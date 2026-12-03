package identity

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testDatabaseURL == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}
	pool, err := pgxpool.New(context.Background(), testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	return pool
}

func createTestChallenge(t *testing.T, repo *Repository, c Challenge) Challenge {
	t.Helper()
	created, err := repo.CreateChallenge(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = repo.pool.Exec(context.Background(), `DELETE FROM registration_challenges WHERE id = $1::uuid`, created.ID)
	})
	return created
}

func TestChallengeRepositoryRoundTrip(t *testing.T) {
	pool := testPool(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	input := Challenge{
		ID:            "00000000-0000-4000-8000-000000000010",
		ChallengeHash: bytes.Repeat([]byte{1}, 32),
		Difficulty:    24,
		ExpiresAt:     now.Add(5 * time.Minute),
		CreatedAt:     now,
	}
	created := createTestChallenge(t, repo, input)
	if created.ID != input.ID || !bytes.Equal(created.ChallengeHash, input.ChallengeHash) ||
		created.Difficulty != input.Difficulty || !created.ExpiresAt.Equal(input.ExpiresAt) ||
		!created.CreatedAt.Equal(input.CreatedAt) || created.ConsumedAt != nil {
		t.Fatalf("created challenge mismatch: %+v", created)
	}
	got, err := repo.ChallengeByID(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != created.ID || !bytes.Equal(got.ChallengeHash, created.ChallengeHash) ||
		got.Difficulty != created.Difficulty || !got.ExpiresAt.Equal(created.ExpiresAt) ||
		!got.CreatedAt.Equal(created.CreatedAt) || got.ConsumedAt != nil || got.Challenge != "" {
		t.Fatalf("stored challenge mismatch: %+v", got)
	}
	if _, err := repo.ChallengeByID(ctx, "00000000-0000-4000-8000-000000000099"); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("missing challenge: %v", err)
	}
	consumedAt := now.Add(time.Minute)
	if err := repo.ConsumeChallenge(ctx, created.ID, created.ChallengeHash, created.Difficulty, consumedAt); err != nil {
		t.Fatal(err)
	}
	got, err = repo.ChallengeByID(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConsumedAt == nil || !got.ConsumedAt.Equal(consumedAt) {
		t.Fatalf("consumed_at=%v, want %v", got.ConsumedAt, consumedAt)
	}
}

func TestConsumeChallengeOnlyOnce(t *testing.T) {
	pool := testPool(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	c := createTestChallenge(t, repo, Challenge{
		ID:            "00000000-0000-4000-8000-000000000001",
		ChallengeHash: make([]byte, 32), Difficulty: 18,
		ExpiresAt: time.Now().Add(5 * time.Minute), CreatedAt: time.Now(),
	})
	var successes atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := repo.ConsumeChallenge(ctx, c.ID, c.ChallengeHash, c.Difficulty, time.Now()); err == nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("successful consumes=%d", successes.Load())
	}
}

func TestConsumeChallengeRejectsWithoutUpdating(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	tests := []struct {
		name       string
		id         string
		hash       byte
		difficulty int
		expiresAt  time.Time
		consume    func(*Repository, Challenge) error
	}{
		{
			name: "expired", id: "00000000-0000-4000-8000-000000000021", hash: 21, difficulty: 18,
			expiresAt: now.Add(-time.Second),
			consume: func(repo *Repository, c Challenge) error {
				return repo.ConsumeChallenge(context.Background(), c.ID, c.ChallengeHash, c.Difficulty, now)
			},
		},
		{
			name: "wrong hash", id: "00000000-0000-4000-8000-000000000022", hash: 22, difficulty: 18,
			expiresAt: now.Add(5 * time.Minute),
			consume: func(repo *Repository, c Challenge) error {
				return repo.ConsumeChallenge(context.Background(), c.ID, bytes.Repeat([]byte{99}, 32), c.Difficulty, now)
			},
		},
		{
			name: "wrong difficulty", id: "00000000-0000-4000-8000-000000000023", hash: 23, difficulty: 18,
			expiresAt: now.Add(5 * time.Minute),
			consume: func(repo *Repository, c Challenge) error {
				return repo.ConsumeChallenge(context.Background(), c.ID, c.ChallengeHash, 19, now)
			},
		},
		{
			name: "already consumed", id: "00000000-0000-4000-8000-000000000024", hash: 24, difficulty: 18,
			expiresAt: now.Add(5 * time.Minute),
			consume: func(repo *Repository, c Challenge) error {
				if err := repo.ConsumeChallenge(context.Background(), c.ID, c.ChallengeHash, c.Difficulty, now); err != nil {
					t.Fatal(err)
				}
				return repo.ConsumeChallenge(context.Background(), c.ID, c.ChallengeHash, c.Difficulty, now.Add(time.Second))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := NewRepository(testPool(t))
			c := createTestChallenge(t, repo, Challenge{
				ID: tt.id, ChallengeHash: bytes.Repeat([]byte{tt.hash}, 32), Difficulty: tt.difficulty,
				ExpiresAt: tt.expiresAt, CreatedAt: now.Add(-time.Minute),
			})
			if err := tt.consume(repo, c); !errors.Is(err, ErrInvalidChallenge) {
				t.Fatalf("consume: %v", err)
			}
			got, err := repo.ChallengeByID(context.Background(), c.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tt.name == "already consumed" {
				if got.ConsumedAt == nil || !got.ConsumedAt.Equal(now) {
					t.Fatalf("already-consumed row was updated: %v", got.ConsumedAt)
				}
			} else if got.ConsumedAt != nil {
				t.Fatalf("rejected consume updated row: %v", got.ConsumedAt)
			}
		})
	}
}
