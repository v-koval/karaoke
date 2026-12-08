package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRateLimiterRetryAndReset(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewRateLimiter(2, time.Minute, 10, func() time.Time { return now })
	key := RateLimitKey("192.0.2.1", "person@example.com")
	if !l.Reserve(key) || !l.Reserve(key) {
		t.Fatal("first two attempts must pass")
	}
	if l.Reserve(key) {
		t.Fatal("third concurrent attempt must fail")
	}
	if got := l.RetryAfter(key); got != time.Minute {
		t.Fatalf("retry=%s", got)
	}
	now = now.Add(30 * time.Second)
	if got := l.RetryAfter(key); got != 30*time.Second {
		t.Fatalf("retry=%s", got)
	}
	l.Reset(key)
	if !l.Reserve(key) {
		t.Fatal("successful workflow resets its key")
	}
}

func TestRateLimiterReleaseRefundsOneReservation(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewRateLimiter(3, time.Minute, 10, func() time.Time { return now })
	for i := 0; i < 3; i++ {
		if !l.Reserve("key") {
			t.Fatalf("reservation %d failed", i)
		}
	}
	l.Release("key")
	if !l.Reserve("key") {
		t.Fatal("release must refund exactly one attempt")
	}
	if l.Reserve("key") {
		t.Fatal("release must not refund the other attempts")
	}
	l.Release("missing") // no-op on an unknown key
	if got := l.size(); got != 1 {
		t.Fatalf("release of unknown key created state: size=%d", got)
	}
	for i := 0; i < 5; i++ {
		l.Release("key")
	}
	if got := l.size(); got != 0 {
		t.Fatalf("fully released key kept state: size=%d", got)
	}
}

func TestRateLimiterConcurrentReservation(t *testing.T) {
	l := NewRateLimiter(5, time.Minute, 10, time.Now)
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Reserve("same") {
				admitted.Add(1)
			}
		}()
	}
	wg.Wait()
	if admitted.Load() != 5 {
		t.Fatalf("admitted=%d", admitted.Load())
	}
}

func TestRateLimiterRetryRoundsUpAndExpires(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewRateLimiter(1, time.Minute, 10, func() time.Time { return now })
	if !l.Reserve("key") {
		t.Fatal("reservation failed")
	}
	now = now.Add(59*time.Second + 100*time.Millisecond)
	if got := l.RetryAfter("key"); got != time.Second {
		t.Fatalf("subsecond retry=%s", got)
	}
	now = now.Add(time.Second)
	if got := l.RetryAfter("key"); got != 0 {
		t.Fatalf("expired retry=%s", got)
	}
}

func TestRateLimiterRetrySubsecondBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remaining time.Duration
		want      time.Duration
	}{
		{"one nanosecond", time.Nanosecond, time.Second},
		{"below one second", time.Second - time.Nanosecond, time.Second},
		{"exactly one second", time.Second, time.Second},
		{"above one second", time.Second + time.Nanosecond, 2 * time.Second},
		{"fractional second", 1500 * time.Millisecond, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1000, 0)
			l := NewRateLimiter(1, time.Minute, 10, func() time.Time { return now })
			if !l.Reserve("key") {
				t.Fatal("reservation failed")
			}
			now = now.Add(time.Minute - tc.remaining)
			if got := l.RetryAfter("key"); got != tc.want {
				t.Fatalf("remaining=%s retry=%s want=%s", tc.remaining, got, tc.want)
			}
		})
	}
}

func TestRateLimiterRetryAfterSaturatesAtMaxDuration(t *testing.T) {
	const maxDuration = time.Duration(1<<63 - 1)
	now := time.Unix(1000, 0)
	l := NewRateLimiter(1, maxDuration, 10, func() time.Time { return now })
	if !l.Reserve("key") {
		t.Fatal("reservation failed")
	}
	if got := l.RetryAfter("key"); got != maxDuration {
		t.Fatalf("retry=%s want saturation at %s", got, maxDuration)
	}
}

