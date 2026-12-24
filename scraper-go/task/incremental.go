package task

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/client"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/parser"
)

// IncrementalCheckpoint is the typed shape of an incremental task's
// checkpoint JSONB. One round = one run_id chain; see
// docs/20260606_river_task_model.md.
type IncrementalCheckpoint struct {
	RunID        string  // "" = no chain in flight
	NextGID      *string // EH list pagination cursor; nil = start of list
	ScannedCount int
	LatestGID    int64 // max gid seen this round; 0 = unset
	Round        int   // completed rounds counter
}

// IncrementalCheckpointFromMap tolerates the historical shapes: run_id was
// once written as a JSON number (the float64 precision loss that made it a
// string), and any field may be absent or null.
func IncrementalCheckpointFromMap(m map[string]any) IncrementalCheckpoint {
	cp := IncrementalCheckpoint{
		NextGID:      getStateString(m, "next_gid"),
		ScannedCount: getStateInt(m, "scanned_count"),
		LatestGID:    int64(getStateFloat(m, "latest_gid")),
		Round:        getStateInt(m, "round"),
	}
	switch v := m["run_id"].(type) {
	case string:
		cp.RunID = v
	case float64:
		cp.RunID = strconv.FormatInt(int64(v), 10)
	}
	return cp
}

// ToMap renders the exact JSONB shape the API and frontend read, explicit
// nulls included.
func (c IncrementalCheckpoint) ToMap() map[string]any {
	m := map[string]any{
		"run_id":        nil,
		"next_gid":      nil,
		"latest_gid":    nil,
		"scanned_count": c.ScannedCount,
		"round":         c.Round,
	}
	if c.RunID != "" {
		m["run_id"] = c.RunID
	}
	if c.NextGID != nil {
		m["next_gid"] = *c.NextGID
	}
	if c.LatestGID > 0 {
		m["latest_gid"] = c.LatestGID
	}
	return m
}

// IncrementalSliceResult is what RunIncrementalSlice returns to the worker so
// it can decide whether to chain another slice, finalize the round, or surface
// an exit reason.
type IncrementalSliceResult struct {
	ExitReason string // "" = continue, "END"/"WINDOW" = round done, "BANNED"/"ERROR" = pause round
	Checkpoint IncrementalCheckpoint
	Pct        float64
	Stats      SliceStats
}

// SliceStats summarizes one slice's page for the task event timeline.
type SliceStats struct {
	Items    int
	New      int
	Refresh  int
	Skip     int
	Upserted int
}

