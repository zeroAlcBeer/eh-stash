package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/client"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/ratelimit"
	"github.com/zeroAlcBeer/eh-stash/scraper-go/thumbstore"
)

const (
	thumbIdleSleep  = 30 * time.Second
	thumbMaxRetries = 10
)

// RunThumbWorker continuously downloads thumbnails from the queue and uploads
// each one straight to R2; an item is marked done only after the PUT succeeds.
// Signal-driven: blocks on notifyCh when queue is empty.
// Safe to run multiple instances concurrently — claim uses FOR UPDATE SKIP LOCKED.
// workerID is logged for traceability across parallel workers.
func RunThumbWorker(
	ctx context.Context,
	workerID int,
	database *db.DB,
	httpClient *client.Client,
	store *thumbstore.R2,
	limiter *ratelimit.SimpleLimiter,
	notifyCh <-chan struct{},
) {
	slog.Info("[THUMB] thumb worker started", "worker_id", workerID)

	for {
		select {
		case <-ctx.Done():
			slog.Info("[THUMB] worker stopped", "worker_id", workerID)
			return
		default:
		}

		if err := limiter.Acquire(ctx); err != nil {
			return // context cancelled
		}

		item, err := database.ClaimNextThumbQueueItem(ctx)
		if err != nil {
			slog.Error("[THUMB] claim item failed", "worker_id", workerID, "error", err)
			sleep(ctx, 10*time.Second)
			continue
		}

		if item == nil {
			// Queue empty — wait for signal or timeout
			select {
			case <-notifyCh:
				continue
			case <-time.After(thumbIdleSleep):
				continue
			case <-ctx.Done():
				return
			}
		}

		// Download thumbnail — hard 60s cap so a hung TLS handshake / stalled body
		// read in the custom uTLS transport can't lock up the single worker goroutine.
		fetchCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		data, statusCode, err := httpClient.FetchThumb(fetchCtx, item.ThumbURL)
		cancel()
		if err != nil {
			slog.Warn(fmt.Sprintf("[THUMB] gid=%d download failed", item.GID), "worker_id", workerID, "error", err)
			database.MarkThumbFailed(ctx, item.ID, thumbMaxRetries)
			continue
		}

		switch {
		case statusCode == 200:
			putCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			err := store.Put(putCtx, item.GID, data)
			cancel()
			if err != nil {
				slog.Error(fmt.Sprintf("[THUMB] gid=%d R2 upload failed", item.GID), "worker_id", workerID, "error", err)
				database.MarkThumbFailed(ctx, item.ID, thumbMaxRetries)
				continue
			}
			database.MarkThumbDone(ctx, item.ID)

		case statusCode == 404:
			slog.Warn(fmt.Sprintf("[THUMB] gid=%d 404 permanent fail", item.GID), "worker_id", workerID)
			database.MarkThumbPermanentFailed(ctx, item.ID)

		default:
			slog.Warn(fmt.Sprintf("[THUMB] gid=%d HTTP %d", item.GID, statusCode), "worker_id", workerID)
			database.MarkThumbFailed(ctx, item.ID, thumbMaxRetries)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}
