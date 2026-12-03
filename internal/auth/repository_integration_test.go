package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration tests run real SQL. They are skipped unless
// KARAOKE_TEST_DATABASE_URL points at a migrated PostgreSQL database.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("KARAOKE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("KARAOKE_TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	return pool
}

func uniqueEmail(t *testing.T, prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b) + "@authtest.example.com"
}

func insertUser(t *testing.T, pool *pgxpool.Pool, email, role string, active bool) string {
	t.Helper()
	hash, err := HashPassword("secret-password-1")
	if err != nil {
		t.Fatal(err)
	}
	var id string
	err = pool.QueryRow(context.Background(),
		`INSERT INTO users (email, password_hash, role, active) VALUES ($1,$2,$3::user_role,$4) RETURNING id::text`,
		email, hash, role, active).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1::uuid`, id) // sessions cascade
	})
	return id
}

func TestRepositorySQL(t *testing.T) {
	pool := testPool(t)
	repo := NewRepository(pool)
	ctx := context.Background()

	email := uniqueEmail(t, "repo")
	id := insertUser(t, pool, email, "editor", true)

	// case-insensitive lookup against lower(email) index
	u, err := repo.UserByEmail(ctx, email)
	if err != nil || u.ID != id || u.Role != "editor" || !u.Active || u.PasswordHash == "" {
		t.Fatalf("%+v %v", u, err)
	}
	if _, err := repo.UserByEmail(ctx, uniqueEmail(t, "missing")); err != ErrNotFound {
		t.Fatalf("missing user: %v", err)
	}

	tok, th, _ := NewToken()
	csrf, ch, _ := NewToken()
	exp := time.Now().Add(time.Hour)
	if err := repo.CreateSession(ctx, id, th, ch, exp); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateSession(ctx, id, th, ch, exp); err == nil {
		t.Fatal("duplicate token hash must be rejected")
	}

	// only hashes are stored
	var stored, storedCSRF []byte
	if err := pool.QueryRow(ctx, `SELECT token_hash, csrf_hash FROM sessions WHERE user_id=$1::uuid`, id).Scan(&stored, &storedCSRF); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, th) || !bytes.Equal(storedCSRF, ch) || bytes.Contains(stored, []byte(tok)) || bytes.Contains(storedCSRF, []byte(csrf)) {
		t.Fatal("stored values must be the hashes only")
	}

	s, err := repo.SessionByTokenHash(ctx, th)
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != id || s.Email != email || s.Role != "editor" || !s.Active || !bytes.Equal(s.CSRFHash, ch) || s.ExpiresAt.Sub(exp).Abs() > time.Second {
		t.Fatalf("%+v", s)
	}

	if _, err := pool.Exec(ctx, `UPDATE users SET active=false WHERE id=$1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if s, _ := repo.SessionByTokenHash(ctx, th); s.Active {
		t.Fatal("deactivation not reflected")
	}

	if err := repo.DeleteSession(ctx, th); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SessionByTokenHash(ctx, th); err != ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
	if _, err := repo.SessionByTokenHash(ctx, bytes.Repeat([]byte{1}, 32)); err != ErrNotFound {
		t.Fatalf("unknown: %v", err)
	}
}

func TestCreateAdminIfNoneSQL(t *testing.T) {
	pool := testPool(t)
	repo := NewRepository(pool)
	ctx := context.Background()

	var admins int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE role='admin' AND active`).Scan(&admins); err != nil {
		t.Fatal(err)
	}
	if admins == 0 {
		email := uniqueEmail(t, "boot")
		t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM users WHERE email=$1`, email) })
		created, err := repo.CreateAdminIfNone(ctx, email, "hash")
		if err != nil || !created {
			t.Fatalf("%v %v", created, err)
		}
		created, err = repo.CreateAdminIfNone(ctx, uniqueEmail(t, "boot2"), "hash")
		if err != nil || created {
			t.Fatalf("second call: %v %v", created, err)
		}
		return
	}
	created, err := repo.CreateAdminIfNone(ctx, uniqueEmail(t, "boot"), "hash")
	if err != nil || created {
		t.Fatalf("admin exists, expected no-op: %v %v", created, err)
	}
}

func TestServiceAgainstPostgres(t *testing.T) {
	pool := testPool(t)
	svc := NewService(NewRepository(pool), Options{TTL: time.Hour})
	ctx := context.Background()
	email := uniqueEmail(t, "svc")
	insertUser(t, pool, email, "editor", true)
	if _, err := pool.Exec(ctx, `UPDATE users SET must_change_password=true WHERE email=$1`, email); err != nil {
		t.Fatal(err)
	}

	res, err := svc.Login(ctx, LoginInput{Email: "  " + email + "  ", Password: "secret-password-1", Client: "10.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.User.MustChangePassword {
		t.Fatal("login did not observe the current password-change flag")
	}
	p, err := svc.Authenticate(ctx, res.SessionToken)
	if err != nil || p.User.Email != email || !svc.CheckCSRF(p, res.CSRFToken) || svc.CheckCSRF(p, res.SessionToken) {
		t.Fatalf("%+v %v", p, err)
	}
	if !p.User.MustChangePassword {
		t.Fatal("new session did not observe the current password-change flag")
	}
	if err := svc.Logout(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, res.SessionToken); err != ErrUnauthenticated {
		t.Fatalf("after logout: %v", err)
	}

	// expired rows are rejected and removed
	tok, th, _ := NewToken()
	_, ch, _ := NewToken()
	var uid string
	_ = pool.QueryRow(ctx, `SELECT id::text FROM users WHERE email=$1`, email).Scan(&uid)
	if err := NewRepository(pool).CreateSession(ctx, uid, th, ch, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, tok); err != ErrUnauthenticated {
		t.Fatalf("expired: %v", err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE user_id=$1::uuid`, uid).Scan(&n)
	if n != 0 {
		t.Fatalf("expired row not removed: %d", n)
	}
}
