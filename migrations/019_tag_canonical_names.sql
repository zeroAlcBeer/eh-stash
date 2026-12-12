-- Store canonical tag names (docs/20261212_tag_canonical_names.md).
--
-- eh_galleries.tags held detail-page link texts. Tags with an alias or note
-- were stored as "name | alias" ("2t | navier haruka 2t") instead of the tag
-- name, which broke tag search, TAG_BLACKLIST, translations and the
-- recommendation vocabulary, and made incremental sync refresh those
-- galleries on every pass. This migration:
--   1. adds eh_galleries.tag_display ("ns:name" -> link text, only where they
--      differ) and tag_vocabulary_meta.rebuild_pending;
--   2. snapshots affected rows in tag_canonical_backup (batch 'initial');
--   3. rewrites each "name | ..." value to "name" (deduplicated within its
--      namespace) and keeps the original text in tag_display. A row where one
--      key would get two different texts is not rewritten and is listed in
--      tag_canonical_exceptions;
--   4. verifies that rows outside the backup are unchanged and that every
--      remaining " | " value is a recorded exception;
--   5. resets the vocabulary, vectors, scores and profile and sets
--      rebuild_pending; the embeddings worker rebuilds them.
-- Rollback and re-apply scripts live in scripts/tag_canonical/, outside this
-- directory, because the runner applies every *.sql file here.

ALTER TABLE eh_galleries
    ADD COLUMN IF NOT EXISTS tag_display JSONB NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE tag_vocabulary_meta
    ADD COLUMN IF NOT EXISTS rebuild_pending BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE IF NOT EXISTS tag_canonical_backup (
    gid         BIGINT      NOT NULL,
    batch       TEXT        NOT NULL,
    old_tags    JSONB,
    new_tags    JSONB,
    migrated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (gid, batch)
);

