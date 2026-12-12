-- Roll back migration 019's tag rewrite so the previous scraper version can
-- run (docs/20261212_tag_canonical_names.md, section 7).
--
-- Not a migration: keep it out of migrations/, whose every *.sql file runs.
--
--   1. Stop the scraper (no writes while this runs).
--   2. psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f scripts/tag_canonical/rollback.sql
--   3. Handle the rows listed as "changed since rewrite" by hand.
--   4. Start the previous scraper version: the empty vocabulary triggers its
--      bootstrap rebuild. Check vocabulary, profile, pending embeddings and the
--      recommended endpoint. If anything fails, stop writes and run
--      SELECT tag_canonical_reset_recommendations(FALSE); again before retrying.
--
-- tag_display, rebuild_pending and tag_canonical_backup stay: forward.sql
-- needs them to re-apply.

BEGIN;

-- Latest rewrite of each gallery.
CREATE TEMP TABLE tc_rb ON COMMIT DROP AS
SELECT DISTINCT ON (b.gid) b.gid, b.batch, b.old_tags, b.new_tags
FROM tag_canonical_backup b
ORDER BY b.gid, b.migrated_at DESC;

UPDATE eh_galleries g
SET tags = r.old_tags
FROM tc_rb r
WHERE g.gid = r.gid AND g.tags IS NOT DISTINCT FROM r.new_tags;

\echo == changed since rewrite (not restored; handle by hand)
SELECT r.gid, r.batch, g.last_synced_at
FROM tc_rb r JOIN eh_galleries g USING (gid)
WHERE g.tags IS DISTINCT FROM r.new_tags AND g.tags IS DISTINCT FROM r.old_tags
ORDER BY r.gid;

SELECT tag_canonical_reset_recommendations(FALSE);

-- From here on the previous version rewrites tags without tag_display;
-- forward.sql rebuilds the display map of rows synced after this point.
INSERT INTO tag_canonical_rollbacks DEFAULT VALUES;

COMMIT;
