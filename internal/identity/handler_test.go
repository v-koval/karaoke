package identity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
)

type registered struct {
	User    auth.User
	Cookies []*http.Cookie
	Code    int
	Body    string
}

type identityHarness struct {
	t       *testing.T
	handler http.Handler
}

func newIdentityHarness(t *testing.T) *identityHarness {
	t.Helper()
	return newIdentityHarnessWithOptions(t, Options{})
}

func newIdentityHarnessWithOptions(t *testing.T, opts Options, handlerOptions ...HandlerOptions) *identityHarness {
	t.Helper()
	pool := testPool(t)
	// -count=N reuses TestMain's scratch database. Identity tests are serial,
	// so clear accounts between harnesses without touching any other database.
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users`)
	})
	repo := NewRepository(pool)
	resolver := auth.NewClientIPResolver(nil)
	if opts.TTL <= 0 {
		opts.TTL = time.Hour
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Difficulty == 0 {
		opts.Difficulty = 18
	}
	if opts.Limits.Challenge.Limit == 0 {
		opts.Limits.Challenge = auth.RatePolicy{Limit: 1000, Window: time.Hour}
	}
	if opts.Limits.RegistrationIP.Limit == 0 {
		opts.Limits.RegistrationIP = auth.RatePolicy{Limit: 1000, Window: time.Hour}
	}
	if opts.Limits.RegistrationEmail.Limit == 0 {
		opts.Limits.RegistrationEmail = auth.RatePolicy{Limit: 1000, Window: time.Hour}
	}
	authSvc := auth.NewService(auth.NewRepository(pool), auth.Options{
		TTL: time.Hour, Now: opts.Now, ClientIP: resolver, RateLimits: opts.Limits,
	})
	identitySvc := NewService(repo, opts)
	mux := http.NewServeMux()
	auth.NewHandler(authSvc).Register(mux)
	identityHandlerOptions := HandlerOptions{ClientIP: resolver}
	if len(handlerOptions) > 0 {
		identityHandlerOptions = handlerOptions[0]
		identityHandlerOptions.ClientIP = resolver
	}
	NewHandler(identitySvc, identityHandlerOptions).Register(mux)
	mux.Handle("GET /v1/productions", auth.RequireEditor(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	return &identityHarness{t: t, handler: NoStore(authSvc.Middleware(mux))}
}

func (h *identityHarness) issueChallenge(t *testing.T) Challenge {
	t.Helper()
	rec := h.do("POST", "/v1/auth/register/challenge", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("challenge: %d %s", rec.Code, rec.Body)
	}
	var challenge Challenge
	decodeResponse(t, rec, &challenge)
	return challenge
}

func (h *identityHarness) newRegistration(email, password string) RegistrationRequest {
	h.t.Helper()
	challenge := h.issueChallenge(h.t)
	return RegistrationRequest{
		Email: email, Password: password, ChallengeID: challenge.ID,
		Challenge: challenge.Challenge, Nonce: solveForTest(h.t, challenge.Challenge, challenge.Difficulty),
	}
}

func (h *identityHarness) register(t *testing.T, email, password string) registered {
	t.Helper()
	rec := h.do("POST", "/v1/auth/register", h.newRegistration(email, password))
	result := registered{Cookies: rec.Result().Cookies(), Code: rec.Code, Body: rec.Body.String()}
	if rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	decodeResponse(t, rec, &result.User)
	return result
}

func (h *identityHarness) loginParticipant(email, password string) registered {
	h.t.Helper()
	rec := h.do("POST", "/v1/auth/login", map[string]string{"email": email, "password": password})
	result := registered{Cookies: rec.Result().Cookies(), Code: rec.Code, Body: rec.Body.String()}
	if rec.Code == http.StatusOK {
		decodeResponse(h.t, rec, &result.User)
	}
	return result
}

func (h *identityHarness) loginStaff(t *testing.T, email, password string) registered {
	t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	pool := testPool(t)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO users(email, password_hash, role, active, must_change_password)
		VALUES($1, $2, 'editor', true, false)`, auth.NormalizeEmail(email), hash); err != nil {
		t.Fatal(err)
	}
	rec := h.do("POST", "/v1/auth/login", map[string]string{"email": email, "password": password})
	result := registered{Cookies: rec.Result().Cookies(), Code: rec.Code, Body: rec.Body.String()}
	if rec.Code != http.StatusOK {
		t.Fatalf("staff login: %d %s", rec.Code, rec.Body)
	}
	decodeResponse(t, rec, &result.User)
	return result
}

