package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"sync"
	"time"
)

const (
	RoleAdmin       = "admin"
	RoleEditor      = "editor"
	RoleParticipant = "participant"

	loginFailureLimit = 5
	loginWindow       = time.Minute
	limiterMaxKeys    = 10000
)

var (
	ErrNotFound           = errors.New("auth: not found")
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrUnauthenticated    = errors.New("auth: unauthenticated")
	ErrAccountDisabled    = errors.New("auth: account disabled")
	ErrRateLimited        = errors.New("auth: rate limited")
)

// User is the authenticated identity placed in request contexts.
type User struct {
	ID                 string `json:"id"`
	Email              string `json:"email"`
	Role               string `json:"role"`
	MustChangePassword bool   `json:"must_change_password"`
}

type UserRecord struct {
	User
	PasswordHash string
	Active       bool
}

type SessionRecord struct {
	User
	Active    bool
	CSRFHash  []byte
	ExpiresAt time.Time
}

// Store is the persistence boundary used by Service.
type Store interface {
	UserByEmail(ctx context.Context, email string) (UserRecord, error)
	CreateSession(ctx context.Context, userID string, tokenHash, csrfHash []byte, expiresAt time.Time) error
	SessionByTokenHash(ctx context.Context, tokenHash []byte) (SessionRecord, error)
	DeleteSession(ctx context.Context, tokenHash []byte) error
	// CreateAdminIfNone atomically inserts an active admin only when none exists.
	CreateAdminIfNone(ctx context.Context, email, passwordHash string) (bool, error)
}

type Options struct {
	TTL time.Duration
	Now func() time.Time
}

type Service struct {
	store   Store
	ttl     time.Duration
	now     func() time.Time
	limiter *limiter

	dummyMu   sync.Mutex
	dummyHash string
}

func NewService(store Store, opts Options) *Service {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &Service{store: store, ttl: ttl, now: now, limiter: newLimiter(loginFailureLimit, loginWindow, limiterMaxKeys, now)}
}

// TTL returns the session lifetime.
func (s *Service) TTL() time.Duration { return s.ttl }

// NormalizeEmail trims and lower-cases an email address.
func NormalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

// NewToken returns a random 32-byte token (raw URL base64) and its SHA-256 hash.
func NewToken() (raw string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", nil, fmt.Errorf("generate token: %w", err)
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, HashToken(raw), nil
}

// HashToken returns the SHA-256 of a raw token value.
func HashToken(raw string) []byte {
	h := sha256.Sum256([]byte(raw))
	return h[:]
}

type LoginInput struct {
	Email    string
	Password string
	Client   string // caller identity for rate limiting, e.g. the remote IP
}

type LoginResult struct {
	User         User
	SessionToken string
	CSRFToken    string
	ExpiresAt    time.Time
}

func limiterKey(client, email string) string {
	h := sha256.Sum256([]byte(client + "\x00" + email))
	return string(h[:])
}

func (s *Service) Login(ctx context.Context, in LoginInput) (LoginResult, error) {
	email := NormalizeEmail(in.Email)
	key := limiterKey(in.Client, email)
	// Reserve before any store or Argon2 work so concurrent attempts count.
	// The reservation stays consumed as a failure unless login succeeds.
	if !s.limiter.Reserve(key) {
		return LoginResult{}, ErrRateLimited
	}
	u, err := s.store.UserByEmail(ctx, email)
	switch {
	case errors.Is(err, ErrNotFound):
		// Spend comparable time so unknown accounts are not distinguishable.
		dummy, derr := s.dummy(ctx)
		if derr != nil {
			return LoginResult{}, derr
		}
		if _, verr := VerifyPasswordContext(ctx, dummy, in.Password); verr != nil {
			return LoginResult{}, verr
		}
		return LoginResult{}, ErrInvalidCredentials
	case err != nil:
		return LoginResult{}, err
	}
	ok, err := VerifyPasswordContext(ctx, u.PasswordHash, in.Password)
	if err != nil {
		return LoginResult{}, err
	}
	if !ok || !u.Active {
		return LoginResult{}, ErrInvalidCredentials
	}
	token, tokenHash, err := NewToken()
	if err != nil {
		return LoginResult{}, err
	}
	csrf, csrfHash, err := NewToken()
	if err != nil {
		return LoginResult{}, err
	}
	exp := s.now().Add(s.ttl)
	if err := s.store.CreateSession(ctx, u.ID, tokenHash, csrfHash, exp); err != nil {
		return LoginResult{}, err
	}
	s.limiter.Reset(key)
	return LoginResult{User: u.User, SessionToken: token, CSRFToken: csrf, ExpiresAt: exp}, nil
}

