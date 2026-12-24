package db

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type DB struct {
	pool *pgxpool.Pool
}

func New(ctx context.Context, databaseURL string) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse db config: %w", err)
	}
	cfg.MaxConns = 5
	cfg.MinConns = 1

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to db: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping db: %w", err)
	}
	return &DB{pool: pool}, nil
}

func (d *DB) Close() {
	d.pool.Close()
}

func (d *DB) Pool() *pgxpool.Pool {
	return d.pool
}

// GalleryRow represents a row to upsert into eh_galleries.
type GalleryRow struct {
	GID          int64
	Token        string
	Category     string
	Title        string
	TitleJPN     string
	BaseTitle    string // normalized title for grouping
	Uploader     string
	PostedAt     *time.Time
	Language     string
	Pages        int
	Rating       *float64
	FavCount     int
	CommentCount int
	Thumb        string
	Tags         map[string][]string
	// TagDisplay maps "namespace:tag" to the detail link text where it
	// differs from the tag name (migration 019).
	TagDisplay map[string]string
	// KeepTags marks a detail whose tags could not all be resolved: an
	// existing row keeps its stored tags and tag_display, and a new gallery
	// is not inserted (the next scan finds it again).
	KeepTags bool
	IsActive bool

	// Fields captured since 006_detail_extras. All pointer/nullable types
	// so zero-value GalleryRows (e.g. from list-only scans) leave the DB
	// columns NULL, which is the "old-style detail, needs refresh" signal.
	FileSize      string
	FileSizeBytes *int64
	RatingCount   *int
	Visible       string
	ParentGID     *int64
	TorrentCount  int
	IsExpunged    bool
}

// CommentRow represents a row to upsert into gallery_comments.
type CommentRow struct {
	GID               int64
	CommentIndex      int
	Author            string
	AuthorURL         string
	PostedAt          string
	Score             *int
	Body              string
	IsUploaderComment bool
}

// UpsertResult reports what UpsertGalleriesBulk wrote.
type UpsertResult struct {
	Written int
	// Skipped are new galleries not inserted because their detail tags could
	// not be resolved (GalleryRow.KeepTags without a stored row).
	Skipped []int64
}

// SkippedSet returns Skipped as a set.
func (r UpsertResult) SkippedSet() map[int64]bool {
	s := make(map[int64]bool, len(r.Skipped))
	for _, gid := range r.Skipped {
		s[gid] = true
	}
	return s
}

