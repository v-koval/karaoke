package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repository is the PostgreSQL-backed Store.
type Repository struct{ pool *pgxpool.Pool }

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

var _ Store = (*Repository)(nil)

func (r *Repository) UserByEmail(ctx context.Context, email string) (UserRecord, error) {
	var u UserRecord
	err := r.pool.QueryRow(ctx,
		`SELECT id::text, email, role::text, must_change_password, password_hash, active FROM users WHERE lower(email) = lower($1)`, email,
	).Scan(&u.ID, &u.Email, &u.Role, &u.MustChangePassword, &u.PasswordHash, &u.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserRecord{}, ErrNotFound
	}
	return u, err
}

func (r *Repository) CreateSession(ctx context.Context, userID string, tokenHash, csrfHash []byte, expiresAt time.Time) error {
	_, err := r.pool.Exec(ctx,
		`INSERT INTO sessions (user_id, token_hash, csrf_hash, expires_at) VALUES ($1::uuid, $2, $3, $4)`,
		userID, tokenHash, csrfHash, expiresAt)
	return err
}

func (r *Repository) SessionByTokenHash(ctx context.Context, tokenHash []byte) (SessionRecord, error) {
	var s SessionRecord
	err := r.pool.QueryRow(ctx, `
SELECT u.id::text, u.email, u.role::text, u.must_change_password, u.active, s.csrf_hash, s.expires_at
FROM sessions s JOIN users u ON u.id = s.user_id
WHERE s.token_hash = $1`, tokenHash,
	).Scan(&s.ID, &s.Email, &s.Role, &s.MustChangePassword, &s.Active, &s.CSRFHash, &s.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionRecord{}, ErrNotFound
	}
	return s, err
}

func (r *Repository) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

// CreateAdminIfNone inserts an active admin only if no active admin exists.
// An advisory transaction lock serializes concurrent startups.
func (r *Repository) CreateAdminIfNone(ctx context.Context, email, passwordHash string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('karaoke_bootstrap_admin'))`); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO users (email, password_hash, role, active)
SELECT $1, $2, 'admin', true
WHERE NOT EXISTS (SELECT 1 FROM users WHERE role = 'admin' AND active)`, email, passwordHash)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
