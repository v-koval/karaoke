package catalog

import (
	"context"
	"log"
	"time"
)

const traversalJanitorInterval = 5 * time.Minute

// RunTraversalJanitor immediately removes every expired traversal in bounded
// batches, then repeats every five minutes until the server context ends.
func RunTraversalJanitor(ctx context.Context, repo *Repository, logger *log.Logger) {
	runTraversalJanitor(ctx, repo, logger, traversalJanitorInterval)
}

func runTraversalJanitor(ctx context.Context, repo *Repository, logger *log.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := sweepAllTraversals(ctx, repo, time.Now()); err != nil && ctx.Err() == nil && logger != nil {
			logger.Printf("catalog: traversal janitor: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepAllTraversals deletes expired traversals one bounded batch at a time
// until a batch removes fewer rows than the batch size. Each batch is its own
// short statement, and cancellation is checked between batches.
func sweepAllTraversals(ctx context.Context, repo *Repository, now time.Time) (int64, error) {
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		deleted, err := repo.SweepTraversals(ctx, now)
		total += deleted
		if err != nil || deleted < traversalCleanupLimit {
			return total, err
		}
	}
}
