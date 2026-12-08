package auth

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRequireEditorRejectsAnonymous(t *testing.T) {
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("must not run") })
	r := httptest.NewRequest(http.MethodGet, "/v1/productions", nil)
	w := httptest.NewRecorder()
	RequireEditor(next).ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("got %d", w.Code)
	}
}

// ---- fakes ----

type fakeStore struct {
	mu       sync.Mutex
	users    map[string]UserRecord // by email
	sessions map[string]SessionRecord
	lookups  atomic.Int32
}

func newFakeStore() *fakeStore {
	return &fakeStore{users: map[string]UserRecord{}, sessions: map[string]SessionRecord{}}
}

var (
	hashOnce sync.Once
	testHash string
)

func sharedHash() string {
	hashOnce.Do(func() { testHash, _ = HashPassword("secret-password-1") })
	return testHash
}

func (f *fakeStore) addUser(email, role string, active bool) UserRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := UserRecord{User: User{ID: "id-" + email, Email: email, Role: role}, PasswordHash: sharedHash(), Active: active}
	f.users[email] = u
	return u
}

func (f *fakeStore) UserByEmail(_ context.Context, email string) (UserRecord, error) {
	f.lookups.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[email]
	if !ok {
		return UserRecord{}, ErrNotFound
	}
	return u, nil
}

func (f *fakeStore) CreateSession(_ context.Context, userID string, token, csrf []byte, exp time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == userID {
			f.sessions[string(token)] = SessionRecord{User: u.User, Active: u.Active, CSRFHash: csrf, ExpiresAt: exp}
			return nil
		}
	}
	return ErrNotFound
}

func (f *fakeStore) SessionByTokenHash(_ context.Context, h []byte) (SessionRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[string(h)]
	if !ok {
		return SessionRecord{}, ErrNotFound
	}
	if u, ok := f.users[s.Email]; ok {
		s.User = u.User
		s.Active = u.Active
	}
	return s, nil
}

func (f *fakeStore) DeleteSession(_ context.Context, h []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, string(h))
	return nil
}

func (f *fakeStore) CreateAdminIfNone(_ context.Context, email, hash string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.Role == "admin" && u.Active {
			return false, nil
		}
	}
	f.users[email] = UserRecord{User: User{ID: "id-" + email, Email: email, Role: "admin"}, PasswordHash: hash, Active: true}
	return true, nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestService(t *testing.T) (*Service, *fakeStore, *clock) {
	t.Helper()
	st := newFakeStore()
	c := &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	return NewService(st, Options{TTL: time.Hour, Now: c.now}), st, c
}

// ---- tokens ----

