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

// CreateParticipant inserts an admin-created participant: active, with a
// temporary password that must be changed at first login, and no session.
func (r *Repository) CreateParticipant(ctx context.Context, email, passwordHash string) (ParticipantAccount, error) {
	var account ParticipantAccount
	err := r.pool.QueryRow(ctx, `
		INSERT INTO users(email,password_hash,role,active,must_change_password)
		VALUES($1,$2,'participant',true,true)
		RETURNING id::text,email,active,must_change_password,created_at`, email, passwordHash).
		Scan(&account.ID, &account.Email, &account.Active, &account.MustChangePassword, &account.CreatedAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_email_unique" {
		return ParticipantAccount{}, errAccountCreationConflict
	}
	return account, err
}

func (r *Repository) ListParticipants(ctx context.Context) ([]ParticipantAccount, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id::text, email, active, must_change_password, created_at
		FROM users
		WHERE role = 'participant'
		ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	accounts := make([]ParticipantAccount, 0)
	for rows.Next() {
		var account ParticipantAccount
		if err := rows.Scan(&account.ID, &account.Email, &account.Active, &account.MustChangePassword, &account.CreatedAt); err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return accounts, nil
}

// beginParticipantMutation locks one participant for an admin account/session
// mutation. Missing accounts and non-participant roles are indistinguishable.
func (r *Repository) beginParticipantMutation(ctx context.Context, id string, requireActive bool) (pgx.Tx, auth.UserRecord, error) {
	return r.beginAccountMutation(ctx, id, requireActive, true)
}

// beginAccountMutation locks one account for a mutation while retaining the
// caller's role restriction. Password rotation uses participantOnly=false;
// participant administration keeps participantOnly=true.
func (r *Repository) beginAccountMutation(ctx context.Context, id string, requireActive, participantOnly bool) (pgx.Tx, auth.UserRecord, error) {
	if !validChallengeID(id) {
		return nil, auth.UserRecord{}, ErrNotFound
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, auth.UserRecord{}, err
	}
	var user auth.UserRecord
	err = tx.QueryRow(ctx, `
		SELECT id::text, email, role::text, must_change_password, password_hash, active
		FROM users
		WHERE id = $1::uuid AND (NOT $2 OR active) AND (NOT $3 OR role = 'participant')
		FOR UPDATE`, id, requireActive, participantOnly).
		Scan(&user.ID, &user.Email, &user.Role, &user.MustChangePassword, &user.PasswordHash, &user.Active)
	if err != nil {
		_ = tx.Rollback(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, auth.UserRecord{}, ErrNotFound
		}
		return nil, auth.UserRecord{}, err
	}
	return tx, user, nil
}

func (r *Repository) SetParticipantActiveAndRevoke(ctx context.Context, id string, active bool) error {
	tx, _, err := r.beginParticipantMutation(ctx, id, false)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE users SET active = $2 WHERE id = $1::uuid`, id, active); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1::uuid`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Repository) ResetParticipantAndRevoke(ctx context.Context, id, passwordHash string) error {
	tx, _, err := r.beginParticipantMutation(ctx, id, false)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		UPDATE users SET password_hash = $2, must_change_password = true
		WHERE id = $1::uuid`, id, passwordHash); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1::uuid`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Repository) RotatePasswordAndSession(ctx context.Context, id, passwordHash, expectedPasswordHash string, expectedMustChangePassword bool, tokenHash, csrfHash []byte, expiresAt time.Time) (auth.User, error) {
	tx, stored, err := r.beginAccountMutation(ctx, id, true, false)
	if err != nil {
		return auth.User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The verified snapshot must still match under the row lock. An admin reset
	// may have changed only the forced-change flag, even for the same password.
	if stored.PasswordHash != expectedPasswordHash || stored.MustChangePassword != expectedMustChangePassword {
		return auth.User{}, auth.ErrInvalidCredentials
	}
	if _, err := tx.Exec(ctx, `
		UPDATE users SET password_hash = $2, must_change_password = false
		WHERE id = $1::uuid`, id, passwordHash); err != nil {
		return auth.User{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1::uuid`, id); err != nil {
		return auth.User{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO sessions(user_id, token_hash, csrf_hash, expires_at)
		VALUES($1::uuid, $2, $3, $4)`, id, tokenHash, csrfHash, expiresAt); err != nil {
		return auth.User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return auth.User{}, err
	}
	stored.MustChangePassword = false
	return stored.User, nil
}

func (r *Repository) activeAccountByID(ctx context.Context, id string) (auth.UserRecord, error) {
	if !validChallengeID(id) {
		return auth.UserRecord{}, ErrNotFound
	}
	var user auth.UserRecord
	err := r.pool.QueryRow(ctx, `
		SELECT id::text, email, role::text, must_change_password, password_hash, active
		FROM users WHERE id = $1::uuid`, id).
		Scan(&user.ID, &user.Email, &user.Role, &user.MustChangePassword, &user.PasswordHash, &user.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.UserRecord{}, ErrNotFound
	}
	return user, err
}

// SweepChallenges deletes one bounded batch of at most challengeCleanupLimit
// challenges that were consumed over 24 hours ago or expired unconsumed over
// an hour ago. It never touches accounts, favorites or history.
func (r *Repository) SweepChallenges(ctx context.Context, now time.Time) (int64, error) {
	tag, err := r.pool.Exec(ctx, `
		WITH old AS (
			SELECT id FROM registration_challenges
			WHERE (consumed_at IS NOT NULL AND consumed_at < $1)
			   OR (consumed_at IS NULL AND expires_at < $2)
			LIMIT $3
		)
		DELETE FROM registration_challenges c USING old WHERE c.id = old.id`,
		now.Add(-24*time.Hour), now.Add(-time.Hour), challengeCleanupLimit)
	return tag.RowsAffected(), err
}
