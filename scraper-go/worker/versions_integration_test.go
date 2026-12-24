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
	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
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
// of 300 with the given status and body.
type fakeEH struct {
	mu           sync.Mutex
	detailStatus int
	detailBody   string
	detailHits   int
	gdataHits    int
}

func (f *fakeEH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/api.php":
		f.gdataHits++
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
			body := f.detailBody
			if body == "" {
				body = latestDetail
			}
			fmt.Fprint(w, body)
		}
	default:
		http.NotFound(w, r)
	}
}

func fakeClient(t *testing.T, eh *fakeEH) *client.Client {
	t.Helper()
	srv := httptest.NewServer(eh)
	t.Cleanup(srv.Close)
	hc, err := client.New(&config.Config{ExBaseURL: srv.URL, Headers: http.Header{}},
		ratelimit.New(time.Millisecond, time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	return hc
}

func pass(t *testing.T, d *db.DB, hc *client.Client, profile chan struct{}, allowRequest bool) passResult {
	t.Helper()
	r, err := versionPass(context.Background(), d, hc, profile, allowRequest)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// seedReplaced stores gallery 100, marked replaced and favorited, queued.
func seedReplaced(t *testing.T, d *db.DB, settings string) {
	t.Helper()
	exec(t, d, `UPDATE app_settings SET value = $1::jsonb WHERE key = 'version_merge'`, settings)
	exec(t, d, `INSERT INTO eh_galleries (gid, token, title, tags, is_active, visible, file_size)
		VALUES (100, 'tok100', 'old', '{"artist":["a"]}', TRUE, 'No (Replaced)', '1 MiB')`)
	exec(t, d, `INSERT INTO recommended_cache (gid) VALUES (100)`)
	exec(t, d, `INSERT INTO user_favorites (gid, favorited_at) VALUES (100, '2020-01-01')`)
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason) VALUES (100, 'tok100', 'replaced')`)
}

func TestVersionPassFetchesLatestBeforeDeleting(t *testing.T) {
	d := testDB(t)
	seedReplaced(t, d, `{"mode":"apply","archive":true}`)
	eh := &fakeEH{detailStatus: 404}
	hc := fakeClient(t, eh)
	profile := make(chan struct{}, 1)

	// One EH request per pass: the gdata lookup first, the fetch next.
	if r := pass(t, d, hc, profile, true); !r.requested || !r.requestWaiting || eh.detailHits != 0 {
		t.Fatalf("pass 1 = %+v, detail hits %d; want gdata only, fetch left waiting", r, eh.detailHits)
	}
	// Not allowed to send a request: nothing is fetched.
	if r := pass(t, d, hc, profile, false); r.requested || !r.requestWaiting || eh.detailHits != 0 {
		t.Fatalf("pass 2 = %+v, detail hits %d; want no request", r, eh.detailHits)
	}
	// The latest page is gone: 100 stays.
	pass(t, d, hc, profile, true)
	if eh.detailHits != 1 {
		t.Fatalf("detail fetches = %d, want 1", eh.detailHits)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries WHERE gid = 100`); n != 1 {
		t.Fatal("old version deleted although the latest could not be fetched")
	}
	if e := scalar[string](t, d, `SELECT last_error FROM gallery_version_checks WHERE gid = 100`); !strings.Contains(e, "not_found") {
		t.Errorf("last_error = %q", e)
	}

	// After the backoff the page is back: 300 is stored and 100 merged.
	eh.detailStatus = 200
	exec(t, d, `UPDATE gallery_version_checks SET next_try_at = NOW()`)
	pass(t, d, hc, profile, true)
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
	seedReplaced(t, d, `{"mode":"dry_run","archive":true}`)
	eh := &fakeEH{detailStatus: 200}
	hc := fakeClient(t, eh)

	for i := 0; i < 3; i++ {
		pass(t, d, hc, make(chan struct{}, 1), true)
	}
	if s := scalar[string](t, d, `SELECT status || ':' || current_gid FROM gallery_version_checks WHERE gid = 100`); s != "checked:300" {
		t.Errorf("check = %s", s)
	}
	if eh.detailHits != 0 || eh.gdataHits != 1 {
		t.Errorf("dry run: %d detail pages, %d gdata requests; want 0 / 1", eh.detailHits, eh.gdataHits)
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries`); n != 1 {
		t.Errorf("galleries = %d, want 1", n)
	}
}

// apply_limit counts chains whose data changed: a chain that only needs its
// checks cleaned up is processed without counting, and the pass stops once
// the limit is reached.
func TestVersionPassApplyLimitCountsChanges(t *testing.T) {
	d := testDB(t)
	exec(t, d, `UPDATE app_settings SET value = '{"mode":"apply","archive":true,"apply_limit":1}' WHERE key = 'version_merge'`)
	for _, gid := range []int{50, 100, 110, 300, 310} {
		exec(t, d, fmt.Sprintf(`INSERT INTO eh_galleries (gid, token, title, tags, is_active, visible)
			VALUES (%d, 't', 'x', '{}', TRUE, 'Yes')`, gid))
	}
	// Chain 50 has nothing older stored; chains 100 and 110 each have one old row.
	exec(t, d, `INSERT INTO gallery_version_checks (gid, token, reason, status, first_gid, checked_at) VALUES
		(50, 't', 'parent', 'checked', 40, NOW()),
		(300, 't', 'parent', 'checked', 100, NOW()),
		(310, 't', 'parent', 'checked', 110, NOW())`)
	hc := fakeClient(t, &fakeEH{})

	r := pass(t, d, hc, make(chan struct{}, 1), false)
	if r.requested || !r.dbWork {
		t.Errorf("pass = %+v, want database work only", r)
	}
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM gallery_version_checks WHERE gid = 50`); got != 0 {
		t.Error("no-op chain 50 not processed")
	}
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM gallery_version_map`); n != 1 {
		t.Errorf("merged chains = %d, want 1", n)
	}
	if s := scalar[string](t, d, `SELECT status FROM gallery_version_checks WHERE gid = 310`); s != "checked" {
		t.Errorf("chain 110 = %s, want left for the next batch", s)
	}
	if s := scalar[string](t, d, `SELECT value::text FROM app_settings WHERE key = 'version_merge'`); !strings.Contains(s, `"dry_run"`) || strings.Contains(s, "apply_limit") {
		t.Errorf("settings = %s, want dry_run without apply_limit", s)
	}
}

// A failed attempt is not counted; the chain counts once when it resolves.
func TestVersionPassApplyLimitIgnoresFailures(t *testing.T) {
	d := testDB(t)
	seedReplaced(t, d, `{"mode":"apply","archive":true,"apply_limit":5}`)
	// The fetched latest page itself says Replaced: stored, but no merge.
	eh := &fakeEH{detailStatus: 200, detailBody: strings.Replace(latestDetail, ">Yes<", ">No (Replaced)<", 1)}
	hc := fakeClient(t, eh)
	pass(t, d, hc, make(chan struct{}, 1), true) // gdata
	pass(t, d, hc, make(chan struct{}, 1), true) // fetch, merge refused
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries WHERE gid IN (100, 300)`); n != 2 {
		t.Fatalf("stored = %d, want 100 kept and 300 stored", n)
	}
	if l := scalar[int](t, d, `SELECT (value->>'apply_limit')::int FROM app_settings WHERE key = 'version_merge'`); l != 5 {
		t.Errorf("apply_limit = %d, want 5 (failure not counted)", l)
	}

	// 300 turns out to be the latest after all: the retry merges and counts once.
	exec(t, d, `UPDATE eh_galleries SET visible = 'Yes' WHERE gid = 300`)
	exec(t, d, `UPDATE gallery_version_checks SET next_try_at = NOW()`)
	exec(t, d, `DELETE FROM gallery_version_checks WHERE gid = 300`)
	pass(t, d, hc, make(chan struct{}, 1), true)
	if n := scalar[int](t, d, `SELECT COUNT(*) FROM eh_galleries WHERE gid = 100`); n != 0 {
		t.Error("old version still stored")
	}
	if l := scalar[int](t, d, `SELECT (value->>'apply_limit')::int FROM app_settings WHERE key = 'version_merge'`); l != 4 {
		t.Errorf("apply_limit = %d, want 4", l)
	}
}
