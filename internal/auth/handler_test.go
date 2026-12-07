package auth

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type harness struct {
	t   *testing.T
	h   http.Handler
	st  *fakeStore
	svc *Service
	clk *clock
}

func newHarness(t *testing.T) *harness {
	svc, st, c := newTestService(t)
	st.addUser("editor@example.com", "editor", true)
	st.addUser("admin@example.com", "admin", true)
	st.addUser("off@example.com", "editor", false)
	mux := http.NewServeMux()
	NewHandler(svc).Register(mux)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.Handle("GET /v1/catalog", RequireUser(ok))
	mux.Handle("POST /v1/auth/password/change", RequireUser(ok))
	mux.Handle("GET /v1/productions", RequireEditor(ok))
	mux.Handle("POST /v1/productions", RequireEditor(ok))
	mux.Handle("POST /v1/soundfonts", RequireRole("admin")(ok))
	return &harness{t: t, h: svc.Middleware(mux), st: st, svc: svc, clk: c}
}

func (h *harness) do(method, path, body string, hdr map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.h.ServeHTTP(w, r)
	return w
}

type sess struct{ session, csrf *http.Cookie }

func (h *harness) login(email string) sess {
	w := h.do("POST", "/v1/auth/login", `{"email":"`+email+`","password":"secret-password-1"}`, nil)
	if w.Code != 200 {
		h.t.Fatalf("login %s: %d %s", email, w.Code, w.Body)
	}
	var s sess
	for _, c := range w.Result().Cookies() {
		switch c.Name {
		case "karaoke_session":
			s.session = c
		case "karaoke_csrf":
			s.csrf = c
		}
	}
	return s
}