-- rollback.sql records when it ran; forward.sql rebuilds tag_display of the
-- rows the previous version re-fetched after that.
CREATE TABLE IF NOT EXISTS tag_canonical_rollbacks (
    rolled_back_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS tag_canonical_exceptions (
    gid         BIGINT      NOT NULL,
    batch       TEXT        NOT NULL,
    ns          TEXT        NOT NULL,
    value       TEXT        NOT NULL,
    reason      TEXT        NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Shared by this migration and scripts/tag_canonical/forward.sql.
CREATE OR REPLACE FUNCTION tag_canonical_apply(p_batch TEXT, p_gids BIGINT[] DEFAULT NULL)
RETURNS INTEGER
LANGUAGE plpgsql AS $$
DECLARE
    v_before TEXT;
    v_after  TEXT;
    v_rows   INTEGER;
    v_left   INTEGER;
BEGIN
    -- Temp tables get no statistics on their own. Each is analyzed so the
    -- planner knows its size instead of rescanning a large table per row
    -- (a semi-join nested loop over tc_vals took over 15 minutes).
    --
    -- Rows whose tags are SQL NULL or not a JSON object are left alone; the
    -- count is reported below.
    CREATE TEMP TABLE tc_gids ON COMMIT DROP AS
    SELECT DISTINCT g.gid
    FROM eh_galleries g,
         jsonb_each(CASE WHEN jsonb_typeof(g.tags) = 'object' THEN g.tags ELSE '{}'::jsonb END) AS e(key, arr),
         jsonb_array_elements_text(CASE WHEN jsonb_typeof(e.arr) = 'array' THEN e.arr ELSE '[]'::jsonb END) AS t(val)
    WHERE jsonb_typeof(e.arr) = 'array'
      AND t.val LIKE '% | %'
      AND (p_gids IS NULL OR g.gid = ANY(p_gids));
    ALTER TABLE tc_gids ADD PRIMARY KEY (gid);
    ANALYZE tc_gids;

    -- The rewrite rebuilds tags from array values only; refuse rows that
    -- carry anything else rather than drop it.
    SELECT COUNT(*) INTO v_left
    FROM eh_galleries g
    JOIN tc_gids USING (gid),
         jsonb_each(g.tags) AS e(key, arr)
    WHERE jsonb_typeof(e.arr) <> 'array';
    IF v_left > 0 THEN
        RAISE EXCEPTION 'tag_canonical_apply(%): affected rows have non-array tag values', p_batch;
    END IF;

    CREATE TEMP TABLE tc_vals ON COMMIT DROP AS
    SELECT g.gid, e.key AS ns, t.val, t.ord,
           split_part(t.val, ' | ', 1) AS name
    FROM eh_galleries g
    JOIN tc_gids USING (gid),
         jsonb_each(g.tags) AS e(key, arr),
         jsonb_array_elements_text(e.arr) WITH ORDINALITY AS t(val, ord);
    ANALYZE tc_vals;

    SELECT COUNT(*) INTO v_left
    FROM eh_galleries g
    WHERE g.tags IS NULL OR jsonb_typeof(g.tags) <> 'object';
    IF v_left > 0 THEN
        RAISE NOTICE 'tag_canonical_apply(%): % rows with NULL or non-object tags left as they are',
            p_batch, v_left;
    END IF;

    -- A gallery where one key would get two different texts is not
    -- rewritten at all. Every " | " value it keeps is recorded, so the final
    -- check can account for all of them.
    CREATE TEMP TABLE tc_conflict_keys ON COMMIT DROP AS
    SELECT gid, ns, name
    FROM tc_vals
    WHERE val LIKE '% | %'
    GROUP BY gid, ns, name
    HAVING COUNT(DISTINCT val) > 1;
    ANALYZE tc_conflict_keys;

    INSERT INTO tag_canonical_exceptions (gid, batch, ns, value, reason)
    SELECT v.gid, p_batch, v.ns, v.val,
           CASE WHEN k.gid IS NOT NULL THEN 'one key, several display texts'
                ELSE 'same gallery as a conflicting key' END
    FROM tc_vals v
    LEFT JOIN tc_conflict_keys k USING (gid, ns, name)
    WHERE v.val LIKE '% | %'
      AND v.gid IN (SELECT gid FROM tc_conflict_keys);

    DELETE FROM tc_vals v
    WHERE EXISTS (SELECT 1 FROM tag_canonical_exceptions x
                  WHERE x.gid = v.gid AND x.batch = p_batch);

    -- Set-based rebuild (a correlated subquery per gallery is quadratic).
    CREATE TEMP TABLE tc_dedup ON COMMIT DROP AS
    SELECT gid, ns, name, MIN(ord) AS first_ord
    FROM tc_vals
    GROUP BY gid, ns, name;
    ANALYZE tc_dedup;

    CREATE TEMP TABLE tc_new ON COMMIT DROP AS
    SELECT t.gid, t.tags, COALESCE(x.display, '{}'::jsonb) AS display
    FROM (
        SELECT gid, jsonb_object_agg(ns, names) AS tags
        FROM (
            SELECT gid, ns, jsonb_agg(name ORDER BY first_ord) AS names
            FROM tc_dedup
            GROUP BY gid, ns
        ) per_ns
        GROUP BY gid
    ) t
    LEFT JOIN (
        SELECT gid, jsonb_object_agg(ns || ':' || name, val) AS display
        FROM (SELECT DISTINCT gid, ns, name, val FROM tc_vals WHERE val LIKE '% | %') piped
        GROUP BY gid
    ) x USING (gid);
    CREATE INDEX ON tc_new (gid);
    ANALYZE tc_new;

    -- Checksum of every row outside this batch, before and after.
    SELECT md5(COALESCE(string_agg(md5(g.gid::text || '=' || COALESCE(g.tags::text, '')), '' ORDER BY g.gid), ''))
    INTO v_before
    FROM eh_galleries g WHERE NOT EXISTS (SELECT 1 FROM tc_new n WHERE n.gid = g.gid);

    INSERT INTO tag_canonical_backup (gid, batch, old_tags, new_tags)
    SELECT g.gid, p_batch, g.tags, n.tags
    FROM eh_galleries g JOIN tc_new n USING (gid);

    UPDATE eh_galleries g
    SET tags = n.tags,
        -- Every value of these rows came from link texts, so their display
        -- map is rebuilt from them rather than merged.
        tag_display = n.display
    FROM tc_new n
    WHERE g.gid = n.gid;
    GET DIAGNOSTICS v_rows = ROW_COUNT;

    SELECT md5(COALESCE(string_agg(md5(g.gid::text || '=' || COALESCE(g.tags::text, '')), '' ORDER BY g.gid), ''))
    INTO v_after
    FROM eh_galleries g WHERE NOT EXISTS (SELECT 1 FROM tc_new n WHERE n.gid = g.gid);

    IF v_before IS DISTINCT FROM v_after THEN
        RAISE EXCEPTION 'tag_canonical_apply(%): rows outside the batch changed', p_batch;
    END IF;

    SELECT COUNT(*) INTO v_left
    FROM eh_galleries g,
         jsonb_each(CASE WHEN jsonb_typeof(g.tags) = 'object' THEN g.tags ELSE '{}'::jsonb END) AS e(key, arr),
         jsonb_array_elements_text(CASE WHEN jsonb_typeof(e.arr) = 'array' THEN e.arr ELSE '[]'::jsonb END) AS t(val)
    WHERE jsonb_typeof(e.arr) = 'array'
      AND t.val LIKE '% | %'
      AND (p_gids IS NULL OR g.gid = ANY(p_gids))
      AND NOT EXISTS (SELECT 1 FROM tag_canonical_exceptions x
                      WHERE x.gid = g.gid AND x.batch = p_batch
                        AND x.ns = e.key AND x.value = t.val);
    IF v_left > 0 THEN
        RAISE EXCEPTION 'tag_canonical_apply(%): % " | " values left that are not recorded exceptions',
            p_batch, v_left;
    END IF;

    DROP TABLE tc_new;
    DROP TABLE tc_dedup;
    DROP TABLE tc_vals;
    DROP TABLE tc_conflict_keys;
    DROP TABLE tc_gids;
    RETURN v_rows;
END;
$$;

-- Shared by this migration and the rollback / forward scripts.
CREATE OR REPLACE FUNCTION tag_canonical_reset_recommendations(p_pending BOOLEAN)
RETURNS VOID
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM tag_vocabulary;
    UPDATE tag_vocabulary_meta
    SET dim_count = 0, active_count = 0, rebuild_pending = p_pending, updated_at = NOW()
    WHERE id = 1;
    UPDATE recommended_cache
    SET tag_embedding = NULL, similarity = NULL, updated_at = NOW()
    WHERE tag_embedding IS NOT NULL OR similarity IS NOT NULL;
    UPDATE user_profile SET embedding = NULL, updated_at = NOW() WHERE id = 1;
END;
$$;

SELECT tag_canonical_apply('initial');
SELECT tag_canonical_reset_recommendations(TRUE);
