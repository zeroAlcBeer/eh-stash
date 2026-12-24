package parser

import (
	"reflect"
	"strings"
	"testing"
)

// Shapes as returned by exhentai.org/api.php (other fields trimmed).
const gdataBody = `{"gmetadata":[
 {"gid":3705458,"token":"c89b19b567","category":"Doujinshi","expunged":false,
  "current_gid":"4052728","current_key":"facd1f47a1"},
 {"gid":4052728,"token":"facd1f47a1","category":"Doujinshi","expunged":false,
  "parent_gid":"3705458","parent_key":"c89b19b567","first_gid":"3705458","first_key":"c89b19b567"},
 {"gid":4100000,"token":"aaaaaaaaaa","parent_gid":"4052728","parent_key":"facd1f47a1",
  "first_gid":"3705458","first_key":"c89b19b567","current_gid":"4200000","current_key":"bbbbbbbbbb"},
 {"gid":1,"token":"x","category":"Manga"},
 {"gid":2,"error":"Key missing, or incorrect key provided."},
 {"gid":3,"token":"y","parent_gid":"1"}
]}`

func TestParseGData(t *testing.T) {
	got, err := ParseGData(gdataBody)
	if err != nil {
		t.Fatal(err)
	}
	want := []GDataVersion{
		{GID: 3705458, Token: "c89b19b567", FirstGID: 3705458, CurrentGID: 4052728, CurrentToken: "facd1f47a1"},
		{GID: 4052728, Token: "facd1f47a1", FirstGID: 3705458},
		{GID: 4100000, Token: "aaaaaaaaaa", FirstGID: 3705458, CurrentGID: 4200000, CurrentToken: "bbbbbbbbbb"},
		{GID: 1, Token: "x", FirstGID: 1},
		{GID: 2, Error: "Key missing, or incorrect key provided."},
		{GID: 3, Token: "y", Error: "parent_gid without first_gid"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseGData =\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseGDataResponseError(t *testing.T) {
	if _, err := ParseGData(`{"error":"Invalid request"}`); err == nil || !strings.Contains(err.Error(), "Invalid request") {
		t.Errorf("err = %v, want response error", err)
	}
	if _, err := ParseGData(`<html>`); err == nil {
		t.Error("want decode error for HTML")
	}
}

func TestBuildGDataRequest(t *testing.T) {
	b, err := BuildGDataRequest([]int64{3705458}, []string{"c89b19b567"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"gidlist":[[3705458,"c89b19b567"]],"method":"gdata","namespace":1}` {
		t.Errorf("body = %s", b)
	}
	if _, err := BuildGDataRequest(make([]int64, 26), make([]string, 26)); err == nil {
		t.Error("want error for 26 gids")
	}
}
