package identity

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"testing"
	"time"
)

func insertOldChallenges(t *testing.T, repo *Repository, n int) {
	t.Helper()
	// Half are long expired and never consumed, half were consumed long ago.
	if _, err := repo.pool.Exec(context.Background(), `
		INSERT INTO registration_challenges(id,challenge_hash,difficulty,expires_at,consumed_at,created_at)
		SELECT gen_random_uuid(), sha256(convert_to(gen_random_uuid()::text, 'UTF8')), 18,
		       now() - interval '3 hours',
		       CASE WHEN g % 2 = 0 THEN now() - interval '2 days' END,
		       now() - interval '3 days'
		FROM generate_series(1, $1::int) g`, n); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = repo.pool.Exec(context.Background(), `DELETE FROM registration_challenges WHERE created_at < now() - interval '2 days'`)
	})
}

func countOldChallenges(t *testing.T, repo *Repository) int {
	t.Helper()
	var n int
	if err := repo.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM registration_challenges WHERE created_at < now() - interval '2 days'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSweepChallengesIsBoundedAndBatched(t *testing.T) {
	repo := NewRepository(testPool(t))
	ctx := context.Background()
	now := time.Now().UTC()
	active := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000121", ChallengeHash: bytes.Repeat([]byte{121}, 32),
		Difficulty: 18, ExpiresAt: now.Add(5 * time.Minute), CreatedAt: now,
	})
	old := challengeCleanupLimit*2 + challengeCleanupLimit/2
	insertOldChallenges(t, repo, old)

	deleted, err := repo.SweepChallenges(ctx, now)
	if err != nil || deleted != challengeCleanupLimit {
		t.Fatalf("one sweep deleted=%d err=%v, want bounded batch of %d", deleted, err, challengeCleanupLimit)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sweepAllChallenges(cancelled, repo, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled sweep err=%v, want context.Canceled", err)
	}
	deleted, err = sweepAllChallenges(ctx, repo, now)
	if err != nil || deleted != int64(old-challengeCleanupLimit) {
		t.Fatalf("drain deleted=%d err=%v, want %d", deleted, err, old-challengeCleanupLimit)
	}
	if got := countOldChallenges(t, repo); got != 0 {
		t.Fatalf("old challenges left=%d", got)
	}
	if _, err := repo.ChallengeByID(ctx, active.ID); err != nil {
		t.Fatalf("active challenge removed: %v", err)
	}
}

func TestRunChallengeJanitorDrainsAllBatches(t *testing.T) {
	repo := NewRepository(testPool(t))
	insertOldChallenges(t, repo, challengeCleanupLimit*3)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		// A tick far in the future proves the first pass drains every batch.
		runChallengeJanitor(ctx, repo, log.New(io.Discard, "", 0), time.Hour)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for countOldChallenges(t, repo) != 0 {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("janitor left %d old challenges after its first pass", countOldChallenges(t, repo))
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("janitor did not stop after context cancellation")
	}
}