func (s *Service) dummy(ctx context.Context) (string, error) {
	s.dummyMu.Lock()
	defer s.dummyMu.Unlock()
	if s.dummyHash == "" {
		h, err := HashPasswordContext(ctx, "dummy-password-for-timing")
		if err != nil {
			return "", err
		}
		s.dummyHash = h
	}
	return s.dummyHash, nil
}

// Principal is a validated session.
type Principal struct {
	User      User
	TokenHash []byte
	csrfHash  []byte
}

// Authenticate resolves a raw session token. Expired sessions are removed.
func (s *Service) Authenticate(ctx context.Context, rawToken string) (Principal, error) {
	if rawToken == "" {
		return Principal{}, ErrUnauthenticated
	}
	th := HashToken(rawToken)
	rec, err := s.store.SessionByTokenHash(ctx, th)
	if errors.Is(err, ErrNotFound) {
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, err
	}
	if !rec.ExpiresAt.After(s.now()) {
		_ = s.store.DeleteSession(ctx, th)
		return Principal{}, ErrUnauthenticated
	}
	if !rec.Active {
		return Principal{}, ErrAccountDisabled
	}
	return Principal{User: rec.User, TokenHash: th, csrfHash: rec.CSRFHash}, nil
}

// CheckCSRF compares the hash of token with the session's stored csrf hash.
func (s *Service) CheckCSRF(p Principal, token string) bool {
	if token == "" || len(p.csrfHash) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare(HashToken(token), p.csrfHash) == 1
}

func (s *Service) Logout(ctx context.Context, p Principal) error {
	return s.store.DeleteSession(ctx, p.TokenHash)
}

// BootstrapAdmin creates the first admin from startup configuration. Both
// values empty is a no-op; only one set is an error. An existing active admin
// is never modified.
func (s *Service) BootstrapAdmin(ctx context.Context, email, password string) (bool, error) {
	email = NormalizeEmail(email)
	if email == "" && password == "" {
		return false, nil
	}
	if email == "" || password == "" {
		return false, errors.New("ADMIN_EMAIL and ADMIN_PASSWORD must be set together")
	}
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email {
		return false, errors.New("ADMIN_EMAIL is not a valid email address")
	}
	if err := ValidateNewPassword(password); err != nil {
		return false, err
	}
	hash, err := HashPasswordContext(ctx, password)
	if err != nil {
		return false, err
	}
	return s.store.CreateAdminIfNone(ctx, email, hash)
}

// ---- login rate limiter ----

type limiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	maxKeys int
	now     func() time.Time
	fails   map[string][]time.Time
	sweepAt time.Time
}

func newLimiter(max int, window time.Duration, maxKeys int, now func() time.Time) *limiter {
	return &limiter{max: max, window: window, maxKeys: maxKeys, now: now, fails: map[string][]time.Time{}}
}

func (l *limiter) prune(key string, now time.Time) []time.Time {
	ts := l.fails[key]
	cut := now.Add(-l.window)
	i := 0
	for i < len(ts) && !ts[i].After(cut) {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(l.fails, key)
		return nil
	}
	l.fails[key] = ts
	return ts
}

func (l *limiter) sweep(now time.Time) {
	for k := range l.fails {
		l.prune(k, now)
	}
	l.sweepAt = now.Add(l.window)
}

// Reserve atomically claims one attempt for key. It returns false when the key
// already holds max attempts (finished or in flight) in the rolling window.
// Every reservation counts as a failure until Reset is called on success.
func (l *limiter) Reserve(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if !now.Before(l.sweepAt) {
		l.sweep(now)
	}
	ts := l.prune(key, now)
	if len(ts) >= l.max {
		return false
	}
	if len(ts) == 0 && len(l.fails) >= l.maxKeys {
		l.sweep(now)
		for k := range l.fails { // still full: evict an arbitrary entry
			if len(l.fails) < l.maxKeys {
				break
			}
			delete(l.fails, k)
		}
	}
	l.fails[key] = append(ts, now)
	return true
}

func (l *limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}

func (l *limiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.fails)
}
