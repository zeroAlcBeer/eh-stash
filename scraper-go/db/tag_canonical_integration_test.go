//go:build integration

package db

// Integration tests for migration 019, the rollback / forward scripts, the
// tag-aware upsert and the conditional embedding write-back.
//
//	docker run -d --rm --name ehstash-test-pg -e POSTGRES_PASSWORD=test \
//	  -p 127.0.0.1:55432:5432 pgvector/pgvector:pg16
//	TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres \
//	  go test -tags integration ./db/ -run TagCanonical

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func testDB(t *testing.T) *DB {
	t.Helper()
	admin := os.Getenv("TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	name := fmt.Sprintf("eh_test_%d", rand.Int63())
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create db: %v", err)
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatalf("parse TEST_DATABASE_URL: %v", err)
	}
	u.Path = "/" + name
	dsn := u.String()
	d, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() {
		d.Close()
		_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		conn.Close(ctx)
	})
	return d
}

// migrate applies migrations/ files whose name sorts at or before upTo.
func migrate(t *testing.T, d *DB, upTo string) {
	t.Helper()
	files, _ := filepath.Glob("../../migrations/*.sql")
	dir := t.TempDir()
	for _, f := range files {
		if filepath.Base(f) > upTo {
			continue
		}
		b, _ := os.ReadFile(f)
		_ = os.WriteFile(filepath.Join(dir, filepath.Base(f)), b, 0o600)
	}
	if err := d.RunMigrations(context.Background(), dir); err != nil {
		t.Fatalf("migrate up to %s: %v", upTo, err)
	}
}

