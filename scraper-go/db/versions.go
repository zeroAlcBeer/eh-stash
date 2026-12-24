package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Gallery version chains (migration 020, docs/20261224_gallery_versions.md).

const (
	VersionModeOff    = "off"
	VersionModeDryRun = "dry_run"
	VersionModeApply  = "apply"

	// versionMaxAttempts failed attempts turn a check (or a chain) blocked.
	versionMaxAttempts = 6
)

// VersionMergeSettings is app_settings.version_merge.
type VersionMergeSettings struct {
	Mode              string
	Archive           bool
	PurgeArchiveAfter *time.Time
	// ApplyLimit, when set, is how many more chains apply mode may merge;
	// at 0 the worker switches the mode back to dry_run (one batch at a time).
	ApplyLimit *int
}

// LoadVersionMergeSettings reads app_settings.version_merge. A missing or
// unreadable setting means "off": nothing is checked or deleted.
func (d *DB) LoadVersionMergeSettings(ctx context.Context) (VersionMergeSettings, error) {
	var raw []byte
	err := d.pool.QueryRow(ctx, `SELECT value FROM app_settings WHERE key = 'version_merge'`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return VersionMergeSettings{Mode: VersionModeOff}, nil
	}
	if err != nil {
		return VersionMergeSettings{Mode: VersionModeOff}, err
	}
	var v struct {
		Mode              string  `json:"mode"`
		Archive           *bool   `json:"archive"`
		PurgeArchiveAfter *string `json:"purge_archive_after"`
		ApplyLimit        *int    `json:"apply_limit"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return VersionMergeSettings{Mode: VersionModeOff}, fmt.Errorf("version_merge: %w", err)
	}
	s := VersionMergeSettings{Mode: v.Mode, Archive: v.Archive == nil || *v.Archive, ApplyLimit: v.ApplyLimit}
	switch s.Mode {
	case VersionModeDryRun, VersionModeApply:
	default:
		s.Mode = VersionModeOff
	}
	if v.PurgeArchiveAfter != nil && *v.PurgeArchiveAfter != "" {
		t, err := time.Parse("2006-01-02", *v.PurgeArchiveAfter)
		if err != nil {
			return VersionMergeSettings{Mode: VersionModeOff}, fmt.Errorf("version_merge.purge_archive_after: %w", err)
		}
		s.PurgeArchiveAfter = &t
	}
	return s, nil
}

// ConsumeVersionApplyLimit subtracts merged chains from apply_limit and, once
// it reaches 0, removes it and sets the mode back to dry_run. Without an
// apply_limit it does nothing.
func (d *DB) ConsumeVersionApplyLimit(ctx context.Context, merged int) error {
	_, err := d.pool.Exec(ctx, `
		UPDATE app_settings
		SET value = CASE
			WHEN (value->>'apply_limit')::int - $1 <= 0
				THEN jsonb_set(value - 'apply_limit', '{mode}', '"dry_run"')
			ELSE jsonb_set(value, '{apply_limit}', to_jsonb((value->>'apply_limit')::int - $1))
		END
		WHERE key = 'version_merge' AND value ? 'apply_limit'`, merged)
	return err
}

// VersionCheck is a gallery waiting for a gdata lookup.
type VersionCheck struct {
	GID   int64
	Token string
}

// PendingVersionChecks returns up to limit due checks in gid order.
func (d *DB) PendingVersionChecks(ctx context.Context, limit int) ([]VersionCheck, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT gid, token FROM gallery_version_checks
		WHERE status = 'pending' AND next_try_at <= NOW()
		ORDER BY gid LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VersionCheck
	for rows.Next() {
		var c VersionCheck
		if err := rows.Scan(&c.GID, &c.Token); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// VersionFact is what gdata reported for one checked gallery.
type VersionFact struct {
	GID          int64
	FirstGID     int64
	CurrentGID   int64 // 0 = this gallery is the latest version
	CurrentToken string
	Error        string // non-empty: the lookup failed for this gallery
}

// RecordVersionFacts stores gdata results: successful checks become
// 'checked' and set eh_galleries.first_gid; failed ones are retried with
// backoff and become 'blocked' after versionMaxAttempts.
func (d *DB) RecordVersionFacts(ctx context.Context, facts []VersionFact) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, f := range facts {
		if f.Error != "" {
			if err := deferChecks(ctx, tx, `gid = $1`, f.GID, f.Error); err != nil {
				return err
			}
			continue
		}
		var current *int64
		var currentToken *string
		if f.CurrentGID != 0 {
			current, currentToken = &f.CurrentGID, &f.CurrentToken
		}
		if _, err := tx.Exec(ctx, `
			UPDATE gallery_version_checks
			SET status = 'checked', first_gid = $2, current_gid = $3, current_token = $4,
			    checked_at = NOW(), next_try_at = NOW(), attempts = 0, last_error = NULL
			WHERE gid = $1`, f.GID, f.FirstGID, current, currentToken); err != nil {
			return fmt.Errorf("record check %d: %w", f.GID, err)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE eh_galleries SET first_gid = $2 WHERE gid = $1`, f.GID, f.FirstGID); err != nil {
			return fmt.Errorf("set first_gid %d: %w", f.GID, err)
		}
	}
	return tx.Commit(ctx)
}

