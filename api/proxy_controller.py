"""Proxy controller: monitors ban events and switches mihomo nodes.

Architecture:
  - Scraper writes `proxy.banned` events to sync_task_events on ban detection.
  - This controller polls sync_task_events every few seconds for new ban events.
  - On a new ban event, it scans mihomo candidate nodes (SELECT group),
    starting after the current one. For each node it first resolves the exit
    IP and skips nodes that exit through the direct (unproxied) IP, then
    probes exhentai with a cookie-authenticated request.
  - Every request opens a fresh connection: mihomo applies a SELECT change to
    new connections only, so a pooled tunnel would keep probing the first node.
  - If a healthy node is found, it switches mihomo's SELECT to that node.
  - If none is, it restores the pre-scan selection and waits (cooldown to
    avoid storm).
  - Scraper's exponential backoff will detect the recovery on its next probe.

The controller is a singleton started once at app startup via start_worker().
"""

import asyncio
import os
import time
import logging
import httpx
import psycopg2
from typing import Optional

from db import connection_pool

logger = logging.getLogger("proxy_controller")

MIHOMO_API = os.getenv("MIHOMO_API", "")
PROXY_URL = os.getenv("PROXY_URL", "")
EX_COOKIES = os.getenv("EX_COOKIES", "")
EX_BASE_URL = os.getenv("EX_BASE_URL", "https://exhentai.org")

# Cooldown between scans to avoid event storms (scraper sends ban events
# every ~30s while banned). Once we scan, we don't scan again for this long.
SCAN_COOLDOWN_SEC = 300  # 5 minutes

# Poll interval for checking new ban events in sync_task_events.
POLL_INTERVAL_SEC = 5

# Per-node probe timeout.
PROBE_TIMEOUT_SEC = 12

# SELECT group name in mihomo (the top-level selector).
SELECT_GROUP = "SELECT"

# Plain-text IP echo used to find a node's exit IP and the direct IP.
IP_ECHO_URL = os.getenv("IP_ECHO_URL", "https://api.ipify.org")

# Fresh connection per request; see the module docstring.
FRESH_CONN = {"Connection": "close"}


class ProxyState:
    """In-memory state of the proxy controller, shared with the router."""

    def __init__(self):
        self.current_node: Optional[str] = None
        self.last_scan_at: Optional[float] = None
        self.last_scan_result: Optional[str] = None  # "switched" | "all_banned" | "error"
        self.last_switched_to: Optional[str] = None
        self.last_ban_event_at: Optional[float] = None
        self.last_ban_duration: Optional[int] = None
        self.scan_in_progress: bool = False
        self.scan_history: list[dict] = []  # recent scan results, newest first

    def snapshot(self) -> dict:
        return {
            "current_node": self.current_node,
            "last_scan_at": self.last_scan_at,
            "last_scan_result": self.last_scan_result,
            "last_switched_to": self.last_switched_to,
            "last_ban_event_at": self.last_ban_event_at,
            "last_ban_duration": self.last_ban_duration,
            "scan_in_progress": self.scan_in_progress,
            "scan_history": self.scan_history[:10],
            "mihomo_api": MIHOMO_API or None,
            "proxy_url": PROXY_URL or None,
        }


# Global singleton state
state = ProxyState()


def _parse_cookies(raw: str) -> dict:
    cookies = {}
    for pair in raw.split(";"):
        pair = pair.strip()
        if not pair:
            continue
        k, _, v = pair.partition("=")
        k = k.strip()
        v = v.strip()
        if k:
            cookies[k] = v
    return cookies


async def _mihomo_get_select_nodes(client: httpx.AsyncClient) -> list[str]:
    """Get the list of selectable items in the SELECT group."""
    resp = await client.get(f"{MIHOMO_API}/proxies/{SELECT_GROUP}", timeout=5)
    resp.raise_for_status()
    data = resp.json()
    return data.get("all", [])


async def _mihomo_get_proxy_type(client: httpx.AsyncClient, name: str) -> str:
    """Get the type of a proxy entry (Selector, URLTest, Shadowsocks, etc.)."""
    from urllib.parse import quote
    resp = await client.get(f"{MIHOMO_API}/proxies/{quote(name)}", timeout=5)
    resp.raise_for_status()
    return resp.json().get("type", "")


