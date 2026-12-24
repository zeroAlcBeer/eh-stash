package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/client"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/parser"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/task"
)

const (
	// versionRequestGap spaces gdata / detail requests so the shared rate
	// limiter keeps serving the sync tasks.
	versionRequestGap = 10 * time.Second
	versionIdle       = 5 * time.Minute
	versionChainBatch = 20
)

var errBanned = errors.New("IP temporarily banned")

// RunVersionResolver keeps only the latest version of each gallery chain
// (migration 020, docs/20261224_gallery_versions.md). Each pass, depending on
// app_settings.version_merge.mode:
//
//   - off:     nothing;
//   - dry_run: look up queued galleries with gdata and record first_gid and
//     current_gid; nothing is fetched or deleted;
//   - apply:   the same, then merge ready chains. A missing latest version is
//     fetched and validated first; if that fails, the old versions stay and
//     the chain is retried with backoff. With apply_limit set, at most that
//     many chains are merged before the mode returns to dry_run.
//
// The archive is emptied once purge_archive_after has passed.
func RunVersionResolver(ctx context.Context, database *db.DB, httpClient *client.Client, profileCh chan<- struct{}) {
	slog.Info("[VERS ] version resolver started")
	for {
		busy, err := versionPass(ctx, database, httpClient, profileCh)
		if err != nil && ctx.Err() == nil {
			slog.Error("[VERS ] pass failed", "error", err)
		}
		wait := versionIdle
		if busy && err == nil {
			wait = versionRequestGap
		}
		select {
		case <-ctx.Done():
			slog.Info("[VERS ] version resolver stopped")
			return
		case <-time.After(wait):
		}
	}
}

// versionPass runs one gdata request and, in apply mode, one batch of chain
// merges. busy reports whether there was work, so the caller polls again soon.
func versionPass(ctx context.Context, database *db.DB, httpClient *client.Client, profileCh chan<- struct{}) (bool, error) {
	settings, err := database.LoadVersionMergeSettings(ctx)
	if err != nil {
		return false, err
	}
	if settings.PurgeArchiveAfter != nil && time.Now().After(*settings.PurgeArchiveAfter) {
		if n, err := database.PurgeVersionArchive(ctx); err != nil {
			slog.Error("[VERS ] archive purge failed", "error", err)
		} else if n > 0 {
			slog.Info("[VERS ] archive purged", "rows", n)
		}
	}
	if settings.Mode == db.VersionModeOff {
		return false, nil
	}

	checked, err := checkVersions(ctx, database, httpClient)
	if err != nil {
		return false, err
	}
	if settings.Mode != db.VersionModeApply {
		return checked > 0, nil
	}

	limit := versionChainBatch
	if settings.ApplyLimit != nil {
		if *settings.ApplyLimit <= 0 {
			return checked > 0, database.ConsumeVersionApplyLimit(ctx, 0)
		}
		limit = min(limit, *settings.ApplyLimit)
	}
	chains, err := database.ReadyVersionChains(ctx, limit)
	if err != nil {
		return false, err
	}
	merged, favMoved, done := 0, 0, 0
	for _, firstGID := range chains {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		res, err := resolveChain(ctx, database, httpClient, firstGID, settings.Archive)
		if errors.Is(err, errBanned) {
			slog.Warn("[VERS ] banned, merges paused until the next pass")
			break
		}
		if err != nil {
			slog.Warn("[VERS ] chain kept, will retry", "first_gid", firstGID, "error", err)
			if derr := database.DeferVersionChain(ctx, firstGID, err.Error()); derr != nil {
				return false, derr
			}
			continue
		}
		merged += len(res.Merged)
		favMoved += res.FavoritesMoved
		done++
	}
	if settings.ApplyLimit != nil && done > 0 {
		if err := database.ConsumeVersionApplyLimit(ctx, done); err != nil {
			return false, err
		}
	}

	if merged > 0 {
		// Old versions often shared a base_title group with their latest
		// version; rebuild so group ids and counts cover stored rows only.
		if n, err := database.GalleryGroupFullRebuild(ctx); err != nil {
			slog.Error("[VERS ] group rebuild failed", "error", err)
		} else {
			slog.Info("[VERS ] groups rebuilt", "rows", n)
		}
	}
	if favMoved > 0 {
		select {
		case profileCh <- struct{}{}:
		default:
		}
	}
	if len(chains) > 0 {
		slog.Info("[VERS ] merge batch", "chains", len(chains), "old_versions_removed", merged, "favorites_moved", favMoved)
	}
	return checked > 0 || len(chains) > 0, nil
}