func TestRateLimiterBoundsKeys(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewRateLimiter(5, time.Minute, 10, func() time.Time { return now })
	for i := 0; i < 100; i++ {
		if !l.Reserve(RateLimitKey(time.Duration(i).String())) {
			t.Fatal("new keys must be admitted")
		}
	}
	if got := l.size(); got > 10 {
		t.Fatalf("limiter grew to %d keys", got)
	}
	now = now.Add(2 * time.Minute)
	if !l.Reserve("fresh") {
		t.Fatal("fresh reservation failed")
	}
	if got := l.size(); got != 1 {
		t.Fatalf("stale keys not swept: %d", got)
	}
}

func TestRateLimitKeyHashesNULJoinedParts(t *testing.T) {
	want := sha256.Sum256([]byte("192.0.2.1\x00person@example.com"))
	if got := RateLimitKey("192.0.2.1", "person@example.com"); got != string(want[:]) {
		t.Fatal("key is not SHA-256 of NUL-joined parts")
	}
	if RateLimitKey("ab", "c") == RateLimitKey("a", "bc") {
		t.Fatal("different part boundaries must produce different keys")
	}
}

func TestLoginRateLimitDimensionsAreIndependent(t *testing.T) {
	st := newFakeStore()
	st.addUser("a@example.com", RoleParticipant, true)
	st.addUser("b@example.com", RoleParticipant, true)
	st.addUser("c@example.com", RoleParticipant, true)
	now := time.Unix(1000, 0)
	svc := NewService(st, Options{
		Now: func() time.Time { return now },
		RateLimits: RateLimits{
			Login:   RatePolicy{Limit: 1, Window: time.Minute},
			LoginIP: RatePolicy{Limit: 3, Window: time.Minute},
		},
	})
	login := func(email, client string) error {
		_, err := svc.Login(context.Background(), LoginInput{Email: email, Password: "wrong", Client: client})
		return err
	}
	if err := login("a@example.com", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("first attempt: %v", err)
	}
	if err := login("b@example.com", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("email dimension must be independent: %v", err)
	}
	if err := login("a@example.com", "192.0.2.2"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("IP dimension must be independent: %v", err)
	}
	if err := login("a@example.com", "192.0.2.1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("email limit: %v", err)
	}
	if err := login("c@example.com", "192.0.2.1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("IP limit: %v", err)
	}
}

func TestLoginReservesEmailDimensionWhenIPLimitRejects(t *testing.T) {
	st := newFakeStore()
	st.addUser("a@example.com", RoleParticipant, true)
	st.addUser("b@example.com", RoleParticipant, true)
	now := time.Unix(1000, 0)
	svc := NewService(st, Options{
		Now: func() time.Time { return now },
		RateLimits: RateLimits{
			Login:   RatePolicy{Limit: 1, Window: 2 * time.Minute},
			LoginIP: RatePolicy{Limit: 1, Window: time.Minute},
		},
	})
	login := func(email, client string) error {
		_, err := svc.Login(context.Background(), LoginInput{Email: email, Password: "wrong", Client: client})
		return err
	}
	if err := login("a@example.com", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("first attempt: %v", err)
	}
	if err := login("b@example.com", "192.0.2.1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("IP-limited attempt: %v", err)
	}
	now = now.Add(time.Minute + time.Nanosecond)
	if err := login("b@example.com", "192.0.2.1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("IP-limited attempt must still reserve the email dimension: %v", err)
	}
}

type sessionFailureStore struct {
	*fakeStore
	createSessionErr error
}

func (s *sessionFailureStore) CreateSession(ctx context.Context, userID string, tokenHash, csrfHash []byte, expiresAt time.Time) error {
	if s.createSessionErr != nil {
		return s.createSessionErr
	}
	return s.fakeStore.CreateSession(ctx, userID, tokenHash, csrfHash, expiresAt)
}

