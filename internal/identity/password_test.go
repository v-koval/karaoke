package identity

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"karaoke/internal/auth"
)

func TestPasswordChangeWrongCurrentPasswordDoesNotRotateAnything(t *testing.T) {
	h := newIdentityHarness(t)
	participant := h.register(t, "wrong-current@example.com", "initial-password-12")
	pool := testPool(t)
	before := readParticipantAccountState(t, pool, participant.User.ID)
	var sessionsBefore int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sessions WHERE user_id = $1::uuid`, participant.User.ID).Scan(&sessionsBefore); err != nil {
		t.Fatal(err)
	}

	rec := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "wrong-password-12", "new_password": "new-final-pass-12",
	}, participant.Cookies)
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), `"invalid_credentials"`) ||
		rec.Header().Get("Cache-Control") != "no-store" || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("wrong current password: %d %s headers=%v cookies=%v", rec.Code, rec.Body, rec.Header(), rec.Result().Cookies())
	}
	assertNoAccountOrLibrarySecrets(t, rec.Body.String(), "wrong-password-12", "new-final-pass-12", before.PasswordHash)
	after := readParticipantAccountState(t, pool, participant.User.ID)
	if after != before {
		t.Fatalf("wrong password changed account: before=%+v after=%+v", before, after)
	}
	var sessionsAfter int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sessions WHERE user_id = $1::uuid`, participant.User.ID).Scan(&sessionsAfter); err != nil {
		t.Fatal(err)
	}
	if sessionsAfter != sessionsBefore {
		t.Fatalf("wrong password rotated sessions: before=%d after=%d", sessionsBefore, sessionsAfter)
	}
	if me := h.doWithCookies("GET", "/v1/auth/me", nil, participant.Cookies); me.Code != 200 {
		t.Fatalf("wrong password revoked current session: %d %s", me.Code, me.Body)
	}
	if login := h.loginParticipant("wrong-current@example.com", "initial-password-12"); login.Code != 200 {
		t.Fatalf("old password no longer works: %d %s", login.Code, login.Body)
	}
	if login := h.loginParticipant("wrong-current@example.com", "new-final-pass-12"); login.Code != 401 {
		t.Fatalf("uncommitted new password works: %d %s", login.Code, login.Body)
	}
}

func TestPasswordChangeRollbackOnSessionInsertFailure(t *testing.T) {
	h := newIdentityHarness(t)
	participant := h.register(t, "rollback-password@example.com", "initial-password-12")
	second := h.loginParticipant("rollback-password@example.com", "initial-password-12")
	if second.Code != 200 {
		t.Fatalf("second login: %d %s", second.Code, second.Body)
	}
	pool := testPool(t)
	before := readParticipantAccountState(t, pool, participant.User.ID)
	dropTrigger := installSessionFailureTrigger(t, pool, "INSERT")

	rec := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "initial-password-12", "new_password": "new-final-pass-12",
	}, participant.Cookies)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"internal_error"`) || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("forced insertion failure: %d %s cookies=%v", rec.Code, rec.Body, rec.Result().Cookies())
	}
	assertNoAccountOrLibrarySecrets(t, rec.Body.String(), "initial-password-12", "new-final-pass-12", before.PasswordHash)
	after := readParticipantAccountState(t, pool, participant.User.ID)
	if after != before {
		t.Fatalf("password change partially committed account: before=%+v after=%+v", before, after)
	}
	var sessions int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sessions WHERE user_id = $1::uuid`, participant.User.ID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 2 {
		t.Fatalf("failed insertion changed old sessions: %d, want 2", sessions)
	}
	for name, cookies := range map[string][]*http.Cookie{"original": participant.Cookies, "second": second.Cookies} {
		if me := h.doWithCookies("GET", "/v1/auth/me", nil, cookies); me.Code != 200 {
			t.Fatalf("%s old session was revoked: %d %s", name, me.Code, me.Body)
		}
	}
	dropTrigger()
	if login := h.loginParticipant("rollback-password@example.com", "initial-password-12"); login.Code != 200 {
		t.Fatalf("old password login after rollback: %d %s", login.Code, login.Body)
	}
	if login := h.loginParticipant("rollback-password@example.com", "new-final-pass-12"); login.Code != 401 {
		t.Fatalf("new password login after rollback: %d %s", login.Code, login.Body)
	}
}

