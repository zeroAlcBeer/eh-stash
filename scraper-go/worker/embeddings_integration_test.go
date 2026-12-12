//go:build integration

package worker

// TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres \
//   go test -tags integration ./worker/ -run EnsureRebuilt

import (
	"context"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
)

func testDB(t *testing.T) *db.DB {
	t.Helper()
	admin := os.Getenv("TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("eh_test_%d", rand.Int63())
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(admin)
	u.Path = "/" + name
	d, err := db.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.Close()
		_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		conn.Close(ctx)
	})
	if err := d.RunMigrations(ctx, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	return d
}

func exec(t *testing.T, d *db.DB, sql string, args ...any) {
	t.Helper()
	if _, err := d.Pool().Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func scalar[T any](t *testing.T, d *db.DB, sql string) T {
	t.Helper()
	var v T
	if err := d.Pool().QueryRow(context.Background(), sql).Scan(&v); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	return v
}

// seed adds three active galleries sharing one tag, so it enters the
// vocabulary (embeddingMinCount = 3), and optionally favorites the first.
func seed(t *testing.T, d *db.DB, favorite bool) {
	for gid := int64(1); gid <= 3; gid++ {
		exec(t, d, `INSERT INTO eh_galleries (gid, token, title, tags, is_active) VALUES ($1, 't', 't', '{"artist":["2t"]}', TRUE)`, gid)
		exec(t, d, `INSERT INTO recommended_cache (gid) VALUES ($1)`, gid)
	}
	if favorite {
		exec(t, d, `INSERT INTO user_favorites (gid) VALUES (1)`)
	}
	exec(t, d, `UPDATE tag_vocabulary_meta SET rebuild_pending = TRUE`)
}

func TestEnsureRebuiltCompletesAndClearsFlag(t *testing.T) {
	d := testDB(t)
	seed(t, d, true)
	if err := ensureRebuilt(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if scalar[bool](t, d, `SELECT rebuild_pending FROM tag_vocabulary_meta`) {
		t.Error("flag still set")
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM tag_vocabulary`); n != 1 {
		t.Errorf("vocabulary rows = %d, want 1", n)
	}
	if !scalar[bool](t, d, `SELECT embedding IS NOT NULL FROM user_profile`) {
		t.Error("profile not rebuilt")
	}
}

func TestEnsureRebuiltResumesAfterVocabularyCommit(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	seed(t, d, true)
	// Crash after the vocabulary transaction committed: vocabulary non-empty,
	// flag still set, profile never built.
	if _, _, err := d.RebuildVocabulary(ctx); err != nil {
		t.Fatal(err)
	}
	dims := scalar[int](t, d, `SELECT dim_count FROM tag_vocabulary_meta`)
	if err := ensureRebuilt(ctx, d); err != nil {
		t.Fatal(err)
	}
	if got := scalar[int](t, d, `SELECT dim_count FROM tag_vocabulary_meta`); got != dims {
		t.Errorf("vocabulary rebuilt again: dim_count %d -> %d", dims, got)
	}
	if !scalar[bool](t, d, `SELECT embedding IS NOT NULL FROM user_profile`) ||
		scalar[bool](t, d, `SELECT rebuild_pending FROM tag_vocabulary_meta`) {
		t.Error("profile not rebuilt or flag not cleared")
	}
}

func TestEnsureRebuiltRetriesAfterProfileFailure(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	seed(t, d, true)
	exec(t, d, `CREATE FUNCTION fail_profile() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected'; END $$`)
	exec(t, d, `CREATE TRIGGER fail_profile BEFORE UPDATE ON user_profile FOR EACH ROW EXECUTE FUNCTION fail_profile()`)
	if err := ensureRebuilt(ctx, d); err == nil {
		t.Fatal("expected injected failure")
	}
	if !scalar[bool](t, d, `SELECT rebuild_pending FROM tag_vocabulary_meta`) {
		t.Fatal("flag cleared after a failed rebuild")
	}
	exec(t, d, `DROP TRIGGER fail_profile ON user_profile`)
	if err := ensureRebuilt(ctx, d); err != nil {
		t.Fatal(err)
	}
	if scalar[bool](t, d, `SELECT rebuild_pending FROM tag_vocabulary_meta`) ||
		!scalar[bool](t, d, `SELECT embedding IS NOT NULL FROM user_profile`) {
		t.Error("retry did not complete the rebuild")
	}
}

func TestEnsureRebuiltWithoutFavorites(t *testing.T) {
	d := testDB(t)
	seed(t, d, false)
	if err := ensureRebuilt(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if scalar[bool](t, d, `SELECT rebuild_pending FROM tag_vocabulary_meta`) {
		t.Error("empty profile should still complete the rebuild")
	}
	if scalar[bool](t, d, `SELECT embedding IS NOT NULL FROM user_profile`) {
		t.Error("profile built without favorites")
	}
}