func (h *identityHarness) doAs(actor registered, method, path string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.doWithCookies(method, path, body, actor.Cookies)
}

func (h *identityHarness) do(method, path string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.doWithCookies(method, path, body, nil)
}

func (h *identityHarness) doWithCookies(method, path string, body any, cookies []*http.Cookie) *httptest.ResponseRecorder {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		var encoded bytes.Buffer
		if err := json.NewEncoder(&encoded).Encode(body); err != nil {
			h.t.Fatal(err)
		}
		reader = &encoded
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
		if cookie.Name == auth.CSRFCookie && method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
			req.Header.Set(auth.CSRFHeader, cookie.Value)
		}
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func (h *identityHarness) doRaw(method, path, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func solveForTest(t *testing.T, challenge string, difficulty int) string {
	t.Helper()
	for i := 0; i < 10000000; i++ {
		nonce := strconv.Itoa(i)
		if VerifySolution(challenge, nonce, difficulty) == nil {
			return nonce
		}
	}
	t.Fatal("no solution found")
	return ""
}

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.NewDecoder(rec.Body).Decode(dst); err != nil {
		t.Fatal(err)
	}
}

func assertSecureSessionCookiePair(t *testing.T, rec *httptest.ResponseRecorder, secure bool) {
	t.Helper()
	cookies := map[string]*http.Cookie{}
	for _, cookie := range rec.Result().Cookies() {
		cookies[cookie.Name] = cookie
	}
	session, csrf := cookies[auth.SessionCookie], cookies[auth.CSRFCookie]
	if session == nil || csrf == nil {
		t.Fatalf("missing session cookie pair: %v", rec.Result().Cookies())
	}
	if session.Value == "" || csrf.Value == "" || session.Value == csrf.Value {
		t.Fatal("session and CSRF tokens must be non-empty and independent")
	}
	for _, cookie := range []*http.Cookie{session, csrf} {
		if cookie.Path != "/" || cookie.SameSite != http.SameSiteLaxMode || cookie.Secure != secure {
			t.Fatalf("cookie flags for %s: %+v", cookie.Name, cookie)
		}
		if cookie.MaxAge != 3600 {
			t.Fatalf("cookie MaxAge for %s: %d", cookie.Name, cookie.MaxAge)
		}
		if !cookie.Expires.Equal(session.Expires) || !cookie.Expires.Equal(csrf.Expires) {
			t.Fatalf("cookie expiry mismatch: %+v %+v", session, csrf)
		}
	}
	if !session.HttpOnly || csrf.HttpOnly {
		t.Fatalf("HttpOnly flags: session=%v csrf=%v", session.HttpOnly, csrf.HttpOnly)
	}
}

func TestRegistrationCreatesParticipantAndSession(t *testing.T) {
	h := newIdentityHarness(t)
	challenge := h.issueChallenge(t)
	nonce := solveForTest(t, challenge.Challenge, challenge.Difficulty)
	rec := h.do("POST", "/v1/auth/register", RegistrationRequest{
		Email: " Person@Example.com ", Password: "correct-horse-12",
		ChallengeID: challenge.ID, Challenge: challenge.Challenge, Nonce: nonce,
	})
	if rec.Code != 201 {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	var user auth.User
	decodeResponse(t, rec, &user)
	if user.ID == "" || user.Email != "person@example.com" || user.Role != auth.RoleParticipant || user.MustChangePassword {
		t.Fatalf("user=%+v", user)
	}
	for _, secret := range []string{"correct-horse-12", nonce, challenge.Challenge} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("raw secret %q in registration response: %s", secret, rec.Body)
		}
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control=%q", rec.Header().Get("Cache-Control"))
	}
	assertSecureSessionCookiePair(t, rec, false)
	if me := h.doWithCookies("GET", "/v1/auth/me", nil, rec.Result().Cookies()); me.Code != 200 {
		t.Fatalf("me: %d %s", me.Code, me.Body)
	}
	if staff := h.doWithCookies("GET", "/v1/productions", nil, rec.Result().Cookies()); staff.Code != 403 {
		t.Fatalf("participant reached staff route: %d", staff.Code)
	}
	login := h.loginParticipant("person@example.com", "correct-horse-12")
	if login.Code != http.StatusOK || login.User.Role != auth.RoleParticipant {
		t.Fatalf("participant login: %+v", login)
	}
	staff := h.loginStaff(t, "registration-staff@example.com", "staff-password-12")
	if rec := h.doAs(staff, "GET", "/v1/productions", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("staff route: %d %s", rec.Code, rec.Body)
	}
}