func TestPasswordChangeValidationAndRateLimit(t *testing.T) {
	now := time.Now()
	h := newIdentityHarnessWithOptions(t, Options{Now: func() time.Time { return now }})
	participant := h.register(t, "password-validation@example.com", "initial-password-12")
	pool := testPool(t)
	before := readParticipantAccountState(t, pool, participant.User.ID)

	for _, call := range []struct {
		body any
		want int
		code string
	}{
		{body: map[string]string{"current_password": "initial-password-12", "new_password": "short"}, want: 422, code: "invalid_password"},
		{body: map[string]string{"current_password": "initial-password-12", "new_password": strings.Repeat("x", 129)}, want: 422, code: "invalid_password"},
		{body: map[string]any{"current_password": "initial-password-12", "new_password": "new-final-pass-12", "session_token": "attacker-controlled"}, want: 400, code: "invalid_request"},
	} {
		rec := h.doWithCookies("POST", "/v1/auth/password/change", call.body, participant.Cookies)
		if rec.Code != call.want || !strings.Contains(rec.Body.String(), `"`+call.code+`"`) {
			t.Fatalf("validation: %d %s, want %d %s", rec.Code, rec.Body, call.want, call.code)
		}
		assertNoAccountOrLibrarySecrets(t, rec.Body.String(), "initial-password-12", "new-final-pass-12", "attacker-controlled", before.PasswordHash)
	}

	h = newIdentityHarnessWithOptions(t, Options{Now: func() time.Time { return now }, Limits: auth.RateLimits{
		Password: auth.RatePolicy{Limit: 1, Window: 90 * time.Second},
	}})
	participant = h.register(t, "password-rate-limit@example.com", "initial-password-12")
	pool = testPool(t)
	before = readParticipantAccountState(t, pool, participant.User.ID)
	wrong := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "wrong-password-12", "new_password": "new-final-pass-12",
	}, participant.Cookies)
	if wrong.Code != 401 {
		t.Fatalf("wrong password: %d %s", wrong.Code, wrong.Body)
	}
	limited := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "initial-password-12", "new_password": "new-final-pass-12",
	}, participant.Cookies)
	if limited.Code != 429 || limited.Header().Get("Retry-After") != "90" ||
		!strings.Contains(limited.Body.String(), `"rate_limited"`) || len(limited.Result().Cookies()) != 0 {
		t.Fatalf("password rate limit: %d %s Retry-After=%q cookies=%v", limited.Code, limited.Body, limited.Header().Get("Retry-After"), limited.Result().Cookies())
	}
	if after := readParticipantAccountState(t, pool, participant.User.ID); after != before {
		t.Fatalf("validation/rate limiting changed account: before=%+v after=%+v", before, after)
	}
	if me := h.doWithCookies("GET", "/v1/auth/me", nil, participant.Cookies); me.Code != 200 {
		t.Fatalf("failed changes revoked session: %d %s", me.Code, me.Body)
	}
}

func TestPasswordChangeSuccessResetsRateLimit(t *testing.T) {
	now := time.Now()
	h := newIdentityHarnessWithOptions(t, Options{Now: func() time.Time { return now }, Limits: auth.RateLimits{
		Password: auth.RatePolicy{Limit: 1, Window: time.Hour},
	}})
	participant := h.register(t, "password-limit-reset@example.com", "initial-password-12")
	first := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "initial-password-12", "new_password": "second-password-12",
	}, participant.Cookies)
	if first.Code != 200 {
		t.Fatalf("first change: %d %s", first.Code, first.Body)
	}
	second := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "second-password-12", "new_password": "third-password-12",
	}, first.Result().Cookies())
	if second.Code != 200 {
		t.Fatalf("successful change did not reset limiter: %d %s", second.Code, second.Body)
	}
}