// RunIncrementalSlice fetches exactly one page of the incremental scan and
// returns the updated checkpoint. The worker is responsible for persisting it
// and deciding the next action. Stop is signaled via ctx cancellation.
func RunIncrementalSlice(
	ctx context.Context,
	database *db.DB,
	httpClient *client.Client,
	def *db.TaskDef,
	grouperTrigger chan struct{},
) (IncrementalSliceResult, error) {
	name := def.Name

	categories := parseCategories(def.Config)
	scanWindow := 10000
	if v, ok := def.Config["scan_window"]; ok {
		if f, ok := v.(float64); ok && f > 0 {
			scanWindow = int(f)
		}
	}
	ratingThreshold := 0.5
	if v, ok := def.Config["rating_diff_threshold"]; ok {
		if f, ok := v.(float64); ok {
			ratingThreshold = f
		}
	}

	cp := IncrementalCheckpointFromMap(def.Checkpoint)
	nextCursor := cp.NextGID
	scannedCount := cp.ScannedCount

	pctFor := func(scanned int) float64 {
		return ClampProgress(float64(scanned) / float64(scanWindow) * 100)
	}

	result := IncrementalSliceResult{Checkpoint: cp, Pct: pctFor(scannedCount)}

	slog.Info("[INCR ] slice start",
		"name", name,
		"next_gid", nextCursor,
		"scanned_count", scannedCount,
		"scan_window", scanWindow,
		"categories", categories,
	)

	if err := ctx.Err(); err != nil {
		return result, err
	}

	listURL := BuildListURL(httpClient.BaseURL(), categories, nextCursor)
	listStart := time.Now()
	body, fetchResult, err := httpClient.FetchPage(ctx, listURL)
	listLatency := time.Since(listStart)
	if err != nil {
		slog.Warn("[INCR ] list fetch failed", "name", name, "url", listURL, "latency", listLatency, "error", err)
		result.ExitReason = "ERROR"
		return result, nil
	}
	if fetchResult == client.ResultBanned {
		slog.Warn("[INCR ] list fetch banned", "name", name, "url", listURL, "latency", listLatency)
		result.ExitReason = "BANNED"
		return result, nil
	}
	slog.Info("[INCR ] list fetched", "name", name, "url", listURL, "latency", listLatency, "bytes", len(body))

	listResult, err := parser.ParseGalleryList(body)
	if err != nil {
		slog.Error("[INCR ] list parse failed", "name", name, "error", err)
		result.ExitReason = "ERROR"
		return result, nil
	}

	if len(listResult.Items) == 0 {
		slog.Info("[INCR ] list empty, round ending", "name", name)
		result.ExitReason = "END"
		return result, nil
	}

	hasNext := listResult.NextCursor != nil
	nextStr := ""
	if hasNext {
		nextStr = *listResult.NextCursor
	}
	slog.Info("[INCR ] list parsed",
		"name", name,
		"items", len(listResult.Items),
		"has_next", hasNext,
		"next_cursor", nextStr,
	)

	if result.Checkpoint.LatestGID == 0 {
		maxGID := int64(0)
		for _, item := range listResult.Items {
			if item.GID > maxGID {
				maxGID = item.GID
			}
		}
		result.Checkpoint.LatestGID = maxGID
	}

	var rowsToUpsert []db.GalleryRow
	var commentBatches []CommentBatch
	nNew, nRefresh, nSkip := 0, 0, 0
	banned := false
	total := len(listResult.Items)

	mapped := oldVersionGIDs(ctx, database, listResult.Items)

	for i, item := range listResult.Items {
		if err := ctx.Err(); err != nil {
			slog.Warn("[INCR ] item loop cancelled",
				"name", name,
				"i", i+1,
				"total", total,
				"new_so_far", nNew,
				"refresh_so_far", nRefresh,
				"skip_so_far", nSkip,
				"ctx_err", err,
			)
			return result, err
		}
		if latest, ok := mapped[item.GID]; ok {
			// An old version already replaced by a stored latest one.
			nSkip++
			slog.Info("[INCR ] item is an old version, skipped",
				"name", name, "gid", item.GID, "latest_gid", latest)
			continue
		}
		existing, err := database.GetGalleryByGID(ctx, item.GID)
		if err != nil {
			slog.Error("[INCR ] item DB lookup failed",
				"name", name,
				"i", i+1,
				"total", total,
				"gid", item.GID,
				"error", err,
			)
			continue
		}

		if item.IsDeleted && existing != nil {
			_ = database.MarkGalleryInactive(ctx, item.GID)
			nSkip++
			slog.Info("[INCR ] item deleted",
				"name", name,
				"i", i+1,
				"total", total,
				"gid", item.GID,
			)
			continue
		}

		if existing == nil {
			slog.Info("[INCR ] item new, fetching detail",
				"name", name,
				"i", i+1,
				"total", total,
				"gid", item.GID,
			)
			detailURL := BuildDetailURL(httpClient.BaseURL(), item.GID, item.Token)
			detailStart := time.Now()
			detailBody, detailResult, err := httpClient.FetchPage(ctx, detailURL)
			detailLatency := time.Since(detailStart)
			if err != nil || detailResult != client.ResultOK {
				slog.Warn("[INCR ] detail fetch failed",
					"name", name,
					"i", i+1,
					"gid", item.GID,
					"latency", detailLatency,
					"result", detailResult,
					"error", err,
				)
				if detailResult == client.ResultBanned {
					banned = true
					break
				}
				continue
			}
			detail, err := parser.ParseDetail(detailBody)
			if err != nil || detail == nil {
				slog.Warn("[INCR ] detail parse failed",
					"name", name,
					"i", i+1,
					"gid", item.GID,
					"latency", detailLatency,
					"error", err,
				)
				continue
			}
			rowsToUpsert = append(rowsToUpsert, BuildUpsertRow(item.GID, item.Token, detail, true))
			commentBatches = append(commentBatches, CommentBatch{
				GID:      item.GID,
				Comments: BuildCommentRows(item.GID, detail.Comments),
			})
			nNew++
			slog.Info("[INCR ] item new ok",
				"name", name,
				"i", i+1,
				"total", total,
				"gid", item.GID,
				"latency", detailLatency,
			)
		} else {
			reason := refreshReason(existing, &item, ratingThreshold)
			if reason != "" {
				slog.Info("[INCR ] item refresh, fetching detail",
					"name", name,
					"i", i+1,
					"total", total,
					"gid", item.GID,
					"reason", reason,
				)
				detailURL := BuildDetailURL(httpClient.BaseURL(), item.GID, item.Token)
				detailStart := time.Now()
				detailBody, detailResult, err := httpClient.FetchPage(ctx, detailURL)
				detailLatency := time.Since(detailStart)
				if err != nil || detailResult != client.ResultOK {
					slog.Warn("[INCR ] detail fetch failed (refresh)",
						"name", name,
						"i", i+1,
						"gid", item.GID,
						"latency", detailLatency,
						"result", detailResult,
						"error", err,
					)
					if detailResult == client.ResultBanned {
						banned = true
						break
					}
					continue
				}
				detail, err := parser.ParseDetail(detailBody)
				if err != nil || detail == nil {
					slog.Warn("[INCR ] detail parse failed (refresh)",
						"name", name,
						"i", i+1,
						"gid", item.GID,
						"latency", detailLatency,
						"error", err,
					)
					continue
				}
				rowsToUpsert = append(rowsToUpsert, BuildUpsertRow(item.GID, item.Token, detail, true))
				commentBatches = append(commentBatches, CommentBatch{
					GID:      item.GID,
					Comments: BuildCommentRows(item.GID, detail.Comments),
				})
				nRefresh++
				slog.Info("[INCR ] item refresh ok",
					"name", name,
					"i", i+1,
					"total", total,
					"gid", item.GID,
					"latency", detailLatency,
				)
			} else {
				nSkip++
			}
		}
	}

	result.Stats = SliceStats{Items: total, New: nNew, Refresh: nRefresh, Skip: nSkip}

	if banned {
		slog.Warn("[INCR ] page interrupted by ban",
			"name", name,
			"new", nNew,
			"refresh", nRefresh,
			"skip", nSkip,
		)
		result.ExitReason = "BANNED"
		return result, nil
	}

	scannedCount += len(listResult.Items)
	result.Checkpoint.ScannedCount = scannedCount

	upserted, nUnresolved := 0, 0
	if len(rowsToUpsert) > 0 {
		res, err := UpsertAndFlush(ctx, database, rowsToUpsert, commentBatches)
		if err != nil {
			slog.Error("[INCR ] upsert failed",
				"name", name,
				"rows", len(rowsToUpsert),
				"error", err,
			)
			return result, fmt.Errorf("upsert galleries: %w", err)
		}
		// Skipped galleries are new ones whose tags did not resolve. They are
		// still absent from the DB, so the next round fetches them again.
		upserted, nUnresolved = res.Written, len(res.Skipped)
		nNew -= nUnresolved
		result.Stats.New = nNew
		notify(grouperTrigger)
	}

	result.Stats.Upserted = upserted

	slog.Info("[INCR ] page summary",
		"name", name,
		"scanned_count", scannedCount,
		"new", nNew,
		"refresh", nRefresh,
		"skip", nSkip,
		"upserted", upserted,
		"unresolved_new", nUnresolved,
	)

	result.Pct = pctFor(scannedCount)

	if listResult.NextCursor == nil {
		slog.Info("[INCR ] page exit END: no next cursor", "name", name, "scanned_count", scannedCount)
		result.ExitReason = "END"
		return result, nil
	}
	if scannedCount >= scanWindow {
		slog.Info("[INCR ] page exit WINDOW: hit scan_window",
			"name", name,
			"scanned_count", scannedCount,
			"scan_window", scanWindow,
		)
		result.ExitReason = "WINDOW"
		return result, nil
	}

	result.Checkpoint.NextGID = listResult.NextCursor
	slog.Info("[INCR ] page continue, chain next",
		"name", name,
		"scanned_count", scannedCount,
		"next_gid", *listResult.NextCursor,
		"pct", result.Pct,
	)
	return result, nil
}