func TestMeAnonymous(t *testing.T) {
	h := newHarness(t)
	if w := h.do("GET", "/v1/auth/me", "", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestLoginSuccessCookiesAndBody(t *testing.T) {
	h := newHarness(t)
	w := h.do("POST", "/v1/auth/login", `{"email":" Editor@Example.com ","password":"secret-password-1"}`, nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["email"] != "editor@example.com" || body["role"] != "editor" || body["id"] == "" || body["must_change_password"] != false || len(body) != 4 {
		t.Fatalf("body %v", body)
	}
	byName := map[string]*http.Cookie{}
	for _, c := range w.Result().Cookies() {
		byName[c.Name] = c
	}
	s, c := byName["karaoke_session"], byName["karaoke_csrf"]
	if s == nil || c == nil {
		t.Fatal("missing cookies")
	}
	if !s.HttpOnly || c.HttpOnly || s.SameSite != http.SameSiteLaxMode || c.SameSite != http.SameSiteLaxMode || s.Path != "/" || c.Path != "/" {
		t.Fatalf("flags %+v %+v", s, c)
	}
	if s.Secure || c.Secure {
		t.Fatal("Secure must be off without TLS")
	}
	if s.MaxAge != 3600 || c.MaxAge != 3600 || !s.Expires.Equal(h.clk.t.Add(time.Hour)) {
		t.Fatalf("expiry %v %v", s.MaxAge, s.Expires)
	}

	r := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"email":"editor@example.com","password":"secret-password-1"}`))
	r.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, r)
	cs := rec.Result().Cookies()
	if len(cs) != 2 {
		t.Fatalf("cookies %d", len(cs))
	}
	for _, ck := range cs {
		if !ck.Secure {
			t.Fatalf("%s must be Secure under TLS", ck.Name)
		}
	}
}

func TestLoginInvalidCredentialsGeneric(t *testing.T) {
	h := newHarness(t)
	var first string
	for _, b := range []string{
		`{"email":"nobody@example.com","password":"secret-password-1"}`,
		`{"email":"editor@example.com","password":"bad"}`,
		`{"email":"off@example.com","password":"secret-password-1"}`,
	} {
		w := h.do("POST", "/v1/auth/login", b, nil)
		if w.Code != 401 {
			t.Fatal(w.Code)
		}
		if first == "" {
			first = w.Body.String()
		}
		if w.Body.String() != first {
			t.Fatalf("differing body %q vs %q", w.Body, first)
		}
		if len(w.Result().Cookies()) != 0 {
			t.Fatal("cookies set on failure")
		}
	}
	var e map[string]string
	_ = json.Unmarshal([]byte(first), &e)
	if e["code"] != "invalid_credentials" || e["message"] != "Invalid email or password" {
		t.Fatalf("%v", e)
	}
}

func TestLoginBadJSON(t *testing.T) {
	h := newHarness(t)
	if w := h.do("POST", "/v1/auth/login", `{`, nil); w.Code != 400 {
		t.Fatal(w.Code)
	}
}

func TestLoginRateLimitedHTTP(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < 5; i++ {
		if w := h.do("POST", "/v1/auth/login", `{"email":"editor@example.com","password":"bad"}`, nil); w.Code != 401 {
			t.Fatal(w.Code)
		}
	}
	w := h.do("POST", "/v1/auth/login", `{"email":"editor@example.com","password":"bad"}`, nil)
	if w.Code != 429 || !strings.Contains(w.Body.String(), `"rate_limited"`) {
		t.Fatal(w.Code, w.Body)
	}
}

func TestMeAndRoleGates(t *testing.T) {
	h := newHarness(t)
	ed, ad := h.login("editor@example.com"), h.login("admin@example.com")

	if w := h.do("GET", "/v1/auth/me", "", nil, ed.session); w.Code != 200 || !strings.Contains(w.Body.String(), `"role":"editor"`) {
		t.Fatal(w.Code, w.Body)
	}
	if w := h.do("GET", "/v1/productions", "", nil); w.Code != 401 {
		t.Fatal("anon", w.Code)
	}
	if w := h.do("GET", "/v1/productions", "", nil, ed.session); w.Code != 204 {
		t.Fatal("editor", w.Code)
	}
	if w := h.do("GET", "/v1/productions", "", nil, ad.session); w.Code != 204 {
		t.Fatal("admin", w.Code)
	}
	hdr := func(s sess) map[string]string { return map[string]string{"X-CSRF-Token": s.csrf.Value} }
	if w := h.do("POST", "/v1/soundfonts", "", hdr(ed), ed.session, ed.csrf); w.Code != 403 {
		t.Fatal("editor on admin route", w.Code)
	}
	if w := h.do("POST", "/v1/soundfonts", "", hdr(ad), ad.session, ad.csrf); w.Code != 204 {
		t.Fatal("admin on admin route", w.Code)
	}
	if w := h.do("POST", "/v1/soundfonts", "", nil); w.Code != 401 {
		t.Fatal("anon admin route", w.Code)
	}
}

func TestCSRF(t *testing.T) {
	h := newHarness(t)
	s := h.login("editor@example.com")
	other := h.login("admin@example.com")
	post := func(hdr map[string]string, cookies ...*http.Cookie) int {
		return h.do("POST", "/v1/productions", "", hdr, cookies...).Code
	}
	if c := post(nil, s.session, s.csrf); c != 403 {
		t.Fatalf("missing header %d", c)
	}
	if c := post(map[string]string{"X-CSRF-Token": s.csrf.Value}, s.session); c != 403 {
		t.Fatalf("missing cookie %d", c)
	}
	if c := post(map[string]string{"X-CSRF-Token": "wrong"}, s.session, s.csrf); c != 403 {
		t.Fatalf("wrong header %d", c)
	}
	// header and cookie match each other but belong to another session
	if c := post(map[string]string{"X-CSRF-Token": other.csrf.Value}, s.session, other.csrf); c != 403 {
		t.Fatalf("foreign csrf %d", c)
	}
	// header != cookie
	if c := post(map[string]string{"X-CSRF-Token": s.csrf.Value}, s.session, other.csrf); c != 403 {
		t.Fatalf("mismatch %d", c)
	}
	if c := post(map[string]string{"X-CSRF-Token": s.csrf.Value}, s.session, s.csrf); c != 204 {
		t.Fatalf("correct %d", c)
	}
	if c := post(nil); c != 401 {
		t.Fatalf("anon %d", c)
	}
	if c := h.do("GET", "/v1/productions", "", nil, s.session).Code; c != 204 {
		t.Fatalf("get %d", c)
	}
}

func TestLogout(t *testing.T) {
	h := newHarness(t)
	s := h.login("editor@example.com")
	if w := h.do("POST", "/v1/auth/logout", "", nil, s.session, s.csrf); w.Code != 403 {
		t.Fatalf("logout without csrf %d", w.Code)
	}
	if w := h.do("POST", "/v1/auth/logout", "", nil); w.Code != 401 {
		t.Fatalf("anon logout %d", w.Code)
	}
	if len(h.st.sessions) != 1 {
		t.Fatal("session should remain")
	}
	w := h.do("POST", "/v1/auth/logout", "", map[string]string{"X-CSRF-Token": s.csrf.Value}, s.session, s.csrf)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	if len(h.st.sessions) != 0 {
		t.Fatal("session row not deleted")
	}
	cleared := map[string]bool{}
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 && c.Value == "" {
			cleared[c.Name] = true
		}
	}
	if !cleared["karaoke_session"] || !cleared["karaoke_csrf"] {
		t.Fatalf("cookies not cleared: %v", cleared)
	}
	if w := h.do("GET", "/v1/auth/me", "", nil, s.session); w.Code != 401 {
		t.Fatal("session still valid", w.Code)
	}
}

func TestExpiredAndInactiveOverHTTP(t *testing.T) {
	h := newHarness(t)
	s := h.login("editor@example.com")
	h.clk.t = h.clk.t.Add(2 * time.Hour)
	if w := h.do("GET", "/v1/auth/me", "", nil, s.session); w.Code != 401 {
		t.Fatal("expired", w.Code)
	}
	h.clk.t = h.clk.t.Add(-2 * time.Hour)
	s = h.login("editor@example.com")
	u := h.st.users["editor@example.com"]
	u.Active = false
	h.st.users["editor@example.com"] = u
	if w := h.do("GET", "/v1/auth/me", "", nil, s.session); w.Code != 403 || !strings.Contains(w.Body.String(), `"account_disabled"`) {
		t.Fatal("inactive", w.Code, w.Body)
	}
}

// Behind a TLS-terminating proxy the API sees plain HTTP; SECURE_COOKIES
// makes session and CSRF cookies Secure regardless (no header is trusted).
func TestSecureCookiesSettingForProxiedHTTPS(t *testing.T) {
	svc, st, _ := newTestService(t)
	st.addUser("editor@example.com", "editor", true)
	mux := http.NewServeMux()
	NewHandler(svc, HandlerOptions{SecureCookies: true}).Register(mux)
	h := svc.Middleware(mux)
	r := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"email":"editor@example.com","password":"secret-password-1"}`))
	r.Header.Set("X-Forwarded-Proto", "http") // spoofable headers change nothing
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("login %d %s", w.Code, w.Body)
	}
	var session, csrf *http.Cookie
	for _, c := range w.Result().Cookies() {
		if !c.Secure {
			t.Fatalf("cookie %s not Secure", c.Name)
		}
		switch c.Name {
		case SessionCookie:
			session = c
		case CSRFCookie:
			csrf = c
		}
	}
	if session == nil || csrf == nil {
		t.Fatal("missing cookies")
	}
	r = httptest.NewRequest("POST", "/v1/auth/logout", nil)
	r.AddCookie(session)
	r.AddCookie(csrf)
	r.Header.Set(CSRFHeader, csrf.Value)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || len(w.Result().Cookies()) != 2 {
		t.Fatalf("logout %d %v", w.Code, w.Result().Cookies())
	}
	for _, c := range w.Result().Cookies() {
		if !c.Secure || c.MaxAge >= 0 {
			t.Fatalf("logout cookie %s secure=%v maxAge=%d", c.Name, c.Secure, c.MaxAge)
		}
	}
}

