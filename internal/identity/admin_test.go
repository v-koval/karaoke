package identity

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"karaoke/internal/auth"
)

func (h *identityHarness) loginAdmin(t *testing.T, email, password string) registered {
	t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testPool(t).Exec(context.Background(), `
		INSERT INTO users(email, password_hash, role, active, must_change_password)
		VALUES($1, $2, 'admin', true, false)`, auth.NormalizeEmail(email), hash); err != nil {
		t.Fatal(err)
	}
	rec := h.do("POST", "/v1/auth/login", map[string]string{"email": email, "password": password})
	result := registered{Cookies: rec.Result().Cookies(), Code: rec.Code, Body: rec.Body.String()}
	if rec.Code != http.StatusOK {
		t.Fatalf("admin login: %d %s", rec.Code, rec.Body)
	}
	decodeResponse(t, rec, &result.User)
	return result
}

type participantAccountState struct {
	Active             bool
	PasswordHash       string
	MustChangePassword bool
}

func readParticipantAccountState(t *testing.T, pool *pgxpool.Pool, id string) participantAccountState {
	t.Helper()
	var state participantAccountState
	if err := pool.QueryRow(context.Background(), `
		SELECT active, password_hash, must_change_password FROM users WHERE id = $1::uuid`, id).
		Scan(&state.Active, &state.PasswordHash, &state.MustChangePassword); err != nil {
		t.Fatal(err)
	}
	return state
}

func installSessionFailureTrigger(t *testing.T, pool *pgxpool.Pool, event string) func() {
	t.Helper()
	if event != "DELETE" && event != "INSERT" {
		t.Fatalf("unsupported trigger event %q", event)
	}
	name := "identity_test_block_session_" + strings.ToLower(event)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE OR REPLACE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'identity test forced session %s failure' USING ERRCODE = 'P0001';
		END;
		$$`, name, event)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON sessions`, name)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE TRIGGER %s BEFORE %s ON sessions
		FOR EACH ROW EXECUTE FUNCTION %s()`, name, event, name)); err != nil {
		t.Fatal(err)
	}
	drop := func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON sessions`, name))
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, name))
	}
	t.Cleanup(drop)
	return drop
}

func assertNoAccountOrLibrarySecrets(t *testing.T, body string, secrets ...string) {
	t.Helper()
	for _, forbidden := range append([]string{
		"password_hash", "$argon2id$", "private-library-sentinel", "private-artist-sentinel",
		`"favorites"`, `"history"`,
	}, secrets...) {
		if strings.Contains(body, forbidden) {
			t.Fatalf("response contains forbidden data %q: %s", forbidden, body)
		}
	}
}

