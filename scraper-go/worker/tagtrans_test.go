package worker

import (
	"sort"
	"strings"
	"testing"
)

func TestParseTagDatabase(t *testing.T) {
	const sample = `{
	  "head": {"sha": "abc123"},
	  "version": 7,
	  "data": [
	    {"namespace": "rows", "data": {"artist": {"name": "艺术家", "intro": "", "links": ""}}},
	    {"namespace": "artist", "data": {
	      "someone": {"name": " 某人 ", "intro": " 说明 ", "links": ""},
	      "blank":   {"name": "", "intro": "x", "links": ""}
	    }},
	    {"namespace": "character", "data": {"someone": {"name": "某角色", "intro": "", "links": ""}}}
	  ]
	}`
	sha, entries, err := parseTagDatabase(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if sha != "abc123" {
		t.Fatalf("sha = %q", sha)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Namespace+":"+e.Raw+"="+e.Name+"|"+e.Intro)
	}
	sort.Strings(got)
	want := []string{
		"artist:someone=某人|说明",
		"character:someone=某角色|",
		"rows:artist=艺术家|",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("entries = %v, want %v", got, want)
	}
}

func TestParseTagDatabaseRejectsMissingSha(t *testing.T) {
	if _, _, err := parseTagDatabase(strings.NewReader(`{"data": []}`)); err == nil {
		t.Fatal("expected an error for a file without head.sha")
	}
}