// deferChecks counts a failed attempt on the checks matching where ($1 is its
// argument) and schedules the next one: 10 min, 20, 40 ... capped at 24 h.
func deferChecks(ctx context.Context, tx pgx.Tx, where string, arg any, msg string) error {
	_, err := tx.Exec(ctx, `
		UPDATE gallery_version_checks
		SET attempts = attempts + 1,
		    last_error = $2,
		    next_try_at = NOW() + LEAST(INTERVAL '10 minutes' * POWER(2, attempts), INTERVAL '24 hours'),
		    status = CASE WHEN attempts + 1 >= $3 THEN 'blocked' ELSE status END
		WHERE `+where, arg, msg, versionMaxAttempts)
	if err != nil {
		return fmt.Errorf("defer version check: %w", err)
	}
	return nil
}

// DeferVersionChain counts a failed merge attempt on every checked row of a
// chain. The chain's rows are kept as they are.
func (d *DB) DeferVersionChain(ctx context.Context, firstGID int64, msg string) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := deferChecks(ctx, tx, `first_gid = $1 AND status = 'checked'`, firstGID, msg); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReadyVersionChains returns up to limit chains (by first_gid) that have a
// checked gallery due for merging.
func (d *DB) ReadyVersionChains(ctx context.Context, limit int) ([]int64, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT first_gid FROM gallery_version_checks
		WHERE status = 'checked' AND next_try_at <= NOW()
		GROUP BY first_gid
		ORDER BY MIN(gid) LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var f int64
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// VersionChainPlan is the merge target of a chain.
type VersionChainPlan struct {
	FirstGID    int64
	LatestGID   int64
	LatestToken string
	LatestInDB  bool
	// Olds are the stored versions older than LatestGID.
	Olds []int64
}

// PlanVersionChain picks the latest version of a chain: the newest gid among
// the current_gid values gdata reported and the checked galleries it reported
// as current themselves. gids grow along a chain (a Parent always has a
// smaller gid), so the largest candidate is the newest.
func (d *DB) PlanVersionChain(ctx context.Context, firstGID int64) (VersionChainPlan, error) {
	p := VersionChainPlan{FirstGID: firstGID}
	err := d.pool.QueryRow(ctx, `
		SELECT gid, token FROM (
			SELECT current_gid AS gid, current_token AS token
			FROM gallery_version_checks
			WHERE first_gid = $1 AND status = 'checked' AND current_gid IS NOT NULL
			UNION ALL
			SELECT gid, token
			FROM gallery_version_checks
			WHERE first_gid = $1 AND status = 'checked' AND current_gid IS NULL
		) c
		ORDER BY gid DESC LIMIT 1`, firstGID).Scan(&p.LatestGID, &p.LatestToken)
	if err != nil {
		return p, fmt.Errorf("plan chain %d: %w", firstGID, err)
	}
	if err := d.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM eh_galleries WHERE gid = $1)`, p.LatestGID).Scan(&p.LatestInDB); err != nil {
		return p, err
	}
	rows, err := d.pool.Query(ctx, `
		SELECT gid FROM eh_galleries
		WHERE (gid = $1 OR first_gid = $1) AND gid < $2
		ORDER BY gid`, firstGID, p.LatestGID)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var gid int64
		if err := rows.Scan(&gid); err != nil {
			return p, err
		}
		p.Olds = append(p.Olds, gid)
	}
	return p, rows.Err()
}

// VersionMergeResult reports one chain merge.
type VersionMergeResult struct {
	Merged         []int64 // old gids deleted and mapped to the latest
	FavoritesMoved int
}

// ErrLatestNotUsable means the merge target is missing, inactive or itself
// replaced; the old versions are kept.
var ErrLatestNotUsable = errors.New("latest version is not usable")

// MergeVersionChain replaces every stored version of a chain older than
// latest with latest, in one transaction:
//
//  1. lock the rows in gid order (as UpsertGalleriesBulk does) and require
//     latest to be stored, active and not marked replaced;
//  2. archive the old rows when archive is set;
//  3. move favorites to latest, keeping the earliest favorited_at;
//  4. delete the old rows and their comments, group and recommendation rows;
//  5. map every old gid, and every gid mapped to one of them, to latest;
//  6. set latest's first_gid and drop the chain's finished checks.
//
// Any error rolls everything back. The caller rebuilds groups and the user
// profile afterwards.
func (d *DB) MergeVersionChain(ctx context.Context, firstGID, latest int64, archive bool) (VersionMergeResult, error) {
	var res VersionMergeResult
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT gid FROM eh_galleries
		WHERE gid = $2 OR ((gid = $1 OR first_gid = $1) AND gid < $2)
		ORDER BY gid FOR UPDATE`, firstGID, latest)
	if err != nil {
		return res, fmt.Errorf("lock chain: %w", err)
	}
	var olds []int64
	latestFound := false
	for rows.Next() {
		var gid int64
		if err := rows.Scan(&gid); err != nil {
			rows.Close()
			return res, err
		}
		if gid == latest {
			latestFound = true
		} else {
			olds = append(olds, gid)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	if !latestFound {
		return res, fmt.Errorf("%w: %d not stored", ErrLatestNotUsable, latest)
	}
	var active, replaced bool
	if err := tx.QueryRow(ctx, `
		SELECT is_active, COALESCE(visible, '') LIKE 'No (Replaced)%'
		FROM eh_galleries WHERE gid = $1`, latest).Scan(&active, &replaced); err != nil {
		return res, err
	}
	if !active || replaced {
		return res, fmt.Errorf("%w: %d active=%v replaced=%v", ErrLatestNotUsable, latest, active, replaced)
	}

	if len(olds) > 0 {
		if archive {
			if _, err := tx.Exec(ctx, `
				INSERT INTO gallery_version_archive (gid, latest_gid, gallery, comments, favorite)
				SELECT g.gid, $2, to_jsonb(g),
				       COALESCE((SELECT jsonb_agg(to_jsonb(c) ORDER BY c.comment_index)
				                 FROM gallery_comments c WHERE c.gid = g.gid), '[]'::jsonb),
				       (SELECT to_jsonb(f) FROM user_favorites f WHERE f.gid = g.gid)
				FROM eh_galleries g WHERE g.gid = ANY($1)
				ON CONFLICT (gid) DO UPDATE SET
				    latest_gid = EXCLUDED.latest_gid, gallery = EXCLUDED.gallery,
				    comments = EXCLUDED.comments, favorite = EXCLUDED.favorite,
				    archived_at = NOW()`, olds, latest); err != nil {
				return res, fmt.Errorf("archive: %w", err)
			}
		}

		if err := tx.QueryRow(ctx, `
			WITH moved AS (
				DELETE FROM user_favorites WHERE gid = ANY($1) RETURNING favorited_at
			), ins AS (
				INSERT INTO user_favorites (gid, favorited_at)
				SELECT $2, MIN(favorited_at) FROM moved HAVING COUNT(*) > 0
				ON CONFLICT (gid) DO UPDATE
				SET favorited_at = LEAST(user_favorites.favorited_at, EXCLUDED.favorited_at)
			)
			SELECT COUNT(*) FROM moved`, olds, latest).Scan(&res.FavoritesMoved); err != nil {
			return res, fmt.Errorf("move favorites: %w", err)
		}

		for _, stmt := range []string{
			`DELETE FROM recommended_cache WHERE gid = ANY($1)`,
			`DELETE FROM gallery_group_members WHERE gid = ANY($1)`,
			`DELETE FROM gallery_comments WHERE gid = ANY($1)`,
			`DELETE FROM eh_galleries WHERE gid = ANY($1)`,
		} {
			if _, err := tx.Exec(ctx, stmt, olds); err != nil {
				return res, fmt.Errorf("delete old versions: %w", err)
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE gallery_version_map SET latest_gid = $2, merged_at = NOW()
			WHERE latest_gid = ANY($1)`, olds, latest); err != nil {
			return res, fmt.Errorf("remap: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO gallery_version_map (old_gid, latest_gid, first_gid)
			SELECT unnest($1::bigint[]), $2, $3
			ON CONFLICT (old_gid) DO UPDATE SET
			    latest_gid = EXCLUDED.latest_gid, first_gid = EXCLUDED.first_gid, merged_at = NOW()`,
			olds, latest, firstGID); err != nil {
			return res, fmt.Errorf("map: %w", err)
		}
	}

	// latest may be mapped from an earlier merge that a rollback undid.
	if _, err := tx.Exec(ctx, `DELETE FROM gallery_version_map WHERE old_gid = $1`, latest); err != nil {
		return res, err
	}
	if _, err := tx.Exec(ctx, `UPDATE eh_galleries SET first_gid = $2 WHERE gid = $1`, latest, firstGID); err != nil {
		return res, err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM gallery_version_checks
		WHERE gid = ANY($1) OR gid = $2 OR (first_gid = $3 AND gid < $2)`,
		olds, latest, firstGID); err != nil {
		return res, fmt.Errorf("drop checks: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	res.Merged = olds
	return res, nil
}

// MappedGIDs returns which of gids are old versions, mapped to their latest.
func (d *DB) MappedGIDs(ctx context.Context, gids []int64) (map[int64]int64, error) {
	out := make(map[int64]int64)
	if len(gids) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT old_gid, latest_gid FROM gallery_version_map WHERE old_gid = ANY($1)`, gids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var o, l int64
		if err := rows.Scan(&o, &l); err != nil {
			return nil, err
		}
		out[o] = l
	}
	return out, rows.Err()
}

// PurgeVersionArchive empties gallery_version_archive.
func (d *DB) PurgeVersionArchive(ctx context.Context) (int, error) {
	tag, err := d.pool.Exec(ctx, `DELETE FROM gallery_version_archive`)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