func TestRegistrationSecureCookiesSettingAndTLS(t *testing.T) {
	t.Run("SecureCookies option", func(t *testing.T) {
		h := newIdentityHarnessWithOptions(t, Options{}, HandlerOptions{SecureCookies: true})
		rec := h.do("POST", "/v1/auth/register", h.newRegistration("secure-option@example.com", "correct-horse-12"))
		if rec.Code != http.StatusCreated {
			t.Fatalf("register: %d %s", rec.Code, rec.Body)
		}
		assertSecureSessionCookiePair(t, rec, true)
	})
	t.Run("direct TLS", func(t *testing.T) {
		h := newIdentityHarness(t)
		body, err := json.Marshal(h.newRegistration("secure-tls@example.com", "correct-horse-12"))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/v1/auth/register", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.TLS = &tls.ConnectionState{}
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("register: %d %s", rec.Code, rec.Body)
		}
		assertSecureSessionCookiePair(t, rec, true)
	})
}

func TestIdentityAuthMiddlewareShortCircuitsAreNoStore(t *testing.T) {
	t.Run("forced password gate", func(t *testing.T) {
		h := newIdentityHarness(t)
		actor := h.register(t, "forced-registration-gate@example.com", "correct-horse-12")
		pool := testPool(t)
		if _, err := pool.Exec(context.Background(), `UPDATE users SET must_change_password = true WHERE id = $1::uuid`, actor.User.ID); err != nil {
			t.Fatal(err)
		}
		rec := h.doAs(actor, "POST", "/v1/auth/register", nil)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"password_change_required"`) ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("forced-password short circuit: %d %s headers=%v", rec.Code, rec.Body, rec.Header())
		}
	})
	t.Run("CSRF", func(t *testing.T) {
		h := newIdentityHarness(t)
		actor := h.register(t, "csrf-registration-gate@example.com", "correct-horse-12")
		req := httptest.NewRequest("POST", "/v1/auth/register", nil)
		for _, cookie := range actor.Cookies {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"csrf_failed"`) ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("CSRF short circuit: %d %s headers=%v", rec.Code, rec.Body, rec.Header())
		}
	})
}

func TestRegistrationDuplicateAndChallengeReuseAreSafe(t *testing.T) {
	h := newIdentityHarness(t)
	h.register(t, "same@example.com", "first-password-12")
	second := h.newRegistration("same@example.com", "second-password-12")
	duplicate := h.do("POST", "/v1/auth/register", second)
	if duplicate.Code != 409 || !strings.Contains(duplicate.Body.String(), `"registration_unavailable"`) ||
		strings.Contains(duplicate.Body.String(), "exists") || strings.Contains(duplicate.Body.String(), "same@example.com") {
		t.Fatalf("duplicate: %d %s", duplicate.Code, duplicate.Body)
	}
	if rec := h.do("POST", "/v1/auth/register", second); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), `"invalid_challenge"`) {
		t.Fatalf("challenge reuse: %d %s", rec.Code, rec.Body)
	}
	if login := h.loginParticipant("same@example.com", "second-password-12"); login.Code != http.StatusUnauthorized {
		t.Fatalf("duplicate registration changed the password: %d %s", login.Code, login.Body)
	}
}