// Without the setting, plain-HTTP local logins keep working (not Secure) and a
// forwarded-proto header alone never makes them Secure.
func TestCookiesFollowTheConnectionByDefault(t *testing.T) {
	hs := newHarness(t)
	w := hs.do("POST", "/v1/auth/login", `{"email":"editor@example.com","password":"secret-password-1"}`, map[string]string{"X-Forwarded-Proto": "https"})
	for _, c := range w.Result().Cookies() {
		if c.Secure {
			t.Fatalf("cookie %s Secure over plain HTTP", c.Name)
		}
	}
}

func TestParticipantRolesAndForcedPasswordGate(t *testing.T) {
	h := newHarness(t)
	participant := h.st.addUser("participant@example.com", RoleParticipant, true)
	temporary := h.st.addUser("temporary@example.com", RoleParticipant, true)
	temporary.MustChangePassword = true
	h.st.users[temporary.Email] = temporary

	p := h.login(participant.Email)
	if w := h.do("GET", "/v1/auth/me", "", nil, p.session); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"must_change_password":false`) {
		t.Fatalf("participant me: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/v1/catalog", "", nil, p.session); w.Code != 204 {
		t.Fatalf("catalog: %d", w.Code)
	}
	if w := h.do("GET", "/v1/productions", "", nil, p.session); w.Code != 403 {
		t.Fatalf("staff gate: %d", w.Code)
	}

	temp := h.login(temporary.Email)
	if w := h.do("GET", "/v1/catalog", "", nil, temp.session); w.Code != 403 ||
		!strings.Contains(w.Body.String(), `"password_change_required"`) {
		t.Fatalf("password gate: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/v1/auth/me", "", nil, temp.session); w.Code != 200 {
		t.Fatalf("me must stay available: %d", w.Code)
	}
	hdr := map[string]string{"X-CSRF-Token": temp.csrf.Value}
	if w := h.do("POST", "/v1/auth/password/change", `{}`, hdr, temp.session, temp.csrf); w.Code != 204 {
		t.Fatalf("password change must stay available: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/v1/productions", `{}`, hdr, temp.session, temp.csrf); w.Code != 403 ||
		!strings.Contains(w.Body.String(), `"password_change_required"`) {
		t.Fatalf("gate must run before staff role check: %d %s", w.Code, w.Body)
	}
}

func TestDisabledSessionClearsCookiesAndAllowsFreshLogin(t *testing.T) {
	h := newHarness(t)
	disabled := h.login("editor@example.com")
	u := h.st.users["editor@example.com"]
	u.Active = false
	h.st.users[u.Email] = u
	for token, session := range h.st.sessions {
		if session.ID == u.ID {
			session.Active = false
			h.st.sessions[token] = session
		}
	}

	assertCleared := func(w *httptest.ResponseRecorder) {
		t.Helper()
		cookies := w.Result().Cookies()
		if len(cookies) != 2 {
			t.Fatalf("clearing cookies: %v", cookies)
		}
		byName := map[string]*http.Cookie{}
		for _, cookie := range cookies {
			byName[cookie.Name] = cookie
		}
		for _, name := range []string{SessionCookie, CSRFCookie} {
			cookie := byName[name]
			if cookie == nil || cookie.Value != "" || cookie.Path != "/" || cookie.MaxAge != -1 ||
				cookie.HttpOnly != (name == SessionCookie) || cookie.SameSite != http.SameSiteLaxMode {
				t.Fatalf("cookie %s was not cleared with matching attributes: %+v", name, cookie)
			}
		}
	}

	me := h.do("GET", "/v1/auth/me", "", nil, disabled.session, disabled.csrf)
	if me.Code != http.StatusForbidden || !strings.Contains(me.Body.String(), `"account_disabled"`) ||
		me.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("disabled me: %d %s headers=%v", me.Code, me.Body, me.Header())
	}
	assertCleared(me)

	logout := h.do("POST", "/v1/auth/logout", "", map[string]string{CSRFHeader: disabled.csrf.Value}, disabled.session, disabled.csrf)
	if logout.Code != http.StatusForbidden || !strings.Contains(logout.Body.String(), `"account_disabled"`) {
		t.Fatalf("disabled logout: %d %s", logout.Code, logout.Body)
	}
	assertCleared(logout)

	// The browser applies the clearing Set-Cookie pairs before this fresh login.
	fresh := h.do("POST", "/v1/auth/login", `{"email":"admin@example.com","password":"secret-password-1"}`, nil)
	if fresh.Code != http.StatusOK {
		t.Fatalf("fresh active-account login: %d %s", fresh.Code, fresh.Body)
	}
}

func TestWriteSessionCookiesUsesLoginResultMaxAge(t *testing.T) {
	expires := time.Date(2027, 2, 3, 4, 5, 6, 0, time.UTC)
	result := LoginResult{SessionToken: "session", CSRFToken: "csrf", ExpiresAt: expires, MaxAge: 17}
	rec := httptest.NewRecorder()
	WriteSessionCookies(rec, httptest.NewRequest("POST", "/v1/auth/register", nil), result, false)
	cookies := rec.Result().Cookies()
	if len(cookies) != 2 {
		t.Fatalf("cookies: %v", cookies)
	}
	for _, cookie := range cookies {
		if cookie.MaxAge != 17 || !cookie.Expires.Equal(expires) {
			t.Fatalf("cookie %s: MaxAge=%d Expires=%v", cookie.Name, cookie.MaxAge, cookie.Expires)
		}
	}
}

func TestExistingSessionForDisabledAccount(t *testing.T) {
	h := newHarness(t)
	u := h.st.addUser("disable-me@example.com", RoleParticipant, true)
	s := h.login(u.Email)
	u.Active = false
	h.st.users[u.Email] = u
	for token, session := range h.st.sessions {
		if session.ID == u.ID {
			session.Active = false
			h.st.sessions[token] = session
		}
	}
	w := h.do("GET", "/v1/auth/me", "", nil, s.session)
	if w.Code != 403 || !strings.Contains(w.Body.String(), `"account_disabled"`) {
		t.Fatalf("disabled session: %d %s", w.Code, w.Body)
	}
}