func parseCategories(cfg map[string]any) []string {
	cats, ok := cfg["categories"]
	if !ok {
		return []string{"Doujinshi", "Manga", "Cosplay"}
	}
	catList, ok := cats.([]any)
	if !ok {
		return []string{"Doujinshi", "Manga", "Cosplay"}
	}
	var result []string
	for _, c := range catList {
		if s, ok := c.(string); ok {
			result = append(result, s)
		}
	}
	if len(result) == 0 {
		return []string{"Doujinshi", "Manga", "Cosplay"}
	}
	return result
}

// refreshReason reports why a listed gallery's detail page should be fetched
// again: "tag_missing" when a visible list tag is absent from the stored tags,
// "rating" when the rating moved a bucket, both joined by "+", or "" for none.
//
// Tags compare as canonical "namespace:tag" keys. A list key without a
// namespace matches the tag name in any namespace.
func refreshReason(existing map[string]any, item *parser.GalleryListItem, threshold float64) string {
	// file_size IS NULL backfill is handled by the refresh_detail task;
	// incremental only checks for tag/rating drift on already-complete rows.
	var reasons []string

	existingTags, _ := existing["tags"].(map[string][]string)
	keys, names := canonicalTagSets(existingTags)
	for _, tag := range item.VisibleTags {
		tag = strings.ToLower(strings.TrimSpace(tag))
		ns, name, ok := strings.Cut(tag, ":")
		if !ok {
			ns, name = "", tag
		}
		if name == "" {
			continue
		}
		if ns == "" && !names[name] || ns != "" && !keys[ns+":"+name] {
			reasons = append(reasons, "tag_missing")
			break
		}
	}

	existingRating, _ := existing["rating"].(*float64)
	switch {
	case existingRating == nil && item.RatingEst != nil:
		reasons = append(reasons, "rating")
	case existingRating != nil && item.RatingEst != nil:
		eBucket := math.Round(*existingRating*2) / 2
		lBucket := math.Round(*item.RatingEst*2) / 2
		if math.Abs(eBucket-lBucket) >= threshold {
			reasons = append(reasons, "rating")
		}
	}

	return strings.Join(reasons, "+")
}

// canonicalTagSets returns stored tags as lower-cased "namespace:tag" keys and
// as bare tag names.
func canonicalTagSets(tags map[string][]string) (map[string]bool, map[string]bool) {
	keys := make(map[string]bool)
	names := make(map[string]bool)
	for ns, values := range tags {
		ns = strings.ToLower(strings.TrimSpace(ns))
		for _, v := range values {
			v = strings.ToLower(strings.TrimSpace(v))
			if v != "" {
				keys[ns+":"+v] = true
				names[v] = true
			}
		}
	}
	return keys, names
}