// checkVersions sends one gdata request for up to 25 due checks and records
// the results. It returns how many galleries were looked up.
func checkVersions(ctx context.Context, database *db.DB, httpClient *client.Client) (int, error) {
	pending, err := database.PendingVersionChecks(ctx, parser.GDataMaxGIDs)
	if err != nil || len(pending) == 0 {
		return 0, err
	}
	gids := make([]int64, len(pending))
	tokens := make([]string, len(pending))
	for i, c := range pending {
		gids[i], tokens[i] = c.GID, c.Token
	}

	facts := make(map[int64]db.VersionFact, len(pending))
	fail := func(msg string) {
		for _, gid := range gids {
			facts[gid] = db.VersionFact{GID: gid, Error: msg}
		}
	}
	payload, err := parser.BuildGDataRequest(gids, tokens)
	if err != nil {
		return 0, err
	}
	body, result, err := httpClient.PostAPI(ctx, payload)
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		fail("gdata: " + err.Error())
	case result == client.ResultBanned:
		return 0, nil // the limiter waits out the ban; nothing is counted
	case result != client.ResultOK:
		fail("gdata: " + result)
	default:
		versions, err := parser.ParseGData(body)
		if err != nil {
			fail(err.Error())
			break
		}
		for _, v := range versions {
			facts[v.GID] = db.VersionFact{
				GID: v.GID, FirstGID: v.FirstGID,
				CurrentGID: v.CurrentGID, CurrentToken: v.CurrentToken,
				Error: v.Error,
			}
		}
		for _, gid := range gids {
			if _, ok := facts[gid]; !ok {
				facts[gid] = db.VersionFact{GID: gid, Error: "missing from gdata response"}
			}
		}
	}

	list := make([]db.VersionFact, 0, len(facts))
	for _, gid := range gids {
		list = append(list, facts[gid])
	}
	if err := database.RecordVersionFacts(ctx, list); err != nil {
		return 0, err
	}
	return len(pending), nil
}

// resolveChain stores the chain's latest version if needed and merges the
// older ones into it.
func resolveChain(ctx context.Context, database *db.DB, httpClient *client.Client, firstGID int64, archive bool) (db.VersionMergeResult, error) {
	plan, err := database.PlanVersionChain(ctx, firstGID)
	if err != nil {
		return db.VersionMergeResult{}, err
	}
	if !plan.LatestInDB {
		if err := storeLatest(ctx, database, httpClient, plan); err != nil {
			return db.VersionMergeResult{}, err
		}
	}
	res, err := database.MergeVersionChain(ctx, plan.FirstGID, plan.LatestGID, archive)
	if err != nil {
		return res, err
	}
	if len(res.Merged) > 0 {
		slog.Info("[VERS ] chain merged", "first_gid", firstGID, "latest_gid", plan.LatestGID,
			"old_gids", res.Merged, "favorites_moved", res.FavoritesMoved)
	}
	return res, nil
}

// storeLatest fetches the latest version's detail page and stores it. Old
// versions are only deleted after this succeeded: a missing, unparsable or
// incomplete page is an error and the chain is kept.
func storeLatest(ctx context.Context, database *db.DB, httpClient *client.Client, plan db.VersionChainPlan) error {
	gid, token := plan.LatestGID, plan.LatestToken
	body, result, err := httpClient.FetchPage(ctx, task.BuildDetailURL(httpClient.BaseURL(), gid, token))
	if err != nil {
		return fmt.Errorf("fetch latest %d: %w", gid, err)
	}
	switch result {
	case client.ResultOK:
	case client.ResultBanned:
		return errBanned
	default:
		return fmt.Errorf("fetch latest %d: %s", gid, result)
	}
	detail, err := parser.ParseDetail(body)
	if err != nil || detail == nil {
		return fmt.Errorf("parse latest %d: %v", gid, err)
	}
	row := task.BuildUpsertRow(gid, token, detail, true)
	switch {
	case row.Title == "":
		return fmt.Errorf("latest %d: no title", gid)
	case row.ParentGID == nil:
		return fmt.Errorf("latest %d: no Parent on a newer version", gid)
	case row.KeepTags:
		return fmt.Errorf("latest %d: tags unresolved", gid)
	}
	res, err := task.UpsertAndFlush(ctx, database, []db.GalleryRow{row},
		[]task.CommentBatch{{GID: gid, Comments: task.BuildCommentRows(gid, detail.Comments)}})
	if err != nil {
		return fmt.Errorf("store latest %d: %w", gid, err)
	}
	if res.Written != 1 {
		return fmt.Errorf("store latest %d: not written", gid)
	}
	slog.Info("[VERS ] latest version stored", "gid", gid, "first_gid", plan.FirstGID)
	return nil
}