func TestLoginResetsBothLimitsOnlyAfterSessionCreation(t *testing.T) {
	createErr := errors.New("create session failed")
	st := &sessionFailureStore{fakeStore: newFakeStore(), createSessionErr: createErr}
	st.addUser("person@example.com", RoleParticipant, true)
	now := time.Unix(1000, 0)
	svc := NewService(st, Options{
		Now: func() time.Time { return now },
		RateLimits: RateLimits{
			Login:   RatePolicy{Limit: 2, Window: time.Minute},
			LoginIP: RatePolicy{Limit: 2, Window: time.Minute},
		},
	})
	good := LoginInput{Email: "person@example.com", Password: "secret-password-1", Client: "192.0.2.1"}
	for i := 0; i < 2; i++ {
		if _, err := svc.Login(context.Background(), good); !errors.Is(err, createErr) {
			t.Fatalf("failed session creation %d: %v", i, err)
		}
	}
	if _, err := svc.Login(context.Background(), good); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("failed session creation must not reset limits: %v", err)
	}
	if got := st.lookups.Load(); got != 2 {
		t.Fatalf("limited attempt reached store; lookups=%d", got)
	}

	st.createSessionErr = nil
	now = now.Add(time.Minute + time.Nanosecond)
	if _, err := svc.Login(context.Background(), good); err != nil {
		t.Fatalf("complete success: %v", err)
	}
	bad := good
	bad.Password = "wrong"
	for i := 0; i < 2; i++ {
		if _, err := svc.Login(context.Background(), bad); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("both limits must reset after success; attempt %d: %v", i, err)
		}
	}
	if _, err := svc.Login(context.Background(), bad); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("limits must apply again after reset: %v", err)
	}
}

func TestLoginRateLimitedHTTPUsesComputedRetry(t *testing.T) {
	st := newFakeStore()
	st.addUser("person@example.com", RoleParticipant, true)
	now := time.Unix(1000, 0)
	svc := NewService(st, Options{
		Now: func() time.Time { return now },
		RateLimits: RateLimits{
			Login:   RatePolicy{Limit: 1, Window: time.Minute},
			LoginIP: RatePolicy{Limit: 1, Window: 2 * time.Minute},
		},
	})
	mux := http.NewServeMux()
	NewHandler(svc).Register(mux)
	login := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"email":"person@example.com","password":"wrong"}`))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := login(); w.Code != http.StatusUnauthorized {
		t.Fatalf("first attempt: %d %s", w.Code, w.Body)
	}
	if w := login(); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "120" {
		t.Fatalf("computed retry: %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
	}
	now = now.Add(30 * time.Second)
	if w := login(); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "90" {
		t.Fatalf("remaining retry: %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
	}
}

func TestLoginRateLimitedHTTPIgnoresNonLimitedWindow(t *testing.T) {
	st := newFakeStore()
	st.addUser("person@example.com", RoleParticipant, true)
	now := time.Unix(1000, 0)
	svc := NewService(st, Options{
		Now: func() time.Time { return now },
		RateLimits: RateLimits{
			Login:   RatePolicy{Limit: 1, Window: time.Minute},
			LoginIP: RatePolicy{Limit: 30, Window: time.Hour},
		},
	})
	mux := http.NewServeMux()
	NewHandler(svc).Register(mux)
	login := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"email":"person@example.com","password":"wrong"}`))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := login(); w.Code != http.StatusUnauthorized {
		t.Fatalf("first attempt: %d %s", w.Code, w.Body)
	}
	if w := login(); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "60" {
		t.Fatalf("non-limited IP window inflated retry: %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
	}
}

func TestLoginRateLimitedHTTPMaxDurationRetry(t *testing.T) {
	const maxDuration = time.Duration(1<<63 - 1)
	st := newFakeStore()
	st.addUser("person@example.com", RoleParticipant, true)
	now := time.Unix(1000, 0)
	svc := NewService(st, Options{
		Now: func() time.Time { return now },
		RateLimits: RateLimits{
			Login: RatePolicy{Limit: 1, Window: maxDuration},
		},
	})
	mux := http.NewServeMux()
	NewHandler(svc).Register(mux)
	login := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"email":"person@example.com","password":"wrong"}`))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := login(); w.Code != http.StatusUnauthorized {
		t.Fatalf("first attempt: %d %s", w.Code, w.Body)
	}
	if w := login(); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "9223372037" {
		t.Fatalf("maximum retry: %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
	}
}
