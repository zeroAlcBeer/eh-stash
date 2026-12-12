-- Re-apply the canonical tag rewrite after rollback.sql, once the new scraper
-- version is going back out (docs/20261212_tag_canonical_names.md, section 7).
-- Migration 019 is already recorded in schema_migrations and will not run
-- again; this script repeats its rewrite on the current data. Safe to run
-- more than once: each run writes a new backup batch and keeps earlier ones.
--
-- Not a migration: keep it out of migrations/.
--
--   1. Stop the scraper.
--   2. psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f scripts/tag_canonical/forward.sql
--   3. Deploy the new scraper version; its embeddings worker sees
--      rebuild_pending and rebuilds.

BEGIN;

SELECT tag_canonical_apply('forward-' || to_char(clock_timestamp(), 'YYYYMMDD"T"HH24MISS'));

-- Drop display entries whose tag is no longer stored (left over from rows the
-- previous version rewrote while rolled back).
UPDATE eh_galleries g
SET tag_display = COALESCE((
        SELECT jsonb_object_agg(d.key, d.value)
        FROM jsonb_each(g.tag_display) AS d(key, value)
        WHERE EXISTS (
            SELECT 1 FROM jsonb_each(g.tags) AS e(ns, arr), jsonb_array_elements_text(e.arr) AS t(name)
            WHERE jsonb_typeof(e.arr) = 'array' AND e.ns || ':' || t.name = d.key)
    ), '{}'::jsonb)
WHERE g.tag_display <> '{}'::jsonb;

SELECT tag_canonical_reset_recommendations(TRUE);

COMMIT;
