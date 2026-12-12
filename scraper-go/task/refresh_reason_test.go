package task

import (
	"testing"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/parser"
)

func f(v float64) *float64 { return &v }

func TestRefreshReason(t *testing.T) {
	stored := map[string]any{
		"tags": map[string][]string{
			"artist": {"2t"},
			"female": {"big breasts"},
		},
		"rating": f(4.81),
	}
	cases := []struct {
		name    string
		visible []string
		rating  *float64
		want    string
	}{
		{"alias tag stored by name", []string{"artist:2t", "female:big breasts"}, f(5.0), ""},
		{"new tag", []string{"artist:2t", "female:stockings"}, f(5.0), "tag_missing"},
		{"same name, other namespace", []string{"male:big breasts"}, f(5.0), "tag_missing"},
		{"no namespace matches any", []string{":2t", ":big breasts"}, f(5.0), ""},
		{"no namespace, unknown name", []string{":hatsuka ringo"}, f(5.0), "tag_missing"},
		{"case and spaces", []string{" Artist:2T "}, f(5.0), ""},
		{"rating in the same bucket", nil, f(4.75), ""},
		{"rating moved", nil, f(4.0), "rating"},
		{"both", []string{"female:stockings"}, f(3.5), "tag_missing+rating"},
	}
	for _, c := range cases {
		item := &parser.GalleryListItem{VisibleTags: c.visible, RatingEst: c.rating}
		if got := refreshReason(stored, item, 0.5); got != c.want {
			t.Errorf("%s: refreshReason = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRefreshReasonNoStoredRating(t *testing.T) {
	stored := map[string]any{"tags": map[string][]string{}, "rating": (*float64)(nil)}
	if got := refreshReason(stored, &parser.GalleryListItem{RatingEst: f(3.0)}, 0.5); got != "rating" {
		t.Errorf("refreshReason = %q, want rating", got)
	}
}