func TestRegistrationFieldValidationIsExplicitAndDoesNotConsumeChallenge(t *testing.T) {
	tests := []struct {
		name     string
		email    string
		password string
		code     string
	}{
		{name: "invalid email", email: "not-an-email", password: "correct-horse-12", code: "invalid_email"},
		{name: "named address is not exact", email: "Person <person@example.com>", password: "correct-horse-12", code: "invalid_email"},
		{name: "eleven character password", email: "short-password@example.com", password: "12345678901", code: "invalid_password"},
		{name: "129 character password", email: "long-password@example.com", password: strings.Repeat("x", 129), code: "invalid_password"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newIdentityHarness(t)
			req := h.newRegistration(tt.email, tt.password)
			rec := h.do("POST", "/v1/auth/register", req)
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"`+tt.code+`"`) {
				t.Fatalf("validation: %d %s", rec.Code, rec.Body)
			}
			if len(rec.Result().Cookies()) != 0 || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("failed registration cookies/cache: %v %q", rec.Result().Cookies(), rec.Header().Get("Cache-Control"))
			}
			stored, err := NewRepository(testPool(t)).ChallengeByID(context.Background(), req.ChallengeID)
			if err != nil || stored.ConsumedAt != nil {
				t.Fatalf("validation consumed challenge: %+v %v", stored, err)
			}
		})
	}
}

func TestRegistrationRejectsInvalidChallenges(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*testing.T, *Repository, *RegistrationRequest)
	}{
		{name: "malformed ID", mutate: func(_ *testing.T, _ *Repository, req *RegistrationRequest) { req.ChallengeID = "not-a-uuid" }},
		{name: "expired", mutate: func(t *testing.T, repo *Repository, req *RegistrationRequest) {
			if _, err := repo.pool.Exec(context.Background(), `UPDATE registration_challenges SET expires_at = $2 WHERE id = $1::uuid`, req.ChallengeID, time.Now().Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "consumed", mutate: func(t *testing.T, repo *Repository, req *RegistrationRequest) {
			stored, err := repo.ChallengeByID(context.Background(), req.ChallengeID)
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.ConsumeChallenge(context.Background(), stored.ID, stored.ChallengeHash, stored.Difficulty, time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "malformed non-hex challenge", mutate: func(_ *testing.T, _ *Repository, req *RegistrationRequest) {
			req.Challenge = "not-a-hex-challenge"
			req.Nonce = "1"
		}},
		{name: "wrong hash", mutate: func(t *testing.T, _ *Repository, req *RegistrationRequest) {
			req.Challenge = strings.Repeat("01", 16)
			req.Nonce = solveForTest(t, req.Challenge, 18)
		}},
		{name: "wrong difficulty", mutate: func(t *testing.T, repo *Repository, req *RegistrationRequest) {
			for i := 0; i < 10000000; i++ {
				nonce := strconv.Itoa(i)
				sum := sha256.Sum256([]byte(req.Challenge + ":" + nonce))
				if sum[0] == 0 && sum[1] == 0 && sum[2]&0xe0 == 0x20 {
					req.Nonce = nonce
					break
				}
			}
			if VerifySolution(req.Challenge, req.Nonce, 19) == nil {
				t.Fatal("test nonce unexpectedly satisfies difficulty 19")
			}
			if _, err := repo.pool.Exec(context.Background(), `UPDATE registration_challenges SET difficulty = 19 WHERE id = $1::uuid`, req.ChallengeID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newIdentityHarness(t)
			req := h.newRegistration("challenge-"+strings.ReplaceAll(tt.name, " ", "-")+"@example.com", "correct-horse-12")
			tt.mutate(t, NewRepository(testPool(t)), &req)
			rec := h.do("POST", "/v1/auth/register", req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_challenge"`) {
				t.Fatalf("challenge: %d %s", rec.Code, rec.Body)
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Fatal("invalid challenge issued cookies")
			}
		})
	}
}