func TestNewTokenUniqueAndHashOnlyPersisted(t *testing.T) {
	a, ah, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := NewToken()
	if a == b {
		t.Fatal("tokens must be unique")
	}
	if len(a) != 43 { // 32 bytes raw url base64
		t.Fatalf("token length %d", len(a))
	}
	sum := sha256.Sum256([]byte(a))
	if string(ah) != string(sum[:]) {
		t.Fatal("hash must be sha256 of raw token")
	}

	svc, st, _ := newTestService(t)
	st.addUser("a@example.com", "editor", true)
	res, err := svc.Login(context.Background(), LoginInput{Email: "a@example.com", Password: "secret-password-1", Client: "1.1.1.1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionToken == res.CSRFToken {
		t.Fatal("session and csrf tokens must be independent")
	}
	if len(st.sessions) != 1 {
		t.Fatal("expected one session")
	}
	for k, s := range st.sessions {
		if k == res.SessionToken || string(s.CSRFHash) == res.CSRFToken {
			t.Fatal("raw token persisted")
		}
		if len(k) != 32 || len(s.CSRFHash) != 32 {
			t.Fatal("hashes must be 32 bytes")
		}
	}
}

// ---- service ----

func TestLoginErrorsAreIdentical(t *testing.T) {
	svc, st, _ := newTestService(t)
	st.addUser("inactive@example.com", "editor", false)
	st.addUser("ok@example.com", "editor", true)
	for _, in := range []LoginInput{
		{Email: "nobody@example.com", Password: "secret-password-1", Client: "c"},
		{Email: "ok@example.com", Password: "wrong", Client: "c"},
		{Email: "inactive@example.com", Password: "secret-password-1", Client: "c"},
	} {
		if _, err := svc.Login(context.Background(), in); err != ErrInvalidCredentials {
			t.Fatalf("%s: got %v", in.Email, err)
		}
	}
}

func TestAuthenticateExpiredAndInactive(t *testing.T) {
	svc, st, c := newTestService(t)
	st.addUser("a@example.com", "editor", true)
	res, _ := svc.Login(context.Background(), LoginInput{Email: "a@example.com", Password: "secret-password-1", Client: "c"})
	if _, err := svc.Authenticate(context.Background(), res.SessionToken); err != nil {
		t.Fatal(err)
	}
	u := st.users["a@example.com"]
	u.Active = false
	st.users["a@example.com"] = u
	if _, err := svc.Authenticate(context.Background(), res.SessionToken); err != ErrAccountDisabled {
		t.Fatalf("inactive: %v", err)
	}
	u.Active = true
	st.users["a@example.com"] = u
	c.t = c.t.Add(time.Hour + time.Second)
	if _, err := svc.Authenticate(context.Background(), res.SessionToken); err != ErrUnauthenticated {
		t.Fatalf("expired: %v", err)
	}
	if len(st.sessions) != 0 {
		t.Fatal("expired session should be deleted")
	}
	if _, err := svc.Authenticate(context.Background(), "garbage"); err != ErrUnauthenticated {
		t.Fatal("unknown token")
	}
}

func TestLoginNormalizesEmail(t *testing.T) {
	svc, st, _ := newTestService(t)
	st.addUser("a@example.com", "editor", true)
	if _, err := svc.Login(context.Background(), LoginInput{Email: "  A@Example.COM ", Password: "secret-password-1", Client: "c"}); err != nil {
		t.Fatal(err)
	}
}

func TestLoginRateLimit(t *testing.T) {
	svc, st, c := newTestService(t)
	st.addUser("a@example.com", "editor", true)
	bad := LoginInput{Email: "a@example.com", Password: "nope", Client: "9.9.9.9"}
	for i := 0; i < 5; i++ {
		if _, err := svc.Login(context.Background(), bad); err != ErrInvalidCredentials {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, err := svc.Login(context.Background(), bad); err != ErrRateLimited {
		t.Fatalf("6th: %v", err)
	}
	good := LoginInput{Email: "a@example.com", Password: "secret-password-1", Client: "9.9.9.9"}
	if _, err := svc.Login(context.Background(), good); err != ErrRateLimited {
		t.Fatalf("correct password while limited: %v", err)
	}
	good.Client = "8.8.8.8"
	if _, err := svc.Login(context.Background(), good); err != nil {
		t.Fatalf("other ip: %v", err)
	}
	c.t = c.t.Add(61 * time.Second)
	good.Client = "9.9.9.9"
	if _, err := svc.Login(context.Background(), good); err != nil {
		t.Fatalf("after window: %v", err)
	}
}

func TestLoginSuccessResetsLimiter(t *testing.T) {
	svc, st, _ := newTestService(t)
	st.addUser("a@example.com", "editor", true)
	bad := LoginInput{Email: "a@example.com", Password: "nope", Client: "c"}
	good := LoginInput{Email: "a@example.com", Password: "secret-password-1", Client: "c"}
	for round := 0; round < 3; round++ {
		for i := 0; i < 4; i++ {
			_, _ = svc.Login(context.Background(), bad)
		}
		if _, err := svc.Login(context.Background(), good); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
}

func TestLoginSuccessDoesNotClearIPFailures(t *testing.T) {
	svc, st, c := newTestService(t)
	st.addUser("attacker@example.com", "participant", true)
	own := LoginInput{Email: "attacker@example.com", Password: "secret-password-1", Client: "203.0.113.7"}
	// Spray other accounts until one attempt short of the per-IP limit.
	for i := 0; i < loginIPLimit-1; i++ {
		in := LoginInput{Email: fmt.Sprintf("victim-%d@example.com", i), Password: "guess", Client: own.Client}
		if _, err := svc.Login(context.Background(), in); err != ErrInvalidCredentials {
			t.Fatalf("spray %d: %v", i, err)
		}
	}
	// The attacker's own successful login must not wipe the IP failures.
	if _, err := svc.Login(context.Background(), own); err != nil {
		t.Fatalf("own login: %v", err)
	}
	// Only the success's own attempt was refunded: one failure remains in the
	// IP budget, after which every further failure is blocked.
	last := LoginInput{Email: "victim-last@example.com", Password: "guess", Client: own.Client}
	if _, err := svc.Login(context.Background(), last); err != ErrInvalidCredentials {
		t.Fatalf("final in-budget failure: %v", err)
	}
	in := LoginInput{Email: "victim-final@example.com", Password: "guess", Client: own.Client}
	if _, err := svc.Login(context.Background(), in); err != ErrRateLimited {
		t.Fatalf("IP limit after own successful login: %v, want rate limited", err)
	}
	if retry := svc.loginRetryAfter(own.Client, in.Email); retry <= 0 {
		t.Fatalf("Retry-After=%v, want positive", retry)
	}
	c.t = c.t.Add(61 * time.Second)
	if _, err := svc.Login(context.Background(), in); err != ErrInvalidCredentials {
		t.Fatalf("after window: %v", err)
	}
}

func TestLoginIPLimitToleratesSuccessfulLoginsBehindNAT(t *testing.T) {
	svc, st, _ := newTestService(t)
	// Guests behind one venue NAT share an address. Successful logins refund
	// their own attempt, so many guests can sign in within one window.
	for i := 0; i < loginIPLimit*2; i++ {
		email := fmt.Sprintf("guest-%d@example.com", i)
		st.addUser(email, "participant", true)
		if _, err := svc.Login(context.Background(), LoginInput{Email: email, Password: "secret-password-1", Client: "198.51.100.1"}); err != nil {
			t.Fatalf("guest %d: %v", i, err)
		}
	}
}

func TestLimiterBoundsMemory(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newLimiter(5, time.Minute, 100, func() time.Time { return now })
	for i := 0; i < 1000; i++ {
		l.Reserve("key-" + time.Duration(i).String())
	}
	if n := l.size(); n > 100 {
		t.Fatalf("limiter grew to %d", n)
	}
	now = now.Add(2 * time.Minute)
	l.Reserve("fresh")
	if n := l.size(); n != 1 {
		t.Fatalf("stale keys not swept: %d", n)
	}
}

// ---- bootstrap ----

func TestBootstrapAdmin(t *testing.T) {
	ctx := context.Background()
	t.Run("neither set is no-op", func(t *testing.T) {
		svc, st, _ := newTestService(t)
		created, err := svc.BootstrapAdmin(ctx, "", "")
		if err != nil || created || len(st.users) != 0 {
			t.Fatalf("%v %v %d", created, err, len(st.users))
		}
	})
	t.Run("partial config fails", func(t *testing.T) {
		svc, st, _ := newTestService(t)
		if _, err := svc.BootstrapAdmin(ctx, "a@example.com", ""); err == nil {
			t.Fatal("expected error")
		}
		if _, err := svc.BootstrapAdmin(ctx, "", "long-enough-password"); err == nil {
			t.Fatal("expected error")
		}
		if len(st.users) != 0 {
			t.Fatal("user created on partial config")
		}
	})
	t.Run("invalid email or short password fails", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		if _, err := svc.BootstrapAdmin(ctx, "not-an-email", "long-enough-password"); err == nil {
			t.Fatal("bad email accepted")
		}
		if _, err := svc.BootstrapAdmin(ctx, "a@example.com", "short"); err == nil {
			t.Fatal("short password accepted")
		}
	})
	t.Run("first creation normalizes and hashes", func(t *testing.T) {
		svc, st, _ := newTestService(t)
		created, err := svc.BootstrapAdmin(ctx, "  Admin@Example.com ", "long-enough-password")
		if err != nil || !created {
			t.Fatalf("%v %v", created, err)
		}
		u, ok := st.users["admin@example.com"]
		if !ok || u.Role != "admin" || !u.Active {
			t.Fatalf("bad user %+v", u)
		}
		if u.PasswordHash == "long-enough-password" || !VerifyPassword(u.PasswordHash, "long-enough-password") {
			t.Fatal("password not hashed correctly")
		}
	})
	t.Run("existing admin untouched", func(t *testing.T) {
		svc, st, _ := newTestService(t)
		existing := st.addUser("root@example.com", "admin", true)
		created, err := svc.BootstrapAdmin(ctx, "other@example.com", "long-enough-password")
		if err != nil || created {
			t.Fatalf("%v %v", created, err)
		}
		if len(st.users) != 1 || st.users["root@example.com"].PasswordHash != existing.PasswordHash {
			t.Fatal("existing admin modified or new admin added")
		}
	})
}