func exec(t *testing.T, d *DB, sql string, args ...any) {
	t.Helper()
	if _, err := d.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// runScript executes a scripts/tag_canonical file, skipping psql meta lines.
func runScript(t *testing.T, d *DB, name string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../../scripts/tag_canonical", name))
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

func seedGallery(t *testing.T, d *DB, gid int64, tags string) {
	t.Helper()
	exec(t, d, `INSERT INTO eh_galleries (gid, token, category, title, tags, is_active, posted_at)
		VALUES ($1, 'tok', 'Manga', 't', $2::jsonb, TRUE, NOW())`, gid, tags)
	exec(t, d, `INSERT INTO recommended_cache (gid) VALUES ($1) ON CONFLICT DO NOTHING`, gid)
}

func galleryTags(t *testing.T, d *DB, gid int64) (map[string][]string, map[string]string) {
	t.Helper()
	var tagsRaw, dispRaw []byte
	if err := d.pool.QueryRow(context.Background(),
		`SELECT tags, tag_display FROM eh_galleries WHERE gid = $1`, gid).Scan(&tagsRaw, &dispRaw); err != nil {
		t.Fatalf("read gid %d: %v", gid, err)
	}
	var tags map[string][]string
	var disp map[string]string
	_ = json.Unmarshal(tagsRaw, &tags)
	_ = json.Unmarshal(dispRaw, &disp)
	return tags, disp
}

func scalar[T any](t *testing.T, d *DB, sql string, args ...any) T {
	t.Helper()
	var v T
	if err := d.pool.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	return v
}

// seedOldRecommendations leaves stale recommendation state that 019 must reset.
func seedOldRecommendations(t *testing.T, d *DB, gids ...int64) {
	exec(t, d, `INSERT INTO tag_vocabulary (dim, namespace, tag, idf, type_weight, is_active)
		VALUES (499, 'artist', '2t | navier haruka 2t', 1, 1, TRUE)`)
	exec(t, d, `UPDATE tag_vocabulary_meta SET dim_count = 500, active_count = 1 WHERE id = 1`)
	exec(t, d, `UPDATE recommended_cache SET tag_embedding = '{500:1}/65536'::sparsevec, similarity = 0.9 WHERE gid = ANY($1)`, gids)
	exec(t, d, `UPDATE user_profile SET embedding = '{500:1}/65536'::sparsevec WHERE id = 1`)
}

func TestTagCanonicalMigration019(t *testing.T) {
	d := testDB(t)
	migrate(t, d, "018_drop_thumb_queue.sql")
	seedGallery(t, d, 1, `{"artist":["2t | navier haruka 2t"],"female":["big breasts"]}`)
	seedGallery(t, d, 2, `{"artist":["abc","abc | alias"],"other":["full color"]}`)
	seedGallery(t, d, 3, `{"artist":["k | a1","k | a2"]}`)
	seedGallery(t, d, 4, `{"female":["big breasts"]}`)
	seedOldRecommendations(t, d, 1, 2, 3, 4)
	migrate(t, d, "019_tag_canonical_names.sql")

	tags, disp := galleryTags(t, d, 1)
	if !reflect.DeepEqual(tags, map[string][]string{"artist": {"2t"}, "female": {"big breasts"}}) ||
		!reflect.DeepEqual(disp, map[string]string{"artist:2t": "2t | navier haruka 2t"}) {
		t.Errorf("gid 1: tags=%v display=%v", tags, disp)
	}
	tags, disp = galleryTags(t, d, 2)
	if !reflect.DeepEqual(tags, map[string][]string{"artist": {"abc"}, "other": {"full color"}}) ||
		!reflect.DeepEqual(disp, map[string]string{"artist:abc": "abc | alias"}) {
		t.Errorf("gid 2: tags=%v display=%v", tags, disp)
	}
	if tags, _ := galleryTags(t, d, 3); !reflect.DeepEqual(tags, map[string][]string{"artist": {"k | a1", "k | a2"}}) {
		t.Errorf("gid 3 (conflict) rewritten: %v", tags)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM tag_canonical_exceptions WHERE gid = 3 AND batch = 'initial'`); n != 2 {
		t.Errorf("exceptions for gid 3 = %d, want 2", n)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM tag_canonical_backup WHERE batch = 'initial'`); n != 2 {
		t.Errorf("backup rows = %d, want 2 (gids 1, 2)", n)
	}
	if tags, _ := galleryTags(t, d, 4); !reflect.DeepEqual(tags, map[string][]string{"female": {"big breasts"}}) {
		t.Errorf("gid 4 changed: %v", tags)
	}

	if n := scalar[int](t, d, `SELECT dim_count FROM tag_vocabulary_meta`); n != 0 {
		t.Errorf("dim_count = %d, want 0", n)
	}
	if !scalar[bool](t, d, `SELECT rebuild_pending FROM tag_vocabulary_meta`) {
		t.Error("rebuild_pending not set")
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM tag_vocabulary`); n != 0 {
		t.Errorf("vocabulary rows = %d, want 0", n)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM recommended_cache WHERE tag_embedding IS NOT NULL OR similarity IS NOT NULL`); n != 0 {
		t.Errorf("stale vectors or scores left: %d", n)
	}
	if scalar[bool](t, d, `SELECT embedding IS NOT NULL FROM user_profile`) {
		t.Error("profile embedding not cleared")
	}
}

func TestTagCanonicalMigration019RollsBackOnCheckFailure(t *testing.T) {
	d := testDB(t)
	migrate(t, d, "018_drop_thumb_queue.sql")
	seedGallery(t, d, 1, `{"artist":["2t | navier haruka 2t"]}`)
	seedGallery(t, d, 2, `{"female":["big breasts"]}`)
	// Touch a row outside the batch whenever an affected row is rewritten.
	exec(t, d, `CREATE FUNCTION touch_other() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN UPDATE eh_galleries SET tags = '{"female":["changed"]}' WHERE gid = 2; RETURN NEW; END $$`)
	exec(t, d, `CREATE TRIGGER touch_other AFTER UPDATE OF tags ON eh_galleries
		FOR EACH ROW WHEN (NEW.gid = 1) EXECUTE FUNCTION touch_other()`)

	files, _ := filepath.Glob("../../migrations/*.sql")
	dir := t.TempDir()
	for _, f := range files {
		b, _ := os.ReadFile(f)
		_ = os.WriteFile(filepath.Join(dir, filepath.Base(f)), b, 0o600)
	}
	err := d.RunMigrations(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "rows outside the batch changed") {
		t.Fatalf("RunMigrations err = %v, want checksum failure", err)
	}
	if tags, _ := galleryTags2(t, d, 1); !reflect.DeepEqual(tags, map[string][]string{"artist": {"2t | navier haruka 2t"}}) {
		t.Errorf("gid 1 changed despite rollback: %v", tags)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM schema_migrations WHERE filename = '019_tag_canonical_names.sql'`); n != 0 {
		t.Error("019 recorded as applied")
	}
}

// galleryTags2 reads tags only (tag_display does not exist when 019 failed).
func galleryTags2(t *testing.T, d *DB, gid int64) (map[string][]string, error) {
	var raw []byte
	err := d.pool.QueryRow(context.Background(), `SELECT tags FROM eh_galleries WHERE gid = $1`, gid).Scan(&raw)
	var tags map[string][]string
	_ = json.Unmarshal(raw, &tags)
	return tags, err
}

func TestTagCanonicalRollbackAndForward(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	migrate(t, d, "018_drop_thumb_queue.sql")
	seedGallery(t, d, 1, `{"artist":["2t | navier haruka 2t"]}`)
	seedGallery(t, d, 2, `{"artist":["abc | alias"]}`)
	migrate(t, d, "019_tag_canonical_names.sql")

	// After going live, gid 2 is re-fetched and gets a new tag.
	if _, err := d.UpsertGalleriesBulk(ctx, []GalleryRow{{
		GID: 2, Token: "tok", IsActive: true,
		Tags:       map[string][]string{"artist": {"abc"}, "female": {"new tag"}},
		TagDisplay: map[string]string{"artist:abc": "abc | alias"},
	}}); err != nil {
		t.Fatal(err)
	}

	runScript(t, d, "rollback.sql")
	if tags, _ := galleryTags(t, d, 1); !reflect.DeepEqual(tags, map[string][]string{"artist": {"2t | navier haruka 2t"}}) {
		t.Errorf("gid 1 not restored: %v", tags)
	}
	if tags, _ := galleryTags(t, d, 2); !reflect.DeepEqual(tags, map[string][]string{"artist": {"abc"}, "female": {"new tag"}}) {
		t.Errorf("gid 2 (changed after go-live) overwritten: %v", tags)
	}
	if scalar[bool](t, d, `SELECT rebuild_pending FROM tag_vocabulary_meta`) {
		t.Error("rollback left rebuild_pending set")
	}

	// The previous version rewrites gid 2 with link texts while rolled back.
	exec(t, d, `UPDATE eh_galleries SET tags = '{"artist":["abc | alias"],"female":["new tag"]}' WHERE gid = 2`)
	time.Sleep(10 * time.Millisecond)
	runScript(t, d, "forward.sql")

	if tags, disp := galleryTags(t, d, 1); !reflect.DeepEqual(tags, map[string][]string{"artist": {"2t"}}) ||
		disp["artist:2t"] != "2t | navier haruka 2t" {
		t.Errorf("gid 1 after forward: %v %v", tags, disp)
	}
	if tags, _ := galleryTags(t, d, 2); !reflect.DeepEqual(tags, map[string][]string{"artist": {"abc"}, "female": {"new tag"}}) {
		t.Errorf("gid 2 after forward: %v", tags)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM tag_canonical_backup WHERE batch = 'initial'`); n != 2 {
		t.Errorf("initial backup rows = %d, want 2 (kept)", n)
	}
	if n := scalar[int](t, d, `SELECT COUNT(DISTINCT batch) FROM tag_canonical_backup`); n != 2 {
		t.Errorf("backup batches = %d, want 2", n)
	}
	if !scalar[bool](t, d, `SELECT rebuild_pending FROM tag_vocabulary_meta`) {
		t.Error("forward did not set rebuild_pending")
	}
}

func TestTagCanonicalUpsert(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	migrate(t, d, "019_tag_canonical_names.sql")
	seedGallery(t, d, 10, `{"artist":["2t"],"female":["a","b"]}`)
	exec(t, d, `UPDATE recommended_cache SET tag_embedding = '{1:1}/65536'::sparsevec, similarity = 0.5 WHERE gid = 10`)
	exec(t, d, `UPDATE eh_galleries SET tag_display = '{"artist:2t":"2t | x"}' WHERE gid = 10`)

	embedded := func() bool {
		return scalar[bool](t, d, `SELECT tag_embedding IS NOT NULL FROM recommended_cache WHERE gid = 10`)
	}

	// Same set, other order, alias gone: vector kept, display not left behind.
	if _, err := d.UpsertGalleriesBulk(ctx, []GalleryRow{{GID: 10, Token: "tok", IsActive: true, Title: "t2",
		Tags: map[string][]string{"female": {"b", "a"}, "artist": {"2t"}}}}); err != nil {
		t.Fatal(err)
	}
	if !embedded() {
		t.Error("reordered tags cleared the vector")
	}
	if _, disp := galleryTags(t, d, 10); len(disp) != 0 {
		t.Errorf("tag_display left behind: %v", disp)
	}

	// Unresolved tags on an existing row: tags kept, other fields written.
	if _, err := d.UpsertGalleriesBulk(ctx, []GalleryRow{{GID: 10, Token: "tok", IsActive: true, Title: "t3",
		Tags: map[string][]string{"female": {"a"}}, KeepTags: true}}); err != nil {
		t.Fatal(err)
	}
	if tags, _ := galleryTags(t, d, 10); len(tags["female"]) != 2 {
		t.Errorf("KeepTags overwrote tags: %v", tags)
	}
	if title := scalar[string](t, d, `SELECT title FROM eh_galleries WHERE gid = 10`); title != "t3" {
		t.Errorf("KeepTags skipped other fields: title=%q", title)
	}
	if !embedded() {
		t.Error("KeepTags cleared the vector")
	}

	// Unresolved tags on a new gallery: not inserted.
	if _, err := d.UpsertGalleriesBulk(ctx, []GalleryRow{{GID: 11, Token: "tok", IsActive: true,
		Tags: map[string][]string{"female": {"a"}}, KeepTags: true}}); err != nil {
		t.Fatal(err)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries WHERE gid = 11`); n != 0 {
		t.Error("new gallery with unresolved tags was inserted")
	}

	// Tag set changed: vector and score cleared.
	if _, err := d.UpsertGalleriesBulk(ctx, []GalleryRow{{GID: 10, Token: "tok", IsActive: true,
		Tags: map[string][]string{"artist": {"2t"}, "female": {"a", "b", "c"}}}}); err != nil {
		t.Fatal(err)
	}
	if embedded() || scalar[bool](t, d, `SELECT similarity IS NOT NULL FROM recommended_cache WHERE gid = 10`) {
		t.Error("changed tag set kept the old vector or score")
	}
}

func TestTagCanonicalWriteEmbeddingsSkipsChangedTags(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	migrate(t, d, "019_tag_canonical_names.sql")
	seedGallery(t, d, 20, `{"artist":["a"]}`)
	seedGallery(t, d, 21, `{"artist":["b"]}`)
	snap := func(gid int64) string {
		return scalar[string](t, d, `SELECT tags::text FROM eh_galleries WHERE gid = $1`, gid)
	}
	s20, s21 := snap(20), snap(21)

	// The scraper changes gid 20 between the batch's read and its write-back.
	if _, err := d.UpsertGalleriesBulk(ctx, []GalleryRow{{GID: 20, Token: "tok", IsActive: true,
		Tags: map[string][]string{"artist": {"c"}}}}); err != nil {
		t.Fatal(err)
	}
	written, err := d.writeEmbeddings(ctx, []int64{20, 21},
		[]string{"{1:1}/65536", "{2:1}/65536"}, []*string{&s20, &s21})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(written, []int64{21}) {
		t.Errorf("written = %v, want [21]", written)
	}
	if scalar[bool](t, d, `SELECT tag_embedding IS NOT NULL FROM recommended_cache WHERE gid = 20`) {
		t.Error("stale vector written for gid 20")
	}
}

func TestTagCanonicalWriteEmbeddingsAtomicWithScores(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	migrate(t, d, "019_tag_canonical_names.sql")
	seedGallery(t, d, 30, `{"artist":["a"]}`)
	exec(t, d, `UPDATE user_profile SET embedding = '{1:1}/65536'::sparsevec WHERE id = 1`)
	s30 := scalar[string](t, d, `SELECT tags::text FROM eh_galleries WHERE gid = 30`)

	exec(t, d, `CREATE FUNCTION fail_score() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.similarity IS NOT NULL THEN RAISE EXCEPTION 'injected'; END IF; RETURN NEW; END $$`)
	exec(t, d, `CREATE TRIGGER fail_score BEFORE UPDATE ON recommended_cache FOR EACH ROW EXECUTE FUNCTION fail_score()`)
	if _, err := d.writeEmbeddings(ctx, []int64{30}, []string{"{1:1}/65536"}, []*string{&s30}); err == nil {
		t.Fatal("expected injected failure")
	}
	if scalar[bool](t, d, `SELECT tag_embedding IS NOT NULL FROM recommended_cache WHERE gid = 30`) {
		t.Error("vector committed without its score")
	}

	exec(t, d, `DROP TRIGGER fail_score ON recommended_cache`)
	written, err := d.writeEmbeddings(ctx, []int64{30}, []string{"{1:1}/65536"}, []*string{&s30})
	if err != nil || len(written) != 1 {
		t.Fatalf("retry: written=%v err=%v", written, err)
	}
	if sim := scalar[float64](t, d, `SELECT similarity FROM recommended_cache WHERE gid = 30`); sim < 0.99 {
		t.Errorf("similarity after retry = %v", sim)
	}

	// No profile: the batch commits with a NULL score, which is valid.
	seedGallery(t, d, 31, `{"artist":["a"]}`)
	exec(t, d, `UPDATE user_profile SET embedding = NULL WHERE id = 1`)
	s31 := scalar[string](t, d, `SELECT tags::text FROM eh_galleries WHERE gid = 31`)
	written, err = d.writeEmbeddings(ctx, []int64{31}, []string{"{1:1}/65536"}, []*string{&s31})
	if err != nil || len(written) != 1 {
		t.Fatalf("no-profile batch: written=%v err=%v", written, err)
	}
	pending := scalar[int](t, d, `SELECT COUNT(*) FROM recommended_cache WHERE tag_embedding IS NULL`)
	if pending != 0 {
		t.Errorf("pending after no-profile batch = %d, want 0", pending)
	}
}

func TestTagCanonicalMigrationConflictGalleryAndNullTags(t *testing.T) {
	d := testDB(t)
	migrate(t, d, "018_drop_thumb_queue.sql")
	seedGallery(t, d, 1, `{"artist":["abc | alias1","abc | alias2","xyz | alias3"]}`)
	seedGallery(t, d, 2, `{"artist":["2t | navier haruka 2t"]}`)
	seedGallery(t, d, 3, `null`)
	exec(t, d, `INSERT INTO eh_galleries (gid, token, title, tags, is_active) VALUES (4, 'tok', 't', NULL, TRUE)`)
	migrate(t, d, "019_tag_canonical_names.sql")

	if tags, _ := galleryTags(t, d, 1); !reflect.DeepEqual(tags, map[string][]string{"artist": {"abc | alias1", "abc | alias2", "xyz | alias3"}}) {
		t.Errorf("conflict gallery rewritten: %v", tags)
	}
	rows, err := d.pool.Query(context.Background(),
		`SELECT value, reason FROM tag_canonical_exceptions WHERE gid = 1 ORDER BY value`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var v, r string
		_ = rows.Scan(&v, &r)
		got = append(got, v+" / "+r)
	}
	rows.Close()
	want := []string{
		"abc | alias1 / one key, several display texts",
		"abc | alias2 / one key, several display texts",
		"xyz | alias3 / same gallery as a conflicting key",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("exceptions = %v, want %v", got, want)
	}
	if tags, _ := galleryTags(t, d, 2); !reflect.DeepEqual(tags, map[string][]string{"artist": {"2t"}}) {
		t.Errorf("normal gallery not rewritten: %v", tags)
	}
	if v := scalar[string](t, d, `SELECT tags::text FROM eh_galleries WHERE gid = 3`); v != "null" {
		t.Errorf("JSON null row changed: %s", v)
	}
	if !scalar[bool](t, d, `SELECT tags IS NULL FROM eh_galleries WHERE gid = 4`) {
		t.Error("SQL NULL row changed")
	}

	// The vocabulary rebuild and profile skip rows without object tags.
	if _, _, err := d.RebuildVocabulary(context.Background()); err != nil {
		t.Errorf("RebuildVocabulary with null tags: %v", err)
	}
	if err := d.RebuildUserProfile(context.Background()); err != nil {
		t.Errorf("RebuildUserProfile with null tags: %v", err)
	}
}

func TestTagCanonicalForwardRebuildsDisplayOfRefetchedRows(t *testing.T) {
	d := testDB(t)
	migrate(t, d, "018_drop_thumb_queue.sql")
	seedGallery(t, d, 1, `{"a":["x | X"]}`) // alias disappears while rolled back
	seedGallery(t, d, 2, `{"a":["y | Y"]}`) // alias changes while rolled back
	seedGallery(t, d, 3, `{"a":["z | Z"]}`) // not re-fetched
	migrate(t, d, "019_tag_canonical_names.sql")
	runScript(t, d, "rollback.sql")

	// The previous version re-fetches gids 1 and 2; it writes link texts and
	// last_synced_at but never tag_display.
	time.Sleep(20 * time.Millisecond)
	exec(t, d, `UPDATE eh_galleries SET tags = '{"a":["x"]}', last_synced_at = NOW() WHERE gid = 1`)
	exec(t, d, `UPDATE eh_galleries SET tags = '{"a":["y | Y2"]}', last_synced_at = NOW() WHERE gid = 2`)
	runScript(t, d, "forward.sql")

	cases := []struct {
		gid  int64
		tags map[string][]string
		disp map[string]string
	}{
		{1, map[string][]string{"a": {"x"}}, map[string]string{}},
		{2, map[string][]string{"a": {"y"}}, map[string]string{"a:y": "y | Y2"}},
		{3, map[string][]string{"a": {"z"}}, map[string]string{"a:z": "z | Z"}},
	}
	for _, c := range cases {
		tags, disp := galleryTags(t, d, c.gid)
		if disp == nil {
			disp = map[string]string{}
		}
		if !reflect.DeepEqual(tags, c.tags) || !reflect.DeepEqual(disp, c.disp) {
			t.Errorf("gid %d: tags=%v display=%v, want %v %v", c.gid, tags, disp, c.tags, c.disp)
		}
	}
}

func TestTagCanonicalUpsertNeverWritesJSONNull(t *testing.T) {
	d := testDB(t)
	migrate(t, d, "019_tag_canonical_names.sql")
	if _, err := d.UpsertGalleriesBulk(context.Background(), []GalleryRow{{GID: 40, Token: "tok", IsActive: true}}); err != nil {
		t.Fatal(err)
	}
	if v := scalar[string](t, d, `SELECT tags::text FROM eh_galleries WHERE gid = 40`); v != "{}" {
		t.Errorf("nil tags stored as %s, want {}", v)
	}
}

func TestTagCanonicalEmbedBatchWithSQLNullTags(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	migrate(t, d, "019_tag_canonical_names.sql")
	seedGallery(t, d, 50, `{"artist":["a"]}`)
	exec(t, d, `INSERT INTO eh_galleries (gid, token, title, tags, is_active) VALUES (51, 'tok', 't', NULL, TRUE)`)
	exec(t, d, `INSERT INTO recommended_cache (gid) VALUES (51)`)
	exec(t, d, `INSERT INTO tag_vocabulary (dim, namespace, tag, idf, type_weight) VALUES (0, 'artist', 'a', 1, 1)`)
	exec(t, d, `UPDATE tag_vocabulary_meta SET dim_count = 1, active_count = 1`)

	gids, err := d.EmbedGalleriesBatch(ctx, 500)
	if err != nil {
		t.Fatalf("EmbedGalleriesBatch: %v", err)
	}
	sort.Slice(gids, func(i, j int) bool { return gids[i] < gids[j] })
	if !reflect.DeepEqual(gids, []int64{50, 51}) {
		t.Errorf("embedded = %v, want [50 51]", gids)
	}
}
