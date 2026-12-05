package worker

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
)

// EhTagTranslation/Database publishes a release for every database commit.
// `sha` (40 bytes) names the commit; db.text.json.gz holds the plain-text
// translations. Neither touches the EH site, so this uses a plain HTTP
// client instead of the rate-limited EH client.
const (
	tagTransReleaseURL  = "https://github.com/EhTagTranslation/Database/releases/latest/download/"
	tagTransInterval    = 6 * time.Hour
	tagTransRetry       = 30 * time.Minute
	tagTransMinEntries  = 10000 // a much smaller set means a broken upstream file
	tagTransHTTPTimeout = 2 * time.Minute
)

// RunTagTranslationSync keeps tag_translations in step with the latest
// EhTagTranslation release: it checks the release sha on start and every
// tagTransInterval, and downloads the database only when the sha changed.
func RunTagTranslationSync(ctx context.Context, database *db.DB) {
	slog.Info("[TAGTR] tag translation sync started")
	client := &http.Client{Timeout: tagTransHTTPTimeout}
	for {
		wait := tagTransInterval
		if err := syncTagTranslations(ctx, database, client, tagTransReleaseURL); err != nil {
			slog.Error("[TAGTR] sync failed", "error", err)
			wait = tagTransRetry
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			slog.Info("[TAGTR] tag translation sync stopped")
			return
		}
	}
}

func syncTagTranslations(ctx context.Context, database *db.DB, client *http.Client, baseURL string) error {
	latest, err := fetch(ctx, client, baseURL+"sha", func(r io.Reader) (string, error) {
		b, err := io.ReadAll(io.LimitReader(r, 256))
		return strings.TrimSpace(string(b)), err
	})
	if err != nil {
		return fmt.Errorf("fetch sha: %w", err)
	}
	current, err := database.TagTranslationSHA(ctx)
	if err != nil {
		return fmt.Errorf("read current sha: %w", err)
	}
	if latest != "" && latest == current {
		return nil
	}

	var sha string
	entries, err := fetch(ctx, client, baseURL+"db.text.json.gz", func(r io.Reader) ([]db.TagTranslation, error) {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		var parsed []db.TagTranslation
		sha, parsed, err = parseTagDatabase(gz)
		return parsed, err
	})
	if err != nil {
		return fmt.Errorf("fetch database: %w", err)
	}
	if len(entries) < tagTransMinEntries {
		return fmt.Errorf("database has only %d entries, keeping the current set", len(entries))
	}
	if err := database.ReplaceTagTranslations(ctx, sha, entries); err != nil {
		return err
	}
	slog.Info("[TAGTR] synced", "sha", sha, "entries", len(entries))
	return nil
}

func fetch[T any](ctx context.Context, client *http.Client, url string, read func(io.Reader) (T, error)) (T, error) {
	var zero T
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return zero, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return zero, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return zero, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	return read(resp.Body)
}

// tagDatabase mirrors the parts of db.text.json we keep.
type tagDatabase struct {
	Head struct {
		Sha string `json:"sha"`
	} `json:"head"`
	Data []struct {
		Namespace string `json:"namespace"`
		Data      map[string]struct {
			Name  string `json:"name"`
			Intro string `json:"intro"`
		} `json:"data"`
	} `json:"data"`
}

// parseTagDatabase returns the database's commit sha and its entries,
// skipping entries without a name.
func parseTagDatabase(r io.Reader) (string, []db.TagTranslation, error) {
	var parsed tagDatabase
	if err := json.NewDecoder(r).Decode(&parsed); err != nil {
		return "", nil, fmt.Errorf("decode: %w", err)
	}
	if parsed.Head.Sha == "" {
		return "", nil, fmt.Errorf("decode: missing head.sha")
	}
	var entries []db.TagTranslation
	for _, ns := range parsed.Data {
		for raw, e := range ns.Data {
			name := strings.TrimSpace(e.Name)
			if raw == "" || name == "" {
				continue
			}
			entries = append(entries, db.TagTranslation{
				Namespace: ns.Namespace,
				Raw:       raw,
				Name:      name,
				Intro:     strings.TrimSpace(e.Intro),
			})
		}
	}
	return parsed.Head.Sha, entries, nil
}
