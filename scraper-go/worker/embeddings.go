package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/zeroAlcBeer/eh-stash/scraper-go/db"
)

const (
	embeddingBatchSize     = 500
	embeddingBatchInterval = 100 * time.Millisecond
	embeddingIdleBase      = 30 * time.Second
	embeddingIdleMax       = time.Hour
)

// RunEmbeddings is the continuous embeddings worker.
//
// Responsibilities:
//   - Rebuild: when tag_vocabulary is empty or tag_vocabulary_meta.rebuild_pending
//     is set, rebuild the vocabulary, user profile and all scores (ensureRebuilt).
//   - Incremental: poll for active galleries with NULL tag_embedding and embed
//     them in batches.
//   - On profileCh signal: recompute the user_profile vector (called after
//     a favorites sync detects changes).
//
// Idle behavior: exponential backoff up to 1h between empty polls.
func RunEmbeddings(
	ctx context.Context,
	database *db.DB,
	profileCh <-chan struct{},
) {
	slog.Info("[EMBED] embeddings worker started")

	idle := 0
	for {
		// Retried every pass until it completes; the batch loop keeps running
		// meanwhile (it does nothing while the vocabulary is empty).
		if err := ensureRebuilt(ctx, database); err != nil {
			slog.Error("[EMBED] rebuild incomplete, will retry", "error", err)
		}

		select {
		case <-ctx.Done():
			slog.Info("[EMBED] embeddings worker stopped")
			return
		case <-profileCh:
			handleProfileUpdate(ctx, database)
			continue
		default:
		}

		gids, err := database.EmbedGalleriesBatch(ctx, embeddingBatchSize)
		if err != nil {
			slog.Error("[EMBED] embed batch failed", "error", err)
			sleep(ctx, 10*time.Second)
			continue
		}

		if len(gids) > 0 {
			idle = 0
			// Scores were written in the same transaction as the vectors.
			slog.Info("[EMBED] batch processed", "count", len(gids))
			sleep(ctx, embeddingBatchInterval)
			continue
		}

		// Idle backoff: 30s → 1m → 2m → ... → 1h
		idle++
		wait := embeddingIdleBase * time.Duration(1<<minInt(idle-1, 7))
		if wait > embeddingIdleMax {
			wait = embeddingIdleMax
		}
		slog.Info("[EMBED] idle", "wait", wait)

		select {
		case <-ctx.Done():
			return
		case <-profileCh:
			handleProfileUpdate(ctx, database)
			idle = 0
		case <-time.After(wait):
		}
	}
}

// handleProfileUpdate runs the full profile + all-scores recompute. Called on
// every ProfileUpdate signal from the favorites task.
func handleProfileUpdate(ctx context.Context, database *db.DB) {
	slog.Info("[EMBED] profile update signal received")
	if err := database.RebuildUserProfile(ctx); err != nil {
		slog.Error("[EMBED] rebuild user_profile failed", "error", err)
		return
	}
	slog.Info("[EMBED] user_profile rebuilt, recomputing all scores")
	if err := database.RecomputeAllScores(ctx); err != nil {
		slog.Error("[EMBED] recompute all scores failed", "error", err)
		return
	}
	slog.Info("[EMBED] all scores recomputed")
}

// ensureRebuilt completes a requested rebuild. It runs when the vocabulary is
// empty or tag_vocabulary_meta.rebuild_pending is set, and clears the flag
// only after the vocabulary, the user profile and every score are rebuilt.
// Each step is safe to repeat, so a crash or error anywhere is retried on the
// next call:
//
//  1. set rebuild_pending (so a crash after step 3 is not mistaken for done);
//  2. with an empty vocabulary, clear all vectors and scores: they index dims
//     of a vocabulary that no longer exists;
//  3. rebuild the vocabulary if empty;
//  4. rebuild the user profile (an empty profile is a valid result);
//  5. recompute scores of every gallery that already has a vector.
func ensureRebuilt(ctx context.Context, database *db.DB) error {
	pending, err := database.RebuildPending(ctx)
	if err != nil {
		return err
	}
	empty, err := database.VocabularyIsEmpty(ctx)
	if err != nil {
		return err
	}
	if !pending && !empty {
		return nil
	}

	slog.Info("[EMBED] rebuild started", "pending", pending, "vocabulary_empty", empty)
	if !pending {
		if err := database.SetRebuildPending(ctx, true); err != nil {
			return err
		}
	}
	if empty {
		if err := database.ClearAllEmbeddings(ctx); err != nil {
			return err
		}
		added, deactivated, err := database.RebuildVocabulary(ctx)
		if err != nil {
			return err
		}
		slog.Info("[EMBED] vocabulary built", "added", added, "deactivated", deactivated)
	}
	if err := database.RebuildUserProfile(ctx); err != nil {
		return err
	}
	if err := database.RecomputeAllScores(ctx); err != nil {
		return err
	}
	if err := database.SetRebuildPending(ctx, false); err != nil {
		return err
	}
	slog.Info("[EMBED] rebuild complete")
	return nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
