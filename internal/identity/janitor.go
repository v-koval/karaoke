package identity

import (
	"context"
	"log"
	"time"
)

const challengeJanitorInterval = 5 * time.Minute

// RunChallengeJanitor sweeps immediately and then every five minutes until ctx ends.
func RunChallengeJanitor(ctx context.Context, repo *Repository, logger *log.Logger) {
	runChallengeJanitor(ctx, repo, logger, challengeJanitorInterval)
}

func runChallengeJanitor(ctx context.Context, repo *Repository, logger *log.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := repo.SweepChallenges(ctx, time.Now()); err != nil && ctx.Err() == nil && logger != nil {
			logger.Printf("identity: challenge janitor: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
