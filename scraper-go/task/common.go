package task

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/parser"
)

var (
	// Markers to strip for base_title normalization:
	// [中国翻訳] [中国語] — translation markers
	// [DL版] — digital version
	// [無修正] — uncensored
	// (C\d+) — Comiket convention prefix e.g. (C107)
	stripMarkersRE = regexp.MustCompile(
		`\s*\[中国翻訳\]|\s*\[中国語\]|\s*\[DL版\]|\s*\[無修正\]|\s*\(C\d+\)`,
	)
	whitespaceRE = regexp.MustCompile(`\s+`)
)

// NormalizeBaseTitle computes the normalized base_title for grouping.
// Prefers title_jpn, falls back to title if empty.
func NormalizeBaseTitle(titleJPN, title string) string {
	src := titleJPN
	if src == "" {
		src = title
	}
	if src == "" {
		return ""
	}
	s := stripMarkersRE.ReplaceAllString(src, "")
	s = whitespaceRE.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

// FavSignals holds channels needed by the favorites task.
type FavSignals struct {
	ProfileUpdate  chan struct{}
	GrouperTrigger chan struct{}
}

// Category bits for ExHentai f_cats bitmask (each bit = category to EXCLUDE)
var CategoryBits = map[string]int{
	"Misc":       1,
	"Doujinshi":  2,
	"Manga":      4,
	"Artist CG":  8,
	"Game CG":    16,
	"Image Set":  32,
	"Cosplay":    64,
	"Asian Porn": 128,
	"Non-H":      256,
	"Western":    512,
}

const AllCats = 1023

func ValidCategory(cat string) bool {
	_, ok := CategoryBits[cat]
	return ok
}

func CalcFCats(categories []string) int {
	include := 0
	for _, c := range categories {
		include |= CategoryBits[c]
	}
	return AllCats - include
}

func ValidateFullTask(def *db.TaskDef) error {
	cat, _ := def.Scope["category"].(string)
	if !ValidCategory(cat) {
		return fmt.Errorf("category '%s' is not a valid ExHentai category", cat)
	}
	return nil
}

func ValidateIncrementalTask(def *db.TaskDef) error {
	cats, ok := def.Config["categories"]
	if !ok {
		return fmt.Errorf("incremental config.categories is required")
	}
	catList, ok := cats.([]any)
	if !ok || len(catList) == 0 {
		return fmt.Errorf("incremental config.categories must be a non-empty list")
	}
	for _, c := range catList {
		s, ok := c.(string)
		if !ok {
			return fmt.Errorf("incremental config.categories must contain strings")
		}
		if !ValidCategory(s) {
			return fmt.Errorf("invalid category '%s' in incremental config.categories", s)
		}
	}
	return nil
}

func ValidateRefreshDetailTask(def *db.TaskDef) error {
	if v, ok := def.Config["batch_size"]; ok {
		f, ok := v.(float64)
		if !ok || f <= 0 {
			return fmt.Errorf("refresh_detail config.batch_size must be a positive number")
		}
	}
	if v, ok := def.Config["min_fav"]; ok {
		f, ok := v.(float64)
		if !ok || f < 0 {
			return fmt.Errorf("refresh_detail config.min_fav must be a non-negative number")
		}
	}
	return nil
}

// cloneState returns a shallow copy of state so workers can mutate without
// aliasing the caller's TaskDef.Checkpoint map.
func cloneState(state map[string]any) map[string]any {
	out := make(map[string]any, len(state)+4)
	for k, v := range state {
		out[k] = v
	}
	return out
}

func BuildListURL(baseURL string, categories []string, nextCursor *string) string {
	fcats := CalcFCats(categories)
	url := fmt.Sprintf("%s/?f_cats=%d&inline_set=dm_e", baseURL, fcats)
	if nextCursor != nil {
		url += "&next=" + *nextCursor
	}
	return url
}

func BuildDetailURL(baseURL string, gid int64, token string) string {
	return fmt.Sprintf("%s/g/%d/%s/", baseURL, gid, token)
}

func BuildUpsertRow(gid int64, token string, detail *parser.GalleryDetail, isActive bool) db.GalleryRow {
	var postedAt *time.Time
	if detail.Posted != "" {
		// Try parsing the posted date
		for _, layout := range []string{
			"2006-01-02 15:04",
			"2006-01-02 15:04:05",
		} {
			if t, err := time.Parse(layout, detail.Posted); err == nil {
				postedAt = &t
				break
			}
		}
	}

	if detail.TagsMissing {
		slog.Warn("[TAGS ] detail page has no #taglist; stored tags kept", "gid", gid)
	} else {
		logTagPaths(gid, detail.TagPaths)
	}

	return db.GalleryRow{
		GID:          gid,
		Token:        token,
		Category:     detail.Category,
		Title:        detail.Title,
		TitleJPN:     detail.TitleJPN,
		BaseTitle:    NormalizeBaseTitle(detail.TitleJPN, detail.Title),
		Uploader:     detail.Uploader,
		PostedAt:     postedAt,
		Language:     detail.Language,
		Pages:        detail.Pages,
		Rating:       detail.Rating,
		FavCount:     detail.FavCount,
		CommentCount: detail.CommentCount,
		Thumb:        detail.Thumb,
		Tags:         detail.Tags,
		TagDisplay:   detail.TagDisplay,
		KeepTags:     detail.TagsMissing || detail.TagPaths.Unresolved > 0,
		IsActive:     isActive,

		FileSize:      detail.FileSize,
		FileSizeBytes: detail.FileSizeBytes,
		RatingCount:   detail.RatingCount,
		Visible:       detail.Visible,
		ParentGID:     detail.ParentGID,
		TorrentCount:  detail.TorrentCount,
		IsExpunged:    detail.IsExpunged,
	}
}

// BuildCommentRows converts parser.Comment slices into db.CommentRow slices
// for the given gid. The caller is responsible for invoking
// db.ReplaceCommentsForGID with the result.
func BuildCommentRows(gid int64, comments []parser.Comment) []db.CommentRow {
	if len(comments) == 0 {
		return nil
	}
	rows := make([]db.CommentRow, len(comments))
	for i, c := range comments {
		rows[i] = db.CommentRow{
			GID:               gid,
			CommentIndex:      c.Index,
			Author:            c.Author,
			AuthorURL:         c.AuthorURL,
			PostedAt:          c.PostedAt,
			Score:             c.Score,
			Body:              c.Body,
			IsUploaderComment: c.IsUploaderComment,
		}
	}
	return rows
}

// CommentBatch pairs a gid with its parsed comments, for deferred
// ReplaceCommentsForGID calls after the gallery bulk upsert succeeds.
type CommentBatch struct {
	GID      int64
	Comments []db.CommentRow
}

// FlushCommentBatches calls ReplaceCommentsForGID for each batch. Errors are
// logged but not returned — comment persistence is best-effort and must not
// block the gallery upsert pipeline.
// UpsertAndFlush writes gallery rows, then the comments of the rows actually
// written: a skipped new gallery has no row for its comments to reference.
func UpsertAndFlush(ctx context.Context, database *db.DB, rows []db.GalleryRow, batches []CommentBatch) (db.UpsertResult, error) {
	res, err := database.UpsertGalleriesBulk(ctx, rows)
	if err != nil {
		return res, err
	}
	skipped := res.SkippedSet()
	kept := batches[:0:0]
	for _, b := range batches {
		if !skipped[b.GID] {
			kept = append(kept, b)
		}
	}
	FlushCommentBatches(ctx, database, kept)
	return res, nil
}

func FlushCommentBatches(ctx context.Context, database *db.DB, batches []CommentBatch) {
	for _, b := range batches {
		if err := database.ReplaceCommentsForGID(ctx, b.GID, b.Comments); err != nil {
			slog.Warn("replace comments failed",
				"gid", b.GID,
				"error", err,
			)
		}
	}
}

func ClampProgress(v float64) float64 {
	return math.Max(0, math.Min(100, v))
}

func CalcFullProgress(dbCount int, totalCount *int, done bool) float64 {
	if done {
		return 100.0
	}
	if totalCount == nil || *totalCount <= 0 {
		return 0.0
	}
	return ClampProgress(float64(dbCount) / float64(*totalCount) * 100)
}

// oldVersionGIDs returns the listed gids that gallery_version_map knows as
// old versions (old gid -> latest gid). Scans skip them instead of storing
// the old version again. On a lookup error nothing is skipped: a re-stored
// old version's detail page says Replaced, which queues it to be merged again.
func oldVersionGIDs(ctx context.Context, database *db.DB, items []parser.GalleryListItem) map[int64]int64 {
	gids := make([]int64, len(items))
	for i, item := range items {
		gids[i] = item.GID
	}
	mapped, err := database.MappedGIDs(ctx, gids)
	if err != nil {
		slog.Warn("[VERS ] old version lookup failed", "error", err)
		return nil
	}
	return mapped
}

// notify sends a non-blocking signal to a channel.
func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func getStateString(state map[string]any, key string) *string {
	v, ok := state[key]
	if !ok || v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return &s
}

func getStateFloat(state map[string]any, key string) float64 {
	v, ok := state[key]
	if !ok {
		return 0
	}
	switch f := v.(type) {
	case float64:
		return f
	case int:
		return float64(f)
	case int64:
		return float64(f)
	default:
		return 0
	}
}

func getStateBool(state map[string]any, key string) bool {
	v, ok := state[key]
	if !ok {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

func getStateInt(state map[string]any, key string) int {
	return int(getStateFloat(state, key))
}

func logTaskEvent(taskType, name, msg string, args ...any) {
	prefix := fmt.Sprintf("[%-5s] [%s] %s", taskType, name, msg)
	slog.Info(prefix, args...)
}

// logTagPaths reports detail tags whose canonical name did not come from the
// toggle_tagmenu argument, so a change in EH's markup shows up in the logs.
func logTagPaths(gid int64, p parser.TagPathCounts) {
	switch {
	case p.Unresolved > 0:
		slog.Warn("[TAGS ] detail tags unresolved; stored tags kept",
			"gid", gid, "onclick", p.Onclick, "id", p.ID, "split", p.Split, "unresolved", p.Unresolved)
	case p.ID > 0 || p.Split > 0:
		slog.Info("[TAGS ] detail tags resolved by fallback",
			"gid", gid, "onclick", p.Onclick, "id", p.ID, "split", p.Split)
	}
}
