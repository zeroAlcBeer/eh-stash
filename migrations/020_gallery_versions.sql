-- 020_gallery_versions.sql
-- Keep only the latest version of each gallery chain
-- (docs/20261224_gallery_versions.md).
--
-- EH links versions of one gallery: the detail page of a newer version
-- names its Parent (the previous version), and the gdata API reports
-- first_gid (the first version of the chain) for newer versions and
-- current_gid (the latest version) for replaced ones. Every version of a
-- chain has the same first_gid, so first_gid identifies the work even when
-- intermediate versions were never scraped.
--
-- The version worker (scraper-go/worker/versions.go) checks queued galleries
-- with gdata, fetches the latest version when it is missing, and then, in
-- one transaction, moves favorites to the latest version, records every old
-- gid in gallery_version_map and deletes the old rows. Nothing else in the
-- system needs to know that a work had several gids.
--
-- New columns / tables:
--   eh_galleries.first_gid   chain identity from gdata; NULL = not checked
--   gallery_version_map      old gid -> latest gid, kept permanently so old
--                            links and favorites still resolve
--   gallery_version_checks   galleries waiting for (or done with) gdata
--   gallery_version_archive  full copies of deleted rows, a temporary
--                            rollback aid only (see purge_archive_after)
--   app_settings.version_merge
--     mode                 'off' | 'dry_run' (gdata only) | 'apply'
--     archive              archive rows before deleting them
--     purge_archive_after  ISO date; the worker empties the archive after it

ALTER TABLE eh_galleries
    ADD COLUMN IF NOT EXISTS first_gid BIGINT;

CREATE INDEX IF NOT EXISTS idx_eh_galleries_first_gid
    ON eh_galleries (first_gid)
    WHERE first_gid IS NOT NULL;

CREATE TABLE IF NOT EXISTS gallery_version_map (
    old_gid    BIGINT PRIMARY KEY,
    latest_gid BIGINT NOT NULL,
    first_gid  BIGINT NOT NULL,
    merged_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (old_gid < latest_gid)
);

CREATE INDEX IF NOT EXISTS idx_gallery_version_map_latest
    ON gallery_version_map (latest_gid);

CREATE TABLE IF NOT EXISTS gallery_version_checks (
    gid           BIGINT PRIMARY KEY,
    token         TEXT NOT NULL,
    reason        TEXT NOT NULL,                 -- 'parent' | 'replaced'
    status        TEXT NOT NULL DEFAULT 'pending'
                  CHECK (status IN ('pending', 'checked', 'blocked')),
    first_gid     BIGINT,
    current_gid   BIGINT,                        -- set when gdata reports a newer version
    current_token TEXT,
    attempts      INT NOT NULL DEFAULT 0,
    next_try_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error    TEXT,
    checked_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_gallery_version_checks_pending
    ON gallery_version_checks (next_try_at, gid)
    WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS idx_gallery_version_checks_chain
    ON gallery_version_checks (first_gid, next_try_at)
    WHERE status = 'checked';

CREATE TABLE IF NOT EXISTS gallery_version_archive (
    gid         BIGINT PRIMARY KEY,
    latest_gid  BIGINT NOT NULL,
    gallery     JSONB NOT NULL,                  -- to_jsonb(eh_galleries row)
    comments    JSONB NOT NULL DEFAULT '[]'::jsonb,
    favorite    JSONB,                           -- to_jsonb(user_favorites row)
    archived_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO app_settings (key, value) VALUES
    ('version_merge', '{"mode": "dry_run", "archive": true, "purge_archive_after": null}'::jsonb)
ON CONFLICT (key) DO NOTHING;

-- Backfill scope: galleries that are known to belong to a chain, i.e. newer
-- versions (Parent set) and versions EH marks as replaced. A first version
-- still marked Visible=Yes whose newer versions were never scraped is not
-- found this way; a later full check can cover it.
INSERT INTO gallery_version_checks (gid, token, reason)
SELECT gid, token,
       CASE WHEN parent_gid IS NOT NULL THEN 'parent' ELSE 'replaced' END
FROM eh_galleries
WHERE parent_gid IS NOT NULL OR visible LIKE 'No (Replaced)%'
ON CONFLICT (gid) DO NOTHING;
