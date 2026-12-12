//go:build integration

package task

// TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres \
//   go test -tags integration ./task/ -run UpsertAndFlush

import (
	"context"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
)

func TestUpsertAndFlushSkipsUnresolvedNewGallery(t *testing.T) {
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

	rows := []db.GalleryRow{
		{GID: 1, Token: "tok", IsActive: true, Tags: map[string][]string{"artist": {"a"}}},
		{GID: 2, Token: "tok", IsActive: true, KeepTags: true},
	}
	comments := []CommentBatch{
		{GID: 1, Comments: []db.CommentRow{{GID: 1, CommentIndex: 0, Author: "u", Body: "ok"}}},
		{GID: 2, Comments: []db.CommentRow{{GID: 2, CommentIndex: 0, Author: "u", Body: "orphan"}}},
	}
	res, err := UpsertAndFlush(ctx, d, rows, comments)
	if err != nil {
		t.Fatal(err)
	}
	if res.Written != 1 || !reflect.DeepEqual(res.Skipped, []int64{2}) {
		t.Errorf("result = %+v, want Written 1, Skipped [2]", res)
	}
	var n1, n2 int
	_ = d.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM gallery_comments WHERE gid = 1`).Scan(&n1)
	_ = d.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM gallery_comments WHERE gid = 2`).Scan(&n2)
	if n1 != 1 || n2 != 0 {
		t.Errorf("comments gid1=%d gid2=%d, want 1 / 0", n1, n2)
	}
}
