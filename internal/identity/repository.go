package identity

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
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

var errAccountCreationConflict = errors.New("identity: account creation conflict")

// CreateParticipantSession inserts the participant and initial session in one
// transaction, so a session failure cannot leave a registered account behind.
func (r *Repository) CreateParticipantSession(ctx context.Context, email, passwordHash string, tokenHash, csrfHash []byte, expiresAt time.Time) (auth.User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return auth.User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var user auth.User
	err = tx.QueryRow(ctx, `
		INSERT INTO users(email,password_hash,role,active,must_change_password)
		VALUES($1,$2,'participant',true,false)
		RETURNING id::text,email,role::text,must_change_password`, email, passwordHash).
		Scan(&user.ID, &user.Email, &user.Role, &user.MustChangePassword)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_email_unique" {
		return auth.User{}, errAccountCreationConflict
	}
	if err != nil {
		return auth.User{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO sessions(user_id,token_hash,csrf_hash,expires_at)
		VALUES($1,$2,$3,$4)`, user.ID, tokenHash, csrfHash, expiresAt); err != nil {
		return auth.User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return auth.User{}, err
	}
	return user, nil
}

func (r *Repository) SweepChallenges(ctx context.Context, now time.Time) (int64, error) {
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM registration_challenges
		WHERE (consumed_at IS NOT NULL AND consumed_at < $1)
		   OR (consumed_at IS NULL AND expires_at < $2)`,
		now.Add(-24*time.Hour), now.Add(-time.Hour))
	return tag.RowsAffected(), err
}
