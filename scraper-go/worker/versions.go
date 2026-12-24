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
	// versionRequestGap spaces EH requests (gdata, latest-version detail
	// pages) so the shared rate limiter keeps serving the sync tasks.
	// Database-only work is not throttled by it.
	versionRequestGap = 10 * time.Second
	versionDBGap      = 50 * time.Millisecond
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
//     the chain is retried with backoff. With apply_limit set, the mode
//     returns to dry_run after that many chains changed data (see
//     versionPass).
//
// At most one EH request is sent per versionRequestGap; passes that only
// touch the database follow each other after versionDBGap.
//
// The archive is emptied once purge_archive_after has passed.
func RunVersionResolver(ctx context.Context, database *db.DB, httpClient *client.Client, profileCh chan<- struct{}) {
	slog.Info("[VERS ] version resolver started")
	var lastRequest time.Time
	for {
		allowRequest := time.Since(lastRequest) >= versionRequestGap
		r, err := versionPass(ctx, database, httpClient, profileCh, allowRequest)
		if r.requested {
			lastRequest = time.Now()
		}
		wait := versionIdle
		switch {
		case err != nil:
			if ctx.Err() == nil {
				slog.Error("[VERS ] pass failed", "error", err)
			}
		case r.dbWork:
			wait = versionDBGap
		case r.requested || r.requestWaiting:
			wait = max(versionDBGap, versionRequestGap-time.Since(lastRequest))
		}
		select {
		case <-ctx.Done():
			slog.Info("[VERS ] version resolver stopped")
			return
		case <-time.After(wait):
		}
	}
}

// passResult tells RunVersionResolver when to run the next pass.
type passResult struct {
	requested      bool // an EH request was sent
	requestWaiting bool // work was left because no EH request was allowed
	dbWork         bool // chains were processed without an EH request
}

// versionPass runs at most one EH request (a gdata lookup, or else one
// latest-version fetch) and, in apply mode, a batch of chain merges.
//
// apply_limit counts chains whose data changed: old rows were deleted or the
// latest version was fetched and stored. A chain is counted once, when it is
// resolved; a chain that only had its checks cleaned up, or that failed and
// will be retried, is not counted.
func versionPass(ctx context.Context, database *db.DB, httpClient *client.Client, profileCh chan<- struct{}, allowRequest bool) (passResult, error) {
	var r passResult
	settings, err := database.LoadVersionMergeSettings(ctx)
	if err != nil {
		return r, err
	}
	if settings.PurgeArchiveAfter != nil && time.Now().After(*settings.PurgeArchiveAfter) {
		if n, err := database.PurgeVersionArchive(ctx); err != nil {
			slog.Error("[VERS ] archive purge failed", "error", err)
		} else if n > 0 {
			slog.Info("[VERS ] archive purged", "rows", n)
		}
	}
	if settings.Mode == db.VersionModeOff {
		return r, nil
	}

	if allowRequest {
		checked, err := checkVersions(ctx, database, httpClient)
		if err != nil {
			return r, err
		}
		r.requested = checked > 0
	} else {
		pending, err := database.PendingVersionChecks(ctx, 1)
		if err != nil {
			return r, err
		}
		r.requestWaiting = len(pending) > 0
	}
	if settings.Mode != db.VersionModeApply {
		return r, nil
	}

	remaining := -1 // no apply_limit
	if settings.ApplyLimit != nil {
		if *settings.ApplyLimit <= 0 {
			return r, database.ConsumeVersionApplyLimit(ctx, 0)
		}
		remaining = *settings.ApplyLimit
	}
	chains, err := database.ReadyVersionChains(ctx, versionChainBatch)
	if err != nil {
		return r, err
	}
	allowFetch := allowRequest && !r.requested
	processed, changed, merged, favMoved := 0, 0, 0, 0
	for _, firstGID := range chains {
		if err := ctx.Err(); err != nil {
			return r, err
		}
		if remaining >= 0 && changed >= remaining {
			break
		}
		plan, err := database.PlanVersionChain(ctx, firstGID)
		if err != nil {
			return r, err
		}
		fetched := false
		if !plan.LatestInDB {
			if !allowFetch {
				r.requestWaiting = true
				continue
			}
			allowFetch = false
			r.requested = true
			err = storeLatest(ctx, database, httpClient, plan)
			if errors.Is(err, errBanned) {
				slog.Warn("[VERS ] banned, merges paused until the next pass")
				break
			}
			fetched = err == nil
		} else {
			r.dbWork = true
		}
		processed++
		var res db.VersionMergeResult
		if err == nil {
			res, err = database.MergeVersionChain(ctx, plan.FirstGID, plan.LatestGID, settings.Archive)
		}
		if err != nil {
			slog.Warn("[VERS ] chain kept, will retry", "first_gid", firstGID, "error", err)
			if derr := database.DeferVersionChain(ctx, firstGID, err.Error()); derr != nil {
				return r, derr
			}
			continue
		}
		if len(res.Merged) > 0 || fetched {
			changed++
			slog.Info("[VERS ] chain merged", "first_gid", firstGID, "latest_gid", plan.LatestGID,
				"old_gids", res.Merged, "latest_fetched", fetched, "favorites_moved", res.FavoritesMoved)
		}
		merged += len(res.Merged)
		favMoved += res.FavoritesMoved
	}
	if settings.ApplyLimit != nil && changed > 0 {
		if err := database.ConsumeVersionApplyLimit(ctx, changed); err != nil {
			return r, err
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
	if changed > 0 {
		slog.Info("[VERS ] merge batch", "chains_processed", processed, "chains_changed", changed,
			"old_versions_removed", merged, "favorites_moved", favMoved)
	}
	return r, nil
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
