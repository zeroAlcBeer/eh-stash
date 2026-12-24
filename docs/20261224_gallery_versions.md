# Keep only the latest version of each gallery

## Problem

EH replaces a gallery by uploading a new version with a new gid. The new
version's detail page names its **Parent** (the previous version), and the
old version shows `Visible: No (Replaced)`.

The listing filter added in `906eb45` read that link backwards. It hid every
gallery with `parent_gid` set, which hid the **newer** versions and kept the
old ones. A read-only check on 2026-12-24 found:

- 11,363 active latest versions hidden, 9,222 of them with no older version
  stored (the work was invisible), and 191 of the user's favorites among them;
- 3,528 stored versions with a stored successor, 2,311 of them still marked
  `Visible: Yes` (the flag goes stale until the detail page is fetched again).

Besides the listings, old copies also fed the tag frequencies (IDF), the
recommendation candidates and the base_title groups.

## Facts the design relies on

- **EH moves personal favorites to the new version** and keeps the original
  favorite time. No stored favorite pointed to a version with a stored
  successor. 51 favorites are older than the version they point to, e.g. a
  gallery posted on 12-13 was favorited on 04-16. Local favorites therefore
  just follow the favorites sync. The only gap is the time between EH's move
  and the next sync.
- **gdata reports the chain directly.** For a replaced gallery it returns
  `current_gid` / `current_key` (the latest version and its token); for a
  newer version it returns `parent_gid` and `first_gid` (the first version of
  the chain). Every version of a chain has the same `first_gid`, even when
  intermediate versions were never scraped. One request covers 25 galleries.
- Along a chain gids only grow: no stored Parent has a gid ≥ its child, and
  no gallery has two children.

## Model

A work is a chain identified by `first_gid`. Only its latest version is
stored. Nothing outside the scraper's version resolver knows that a work had
several gids.

| Object | Lifetime | Purpose |
|---|---|---|
| `eh_galleries.first_gid` | permanent | chain identity, set from gdata |
| `gallery_version_map` (old → latest) | permanent | old links, favorites sync and scans resolve old gids |
| `gallery_version_checks` | until merged | galleries waiting for, or done with, gdata |
| `gallery_version_archive` | temporary | rollback during the migration only |
| `app_settings.version_merge` | | mode and archive settings (below) |

Translations are not versions: a Japanese chain and a Chinese chain of the
same work are separate chains, each keeping its own latest version, grouped by
`base_title` as before. Neither `base_title` nor `group_id` is used to infer
versions.

## Flow

1. **Queue.** Every detail upsert queues a check for a newer version whose
   chain is unknown (`parent_gid` set, `first_gid` empty) and for a version
   marked replaced. Migration 020 queues the existing ones (13,330 rows, 534
   gdata requests).
2. **Check** (all modes except `off`). The worker sends at most one EH
   request (gdata, or else one latest-version fetch) per 10 s through the
   shared rate limiter; database-only work (merges of stored chains, check
   cleanup) runs without that gap. It records
   `first_gid` and `current_gid`. Failed lookups back off (10 min, doubling,
   capped at 24 h) and become `blocked` after 6 attempts.
3. **Merge** (`apply` only). For each ready chain the target is the largest
   gid among the reported `current_gid`s and the checked galleries reported
   as current.
   - If the target is not stored, its detail page is fetched first. It must
     parse, have a title and a Parent, and have all tags resolved. Otherwise
     the old versions stay and the chain is retried with backoff. A target
     whose page says Replaced is stored, the merge waits, and its own check
     finds the next version.
   - Then one transaction locks the rows and requires the target to be
     stored, active and not replaced. It archives the old rows if `archive`
     is set, moves favorites to the target (earliest time wins), deletes the
     old rows with their comments, group and recommendation rows, maps every
     old gid (and gids already mapped to them) to the target, and drops the
     finished checks. Any error rolls back everything.
   - Afterwards the groups are rebuilt, and the user profile is rebuilt when a
     favorite moved.
4. **Sync paths.** Incremental and full scans skip mapped gids. The favorites
   sync resolves them to the latest version (several gids of one chain become
   one favorite) and does not remove a favorite whose old gid is still listed.
   `GET /v1/galleries/{gid}` and its comments resolve an old gid; the detail
   page then replaces the URL with the latest gid.

Comments of old versions are not carried over; they are dropped with the row.

## Settings

`app_settings.version_merge` (JSONB):

| Key | Values |
|---|---|
| `mode` | `off`, `dry_run` (default after migration 020: checks only, nothing fetched or deleted), `apply` |
| `archive` | `true` (default): archive rows before deleting them |
| `apply_limit` | optional: number of chains whose data may change (old rows deleted or latest version stored); then `mode` goes back to `dry_run`. Chains that only need their checks cleaned up and failed attempts do not count; a chain counts once, when it resolves |
| `purge_archive_after` | optional ISO date: once passed, the worker empties the archive |

```sql
UPDATE app_settings SET value = value || '{"mode":"apply","apply_limit":200}'
WHERE key = 'version_merge';
```

## Runbook

Deploy order: scraper (runs migration 020, starts in `dry_run`), then api,
then frontend.

1. **Dry run.** Wait until `report.sql` shows no `pending` checks, then read
   the merge plan: chains, latest versions to fetch, rows to delete,
   favorites to move, blocked checks and their errors.

   ```sh
   psql "$DATABASE_URL" -X -f scripts/gallery_versions/report.sql
   ```

2. **Batches.** Set `mode` to `apply` with an `apply_limit` (start small,
   e.g. 50). When the worker returns to `dry_run`, check before the next
   batch: `report.sql` "done so far" shows mapped old gids, archived rows, map
   targets missing (must be 0), mapped rows still stored (must be 0) and
   favorites without a gallery (must be 0). Spot-check a few old gids in the
   UI: they open the latest version.
3. **Acceptance.** After the last batch, set `"archive": false` (daily
   updates are not archived) and `"purge_archive_after"` to 30 days after
   acceptance. Leave `mode` at `apply` so new versions merge as they arrive.
4. **Rollback** (only while the archive exists). Stop the scraper, run
   `scripts/gallery_versions/rollback.sql`, start the scraper. It restores
   the archived rows, their comments, favorites and recommendation rows,
   removes their map entries, queues them for checking again, sets `mode` to
   `off` and requests a profile/score rebuild.

## Limits

- A first version stored as `Visible: Yes` whose newer versions were never
  scraped is not queued: it has no Parent and no Replaced flag. It is found
  when its detail page is fetched again (refresh shows Replaced and queues
  it) or by a later full check of all stored galleries, which is not part of
  this change (≈8,900 gdata requests).
- The tag vocabulary's IDF is rebuilt only when the vocabulary is rebuilt.
  Old rows stop counting from then on; 3.5k of 222k rows barely move it, so
  no forced rebuild.
