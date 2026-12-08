package identity

import (
	"context"
	"log"
	"time"
)

const (
	challengeJanitorInterval = 5 * time.Minute
	// challengeCleanupLimit bounds each cleanup statement (spec §6.1).
	challengeCleanupLimit = 100
)

// RunChallengeJanitor removes every old challenge in bounded batches
// immediately and then every five minutes until ctx ends.
func RunChallengeJanitor(ctx context.Context, repo *Repository, logger *log.Logger) {
	runChallengeJanitor(ctx, repo, logger, challengeJanitorInterval)
}

func runChallengeJanitor(ctx context.Context, repo *Repository, logger *log.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := sweepAllChallenges(ctx, repo, time.Now()); err != nil && ctx.Err() == nil && logger != nil {
			logger.Printf("identity: challenge janitor: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepAllChallenges deletes old challenges one bounded batch at a time until
// a batch removes fewer rows than the batch size, checking cancellation
// between batches.
func sweepAllChallenges(ctx context.Context, repo *Repository, now time.Time) (int64, error) {
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		deleted, err := repo.SweepChallenges(ctx, now)
		total += deleted
		if err != nil || deleted < challengeCleanupLimit {
			return total, err
		}
	}
}