func TestRegistrationRateLimitsIncludeComputedRetryAfter(t *testing.T) {
	t.Run("registration IP", func(t *testing.T) {
		now := time.Now()
		h := newIdentityHarnessWithOptions(t, Options{Now: func() time.Time { return now }, Limits: auth.RateLimits{
			RegistrationIP: auth.RatePolicy{Limit: 1, Window: 90 * time.Second},
		}})
		first := h.newRegistration("not-an-email", "correct-horse-12")
		if rec := h.do("POST", "/v1/auth/register", first); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("first request: %d %s", rec.Code, rec.Body)
		}
		rec := h.do("POST", "/v1/auth/register", h.newRegistration("rate-limit@example.com", "correct-horse-12"))
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "90" ||
			!strings.Contains(rec.Body.String(), `"rate_limited"`) {
			t.Fatalf("rate limit: %d %s Retry-After=%q", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
	})
	t.Run("null registration does not consume limiter", func(t *testing.T) {
		h := newIdentityHarnessWithOptions(t, Options{Limits: auth.RateLimits{
			RegistrationIP: auth.RatePolicy{Limit: 1, Window: time.Hour},
		}})
		if rec := h.doRaw("POST", "/v1/auth/register", "null"); rec.Code != http.StatusBadRequest {
			t.Fatalf("null registration: %d %s", rec.Code, rec.Body)
		}
		h.register(t, "null-limiter@example.com", "correct-horse-12")
	})
	t.Run("invalid challenge body does not consume limiter", func(t *testing.T) {
		h := newIdentityHarnessWithOptions(t, Options{Limits: auth.RateLimits{
			Challenge: auth.RatePolicy{Limit: 1, Window: time.Hour},
		}})
		if rec := h.doRaw("POST", "/v1/auth/register/challenge", "{}"); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid challenge body: %d %s", rec.Code, rec.Body)
		}
		h.issueChallenge(t)
	})
	t.Run("normalized email reservation survives failure", func(t *testing.T) {
		now := time.Now()
		h := newIdentityHarnessWithOptions(t, Options{Now: func() time.Time { return now }, Limits: auth.RateLimits{
			RegistrationEmail: auth.RatePolicy{Limit: 1, Window: 24 * time.Hour},
		}})
		first := h.newRegistration(" Normalized-Rate@Example.com ", "12345678901")
		if rec := h.do("POST", "/v1/auth/register", first); rec.Code != http.StatusUnprocessableEntity ||
			!strings.Contains(rec.Body.String(), `"invalid_password"`) {
			t.Fatalf("first validation failure: %d %s", rec.Code, rec.Body)
		}
		rec := h.do("POST", "/v1/auth/register", h.newRegistration("normalized-rate@example.com", "correct-horse-12"))
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "86400" {
			t.Fatalf("normalized email limit: %d %s Retry-After=%q", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
		other := h.newRegistration("other-rate@example.com", "12345678901")
		if rec := h.do("POST", "/v1/auth/register", other); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("independent email key: %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("complete success resets normalized email reservation", func(t *testing.T) {
		now := time.Now()
		h := newIdentityHarnessWithOptions(t, Options{Now: func() time.Time { return now }, Limits: auth.RateLimits{
			RegistrationEmail: auth.RatePolicy{Limit: 1, Window: 24 * time.Hour},
		}})
		h.register(t, "reset-email@example.com", "correct-horse-12")
		duplicate := h.newRegistration(" Reset-Email@Example.com ", "another-password-12")
		if rec := h.do("POST", "/v1/auth/register", duplicate); rec.Code != http.StatusConflict ||
			!strings.Contains(rec.Body.String(), `"registration_unavailable"`) {
			t.Fatalf("successful registration did not reset email key: %d %s", rec.Code, rec.Body)
		}
		rec := h.do("POST", "/v1/auth/register", h.newRegistration("reset-email@example.com", "correct-horse-12"))
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "86400" {
			t.Fatalf("failed duplicate did not retain its reservation: %d %s Retry-After=%q", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
	})
	t.Run("challenge IP", func(t *testing.T) {
		now := time.Now()
		h := newIdentityHarnessWithOptions(t, Options{Now: func() time.Time { return now }, Limits: auth.RateLimits{
			Challenge: auth.RatePolicy{Limit: 1, Window: 2 * time.Minute},
		}})
		h.issueChallenge(t)
		rec := h.do("POST", "/v1/auth/register/challenge", nil)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "120" ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("challenge limit: %d %s headers=%v", rec.Code, rec.Body, rec.Header())
		}
	})
}

func TestRegistrationRejectsMalformedUnknownTrailingAndOversizedJSON(t *testing.T) {
	h := newIdentityHarness(t)
	for _, body := range []string{
		`{"email":`,
		`{"email":"json@example.com","password":"correct-horse-12","challenge_id":"x","challenge":"y","nonce":"1","unknown":true}`,
		`{"email":"json@example.com","password":"correct-horse-12","challenge_id":"x","challenge":"y","nonce":"1"} {}`,
		`{"email":"` + strings.Repeat("a", 5000) + `"}`,
	} {
		rec := h.doRaw("POST", "/v1/auth/register", body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("body rejection: %d %s headers=%v", rec.Code, rec.Body, rec.Header())
		}
	}
}

type bodyIdentityAPI struct {
	challengeCalls int
	registerCalls  int
}

func (a *bodyIdentityAPI) IssueChallenge(context.Context, string) (Challenge, error) {
	a.challengeCalls++
	return Challenge{ID: "challenge-id", Challenge: "challenge", Difficulty: 18}, nil
}

func (a *bodyIdentityAPI) Register(context.Context, string, RegistrationRequest) (RegistrationResult, error) {
	a.registerCalls++
	return RegistrationResult{}, auth.ErrPasswordServiceBusy
}

func TestRegistrationRejectsJSONNullBeforeService(t *testing.T) {
	api := &bodyIdentityAPI{}
	mux := http.NewServeMux()
	NewHandler(api).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/auth/register", strings.NewReader("null")))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) || api.registerCalls != 0 {
		t.Fatalf("null registration: %d %s service calls=%d", rec.Code, rec.Body, api.registerCalls)
	}
}

func TestIssueChallengeBodyCapAndEmptyBodyContract(t *testing.T) {
	api := &bodyIdentityAPI{}
	mux := http.NewServeMux()
	NewHandler(api).Register(mux)
	for _, body := range []string{"{}", "null", strings.Repeat(" ", maxIdentityBodyBytes+1)} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/auth/register/challenge", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) || api.challengeCalls != 0 {
			t.Fatalf("invalid challenge body: %d %s service calls=%d", rec.Code, rec.Body, api.challengeCalls)
		}
	}
	for _, body := range []string{"", " \n\t\r"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/auth/register/challenge", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("empty challenge body %q: %d %s", body, rec.Code, rec.Body)
		}
	}
	if api.challengeCalls != 2 {
		t.Fatalf("challenge service calls=%d, want 2", api.challengeCalls)
	}
}

