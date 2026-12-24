//go:build integration

package db

// Integration tests for migration 020 and the version merge.
//
//	docker run -d --rm --name ehstash-test-pg -e POSTGRES_PASSWORD=test \
//	  -p 127.0.0.1:55432:5432 pgvector/pgvector:pg16
//	TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres \
//	  go test -tags integration ./db/ -run Version

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func versionDB(t *testing.T) *DB {
	t.Helper()
	d := testDB(t)
	migrate(t, d, "999")
	exec(t, d, `UPDATE app_settings SET value = '{"mode":"apply","archive":true}' WHERE key = 'version_merge'`)
	return d
}

// seedVersion stores a gallery as the scraper would: parent and visible from
// the detail page.
func seedVersion(t *testing.T, d *DB, gid int64, parent any, visible string) {
	t.Helper()
	exec(t, d, `INSERT INTO eh_galleries (gid, token, category, title, base_title, tags, is_active,
		posted_at, parent_gid, visible, file_size)
		VALUES ($1::bigint, 'tok'||$1::text, 'Manga', 't', 'same', '{"artist":["a"]}'::jsonb, TRUE, NOW(), $2::bigint, $3, '1 MiB')`,
		gid, parent, visible)
	exec(t, d, `INSERT INTO recommended_cache (gid) VALUES ($1)`, gid)
}

func gids(t *testing.T, d *DB, sql string, args ...any) []int64 {
	t.Helper()
	rows, err := d.pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var g int64
		if err := rows.Scan(&g); err != nil {
			t.Fatal(err)
		}
		out = append(out, g)
	}
	return out
}

func runVersionScript(t *testing.T, d *DB, name string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../../scripts/gallery_versions", name))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), `\`) {
			lines = append(lines, l)
		}
	}
	if _, err := d.pool.Exec(context.Background(), strings.Join(lines, "\n"), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("script %s: %v", name, err)
	}
}

