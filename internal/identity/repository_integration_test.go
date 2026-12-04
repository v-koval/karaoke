package identity

import (
	"bytes"
	"context"
	"errors"
	"sync"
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
		Challenge:     "000102030405060708090a0b0c0d0e0f",
		ChallengeHash: bytes.Repeat([]byte{1}, 32),
		Difficulty:    24,
		ExpiresAt:     now.Add(5 * time.Minute),
		CreatedAt:     now,
	}
	created := createTestChallenge(t, repo, input)
	if created.ID != input.ID || created.Challenge != input.Challenge ||
		!bytes.Equal(created.ChallengeHash, input.ChallengeHash) ||
		created.Difficulty != input.Difficulty || !created.ExpiresAt.Equal(input.ExpiresAt) ||
		!created.CreatedAt.Equal(input.CreatedAt) || created.ConsumedAt != nil {
		t.Fatal("created challenge metadata mismatch or plaintext was not returned")
	}
	got, err := repo.ChallengeByID(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != created.ID || !bytes.Equal(got.ChallengeHash, created.ChallengeHash) ||
		got.Difficulty != created.Difficulty || !got.ExpiresAt.Equal(created.ExpiresAt) ||
		!got.CreatedAt.Equal(created.CreatedAt) || got.ConsumedAt != nil || got.Challenge != "" {
		t.Fatal("stored challenge mismatch or plaintext was persisted")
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

func TestChallengeRepositoryRejectsMalformedID(t *testing.T) {
	repo := NewRepository(testPool(t))
	ctx := context.Background()
	now := time.Now()
	c := createTestChallenge(t, repo, Challenge{
		ID: "00000000-0000-4000-8000-000000000011", ChallengeHash: bytes.Repeat([]byte{11}, 32),
		Difficulty: 18, ExpiresAt: now.Add(5 * time.Minute), CreatedAt: now,
	})
	if _, err := repo.ChallengeByID(ctx, "not-a-uuid"); !errors.Is(err, ErrInvalidChallenge) {
		t.Errorf("malformed lookup: %v", err)
	}
	if err := repo.ConsumeChallenge(ctx, "not-a-uuid", c.ChallengeHash, c.Difficulty, now); !errors.Is(err, ErrInvalidChallenge) {
		t.Errorf("malformed consume: %v", err)
	}
	got, err := repo.ChallengeByID(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConsumedAt != nil {
		t.Fatal("malformed consume updated the stored challenge")
	}
}

func TestConsumeChallengeOnlyOnce(t *testing.T) {
	pool := testPool(t)
	repo := NewRepository(pool)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	c := createTestChallenge(t, repo, Challenge{
		ID:            "00000000-0000-4000-8000-000000000001",
		ChallengeHash: make([]byte, 32), Difficulty: 18,
		ExpiresAt: now.Add(5 * time.Minute), CreatedAt: now,
	})
	start := make(chan struct{})
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- repo.ConsumeChallenge(ctx, c.ID, c.ChallengeHash, c.Difficulty, now)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	var successes, invalid int
	for err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrInvalidChallenge):
			invalid++
		default:
			t.Errorf("unexpected consumer error: %v", err)
		}
	}
	if successes != 1 || invalid != 7 {
		t.Fatalf("successful consumes=%d, invalid consumes=%d", successes, invalid)
	}
	got, err := repo.ChallengeByID(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConsumedAt == nil || !got.ConsumedAt.Equal(now) {
		t.Fatal("winning consume did not persist consumed_at")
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