func TestPasswordChangeSessionExpiryUsesFreshIssuanceTime(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Microsecond)
	current := start
	var reads []time.Time
	now := func() time.Time {
		current = current.Add(2 * time.Second)
		reads = append(reads, current)
		return current
	}
	h := newIdentityHarnessWithOptions(t, Options{TTL: time.Second, Now: now})
	participant := h.register(t, "fresh-password-expiry@example.com", "initial-password-12")
	// Keep the old session valid while the test clock advances through Argon2
	// and limiter reads; only the newly issued session is under test here.
	if _, err := testPool(t).Exec(context.Background(), `UPDATE sessions SET expires_at = $2 WHERE user_id = $1::uuid`,
		participant.User.ID, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	readCount := len(reads)
	rec := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "initial-password-12", "new_password": "new-final-pass-12",
	}, participant.Cookies)
	if rec.Code != 200 {
		t.Fatalf("change: %d %s", rec.Code, rec.Body)
	}
	changeReads := reads[readCount:]
	if len(changeReads) < 2 {
		t.Fatalf("clock reads=%v, want pre-issuance and issuance reads", changeReads)
	}
	issuedAt := changeReads[len(changeReads)-1]
	preIssuanceAt := changeReads[len(changeReads)-2]
	if issuedAt.Sub(preIssuanceAt) <= time.Second {
		t.Fatalf("issuance reads %v then %v are not separated beyond TTL", preIssuanceAt, issuedAt)
	}
	var sessionCookie *http.Cookie
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == auth.SessionCookie {
			sessionCookie = cookie
		}
		if cookie.MaxAge != 1 {
			t.Fatalf("cookie %s MaxAge=%d, want 1", cookie.Name, cookie.MaxAge)
		}
	}
	wantExpiry := issuedAt.Add(time.Second)
	// net/http serializes cookie Expires at whole-second precision; the stored
	// timestamptz retains the actual issuance clock's sub-second precision.
	if sessionCookie == nil || !sessionCookie.Expires.Equal(wantExpiry.Truncate(time.Second)) || !sessionCookie.Expires.After(issuedAt) {
		t.Fatalf("session cookie=%v, issuance=%v", sessionCookie, issuedAt)
	}
	stored, err := auth.NewRepository(testPool(t)).SessionByTokenHash(context.Background(), auth.HashToken(sessionCookie.Value))
	if err != nil {
		t.Fatal(err)
	}
	if !stored.ExpiresAt.Equal(wantExpiry) || !stored.ExpiresAt.After(issuedAt) {
		t.Fatalf("stored expiry=%v want=%v issuance=%v", stored.ExpiresAt, wantExpiry, issuedAt)
	}
}

func TestPasswordChangeRejectsRevokedSessionAfterReset(t *testing.T) {
	h := newIdentityHarness(t)
	participant := h.register(t, "reset-revocation@example.com", "initial-password-12")
	admin := h.loginAdmin(t, "reset-revocation-admin@example.com", "admin-password-12")
	reset := h.doAs(admin, "POST", "/v1/admin/participants/"+participant.User.ID+"/password-reset",
		map[string]string{"new_temporary_password": "temporary-pass-12"})
	if reset.Code != 200 {
		t.Fatalf("reset: %d %s", reset.Code, reset.Body)
	}
	old := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "initial-password-12", "new_password": "new-final-pass-12",
	}, participant.Cookies)
	if old.Code != 401 || !strings.Contains(old.Body.String(), `"unauthenticated"`) {
		t.Fatalf("reset left old session able to change password: %d %s", old.Code, old.Body)
	}
}