// mergeAll runs the plan + merge steps the worker runs for every ready chain
// whose latest version is stored.
func mergeAll(t *testing.T, d *DB) {
	t.Helper()
	ctx := context.Background()
	chains, err := d.ReadyVersionChains(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range chains {
		p, err := d.PlanVersionChain(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.MergeVersionChain(ctx, p.FirstGID, p.LatestGID, true); err != nil {
			t.Fatalf("merge chain %d: %v", f, err)
		}
	}
}

func TestVersionMigrationQueuesKnownChains(t *testing.T) {
	d := testDB(t)
	migrate(t, d, "019_tag_canonical_names.sql")
	seedVersion(t, d, 10, nil, "Yes")
	seedVersion(t, d, 11, nil, "No (Replaced)")
	seedVersion(t, d, 20, 10, "Yes")
	migrate(t, d, "999")
	if got := gids(t, d, `SELECT gid FROM gallery_version_checks WHERE status = 'pending' ORDER BY gid`); !reflect.DeepEqual(got, []int64{11, 20}) {
		t.Errorf("queued = %v, want [11 20]", got)
	}
	s, err := d.LoadVersionMergeSettings(context.Background())
	if err != nil || s.Mode != VersionModeDryRun || !s.Archive {
		t.Errorf("settings = %+v, %v; want dry_run with archive", s, err)
	}
}

// A -> B -> C stored, A favorited before C existed, B still marked Yes.
func TestVersionMergeChain(t *testing.T) {
	d := versionDB(t)
	ctx := context.Background()
	seedVersion(t, d, 100, nil, "Yes")
	seedVersion(t, d, 200, 100, "Yes")
	seedVersion(t, d, 300, 200, "Yes")
	exec(t, d, `INSERT INTO user_favorites (gid, favorited_at) VALUES (100, '2020-01-01'), (300, '2024-01-01')`)
	exec(t, d, `INSERT INTO gallery_comments (gid, comment_index, author, body) VALUES (100, 0, 'u', 'old note')`)
	exec(t, d, `INSERT INTO gallery_group_members (group_id, gid) VALUES (100, 100), (100, 200), (100, 300)`)
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (200, 'tok200', 'parent'), (300, 'tok300', 'parent')`)

	if err := d.RecordVersionFacts(ctx, []VersionFact{
		{GID: 200, FirstGID: 100, CurrentGID: 300, CurrentToken: "tok300"},
		{GID: 300, FirstGID: 100},
	}); err != nil {
		t.Fatal(err)
	}
	p, err := d.PlanVersionChain(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if p.LatestGID != 300 || !p.LatestInDB || !reflect.DeepEqual(p.Olds, []int64{100, 200}) {
		t.Fatalf("plan = %+v", p)
	}
	res, err := d.MergeVersionChain(ctx, 100, 300, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Merged, []int64{100, 200}) || res.FavoritesMoved != 1 {
		t.Errorf("result = %+v", res)
	}

	if got := gids(t, d, `SELECT gid FROM eh_galleries ORDER BY gid`); !reflect.DeepEqual(got, []int64{300}) {
		t.Errorf("stored = %v, want [300]", got)
	}
	if got := scalar[time.Time](t, d, `SELECT favorited_at FROM user_favorites WHERE gid = 300`); !got.Equal(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("favorited_at = %v, want the earliest (2020-01-01)", got)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM user_favorites`); n != 1 {
		t.Errorf("favorites = %d, want 1", n)
	}
	if got := gids(t, d, `SELECT latest_gid FROM gallery_version_map ORDER BY old_gid`); !reflect.DeepEqual(got, []int64{300, 300}) {
		t.Errorf("map targets = %v", got)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM gallery_comments`,
		`SELECT COUNT(*) FROM recommended_cache WHERE gid <> 300`,
		`SELECT COUNT(*) FROM gallery_group_members WHERE gid <> 300`,
		`SELECT COUNT(*) FROM gallery_version_checks`,
	} {
		if n := scalar[int](t, d, q); n != 0 {
			t.Errorf("%s = %d, want 0", q, n)
		}
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM gallery_version_archive WHERE latest_gid = 300 AND jsonb_array_length(comments) = (gid = 100)::int`); n != 2 {
		t.Errorf("archived rows = %d, want 2", n)
	}
	if f := scalar[int64](t, d, `SELECT first_gid FROM eh_galleries WHERE gid = 300`); f != 100 {
		t.Errorf("first_gid = %d", f)
	}

	// Idempotent: nothing is ready any more, and a repeated merge changes nothing.
	if chains, _ := d.ReadyVersionChains(ctx, 10); len(chains) != 0 {
		t.Errorf("ready chains after merge = %v", chains)
	}
	if res, err := d.MergeVersionChain(ctx, 100, 300, true); err != nil || len(res.Merged) != 0 {
		t.Errorf("repeat merge = %+v, %v", res, err)
	}

	// D replaces C later: old links follow to D.
	seedVersion(t, d, 400, 300, "Yes")
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (400, 'tok400', 'parent')`)
	if err := d.RecordVersionFacts(ctx, []VersionFact{{GID: 400, FirstGID: 100}}); err != nil {
		t.Fatal(err)
	}
	mergeAll(t, d)
	if got := gids(t, d, `SELECT latest_gid FROM gallery_version_map ORDER BY old_gid`); !reflect.DeepEqual(got, []int64{400, 400, 400}) {
		t.Errorf("map targets after D = %v, want all 400", got)
	}
	if got := gids(t, d, `SELECT gid FROM user_favorites`); !reflect.DeepEqual(got, []int64{400}) {
		t.Errorf("favorites after D = %v", got)
	}
}

// Only C stored, its parent B never scraped: nothing to delete, chain closed.
func TestVersionMergeOnlyLatestStored(t *testing.T) {
	d := versionDB(t)
	ctx := context.Background()
	seedVersion(t, d, 300, 200, "Yes")
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (300, 'tok300', 'parent')`)
	if err := d.RecordVersionFacts(ctx, []VersionFact{{GID: 300, FirstGID: 100}}); err != nil {
		t.Fatal(err)
	}
	mergeAll(t, d)
	if got := gids(t, d, `SELECT gid FROM eh_galleries`); !reflect.DeepEqual(got, []int64{300}) {
		t.Errorf("stored = %v", got)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM gallery_version_map`); n != 0 {
		t.Errorf("map rows = %d", n)
	}
}

// The latest version is not stored, inactive or itself replaced: the old
// versions are the only copy and must stay.
func TestVersionMergeKeepsOldsWithoutUsableLatest(t *testing.T) {
	d := versionDB(t)
	ctx := context.Background()
	seedVersion(t, d, 100, nil, "No (Replaced)")
	exec(t, d, `INSERT INTO user_favorites (gid) VALUES (100)`)
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (100, 'tok100', 'replaced')`)
	if err := d.RecordVersionFacts(ctx, []VersionFact{{GID: 100, FirstGID: 100, CurrentGID: 300, CurrentToken: "tok300"}}); err != nil {
		t.Fatal(err)
	}
	p, err := d.PlanVersionChain(ctx, 100)
	if err != nil || p.LatestGID != 300 || p.LatestInDB || p.LatestToken != "tok300" {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	if _, err := d.MergeVersionChain(ctx, 100, 300, true); !errors.Is(err, ErrLatestNotUsable) {
		t.Errorf("missing latest: err = %v", err)
	}

	seedVersion(t, d, 300, 100, "No (Replaced)")
	if _, err := d.MergeVersionChain(ctx, 100, 300, true); !errors.Is(err, ErrLatestNotUsable) {
		t.Errorf("replaced latest: err = %v", err)
	}
	exec(t, d, `UPDATE eh_galleries SET visible = 'Yes', is_active = FALSE WHERE gid = 300`)
	if _, err := d.MergeVersionChain(ctx, 100, 300, true); !errors.Is(err, ErrLatestNotUsable) {
		t.Errorf("inactive latest: err = %v", err)
	}
	if got := gids(t, d, `SELECT gid FROM user_favorites`); !reflect.DeepEqual(got, []int64{100}) {
		t.Errorf("favorites = %v, want [100] kept", got)
	}

	// Each failed attempt backs off; after versionMaxAttempts the chain is blocked.
	for i := 0; i < versionMaxAttempts; i++ {
		if err := d.DeferVersionChain(ctx, 100, "latest 300: tags unresolved"); err != nil {
			t.Fatal(err)
		}
		exec(t, d, `UPDATE gallery_version_checks SET next_try_at = NOW()`)
	}
	if s := scalar[string](t, d, `SELECT status FROM gallery_version_checks WHERE gid = 100`); s != "blocked" {
		t.Errorf("status = %s, want blocked", s)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries WHERE gid = 100`); n != 1 {
		t.Error("old version deleted")
	}
}

// A failure inside the merge rolls back every step.
func TestVersionMergeRollsBackOnFailure(t *testing.T) {
	d := versionDB(t)
	ctx := context.Background()
	seedVersion(t, d, 100, nil, "Yes")
	seedVersion(t, d, 300, 100, "Yes")
	exec(t, d, `INSERT INTO user_favorites (gid) VALUES (100)`)
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (300, 'tok300', 'parent')`)
	if err := d.RecordVersionFacts(ctx, []VersionFact{{GID: 300, FirstGID: 100}}); err != nil {
		t.Fatal(err)
	}
	exec(t, d, `CREATE FUNCTION fail_map() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'boom'; END $$`)
	exec(t, d, `CREATE TRIGGER fail_map BEFORE INSERT ON gallery_version_map FOR EACH ROW EXECUTE FUNCTION fail_map()`)
	if _, err := d.MergeVersionChain(ctx, 100, 300, true); err == nil {
		t.Fatal("want error")
	}
	if got := gids(t, d, `SELECT gid FROM eh_galleries ORDER BY gid`); !reflect.DeepEqual(got, []int64{100, 300}) {
		t.Errorf("stored = %v", got)
	}
	if got := gids(t, d, `SELECT gid FROM user_favorites`); !reflect.DeepEqual(got, []int64{100}) {
		t.Errorf("favorites = %v", got)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM gallery_version_archive`); n != 0 {
		t.Errorf("archive rows = %d", n)
	}

	exec(t, d, `DROP TRIGGER fail_map ON gallery_version_map`)
	mergeAll(t, d)
	if got := gids(t, d, `SELECT gid FROM eh_galleries`); !reflect.DeepEqual(got, []int64{300}) {
		t.Errorf("after retry stored = %v", got)
	}
}

// Sync paths after a merge: favorites listing the old gid, scans meeting it,
// and a newer version arriving through the normal upsert.
func TestVersionSyncPathsResolveOldGIDs(t *testing.T) {
	d := versionDB(t)
	ctx := context.Background()
	seedVersion(t, d, 100, nil, "Yes")
	seedVersion(t, d, 300, 100, "Yes")
	seedVersion(t, d, 500, nil, "Yes")
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (300, 'tok300', 'parent')`)
	if err := d.RecordVersionFacts(ctx, []VersionFact{{GID: 300, FirstGID: 100}}); err != nil {
		t.Fatal(err)
	}
	mergeAll(t, d)

	ts := "2021-05-05T00:00:00Z"
	n, err := d.UpsertFavoritesCountNew(ctx, []FavoriteRow{{GID: 100, FavoritedAt: &ts}, {GID: 300, FavoritedAt: &ts}})
	if err != nil || n != 1 {
		t.Fatalf("new favorites = %d, %v; want 1", n, err)
	}
	if got := gids(t, d, `SELECT gid FROM user_favorites`); !reflect.DeepEqual(got, []int64{300}) {
		t.Errorf("favorites = %v, want [300]", got)
	}
	if n, err := d.UpsertFavoritesCountNew(ctx, []FavoriteRow{{GID: 100, FavoritedAt: &ts}}); err != nil || n != 0 {
		t.Errorf("repeat = %d, %v; want 0 new", n, err)
	}
	exec(t, d, `INSERT INTO user_favorites (gid) VALUES (500)`)
	if removed, err := d.CleanupStaleFavorites(ctx, []int64{100}); err != nil || removed != 1 {
		t.Errorf("cleanup removed %d, %v; want only 500", removed, err)
	}
	if got := gids(t, d, `SELECT gid FROM user_favorites`); !reflect.DeepEqual(got, []int64{300}) {
		t.Errorf("favorites after cleanup = %v", got)
	}

	missing, err := d.GetNonExistingGIDs(ctx, []int64{100, 300, 999})
	if err != nil || !reflect.DeepEqual(missing, []int64{999}) {
		t.Errorf("non-existing = %v, %v; want [999]", missing, err)
	}
	mapped, err := d.MappedGIDs(ctx, []int64{100, 300})
	if err != nil || !reflect.DeepEqual(mapped, map[int64]int64{100: 300}) {
		t.Errorf("mapped = %v, %v", mapped, err)
	}

	parent := int64(300)
	res, err := d.UpsertGalleriesBulk(ctx, []GalleryRow{
		{GID: 600, Token: "tok600", Title: "t", IsActive: true, ParentGID: &parent, Visible: "Yes"},
		{GID: 300, Token: "tok300", Title: "t", IsActive: true, ParentGID: func() *int64 { p := int64(100); return &p }(), Visible: "Yes"},
		{GID: 700, Token: "tok700", Title: "t", IsActive: true, Visible: "Yes"},
	})
	if err != nil || res.Written != 3 {
		t.Fatalf("upsert = %+v, %v", res, err)
	}
	// 600 is new with a parent; 300 keeps its first_gid and is not queued again.
	if got := gids(t, d, `SELECT gid FROM gallery_version_checks ORDER BY gid`); !reflect.DeepEqual(got, []int64{600}) {
		t.Errorf("queued = %v, want [600]", got)
	}
}

// rollback.sql restores archived rows and their references, and mode goes off.
func TestVersionRollbackScript(t *testing.T) {
	d := versionDB(t)
	ctx := context.Background()
	seedVersion(t, d, 100, nil, "Yes")
	seedVersion(t, d, 300, 100, "Yes")
	exec(t, d, `INSERT INTO user_favorites (gid, favorited_at) VALUES (100, '2020-01-01')`)
	exec(t, d, `INSERT INTO gallery_comments (gid, comment_index, author, body) VALUES (100, 0, 'u', 'old note')`)
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (300, 'tok300', 'parent')`)
	if err := d.RecordVersionFacts(ctx, []VersionFact{{GID: 300, FirstGID: 100}}); err != nil {
		t.Fatal(err)
	}
	mergeAll(t, d)
	runVersionScript(t, d, "report.sql")

	runVersionScript(t, d, "rollback.sql")
	if got := gids(t, d, `SELECT gid FROM eh_galleries ORDER BY gid`); !reflect.DeepEqual(got, []int64{100, 300}) {
		t.Errorf("stored = %v", got)
	}
	if b := scalar[string](t, d, `SELECT body FROM gallery_comments WHERE gid = 100`); b != "old note" {
		t.Errorf("comment = %q", b)
	}
	if got := gids(t, d, `SELECT gid FROM user_favorites ORDER BY gid`); !reflect.DeepEqual(got, []int64{100, 300}) {
		t.Errorf("favorites = %v", got)
	}
	for _, q := range []string{`SELECT COUNT(*) FROM gallery_version_map`, `SELECT COUNT(*) FROM gallery_version_archive`} {
		if n := scalar[int](t, d, q); n != 0 {
			t.Errorf("%s = %d", q, n)
		}
	}
	s, _ := d.LoadVersionMergeSettings(ctx)
	if s.Mode != VersionModeOff {
		t.Errorf("mode = %s, want off", s.Mode)
	}
	exec(t, d, `INSERT INTO gallery_comments (gid, comment_index, author, body) VALUES (300, 0, 'u', 'new')`)
}

func TestVersionArchivePurgeSetting(t *testing.T) {
	d := versionDB(t)
	exec(t, d, `UPDATE app_settings SET value = '{"mode":"apply","archive":false,"purge_archive_after":"2027-02-01"}' WHERE key = 'version_merge'`)
	s, err := d.LoadVersionMergeSettings(context.Background())
	if err != nil || s.Archive || s.PurgeArchiveAfter == nil || s.PurgeArchiveAfter.Format("2006-01-02") != "2027-02-01" {
		t.Errorf("settings = %+v, %v", s, err)
	}
	exec(t, d, `UPDATE app_settings SET value = '{"mode":"bogus"}' WHERE key = 'version_merge'`)
	if s, _ := d.LoadVersionMergeSettings(context.Background()); s.Mode != VersionModeOff {
		t.Errorf("unknown mode = %s, want off", s.Mode)
	}
}
