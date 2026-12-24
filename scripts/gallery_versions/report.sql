-- Read-only report of the version merge (docs/20261224_gallery_versions.md).
-- In dry_run mode it shows what apply would do with the checks made so far.
--
--   psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1 -f scripts/gallery_versions/report.sql

BEGIN TRANSACTION READ ONLY;

\echo == settings
SELECT value FROM app_settings WHERE key = 'version_merge';

\echo == checks by status
SELECT status, reason, COUNT(*) AS galleries,
       COUNT(*) FILTER (WHERE current_gid IS NOT NULL) AS replaced
FROM gallery_version_checks
GROUP BY status, reason ORDER BY status, reason;

\echo == most frequent check errors
SELECT status, last_error, COUNT(*) AS galleries
FROM gallery_version_checks
WHERE last_error IS NOT NULL
GROUP BY status, last_error ORDER BY galleries DESC LIMIT 10;

\echo == merge plan for checked chains
WITH vr_latest AS (
    -- Same target rule as db.PlanVersionChain.
    SELECT first_gid, MAX(gid) AS latest_gid
    FROM (
        SELECT first_gid, current_gid AS gid FROM gallery_version_checks
        WHERE status = 'checked' AND current_gid IS NOT NULL
        UNION ALL
        SELECT first_gid, gid FROM gallery_version_checks
        WHERE status = 'checked' AND current_gid IS NULL
    ) c
    GROUP BY first_gid
), vr_olds AS (
    SELECT l.first_gid, l.latest_gid, g.gid
    FROM vr_latest l
    JOIN eh_galleries g ON (g.gid = l.first_gid OR g.first_gid = l.first_gid) AND g.gid < l.latest_gid
)
SELECT
    (SELECT COUNT(*) FROM vr_latest) AS chains,
    (SELECT COUNT(DISTINCT first_gid) FROM vr_olds) AS chains_with_old_rows,
    (SELECT COUNT(*) FROM vr_latest l
      WHERE NOT EXISTS (SELECT 1 FROM eh_galleries g WHERE g.gid = l.latest_gid)) AS latest_to_fetch,
    (SELECT COUNT(*) FROM vr_olds) AS old_rows_to_delete,
    (SELECT COUNT(*) FROM vr_olds o JOIN user_favorites f USING (gid)) AS favorites_to_move,
    (SELECT COUNT(*) FROM vr_olds o JOIN gallery_comments c USING (gid)) AS comments_dropped;

\echo == old rows by stored Visible value
WITH vr_latest AS (
    -- Same target rule as db.PlanVersionChain.
    SELECT first_gid, MAX(gid) AS latest_gid
    FROM (
        SELECT first_gid, current_gid AS gid FROM gallery_version_checks
        WHERE status = 'checked' AND current_gid IS NOT NULL
        UNION ALL
        SELECT first_gid, gid FROM gallery_version_checks
        WHERE status = 'checked' AND current_gid IS NULL
    ) c
    GROUP BY first_gid
), vr_olds AS (
    SELECT l.first_gid, l.latest_gid, g.gid
    FROM vr_latest l
    JOIN eh_galleries g ON (g.gid = l.first_gid OR g.first_gid = l.first_gid) AND g.gid < l.latest_gid
)
SELECT COALESCE(NULLIF(g.visible, ''), '(no detail)') AS visible, COUNT(*) AS rows
FROM vr_olds o JOIN eh_galleries g USING (gid)
GROUP BY 1 ORDER BY 2 DESC;

\echo == sample chains (first_gid, latest, old gids)
WITH vr_latest AS (
    -- Same target rule as db.PlanVersionChain.
    SELECT first_gid, MAX(gid) AS latest_gid
    FROM (
        SELECT first_gid, current_gid AS gid FROM gallery_version_checks
        WHERE status = 'checked' AND current_gid IS NOT NULL
        UNION ALL
        SELECT first_gid, gid FROM gallery_version_checks
        WHERE status = 'checked' AND current_gid IS NULL
    ) c
    GROUP BY first_gid
), vr_olds AS (
    SELECT l.first_gid, l.latest_gid, g.gid
    FROM vr_latest l
    JOIN eh_galleries g ON (g.gid = l.first_gid OR g.first_gid = l.first_gid) AND g.gid < l.latest_gid
)
SELECT first_gid, latest_gid, array_agg(gid ORDER BY gid) AS old_gids
FROM vr_olds GROUP BY first_gid, latest_gid ORDER BY COUNT(*) DESC, first_gid LIMIT 10;

\echo == done so far
SELECT (SELECT COUNT(*) FROM gallery_version_map) AS mapped_old_gids,
       (SELECT COUNT(*) FROM gallery_version_archive) AS archived_rows,
       (SELECT COUNT(*) FROM gallery_version_map m
         WHERE NOT EXISTS (SELECT 1 FROM eh_galleries g WHERE g.gid = m.latest_gid)) AS map_targets_missing,
       (SELECT COUNT(*) FROM eh_galleries g
         WHERE EXISTS (SELECT 1 FROM gallery_version_map m WHERE m.old_gid = g.gid)) AS mapped_rows_still_stored,
       (SELECT COUNT(*) FROM user_favorites f
         WHERE NOT EXISTS (SELECT 1 FROM eh_galleries g WHERE g.gid = f.gid)) AS favorites_without_gallery;

COMMIT;