func seedParticipantLibrary(t *testing.T, pool *pgxpool.Pool, participantID string) {
	t.Helper()
	const productionID = "11111111-2222-4333-8444-555555555555"
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO productions(id, title, artist, language, created_by)
		VALUES($1::uuid, 'private-library-sentinel', 'private-artist-sentinel', 'en', $2::uuid)`,
		productionID, participantID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM productions WHERE id = $1::uuid`, productionID)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO favorites(user_id, production_id) VALUES($1::uuid, $2::uuid)`, participantID, productionID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO history(user_id, production_id, last_opened_at)
		VALUES($1::uuid, $2::uuid, $3)`, participantID, productionID, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestDisableResetAndPasswordChangeRotateSessions(t *testing.T) {
	h := newIdentityHarness(t)
	participant := h.register(t, "lifecycle@example.com", "initial-password-12")
	admin := h.loginAdmin(t, "admin@example.com", "admin-password-12")

	rec := h.doAs(admin, "PATCH", "/v1/admin/participants/"+participant.User.ID, map[string]bool{"active": false})
	if rec.Code != 204 {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body)
	}
	if old := h.doWithCookies("GET", "/v1/auth/me", nil, participant.Cookies); old.Code != 401 {
		t.Fatalf("revoked session: %d", old.Code)
	}
	if login := h.loginParticipant("lifecycle@example.com", "initial-password-12"); login.Code != 401 {
		t.Fatalf("disabled login: %d", login.Code)
	}
	if enable := h.doAs(admin, "PATCH", "/v1/admin/participants/"+participant.User.ID, map[string]bool{"active": true}); enable.Code != 204 {
		t.Fatalf("enable: %d", enable.Code)
	}
	if old := h.doWithCookies("GET", "/v1/auth/me", nil, participant.Cookies); old.Code != 401 {
		t.Fatalf("enable restored a revoked session: %d", old.Code)
	}

	reset := h.doAs(admin, "POST", "/v1/admin/participants/"+participant.User.ID+"/password-reset",
		map[string]string{"new_temporary_password": "temporary-pass-12"})
	if reset.Code != 200 || !strings.Contains(reset.Body.String(), `"temporary_password":"temporary-pass-12"`) {
		t.Fatalf("reset: %d %s", reset.Code, reset.Body)
	}
	temporary := h.loginParticipant("lifecycle@example.com", "temporary-pass-12")
	if temporary.Code != 200 || !strings.Contains(temporary.Body, `"must_change_password":true`) {
		t.Fatalf("temporary login: %d %s", temporary.Code, temporary.Body)
	}
	if catalog := h.doWithCookies("GET", "/v1/catalog", nil, temporary.Cookies); catalog.Code != 403 ||
		!strings.Contains(catalog.Body.String(), `"password_change_required"`) {
		t.Fatalf("forced gate: %d", catalog.Code)
	}

	changed := h.doWithCookies("POST", "/v1/auth/password/change", map[string]string{
		"current_password": "temporary-pass-12", "new_password": "new-final-pass-12",
	}, temporary.Cookies)
	if changed.Code != 200 {
		t.Fatalf("change: %d %s", changed.Code, changed.Body)
	}
	assertNoAccountOrLibrarySecrets(t, changed.Body.String(), "temporary-pass-12", "new-final-pass-12")
	if old := h.doWithCookies("GET", "/v1/auth/me", nil, temporary.Cookies); old.Code != 401 {
		t.Fatalf("old session survived: %d", old.Code)
	}
	me := h.doWithCookies("GET", "/v1/auth/me", nil, changed.Result().Cookies())
	if me.Code != 200 || !strings.Contains(me.Body.String(), `"must_change_password":false`) {
		t.Fatalf("new session: %d %s", me.Code, me.Body)
	}
	if login := h.loginParticipant("lifecycle@example.com", "new-final-pass-12"); login.Code != 200 {
		t.Fatalf("new password login: %d %s", login.Code, login.Body)
	}
}