async def _mihomo_get_urltest_groups(client: httpx.AsyncClient) -> list[str]:
    """Get SELECT children that are URLTest groups (skip Selector groups like NON-JP and DIRECT)."""
    all_nodes = await _mihomo_get_select_nodes(client)
    groups = []
    for name in all_nodes:
        if name == "DIRECT":
            continue
        ptype = await _mihomo_get_proxy_type(client, name)
        if ptype == "URLTest":
            groups.append(name)
    return groups


async def _mihomo_switch(client: httpx.AsyncClient, node: str) -> None:
    """Switch the SELECT group to the given node."""
    resp = await client.put(
        f"{MIHOMO_API}/proxies/{SELECT_GROUP}",
        json={"name": node},
        timeout=5,
    )
    resp.raise_for_status()


async def _mihomo_get_current(client: httpx.AsyncClient) -> Optional[str]:
    """Get the currently selected node in the SELECT group."""
    resp = await client.get(f"{MIHOMO_API}/proxies/{SELECT_GROUP}", timeout=5)
    resp.raise_for_status()
    return resp.json().get("now")


async def _exit_ip(proxy: Optional[str]) -> Optional[str]:
    """Return the public IP seen through proxy (None = direct), or None on failure."""
    try:
        async with httpx.AsyncClient(proxy=proxy, headers=FRESH_CONN) as client:
            resp = await client.get(IP_ECHO_URL, timeout=PROBE_TIMEOUT_SEC)
            resp.raise_for_status()
            return resp.text.strip() or None
    except httpx.HTTPError as e:
        logger.warning(f"exit ip lookup failed (proxy={proxy}): {e}")
        return None


def _rotate(nodes: list[str], current: Optional[str]) -> list[str]:
    """Start after the current node and try the current node last."""
    if current not in nodes:
        return nodes
    i = nodes.index(current)
    return nodes[i + 1:] + nodes[: i + 1]


async def _probe_node(
    mihomo_client: httpx.AsyncClient, node: str, cookies: dict, direct_ip: str
) -> dict:
    """Switch SELECT to node and probe exhentai through it.

    Returns {"node", "exit_ip", "status"} where status is:
      "ok"       — site responds normally (200 + content)
      "banned"   — ban page detected
      "direct"   — node exits through the direct IP; not probed
      "error"    — inconclusive (exit IP unknown, timeout, connection error, etc.)
    """
    await _mihomo_switch(mihomo_client, node)
    await asyncio.sleep(0.5)  # let mihomo pick up the switch

    exit_ip = await _exit_ip(PROXY_URL)
    result = {"node": node, "exit_ip": exit_ip}
    if exit_ip is None:
        logger.warning(f"probe {node}: exit ip unknown, skipped")
        return {**result, "status": "error"}
    if exit_ip == direct_ip:
        logger.warning(f"probe {node}: exits through the direct ip, skipped")
        return {**result, "status": "direct"}

    try:
        async with httpx.AsyncClient(proxy=PROXY_URL, headers=FRESH_CONN) as client:
            resp = await client.get(
                EX_BASE_URL,
                cookies=cookies,
                timeout=PROBE_TIMEOUT_SEC,
                follow_redirects=False,
            )
    except httpx.HTTPError as e:
        logger.warning(f"probe {node}: error {type(e).__name__}: {e}")
        return {**result, "status": "error"}

    if resp.status_code != 200:
        logger.warning(f"probe {node}: HTTP {resp.status_code}")
        return {**result, "status": "error"}

    body = resp.text
    if "temporarily banned" in body or "IP address has been" in body:
        logger.info(f"probe {node} ({exit_ip}): banned")
        return {**result, "status": "banned"}

    if len(body) > 100 and ("front_page" in body or "itg" in body):
        logger.info(f"probe {node} ({exit_ip}): ok")
        return {**result, "status": "ok"}

    logger.warning(f"probe {node}: inconclusive (status={resp.status_code} len={len(body)})")
    return {**result, "status": "error"}