// UpsertGalleriesBulk writes detail rows in gid order. In the same
// transaction it locks the existing rows (the embeddings batch locks in the
// same order), and clears the embedding and score of every gallery whose
// canonical tag set changed so the embeddings worker recomputes them.
func (d *DB) UpsertGalleriesBulk(ctx context.Context, rows []GalleryRow) (UpsertResult, error) {
	var res UpsertResult
	if len(rows) == 0 {
		return res, nil
	}
	rows = append([]GalleryRow(nil), rows...)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].GID < rows[j].GID })

	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return UpsertResult{}, err
	}
	defer tx.Rollback(ctx)

	gids := make([]int64, len(rows))
	for i, r := range rows {
		gids[i] = r.GID
	}
	oldTags, err := lockGalleryTags(ctx, tx, gids)
	if err != nil {
		return UpsertResult{}, err
	}

	var full, keep []GalleryRow
	var changed []int64
	for _, r := range rows {
		old, exists := oldTags[r.GID]
		switch {
		case r.KeepTags && !exists:
			slog.Warn("[DB   ] new gallery skipped: detail tags unresolved", "gid", r.GID)
			res.Skipped = append(res.Skipped, r.GID)
		case r.KeepTags:
			keep = append(keep, r)
		default:
			full = append(full, r)
			if exists && !sameTagSet(old, r.Tags) {
				changed = append(changed, r.GID)
			}
		}
	}

	if err := upsertGalleries(ctx, tx, full, true); err != nil {
		return UpsertResult{}, err
	}
	if err := upsertGalleries(ctx, tx, keep, false); err != nil {
		return UpsertResult{}, err
	}

	// Queue version checks (migration 020) for newer versions whose chain is
	// not known yet and for versions EH marks as replaced.
	if _, err := tx.Exec(ctx, `
		INSERT INTO gallery_version_checks (gid, token, reason)
		SELECT gid, token, CASE WHEN parent_gid IS NOT NULL THEN 'parent' ELSE 'replaced' END
		FROM eh_galleries
		WHERE gid = ANY($1)
		  AND ((parent_gid IS NOT NULL AND first_gid IS NULL) OR visible LIKE 'No (Replaced)%')
		ON CONFLICT (gid) DO NOTHING`, gids); err != nil {
		return UpsertResult{}, fmt.Errorf("queue version checks: %w", err)
	}

	if len(changed) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE recommended_cache SET tag_embedding = NULL, similarity = NULL, updated_at = NOW()
			WHERE gid = ANY($1)`, changed); err != nil {
			return UpsertResult{}, fmt.Errorf("invalidate embeddings: %w", err)
		}
	}

	// Maintain invariant: every gallery row has a matching recommended_cache row
	// so the embeddings worker can pick it up via the partial index without
	// needing a LEFT JOIN.
	var rcValues []string
	var rcArgs []any
	rcIdx := 1
	for _, r := range append(full, keep...) {
		if !r.IsActive {
			continue
		}
		rcValues = append(rcValues, fmt.Sprintf("($%d)", rcIdx))
		rcArgs = append(rcArgs, r.GID)
		rcIdx++
	}
	if len(rcValues) > 0 {
		_, err = tx.Exec(ctx,
			`INSERT INTO recommended_cache (gid) VALUES `+strings.Join(rcValues, ",")+
				` ON CONFLICT (gid) DO NOTHING`,
			rcArgs...)
		if err != nil {
			return UpsertResult{}, fmt.Errorf("upsert recommended_cache: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return UpsertResult{}, err
	}
	res.Written = len(full) + len(keep)
	return res, nil
}

// lockGalleryTags row-locks the existing galleries among gids in gid order and
// returns their stored tags.
func lockGalleryTags(ctx context.Context, tx pgx.Tx, gids []int64) (map[int64]map[string][]string, error) {
	rows, err := tx.Query(ctx,
		`SELECT gid, tags FROM eh_galleries WHERE gid = ANY($1) ORDER BY gid FOR UPDATE`, gids)
	if err != nil {
		return nil, fmt.Errorf("lock galleries: %w", err)
	}
	defer rows.Close()
	out := make(map[int64]map[string][]string)
	for rows.Next() {
		var gid int64
		var raw []byte
		if err := rows.Scan(&gid, &raw); err != nil {
			return nil, err
		}
		var tags map[string][]string
		_ = json.Unmarshal(raw, &tags)
		out[gid] = tags
	}
	return out, rows.Err()
}

// sameTagSet compares two tag maps as sets of (namespace, tag), ignoring
// order and duplicates.
func sameTagSet(a, b map[string][]string) bool {
	set := func(m map[string][]string) map[string]bool {
		s := make(map[string]bool)
		for ns, vals := range m {
			for _, v := range vals {
				s[ns+"\x00"+v] = true
			}
		}
		return s
	}
	sa, sb := set(a), set(b)
	if len(sa) != len(sb) {
		return false
	}
	for k := range sa {
		if !sb[k] {
			return false
		}
	}
	return true
}

// upsertGalleries inserts or updates rows. withTags=false leaves tags and
// tag_display of existing rows untouched (callers only pass existing rows).
func upsertGalleries(ctx context.Context, tx pgx.Tx, rows []GalleryRow, withTags bool) error {
	if len(rows) == 0 {
		return nil
	}
	var values []string
	var args []any
	idx := 1
	for _, r := range rows {
		tags := r.Tags
		if tags == nil {
			// Never store JSON null: tag queries call jsonb_each on it.
			tags = map[string][]string{}
		}
		tagsJSON, _ := json.Marshal(tags)
		display := r.TagDisplay
		if display == nil {
			display = map[string]string{}
		}
		displayJSON, _ := json.Marshal(display)
		ph := make([]string, 0, 25)
		for i := 0; i < 24; i++ {
			p := fmt.Sprintf("$%d", idx+i)
			switch i {
			case 14, 15:
				p += "::jsonb"
			}
			ph = append(ph, p)
			if i == 15 {
				ph = append(ph, "NOW()")
			}
		}
		values = append(values, "("+strings.Join(ph, ",")+")")
		args = append(args,
			r.GID, r.Token, r.Category, r.Title, r.TitleJPN, r.BaseTitle, r.Uploader,
			r.PostedAt, r.Language, r.Pages, r.Rating, r.FavCount,
			r.CommentCount, r.Thumb, string(tagsJSON), string(displayJSON), r.IsActive,
			r.FileSize, r.FileSizeBytes, r.RatingCount, r.Visible,
			r.ParentGID, r.TorrentCount, r.IsExpunged,
		)
		idx += 24
	}

	tagSet := ""
	if withTags {
		tagSet = "tags = EXCLUDED.tags, tag_display = EXCLUDED.tag_display,"
	}
	sql := `INSERT INTO eh_galleries (
		gid, token, category, title, title_jpn, base_title, uploader, posted_at, language,
		pages, rating, fav_count, comment_count, thumb, tags, tag_display, last_synced_at, is_active,
		file_size, file_size_bytes, rating_count, visible, parent_gid, torrent_count, is_expunged
	) VALUES ` + strings.Join(values, ",") + `
	ON CONFLICT (gid) DO UPDATE SET
		token = EXCLUDED.token, category = EXCLUDED.category,
		title = EXCLUDED.title, title_jpn = EXCLUDED.title_jpn,
		base_title = EXCLUDED.base_title,
		uploader = EXCLUDED.uploader, posted_at = EXCLUDED.posted_at,
		language = EXCLUDED.language, pages = EXCLUDED.pages,
		rating = EXCLUDED.rating, fav_count = EXCLUDED.fav_count,
		comment_count = EXCLUDED.comment_count, thumb = EXCLUDED.thumb,
		` + tagSet + ` last_synced_at = NOW(),
		is_active = eh_galleries.is_active AND EXCLUDED.is_active,
		file_size = EXCLUDED.file_size,
		file_size_bytes = EXCLUDED.file_size_bytes,
		rating_count = EXCLUDED.rating_count,
		visible = EXCLUDED.visible,
		parent_gid = EXCLUDED.parent_gid,
		torrent_count = EXCLUDED.torrent_count,
		is_expunged = EXCLUDED.is_expunged`

	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("upsert galleries: %w", err)
	}
	return nil
}

// ReplaceCommentsForGID deletes all existing comments for the given gid and
// inserts the new batch in a single transaction. Called after each detail
// fetch so comment edits / deletions on EH's side are reflected. An empty
// rows slice still clears existing comments (the gallery may have had all
// comments removed).
func (d *DB) ReplaceCommentsForGID(ctx context.Context, gid int64, rows []CommentRow) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx,
		`DELETE FROM gallery_comments WHERE gid = $1`, gid); err != nil {
		return fmt.Errorf("delete gallery_comments: %w", err)
	}

	if len(rows) > 0 {
		var values []string
		var args []any
		args = append(args, gid)
		idx := 2
		for _, r := range rows {
			values = append(values, fmt.Sprintf(
				"($1,$%d,$%d,$%d,$%d,$%d,$%d,$%d)",
				idx, idx+1, idx+2, idx+3, idx+4, idx+5, idx+6,
			))
			args = append(args,
				r.CommentIndex, r.Author, r.AuthorURL, r.PostedAt,
				r.Score, r.Body, r.IsUploaderComment,
			)
			idx += 7
		}
		sql := `INSERT INTO gallery_comments
			(gid, comment_index, author, author_url, posted_at, score, body, is_uploader_comment)
			VALUES ` + strings.Join(values, ",")
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("insert gallery_comments: %w", err)
		}
	}

	return tx.Commit(ctx)
}

func (d *DB) MarkGalleryInactive(ctx context.Context, gid int64) error {
	_, err := d.pool.Exec(ctx,
		"UPDATE eh_galleries SET is_active = FALSE WHERE gid = $1", gid)
	return err
}

func (d *DB) CountGalleriesByCategory(ctx context.Context, category string) (int, error) {
	var count int
	err := d.pool.QueryRow(ctx,
		"SELECT COUNT(*) FROM eh_galleries WHERE LOWER(category) = LOWER($1)", category,
	).Scan(&count)
	return count, err
}

type FavoriteRow struct {
	GID         int64
	FavoritedAt *string
}

// UpsertFavoritesCountNew inserts favorites and returns the count of genuinely
// new rows. An old version's gid is resolved to its latest version through
// gallery_version_map (EH moves favorites to the new version itself, but the
// favorites page may still list the old gid until then); several gids of one
// chain become one favorite with the earliest time.
func (d *DB) UpsertFavoritesCountNew(ctx context.Context, favorites []FavoriteRow) (int, error) {
	if len(favorites) == 0 {
		return 0, nil
	}

	gids := make([]int64, len(favorites))
	tsArr := make([]*string, len(favorites))
	for i, f := range favorites {
		gids[i] = f.GID
		tsArr[i] = f.FavoritedAt
	}

	var newCount int
	err := d.pool.QueryRow(ctx, `
		WITH listed AS (
			SELECT COALESCE(m.latest_gid, t.gid) AS gid,
			       COALESCE((t.val)::timestamptz, NOW()) AS ts
			FROM unnest($1::bigint[], $2::text[]) AS t(gid, val)
			LEFT JOIN gallery_version_map m ON m.old_gid = t.gid
		), upserted AS (
			INSERT INTO user_favorites (gid, favorited_at)
			SELECT l.gid, MIN(l.ts)
			FROM listed l JOIN eh_galleries g ON g.gid = l.gid
			GROUP BY l.gid
			ON CONFLICT (gid) DO UPDATE SET favorited_at = EXCLUDED.favorited_at
			RETURNING (xmax = 0) AS inserted
		)
		SELECT COUNT(*) FILTER (WHERE inserted) FROM upserted
	`, gids, tsArr).Scan(&newCount)
	if err != nil {
		return 0, err
	}
	return newCount, nil
}

func (d *DB) CleanupStaleFavorites(ctx context.Context, allGIDs []int64) (int, error) {
	if len(allGIDs) == 0 {
		tag, err := d.pool.Exec(ctx,
			"DELETE FROM user_favorites WHERE gid IN (SELECT gid FROM eh_galleries WHERE is_active = TRUE)")
		if err != nil {
			return 0, err
		}
		return int(tag.RowsAffected()), nil
	}

	// Listed old versions keep their latest version's favorite.
	tag, err := d.pool.Exec(ctx, `
		DELETE FROM user_favorites
		WHERE gid NOT IN (
			SELECT COALESCE(m.latest_gid, t.gid)
			FROM unnest($1::bigint[]) AS t(gid)
			LEFT JOIN gallery_version_map m ON m.old_gid = t.gid
		)
		  AND gid IN (SELECT gid FROM eh_galleries WHERE is_active = TRUE)
	`, allGIDs)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// GetNonExistingGIDs returns the gids that are neither stored nor known old
// versions (gallery_version_map).
func (d *DB) GetNonExistingGIDs(ctx context.Context, gids []int64) ([]int64, error) {
	if len(gids) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `
		SELECT v.gid FROM unnest($1::bigint[]) AS v(gid)
		LEFT JOIN eh_galleries g ON g.gid = v.gid
		WHERE g.gid IS NULL
		  AND NOT EXISTS (SELECT 1 FROM gallery_version_map m WHERE m.old_gid = v.gid)
	`, gids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []int64
	for rows.Next() {
		var gid int64
		if err := rows.Scan(&gid); err != nil {
			return nil, err
		}
		result = append(result, gid)
	}
	return result, rows.Err()
}

func (d *DB) GalleryGroupFullRebuild(ctx context.Context) (int, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, "TRUNCATE gallery_group_members")
	if err != nil {
		return 0, err
	}

	tag, err := tx.Exec(ctx, `
		WITH multi AS (
			SELECT base_title FROM eh_galleries
			WHERE base_title IS NOT NULL AND base_title != ''
			GROUP BY base_title HAVING COUNT(*) > 1
		),
		grouped AS (
			SELECT MIN(g.gid) OVER (PARTITION BY g.base_title) AS group_id, g.gid
			FROM eh_galleries g JOIN multi m ON g.base_title = m.base_title
		)
		INSERT INTO gallery_group_members (group_id, gid)
		SELECT group_id, gid FROM grouped
		ON CONFLICT (gid) DO UPDATE SET group_id = EXCLUDED.group_id
	`)
	if err != nil {
		return 0, err
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (d *DB) GalleryGroupIncremental(ctx context.Context) (int, error) {
	tag, err := d.pool.Exec(ctx, `
		WITH new_galleries AS (
			SELECT gid, base_title
			FROM eh_galleries
			WHERE base_title IS NOT NULL AND base_title != ''
			  AND gid NOT IN (SELECT gid FROM gallery_group_members)
		),
		matching AS (
			SELECT g.gid, g.base_title
			FROM eh_galleries g
			WHERE g.base_title IS NOT NULL AND g.base_title != ''
			  AND g.base_title IN (SELECT base_title FROM new_galleries)
		),
		multi AS (
			SELECT base_title FROM matching GROUP BY base_title HAVING COUNT(*) > 1
		),
		grouped AS (
			SELECT MIN(m.gid) OVER (PARTITION BY m.base_title) AS group_id, m.gid
			FROM matching m JOIN multi mu ON m.base_title = mu.base_title
		)
		INSERT INTO gallery_group_members (group_id, gid)
		SELECT group_id, gid FROM grouped
		ON CONFLICT (gid) DO UPDATE SET group_id = EXCLUDED.group_id
	`)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (d *DB) GalleryGroupIsEmpty(ctx context.Context) (bool, error) {
	var exists bool
	err := d.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM gallery_group_members LIMIT 1)").Scan(&exists)
	return !exists, err
}

// GetGalleryByGID returns a gallery's basic info for incremental comparison.
func (d *DB) GetGalleryByGID(ctx context.Context, gid int64) (map[string]any, error) {
	var tagsJSON []byte
	var rating *float64
	var fileSize *string
	err := d.pool.QueryRow(ctx,
		"SELECT tags, rating, file_size FROM eh_galleries WHERE gid = $1", gid,
	).Scan(&tagsJSON, &rating, &fileSize)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"rating":    rating,
		"file_size": fileSize,
	}
	var tags map[string][]string
	_ = json.Unmarshal(tagsJSON, &tags)
	result["tags"] = tags
	return result, nil
}

// RefreshCandidate is a gallery that needs detail re-fetch to populate
// the 006_detail_extras columns (file_size, rating_count, visible, etc.).
type RefreshCandidate struct {
	GID      int64
	Token    string
	FavCount int
}

// GetGalleriesNeedingRefresh returns up to limit active galleries where
// file_size IS NULL, ordered by fav_count DESC (highest value first).
// The optional cursor provides stable keyset pagination while successful rows
// disappear from the pending set. OFFSET must not be used on this shrinking
// result set because it skips still-pending galleries after every upsert.
func (d *DB) GetGalleriesNeedingRefresh(
	ctx context.Context,
	minFav int,
	limit int,
	cursorFav *int,
	cursorGID *int64,
) ([]RefreshCandidate, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT gid, token, fav_count
		 FROM eh_galleries
		 WHERE file_size IS NULL
		   AND is_active = true
		   AND fav_count >= $1
		   AND ($3::integer IS NULL OR (fav_count, gid) < ($3::integer, $4::bigint))
		 ORDER BY fav_count DESC, gid DESC
		 LIMIT $2`,
		minFav, limit, cursorFav, cursorGID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []RefreshCandidate
	for rows.Next() {
		var c RefreshCandidate
		if err := rows.Scan(&c.GID, &c.Token, &c.FavCount); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

// GetGalleryRefreshCoverage returns the authoritative target population and
// remaining count for active galleries at the configured favorite threshold.
func (d *DB) GetGalleryRefreshCoverage(ctx context.Context, minFav int) (total int, pending int, err error) {
	err = d.pool.QueryRow(ctx,
		`SELECT COUNT(*), COUNT(*) FILTER (WHERE file_size IS NULL)
		 FROM eh_galleries
		 WHERE is_active = true AND fav_count >= $1`,
		minFav).Scan(&total, &pending)
	return total, pending, err
}
