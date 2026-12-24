-- Undo the version merges that are still in gallery_version_archive
-- (docs/20261224_gallery_versions.md). Only works until the archive is
-- purged; merges made with archive=false cannot be undone.
--
-- Not a migration: keep it out of migrations/, whose every *.sql file runs.
--
--   1. Stop the scraper (no writes while this runs).
--   2. psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f scripts/gallery_versions/rollback.sql
--   3. Start the scraper: its grouper regroups the restored rows at startup,
--      and rebuild_pending makes the embeddings worker rebuild the profile
--      and scores. Mode stays 'off' until it is set again.
--
-- Favorites moved to a latest version stay there as well (EH lists them on
-- the latest version); the old row gets its own favorite back.

BEGIN;

UPDATE app_settings
SET value = jsonb_set(value, '{mode}', '"off"')
WHERE key = 'version_merge';

INSERT INTO eh_galleries
SELECT r.*
FROM gallery_version_archive a,
     jsonb_populate_record(NULL::eh_galleries, a.gallery) AS r
ON CONFLICT (gid) DO NOTHING;

INSERT INTO gallery_comments
SELECT c.*
FROM gallery_version_archive a,
     jsonb_populate_recordset(NULL::gallery_comments, a.comments) AS c
ON CONFLICT DO NOTHING;

INSERT INTO user_favorites
SELECT f.*
FROM gallery_version_archive a,
     jsonb_populate_record(NULL::user_favorites, a.favorite) AS f
WHERE a.favorite IS NOT NULL
ON CONFLICT (gid) DO NOTHING;

INSERT INTO recommended_cache (gid)
SELECT gid FROM gallery_version_archive
ON CONFLICT (gid) DO NOTHING;

DELETE FROM gallery_version_map
WHERE old_gid IN (SELECT gid FROM gallery_version_archive);

-- Check the restored rows again if merging is resumed later.
INSERT INTO gallery_version_checks (gid, token, reason)
SELECT g.gid, g.token, 'rollback'
FROM eh_galleries g
WHERE g.gid IN (SELECT gid FROM gallery_version_archive)
ON CONFLICT (gid) DO UPDATE
SET status = 'pending', attempts = 0, next_try_at = NOW(), last_error = NULL;

SELECT setval(pg_get_serial_sequence('gallery_comments', 'id'),
              GREATEST((SELECT COALESCE(MAX(id), 1) FROM gallery_comments), 1));

UPDATE tag_vocabulary_meta SET rebuild_pending = TRUE, updated_at = NOW() WHERE id = 1;

\echo == restored
SELECT COUNT(*) AS restored_rows FROM gallery_version_archive;

DELETE FROM gallery_version_archive;

COMMIT;
