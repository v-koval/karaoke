package identity

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

func (r *Repository) CreateChallenge(ctx context.Context, c Challenge) (Challenge, error) {
	var stored Challenge
	err := r.pool.QueryRow(ctx, `
		INSERT INTO registration_challenges (id, challenge_hash, difficulty, expires_at, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5)
		RETURNING id::text, challenge_hash, difficulty, expires_at, consumed_at, created_at`,
		c.ID, c.ChallengeHash, c.Difficulty, c.ExpiresAt, c.CreatedAt).
		Scan(&stored.ID, &stored.ChallengeHash, &stored.Difficulty, &stored.ExpiresAt, &stored.ConsumedAt, &stored.CreatedAt)
	if err != nil {
		return Challenge{}, err
	}
	stored.Challenge = c.Challenge
	return stored, nil
}

func validChallengeID(id string) bool {
	var parsed pgtype.UUID
	return parsed.Scan(id) == nil
}

func (r *Repository) ChallengeByID(ctx context.Context, id string) (Challenge, error) {
	if !validChallengeID(id) {
		return Challenge{}, ErrInvalidChallenge
	}
	var c Challenge
	err := r.pool.QueryRow(ctx, `
		SELECT id::text, challenge_hash, difficulty, expires_at, consumed_at, created_at
		FROM registration_challenges
		WHERE id = $1::uuid`, id).
		Scan(&c.ID, &c.ChallengeHash, &c.Difficulty, &c.ExpiresAt, &c.ConsumedAt, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Challenge{}, ErrInvalidChallenge
	}
	return c, err
}

func (r *Repository) ConsumeChallenge(ctx context.Context, id string, challengeHash []byte, difficulty int, now time.Time) error {
	if !validChallengeID(id) {
		return ErrInvalidChallenge
	}
	var consumedAt time.Time
	err := r.pool.QueryRow(ctx, `
		UPDATE registration_challenges
		SET consumed_at = $4
		WHERE id = $1::uuid
		  AND challenge_hash = $2
		  AND difficulty = $3
		  AND consumed_at IS NULL
		  AND expires_at > $4
		RETURNING consumed_at`, id, challengeHash, difficulty, now).Scan(&consumedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidChallenge
	}
	return err
}

func (r *Repository) SweepChallenges(ctx context.Context, now time.Time) (int64, error) {
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM registration_challenges
		WHERE (consumed_at IS NOT NULL AND consumed_at < $1)
		   OR (consumed_at IS NULL AND expires_at < $2)`,
		now.Add(-24*time.Hour), now.Add(-time.Hour))
	return tag.RowsAffected(), err
}
