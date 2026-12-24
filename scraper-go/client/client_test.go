package client

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/config"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/ratelimit"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFetchPageClassifiesMissingGallery(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			c := &Client{
				http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: status,
						Body:       io.NopCloser(strings.NewReader("missing")),
						Header:     make(http.Header),
					}, nil
				})},
				cfg:     &config.Config{ExBaseURL: "https://example.test"},
				limiter: ratelimit.New(0, 0),
			}
			body, result, err := c.FetchPage(context.Background(), "https://example.test/g/1/token/")
			if err != nil {
				t.Fatalf("FetchPage returned error: %v", err)
			}
			if result != ResultNotFound || body != "" {
				t.Fatalf("result=%q body=%q, want %q and empty body", result, body, ResultNotFound)
			}
		})
	}
}

// A gdata batch reports a missing gallery as that item's error; the response
// as a whole is fine. Detail pages keep the soft-404 check.
func TestPostAPIKeepsBatchWithMissingGallery(t *testing.T) {
	const batch = `{"gmetadata":[{"gid":1,"token":"a"},{"gid":2,"error":"Gallery not found. It might also have been reverted to its previous version."}]}`
	c := &Client{
		http: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			text := batch
			if req.Method == http.MethodGet {
				text = "Gallery not found. If you just added this gallery, you may have to wait a short while before it becomes available. It might also have been reverted to its previous version."
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(text)), Header: make(http.Header)}, nil
		})},
		cfg:     &config.Config{ExBaseURL: "https://example.test"},
		limiter: ratelimit.New(0, 0),
	}
	body, result, err := c.PostAPI(context.Background(), []byte(`{"method":"gdata"}`))
	if err != nil || result != ResultOK || body != batch {
		t.Fatalf("PostAPI = %q, %q, %v; want the batch with %q", body, result, err, ResultOK)
	}
	if _, result, _ := c.FetchPage(context.Background(), "https://example.test/g/2/a/"); result != ResultNotFound {
		t.Fatalf("FetchPage soft 404 = %q, want %q", result, ResultNotFound)
	}
}