async def scan_and_switch() -> dict:
    """Scan candidate nodes and switch to the first healthy one.

    Returns a dict with scan result details.
    """
    if not MIHOMO_API or not PROXY_URL or not EX_COOKIES:
        result = {"error": "MIHOMO_API, PROXY_URL, or EX_COOKIES not configured"}
        logger.warning(result["error"])
        state.last_scan_result = "error"
        state.scan_history.insert(0, result)
        return result

    if state.scan_in_progress:
        result = {"error": "scan already in progress"}
        return result

    state.scan_in_progress = True
    start_time = time.time()

    original: Optional[str] = None
    switched_to: Optional[str] = None
    mihomo_client = httpx.AsyncClient()
    try:
        cookies = _parse_cookies(EX_COOKIES)
        original = await _mihomo_get_current(mihomo_client)
        state.current_node = original

        direct_ip = await _exit_ip(None)
        if direct_ip is None:
            raise RuntimeError("direct ip unknown; cannot tell proxied nodes from direct ones")

        nodes = _rotate(await _mihomo_get_urltest_groups(mihomo_client), original)
        logger.info(f"scan started: {len(nodes)} URLTest groups, current={original}")

        results = []
        for node in nodes:
            r = await _probe_node(mihomo_client, node, cookies, direct_ip)
            results.append(r)
            if r["status"] == "ok":
                switched_to = node
                break

        elapsed = time.time() - start_time
        result = {
            "scanned": len(results),
            "results": results,
            "switched_to": switched_to,
            "restored_to": None if switched_to else original,
            "elapsed_sec": round(elapsed, 1),
            "timestamp": time.time(),
        }

        if switched_to:
            state.last_scan_result = "switched"
            state.last_switched_to = switched_to
            state.current_node = switched_to
            logger.info(f"scan complete: switched to {switched_to} in {elapsed:.1f}s")
        else:
            state.last_scan_result = "all_banned"
            logger.warning(
                f"scan complete: no usable node in {elapsed:.1f}s, restoring {original}"
            )

        state.scan_history.insert(0, result)
        state.last_scan_at = time.time()
        return result

    except Exception as e:
        result = {"error": str(e), "restored_to": original, "timestamp": time.time()}
        state.last_scan_result = "error"
        state.scan_history.insert(0, result)
        logger.error(f"scan failed: {e}")
        return result
    finally:
        # Never leave SELECT on whatever node was probed last.
        if switched_to is None and original:
            try:
                await _mihomo_switch(mihomo_client, original)
                state.current_node = original
            except Exception as e:
                logger.error(f"failed to restore {original}: {e}")
        await mihomo_client.aclose()
        state.scan_in_progress = False


def _fetch_latest_ban_event() -> Optional[dict]:
    """Check for recent proxy.banned events in sync_task_events.

    Returns the latest ban event if there's a new one since last check,
    or None if no new ban events.
    """
    conn = connection_pool.getconn()
    try:
        cur = conn.cursor()
        cur.execute(
            """
            SELECT id, event_type, message, payload, created_at
            FROM sync_task_events
            WHERE event_type = 'proxy.banned'
            ORDER BY id DESC
            LIMIT 1
            """,
        )
        row = cur.fetchone()
        if not row:
            return None
        event_id, event_type, message, payload, created_at = row
        return {
            "id": event_id,
            "event_type": event_type,
            "message": message,
            "payload": payload or {},
            "created_at": created_at,
        }
    finally:
        cur.close()
        connection_pool.putconn(conn)


async def _worker_loop():
    """Background worker: poll for ban events and trigger scan_and_switch."""
    logger.info("proxy controller worker started")
    last_seen_event_id = 0

    # Initialize: fetch current mihomo state
    if MIHOMO_API:
        try:
            async with httpx.AsyncClient() as client:
                state.current_node = await _mihomo_get_current(client)
                logger.info(f"proxy controller initialized, current node: {state.current_node}")
        except Exception as e:
            logger.warning(f"failed to get initial mihomo state: {e}")

    while True:
        try:
            event = _fetch_latest_ban_event()
            if event and event["id"] > last_seen_event_id:
                last_seen_event_id = event["id"]
                state.last_ban_event_at = time.time()
                payload = event.get("payload") or {}
                state.last_ban_duration = payload.get("duration_secs")

                logger.info(
                    f"ban event detected (id={event['id']}), "
                    f"duration={state.last_ban_duration}s"
                )

                # Check cooldown: don't scan if we scanned recently
                if state.last_scan_at and (time.time() - state.last_scan_at) < SCAN_COOLDOWN_SEC:
                    remaining = SCAN_COOLDOWN_SEC - (time.time() - state.last_scan_at)
                    logger.info(f"scan cooldown active, skipping (remaining {remaining:.0f}s)")
                else:
                    await scan_and_switch()

        except Exception as e:
            logger.error(f"worker loop error: {e}")

        await asyncio.sleep(POLL_INTERVAL_SEC)


def start_worker():
    """Start the proxy controller background worker."""
    if not MIHOMO_API:
        logger.warning("MIHOMO_API not set, proxy controller disabled")
        return
    asyncio.create_task(_worker_loop())