func TestParticipantAdminAuthorizationSafeListAndLibraryPreservation(t *testing.T) {
	h := newIdentityHarness(t)
	participant := h.register(t, "admin-target@example.com", "initial-password-12")
	newer := h.register(t, "admin-newer@example.com", "initial-password-12")
	editor := h.loginStaff(t, "admin-editor@example.com", "editor-password-12")
	admin := h.loginAdmin(t, "admin-owner@example.com", "admin-password-12")
	pool := testPool(t)
	seedParticipantLibrary(t, pool, participant.User.ID)
	if _, err := pool.Exec(context.Background(), `
		UPDATE users SET created_at = CASE id
			WHEN $1::uuid THEN $3::timestamptz
			WHEN $2::uuid THEN $4::timestamptz
		END WHERE id IN ($1::uuid, $2::uuid)`,
		participant.User.ID, newer.User.ID, time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	for _, actor := range []registered{editor, participant} {
		for _, call := range []struct {
			method string
			path   string
			body   any
		}{
			{method: "GET", path: "/v1/admin/participants"},
			{method: "PATCH", path: "/v1/admin/participants/" + participant.User.ID, body: map[string]bool{"active": false}},
			{method: "POST", path: "/v1/admin/participants/" + participant.User.ID + "/password-reset", body: map[string]string{"new_temporary_password": "temporary-pass-12"}},
		} {
			rec := h.doAs(actor, call.method, call.path, call.body)
			if rec.Code != 403 || !strings.Contains(rec.Body.String(), `"forbidden"`) {
				t.Fatalf("%s reached %s %s: %d %s", actor.User.Role, call.method, call.path, rec.Code, rec.Body)
			}
			assertNoAccountOrLibrarySecrets(t, rec.Body.String(), "temporary-pass-12")
		}
	}

	self := h.doAs(admin, "PATCH", "/v1/admin/participants/"+admin.User.ID, map[string]bool{"active": false})
	if self.Code != 403 || !strings.Contains(self.Body.String(), `"forbidden"`) {
		t.Fatalf("admin self-disable: %d %s", self.Code, self.Body)
	}
	if me := h.doAs(admin, "GET", "/v1/auth/me", nil); me.Code != 200 {
		t.Fatalf("self-disable changed admin session: %d %s", me.Code, me.Body)
	}
	for _, target := range []string{editor.User.ID, admin.User.ID, "00000000-0000-4000-8000-000000000099", "not-a-uuid"} {
		for _, call := range []struct {
			method string
			suffix string
			body   any
		}{
			{method: "PATCH", body: map[string]bool{"active": false}},
			{method: "POST", suffix: "/password-reset", body: map[string]string{"new_temporary_password": "temporary-pass-12"}},
		} {
			if target == admin.User.ID && call.method == "PATCH" {
				continue // The explicit self-disable case above returns 403.
			}
			rec := h.doAs(admin, call.method, "/v1/admin/participants/"+target+call.suffix, call.body)
			if rec.Code != 404 || !strings.Contains(rec.Body.String(), `"not_found"`) {
				t.Fatalf("nonparticipant %s %s: %d %s", call.method, target, rec.Code, rec.Body)
			}
			assertNoAccountOrLibrarySecrets(t, rec.Body.String(), "temporary-pass-12")
		}
	}

	list := h.doAs(admin, "GET", "/v1/admin/participants", nil)
	if list.Code != 200 || list.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list: %d %s headers=%v", list.Code, list.Body, list.Header())
	}
	assertNoAccountOrLibrarySecrets(t, list.Body.String())
	var response struct {
		Items []map[string]any `json:"items"`
	}
	decodeResponse(t, list, &response)
	if len(response.Items) != 2 {
		t.Fatalf("list items=%v", response.Items)
	}
	if response.Items[0]["id"] != newer.User.ID || response.Items[1]["id"] != participant.User.ID {
		t.Fatalf("list order=%v", response.Items)
	}
	for _, item := range response.Items {
		if len(item) != 5 || item["email"] == "" || item["active"] != true || item["must_change_password"] != false || item["created_at"] == "" {
			t.Fatalf("unsafe or incomplete list item: %v", item)
		}
	}
	if strings.Contains(list.Body.String(), editor.User.Email) || strings.Contains(list.Body.String(), admin.User.Email) {
		t.Fatalf("staff account leaked into participant list: %s", list.Body)
	}

	disable := h.doAs(admin, "PATCH", "/v1/admin/participants/"+participant.User.ID, map[string]bool{"active": false})
	if disable.Code != 204 {
		t.Fatalf("disable with library: %d %s", disable.Code, disable.Body)
	}
	var favorites, history int
	if err := pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM favorites WHERE user_id = $1::uuid),
		(SELECT count(*) FROM history WHERE user_id = $1::uuid)`, participant.User.ID).Scan(&favorites, &history); err != nil {
		t.Fatal(err)
	}
	if favorites != 1 || history != 1 {
		t.Fatalf("disable removed library rows: favorites=%d history=%d", favorites, history)
	}
}

func TestParticipantAdminRollbackOnSessionDeleteFailure(t *testing.T) {
	for _, operation := range []string{"disable", "reset"} {
		t.Run(operation, func(t *testing.T) {
			h := newIdentityHarness(t)
			participant := h.register(t, "rollback-"+operation+"@example.com", "initial-password-12")
			admin := h.loginAdmin(t, "rollback-"+operation+"-admin@example.com", "admin-password-12")
			pool := testPool(t)
			before := readParticipantAccountState(t, pool, participant.User.ID)
			installSessionFailureTrigger(t, pool, "DELETE")

			var recBody string
			var code int
			if operation == "disable" {
				rec := h.doAs(admin, "PATCH", "/v1/admin/participants/"+participant.User.ID, map[string]bool{"active": false})
				code, recBody = rec.Code, rec.Body.String()
			} else {
				rec := h.doAs(admin, "POST", "/v1/admin/participants/"+participant.User.ID+"/password-reset",
					map[string]string{"new_temporary_password": "temporary-pass-12"})
				code, recBody = rec.Code, rec.Body.String()
			}
			if code != 500 || !strings.Contains(recBody, `"internal_error"`) {
				t.Fatalf("forced %s failure: %d %s", operation, code, recBody)
			}
			assertNoAccountOrLibrarySecrets(t, recBody, "initial-password-12", "temporary-pass-12", before.PasswordHash)
			after := readParticipantAccountState(t, pool, participant.User.ID)
			if after != before {
				t.Fatalf("%s partially committed account: before=%+v after=%+v", operation, before, after)
			}
			if me := h.doWithCookies("GET", "/v1/auth/me", nil, participant.Cookies); me.Code != 200 {
				t.Fatalf("%s rolled back account but deleted old session: %d %s", operation, me.Code, me.Body)
			}
		})
	}
}

func TestParticipantAdminValidationAndRateLimit(t *testing.T) {
	now := time.Now()
	h := newIdentityHarnessWithOptions(t, Options{Now: func() time.Time { return now }, Limits: auth.RateLimits{
		Admin: auth.RatePolicy{Limit: 1, Window: 90 * time.Second},
	}})
	participant := h.register(t, "admin-validation@example.com", "initial-password-12")
	admin := h.loginAdmin(t, "admin-validation-admin@example.com", "admin-password-12")
	for _, call := range []struct {
		method string
		path   string
		body   any
		want   int
		code   string
	}{
		{method: "PATCH", path: "/v1/admin/participants/" + participant.User.ID, body: map[string]any{}, want: 422, code: "invalid_active"},
		{method: "PATCH", path: "/v1/admin/participants/" + participant.User.ID, body: map[string]any{"active": true, "role": "admin"}, want: 400, code: "invalid_request"},
		{method: "POST", path: "/v1/admin/participants/" + participant.User.ID + "/password-reset", body: map[string]string{"new_temporary_password": "short"}, want: 422, code: "invalid_password"},
		{method: "POST", path: "/v1/admin/participants/" + participant.User.ID + "/password-reset", body: map[string]any{"new_temporary_password": "temporary-pass-12", "role": "admin"}, want: 400, code: "invalid_request"},
	} {
		rec := h.doAs(admin, call.method, call.path, call.body)
		if rec.Code != call.want || !strings.Contains(rec.Body.String(), `"`+call.code+`"`) {
			t.Fatalf("validation %s: %d %s, want %d %s", call.method, rec.Code, rec.Body, call.want, call.code)
		}
		assertNoAccountOrLibrarySecrets(t, rec.Body.String(), "temporary-pass-12")
	}

	missing := h.doAs(admin, "GET", "/v1/admin/participants", nil)
	if missing.Code != 200 {
		t.Fatalf("first admin request: %d %s", missing.Code, missing.Body)
	}
	// A successful action resets its own limiter key. A failed action consumes it.
	failed := h.doAs(admin, "PATCH", "/v1/admin/participants/00000000-0000-4000-8000-000000000099", map[string]bool{"active": false})
	if failed.Code != 404 {
		t.Fatalf("missing participant: %d %s", failed.Code, failed.Body)
	}
	limited := h.doAs(admin, "GET", "/v1/admin/participants", nil)
	if limited.Code != 429 || limited.Header().Get("Retry-After") != "90" ||
		!strings.Contains(limited.Body.String(), `"rate_limited"`) {
		t.Fatalf("admin rate limit: %d %s Retry-After=%q", limited.Code, limited.Body, limited.Header().Get("Retry-After"))
	}
}
