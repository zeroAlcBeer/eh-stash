import gzip
import json
import threading

from fastapi import APIRouter, Depends, Request, Response

from db import get_db

router = APIRouter(prefix="/v1/tags", tags=["tags"])

# Translations change only when the scraper syncs a new EhTagTranslation
# release, so the serialized (and gzipped) payload is built once per sha and
# the sha doubles as the ETag.
_cache_lock = threading.Lock()
_cache: dict = {"sha": None, "json": b"", "gzip": b""}

# 'rows' holds the namespace names, served separately as `namespaces`.
_NAMESPACE_ROWS = "rows"


def _build(db, sha: str) -> None:
    db.execute("SELECT raw, name FROM tag_translations WHERE namespace = %s", (_NAMESPACE_ROWS,))
    namespaces = {raw: name for raw, name in db.fetchall()}
    db.execute(
        "SELECT namespace, raw, name FROM tag_translations WHERE namespace <> %s",
        (_NAMESPACE_ROWS,),
    )
    tags: dict[str, dict[str, str]] = {}
    for namespace, raw, name in db.fetchall():
        tags.setdefault(namespace, {})[raw] = name
    body = json.dumps(
        {
            "sha": sha,
            "source": "https://github.com/EhTagTranslation/Database",
            "license": "CC BY-NC-SA 3.0",
            "namespaces": namespaces,
            "tags": tags,
        },
        ensure_ascii=False,
        separators=(",", ":"),
    ).encode()
    _cache.update(sha=sha, json=body, gzip=gzip.compress(body, 6))


@router.get("/translations")
def tag_translations(request: Request, db=Depends(get_db)):
    """Chinese tag translations, keyed namespace -> raw value -> name."""
    db.execute("SELECT sha FROM tag_translation_source")
    row = db.fetchone()
    if row is None:
        # Not synced yet: an empty set lets the frontend fall back to raw tags.
        return {"sha": None, "namespaces": {}, "tags": {}}
    sha = row[0]
    etag = f'"{sha}"'
    headers = {"ETag": etag, "Cache-Control": "no-cache", "Vary": "Accept-Encoding"}
    if request.headers.get("if-none-match") == etag:
        return Response(status_code=304, headers=headers)

    with _cache_lock:
        if _cache["sha"] != sha:
            _build(db, sha)
        body_json, body_gzip = _cache["json"], _cache["gzip"]

    if "gzip" in request.headers.get("accept-encoding", ""):
        return Response(body_gzip, media_type="application/json",
                        headers={**headers, "Content-Encoding": "gzip"})
    return Response(body_json, media_type="application/json", headers=headers)
