package catalog

import (
	"context"
	"log"
	"time"
)

const traversalJanitorInterval = 5 * time.Minute

// RunTraversalJanitor immediately removes one bounded batch, then repeats every
// five minutes until the server context ends.
func RunTraversalJanitor(ctx context.Context, repo *Repository, logger *log.Logger) {
	runTraversalJanitor(ctx, repo, logger, traversalJanitorInterval)
}

func runTraversalJanitor(ctx context.Context, repo *Repository, logger *log.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := repo.SweepTraversals(ctx, time.Now()); err != nil && ctx.Err() == nil && logger != nil {
			logger.Printf("catalog: traversal janitor: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
