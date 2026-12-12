package parser

import (
	"reflect"
	"sort"
	"testing"
)

// Markup mirrors the extended list (table.glte) and the detail #taglist as
// served on 2026-12-12; titles and names are placeholders.
const listHTML = `<html><body>
<table class="itg glte"><tr>
  <td class="gl1e"><a href="https://exhentai.org/g/111/aaaaaaaaaa/"><div class="glname"><div class="glink">Title</div></div></a></td>
  <td class="gl2e"><div class="ir" style="background-position:0px -1px;opacity:1"></div>
    <table><tr><td class="tc">artist:</td><td>
      <div class="gt" title="artist:2t">2t</div>
      <div class="gtl" title="female:big breasts">big breasts</div>
      <div class="gtl" title=":hatsuka ringo">hatsuka ringo</div>
      <div class="gt">no title tag</div>
    </td></tr></table>
  </td>
</tr></table>
</body></html>`

const detailHTML = `<html><body><div class="gm">
<div id="gn">Title</div>
<div id="taglist"><table>
  <tr><td class="tc">artist:</td><td>
    <div class="gt" id="td_artist:2t"><a id="ta_artist:2t" onclick="return toggle_tagmenu(283924,'artist:2t',this)">2t | navier haruka 2t</a></div>
  </td></tr>
  <tr><td class="tc">female:</td><td>
    <div class="gtl" id="td_female:big_breasts"><a id="ta_female:big_breasts" onclick="return toggle_tagmenu(1533,'female:big breasts',this)">big breasts</a></div>
    <div class="gt" id="td_female:dark_skin"><a id="ta_female:dark_skin">dark skin</a></div>
    <div class="gt"><a>stockings | thigh highs</a></div>
  </td></tr>
  <tr><td class="tc">parody:</td><td>
    <div class="gt" id="td_parody:quoted"><a onclick="return toggle_tagmenu(7,'parody:it\'s a test',this)">it's a test</a></div>
  </td></tr>
  <tr><td class="tc">language:</td><td>
    <div class="gt"><a>japanese | definition revised | extra</a></div>
  </td></tr>
</table></div>
</div></body></html>`

func TestParseGalleryListVisibleTagsCanonical(t *testing.T) {
	res, err := ParseGalleryList(listHTML)
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("ParseGalleryList: %v, items=%d", err, len(res.Items))
	}
	got := append([]string(nil), res.Items[0].VisibleTags...)
	sort.Strings(got)
	want := []string{":hatsuka ringo", ":no title tag", "artist:2t", "female:big breasts"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("VisibleTags = %v, want %v", got, want)
	}
}

func TestParseDetailTagsCanonical(t *testing.T) {
	d, err := ParseDetail(detailHTML)
	if err != nil || d == nil {
		t.Fatalf("ParseDetail: %v", err)
	}
	wantTags := map[string][]string{
		"artist": {"2t"},
		"female": {"big breasts", "dark skin", "stockings"},
		"parody": {"it's a test"},
	}
	if !reflect.DeepEqual(d.Tags, wantTags) {
		t.Errorf("Tags = %v, want %v", d.Tags, wantTags)
	}
	wantDisplay := map[string]string{
		"artist:2t":        "2t | navier haruka 2t",
		"female:stockings": "stockings | thigh highs",
	}
	if !reflect.DeepEqual(d.TagDisplay, wantDisplay) {
		t.Errorf("TagDisplay = %v, want %v", d.TagDisplay, wantDisplay)
	}
	// artist, big breasts, parody: onclick; dark skin: id; stockings: split;
	// the language text has two separators and is not guessed at.
	want := TagPathCounts{Onclick: 3, ID: 1, Split: 1, Unresolved: 1}
	if d.TagPaths != want {
		t.Errorf("TagPaths = %+v, want %+v", d.TagPaths, want)
	}
}

func TestSplitCanonical(t *testing.T) {
	cases := []struct {
		in, row  string
		ns, name string
		ok       bool
	}{
		{"artist:2t", "artist", "artist", "2t", true},
		{"other:full color", "artist", "other", "full color", true}, // canonical namespace wins
		{"lonely", "", "misc", "lonely", true},
		{":hatsuka ringo", "artist", "artist", "hatsuka ringo", true},
		{"artist:", "artist", "", "", false},
	}
	for _, c := range cases {
		ns, name, ok := splitCanonical(c.in, c.row)
		if ns != c.ns || name != c.name || ok != c.ok {
			t.Errorf("splitCanonical(%q, %q) = %q, %q, %v", c.in, c.row, ns, name, ok)
		}
	}
}

func TestParseDetailTagsMissingVersusEmpty(t *testing.T) {
	missing, err := ParseDetail(`<html><body><div class="gm"><div id="gn">T</div></div></body></html>`)
	if err != nil || missing == nil {
		t.Fatalf("ParseDetail: %v", err)
	}
	if !missing.TagsMissing || missing.Tags != nil {
		t.Errorf("no #taglist: TagsMissing=%v Tags=%v, want true / nil", missing.TagsMissing, missing.Tags)
	}

	empty, err := ParseDetail(`<html><body><div class="gm"><div id="gn">T</div><div id="taglist"><table></table></div></div></body></html>`)
	if err != nil || empty == nil {
		t.Fatalf("ParseDetail: %v", err)
	}
	if empty.TagsMissing || empty.Tags == nil || len(empty.Tags) != 0 {
		t.Errorf("empty #taglist: TagsMissing=%v Tags=%v, want false / {}", empty.TagsMissing, empty.Tags)
	}
}