func TestNoStoreExactIdentityPaths(t *testing.T) {
	handler := NoStore(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	for _, path := range []string{
		"/v1/auth/register/challenge", "/v1/auth/register", "/v1/auth/password/change",
		"/v1/admin/participants", "/v1/admin/participants/user-1", "/v1/admin/participants/user-1/password-reset",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s Cache-Control=%q", path, rec.Header().Get("Cache-Control"))
		}
	}
	for _, path := range []string{
		"/v1/auth/login", "/v1/auth/me", "/v1/productions", "/v1/admin/participants/", "/v1/admin/participants/user-1/other",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
		if rec.Header().Get("Cache-Control") != "" {
			t.Errorf("unrelated path %s Cache-Control=%q", path, rec.Header().Get("Cache-Control"))
		}
	}
}

type busyIdentityAPI struct{}

func (busyIdentityAPI) IssueChallenge(context.Context, string) (Challenge, error) {
	return Challenge{}, errors.New("unused")
}
func (busyIdentityAPI) Register(context.Context, string, RegistrationRequest) (RegistrationResult, error) {
	return RegistrationResult{}, auth.ErrPasswordServiceBusy
}

func TestRegistrationMapsPasswordServiceBusyTo503(t *testing.T) {
	mux := http.NewServeMux()
	NewHandler(busyIdentityAPI{}).Register(mux)
	req := httptest.NewRequest("POST", "/v1/auth/register", strings.NewReader(`{"email":"busy@example.com","password":"correct-horse-12","challenge_id":"x","challenge":"y","nonce":"1"}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" ||
		!strings.Contains(rec.Body.String(), `"password_service_busy"`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("busy: %d %s headers=%v", rec.Code, rec.Body, rec.Header())
	}
}

func TestRegistrationNeverLogsRawSecrets(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	pool := testPool(t)
	repo := NewRepository(pool)
	svc := NewService(repo, Options{TTL: time.Hour, Difficulty: 18})
	mux := http.NewServeMux()
	NewHandler(svc).Register(mux)
	challenge, err := svc.IssueChallenge(context.Background(), "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	req := RegistrationRequest{
		Email: "log-secrets@example.com", Password: "raw-password-secret-12",
		ChallengeID: challenge.ID, Challenge: challenge.Challenge,
		Nonce: solveForTest(t, challenge.Challenge, challenge.Difficulty),
	}
	pool.Close() // Force the unexpected-error logging path after decoding secrets.
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/auth/register", bytes.NewReader(body)))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"internal_error"`) {
		t.Fatalf("internal error: %d %s", rec.Code, rec.Body)
	}
	for _, secret := range []string{req.Password, req.Challenge, req.Nonce} {
		if strings.Contains(logs.String(), secret) || strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("secret %q leaked: logs=%q body=%q", secret, logs.String(), rec.Body.String())
		}
	}
}

func TestRegistrationResponseDoesNotPersistPlaintextChallenge(t *testing.T) {
	h := newIdentityHarness(t)
	req := h.newRegistration("stored-challenge@example.com", "correct-horse-12")
	rec := h.do("POST", "/v1/auth/register", req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	stored, err := NewRepository(testPool(t)).ChallengeByID(context.Background(), req.ChallengeID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Challenge != "" || stored.ConsumedAt == nil {
		t.Fatalf("stored challenge: %+v", stored)
	}
	raw, err := hex.DecodeString(req.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(raw)
	if !bytes.Equal(stored.ChallengeHash, hash[:]) {
		t.Fatal("stored hash does not bind challenge")
	}
}
