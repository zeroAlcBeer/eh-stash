//go:build integration

package worker

// TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres \
//   go test -tags integration ./worker/ -run Version

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/client"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/config"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/ratelimit"
)

const latestDetail = `<html><body><div class="gm">
<div id="gn">Work [Chinese]</div><div id="gj">作品</div>
<div id="gdd"><table>
<tr><td class="gdt1">Posted:</td><td class="gdt2">2026-07-14 21:21</td></tr>
<tr><td class="gdt1">Parent:</td><td class="gdt2"><a href="https://exhentai.org/g/100/tok100/">100</a></td></tr>
<tr><td class="gdt1">Visible:</td><td class="gdt2">Yes</td></tr>
<tr><td class="gdt1">Language:</td><td class="gdt2">Chinese</td></tr>
<tr><td class="gdt1">File Size:</td><td class="gdt2">1 MiB</td></tr>
<tr><td class="gdt1">Length:</td><td class="gdt2">42 pages</td></tr>
<tr><td class="gdt1">Favorited:</td><td class="gdt2">7 times</td></tr>
</table></div>
<div id="taglist"><table><tr><td class="tc">artist:</td><td>
<div class="gt"><a onclick="return toggle_tagmenu(1,'artist:a',this)">a</a></div>
</td></tr></table></div>
</div></body></html>`

// fakeEH serves gdata for gallery 100 (replaced by 300) and the detail page
// of 300 with the given status.
type fakeEH struct {
	mu           sync.Mutex
	detailStatus int
	detailHits   int
}

func (f *fakeEH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/api.php":
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), `"gdata"`) {
			http.Error(w, "bad", 400)
			return
		}
		fmt.Fprint(w, `{"gmetadata":[{"gid":100,"token":"tok100","current_gid":"300","current_key":"tok300"}]}`)
	case r.URL.Path == "/g/300/tok300/":
		f.detailHits++
		w.WriteHeader(f.detailStatus)
		if f.detailStatus == 200 {
			fmt.Fprint(w, latestDetail)
		}
	default:
		http.NotFound(w, r)
	}
}

func TestVersionPassFetchesLatestBeforeDeleting(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	exec(t, d, `UPDATE app_settings SET value = '{"mode":"apply","archive":true}' WHERE key = 'version_merge'`)
	exec(t, d, `INSERT INTO eh_galleries (gid, token, title, tags, is_active, visible, file_size)
		VALUES (100, 'tok100', 'old', '{"artist":["a"]}', TRUE, 'No (Replaced)', '1 MiB')`)
	exec(t, d, `INSERT INTO recommended_cache (gid) VALUES (100)`)
	exec(t, d, `INSERT INTO user_favorites (gid, favorited_at) VALUES (100, '2020-01-01')`)
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (100, 'tok100', 'replaced')`)

	eh := &fakeEH{detailStatus: 404}
	srv := httptest.NewServer(eh)
	defer srv.Close()
	hc, err := client.New(&config.Config{ExBaseURL: srv.URL, Headers: http.Header{}},
		ratelimit.New(time.Millisecond, time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	profile := make(chan struct{}, 1)

	// Pass 1: gdata says 300 is current, its page is gone: 100 stays.
	if _, err := versionPass(ctx, d, hc, profile); err != nil {
		t.Fatal(err)
	}
	if eh.detailHits != 1 {
		t.Fatalf("detail fetches = %d, want 1", eh.detailHits)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries WHERE gid = 100`); n != 1 {
		t.Fatal("old version deleted although the latest could not be fetched")
	}
	if e := scalar[string](t, d, `SELECT last_error FROM gallery_version_checks WHERE gid = 100`); !strings.Contains(e, "not_found") {
		t.Errorf("last_error = %q", e)
	}

	// Pass 2, after the backoff: the page is back, 300 is stored and 100 merged.
	eh.detailStatus = 200
	exec(t, d, `UPDATE gallery_version_checks SET next_try_at = NOW()`)
	if _, err := versionPass(ctx, d, hc, profile); err != nil {
		t.Fatal(err)
	}
	if got := scalar[string](t, d, `SELECT title FROM eh_galleries WHERE gid = 300`); got != "Work [Chinese]" {
		t.Errorf("latest title = %q", got)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries WHERE gid = 100`); n != 0 {
		t.Error("old version still stored")
	}
	if l := scalar[int64](t, d, `SELECT latest_gid FROM gallery_version_map WHERE old_gid = 100`); l != 300 {
		t.Errorf("map 100 -> %d", l)
	}
	if got := scalar[time.Time](t, d, `SELECT favorited_at FROM user_favorites WHERE gid = 300`); got.Year() != 2020 {
		t.Errorf("favorite time = %v, want 2020", got)
	}
	select {
	case <-profile:
	default:
		t.Error("profile update not signaled after a favorite moved")
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM gallery_version_checks`); n != 0 {
		t.Errorf("checks left = %d", n)
	}
}

func TestVersionPassDryRunOnlyRecords(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	exec(t, d, `INSERT INTO eh_galleries (gid, token, title, tags, is_active, visible)
		VALUES (100, 'tok100', 'old', '{}', TRUE, 'No (Replaced)')`)
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (100, 'tok100', 'replaced')`)
	eh := &fakeEH{detailStatus: 200}
	srv := httptest.NewServer(eh)
	defer srv.Close()
	hc, _ := client.New(&config.Config{ExBaseURL: srv.URL, Headers: http.Header{}},
		ratelimit.New(time.Millisecond, time.Second), nil)

	if _, err := versionPass(ctx, d, hc, make(chan struct{}, 1)); err != nil {
		t.Fatal(err)
	}
	if s := scalar[string](t, d, `SELECT status || ':' || current_gid FROM gallery_version_checks WHERE gid = 100`); s != "checked:300" {
		t.Errorf("check = %s", s)
	}
	if eh.detailHits != 0 {
		t.Errorf("dry run fetched %d detail pages", eh.detailHits)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries`); n != 1 {
		t.Errorf("galleries = %d, want 1", n)
	}
}

// apply_limit merges one batch and then returns the mode to dry_run.
func TestVersionPassApplyLimit(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	exec(t, d, `UPDATE app_settings SET value = '{"mode":"apply","archive":true,"apply_limit":1}' WHERE key = 'version_merge'`)
	for _, gid := range []int{100, 110, 300, 310} {
		exec(t, d, fmt.Sprintf(`INSERT INTO eh_galleries (gid, token, title, tags, is_active, visible)
			VALUES (%d, 't', 'x', '{}', TRUE, 'Yes')`, gid))
	}
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason, status, first_gid, checked_at)
		VALUES (300, 't', 'parent', 'checked', 100, NOW()), (310, 't', 'parent', 'checked', 110, NOW())`)
	srv := httptest.NewServer(&fakeEH{})
	defer srv.Close()
	hc, _ := client.New(&config.Config{ExBaseURL: srv.URL, Headers: http.Header{}},
		ratelimit.New(time.Millisecond, time.Second), nil)

	for i := 0; i < 2; i++ {
		if _, err := versionPass(ctx, d, hc, make(chan struct{}, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM gallery_version_map`); n != 1 {
		t.Errorf("merged chains = %d, want 1", n)
	}
	if s := scalar[string](t, d, `SELECT value::text FROM app_settings WHERE key = 'version_merge'`); !strings.Contains(s, `"dry_run"`) || strings.Contains(s, "apply_limit") {
		t.Errorf("settings = %s, want dry_run without apply_limit", s)
	}
}
