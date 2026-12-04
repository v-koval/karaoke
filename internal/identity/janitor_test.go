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

func TestSweepChallengesRetention(t *testing.T) {
	repo := NewRepository(testPool(t))
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	active := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000101", ChallengeHash: bytes.Repeat([]byte{101}, 32),
		Difficulty: 18, ExpiresAt: now.Add(5 * time.Minute), CreatedAt: now,
	})
	recentlyExpired := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000102", ChallengeHash: bytes.Repeat([]byte{102}, 32),
		Difficulty: 18, ExpiresAt: now.Add(-30 * time.Minute), CreatedAt: now.Add(-time.Hour),
	})
	recentlyConsumed := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000103", ChallengeHash: bytes.Repeat([]byte{103}, 32),
		Difficulty: 18, ExpiresAt: now.Add(-2 * time.Hour), CreatedAt: now.Add(-24 * time.Hour),
	})
	if err := repo.ConsumeChallenge(ctx, recentlyConsumed.ID, recentlyConsumed.ChallengeHash, 18, now.Add(-23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	oldConsumed := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000104", ChallengeHash: bytes.Repeat([]byte{104}, 32),
		Difficulty: 18, ExpiresAt: now.Add(time.Hour), CreatedAt: now.Add(-26 * time.Hour),
	})
	if err := repo.ConsumeChallenge(ctx, oldConsumed.ID, oldConsumed.ChallengeHash, 18, now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	oldExpired := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000105", ChallengeHash: bytes.Repeat([]byte{105}, 32),
		Difficulty: 18, ExpiresAt: now.Add(-2 * time.Hour), CreatedAt: now.Add(-3 * time.Hour),
	})
	exactExpired := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000106", ChallengeHash: bytes.Repeat([]byte{106}, 32),
		Difficulty: 18, ExpiresAt: now.Add(-time.Hour), CreatedAt: now.Add(-2 * time.Hour),
	})
	beyondExpired := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000107", ChallengeHash: bytes.Repeat([]byte{107}, 32),
		Difficulty: 18, ExpiresAt: now.Add(-time.Hour - time.Microsecond), CreatedAt: now.Add(-2 * time.Hour),
	})
	exactConsumed := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000108", ChallengeHash: bytes.Repeat([]byte{108}, 32),
		Difficulty: 18, ExpiresAt: now.Add(time.Hour), CreatedAt: now.Add(-25 * time.Hour),
	})
	if err := repo.ConsumeChallenge(ctx, exactConsumed.ID, exactConsumed.ChallengeHash, 18, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	beyondConsumed := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000109", ChallengeHash: bytes.Repeat([]byte{109}, 32),
		Difficulty: 18, ExpiresAt: now.Add(time.Hour), CreatedAt: now.Add(-25 * time.Hour),
	})
	if err := repo.ConsumeChallenge(ctx, beyondConsumed.ID, beyondConsumed.ChallengeHash, 18, now.Add(-24*time.Hour-time.Microsecond)); err != nil {
		t.Fatal(err)
	}

	deleted, err := repo.SweepChallenges(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 4 {
		t.Fatalf("deleted=%d, want 4", deleted)
	}
	for _, id := range []string{active.ID, recentlyExpired.ID, recentlyConsumed.ID, exactExpired.ID, exactConsumed.ID} {
		if _, err := repo.ChallengeByID(ctx, id); err != nil {
			t.Fatalf("retained challenge %s: %v", id, err)
		}
	}
	for _, id := range []string{oldConsumed.ID, oldExpired.ID, beyondExpired.ID, beyondConsumed.ID} {
		if _, err := repo.ChallengeByID(ctx, id); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("old challenge %s was not deleted: %v", id, err)
		}
	}
}

func TestRunChallengeJanitorSweepsImmediatelyAndStops(t *testing.T) {
	repo := NewRepository(testPool(t))
	now := time.Now()
	old := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000111", ChallengeHash: bytes.Repeat([]byte{111}, 32),
		Difficulty: 18, ExpiresAt: now.Add(-2 * time.Hour), CreatedAt: now.Add(-3 * time.Hour),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunChallengeJanitor(ctx, repo, log.New(io.Discard, "", 0))
	}()
	waitForDeletedChallenge(t, repo, old.ID)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("janitor did not stop after context cancellation")
	}
}

func TestRunChallengeJanitorRepeats(t *testing.T) {
	repo := NewRepository(testPool(t))
	now := time.Now()
	immediate := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000112", ChallengeHash: bytes.Repeat([]byte{112}, 32),
		Difficulty: 18, ExpiresAt: now.Add(-2 * time.Hour), CreatedAt: now.Add(-3 * time.Hour),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runChallengeJanitor(ctx, repo, log.New(io.Discard, "", 0), 10*time.Millisecond)
	}()
	waitForDeletedChallenge(t, repo, immediate.ID)
	later := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000113", ChallengeHash: bytes.Repeat([]byte{113}, 32),
		Difficulty: 18, ExpiresAt: now.Add(-2 * time.Hour), CreatedAt: now.Add(-3 * time.Hour),
	})
	waitForDeletedChallenge(t, repo, later.ID)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("repeating janitor did not stop after context cancellation")
	}
}

func waitForDeletedChallenge(t *testing.T, repo *Repository, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, err := repo.ChallengeByID(context.Background(), id)
		if errors.Is(err, ErrInvalidChallenge) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("janitor did not delete old challenge")
}
