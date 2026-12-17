package identity

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"karaoke/internal/auth"
)

type createdResponse struct {
	Participant       ParticipantAccount `json:"participant"`
	TemporaryPassword string             `json:"temporary_password"`
}

func TestNewTemporaryPasswordShape(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		password, err := newTemporaryPassword()
		if err != nil {
			t.Fatal(err)
		}
		if len(password) != temporaryPasswordLength {
			t.Fatalf("length %d: %q", len(password), password)
		}
		if err := auth.ValidateNewPassword(password); err != nil {
			t.Fatalf("server rejects its own temporary password %q: %v", password, err)
		}
		for _, r := range password {
			if !strings.ContainsRune(temporaryPasswordAlphabet, r) || strings.ContainsRune("0O1lI", r) {
				t.Fatalf("unexpected character %q in %q", r, password)
			}
		}
		if seen[password] {
			t.Fatalf("repeated password %q", password)
		}
		seen[password] = true
	}
}

func TestParticipantAdminCreate(t *testing.T) {
	h := newIdentityHarness(t)
	admin := h.loginAdmin(t, "create-admin@example.com", "admin-password-12")

	rec := h.doAs(admin, "POST", "/v1/admin/participants", map[string]string{"email": "  New.Guest@Example.com "})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q", got)
	}
	var created createdResponse
	decodeResponse(t, rec, &created)
	p := created.Participant
	if p.ID == "" || p.Email != "new.guest@example.com" || !p.Active || !p.MustChangePassword || p.CreatedAt.IsZero() {
		t.Fatalf("participant %+v", p)
	}
	if len(created.TemporaryPassword) != temporaryPasswordLength {
		t.Fatalf("temporary password %q", created.TemporaryPassword)
	}

	// The account is a participant, listed, and nothing but the hash is stored.
	state := readParticipantAccountState(t, testPool(t), p.ID)
	if state.PasswordHash == created.TemporaryPassword || !strings.HasPrefix(state.PasswordHash, "$argon2id$") {
		t.Fatalf("password stored as %q", state.PasswordHash)
	}
	list := h.doAs(admin, "GET", "/v1/admin/participants", nil)
	if !strings.Contains(list.Body.String(), p.ID) {
		t.Fatalf("created participant not listed: %s", list.Body)
	}

	// No session is issued on creation; the participant logs in with the
	// temporary password and must change it before anything else.
	login := h.loginParticipant("new.guest@example.com", created.TemporaryPassword)
	if login.Code != http.StatusOK || !login.User.MustChangePassword || login.User.Role != auth.RoleParticipant {
		t.Fatalf("login: %d %+v %s", login.Code, login.User, login.Body)
	}
	if change := h.doAs(login, "POST", "/v1/auth/password/change", map[string]string{
		"current_password": created.TemporaryPassword, "new_password": "participant-own-12",
	}); change.Code != http.StatusOK {
		t.Fatalf("password change: %d %s", change.Code, change.Body)
	}

	// An email used by any account, staff included, is reported to the admin.
	for _, email := range []string{"NEW.GUEST@example.com", "create-admin@example.com"} {
		dup := h.doAs(admin, "POST", "/v1/admin/participants", map[string]string{"email": email})
		if dup.Code != http.StatusConflict || !strings.Contains(dup.Body.String(), `"account_exists"`) {
			t.Fatalf("duplicate %s: %d %s", email, dup.Code, dup.Body)
		}
	}
}

func TestParticipantAdminCreateValidationAndAuthorization(t *testing.T) {
	h := newIdentityHarness(t)
	admin := h.loginAdmin(t, "create-validation-admin@example.com", "admin-password-12")
	editor := h.loginStaff(t, "create-editor@example.com", "editor-password-12")
	participant := h.register(t, "create-participant@example.com", "participant-pass-12")

	for _, actor := range []registered{editor, participant} {
		rec := h.doAs(actor, "POST", "/v1/admin/participants", map[string]string{"email": "nope@example.com"})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s create: %d %s", actor.User.Role, rec.Code, rec.Body)
		}
	}
	if rec := h.do("POST", "/v1/admin/participants", map[string]string{"email": "anon@example.com"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous create: %d %s", rec.Code, rec.Body)
	}

	cases := []struct {
		body any
		want int
		code string
	}{
		{map[string]string{"email": "not-an-email"}, http.StatusUnprocessableEntity, "invalid_email"},
		{map[string]string{"email": "Name <x@example.com>"}, http.StatusUnprocessableEntity, "invalid_email"},
		{map[string]string{"email": ""}, http.StatusUnprocessableEntity, "invalid_email"},
		{map[string]any{"email": "x@example.com", "role": "admin"}, http.StatusBadRequest, "invalid_request"},
		{map[string]any{"email": "x@example.com", "password": "chosen-by-admin"}, http.StatusBadRequest, "invalid_request"},
	}
	for _, c := range cases {
		rec := h.doAs(admin, "POST", "/v1/admin/participants", c.body)
		if rec.Code != c.want || !strings.Contains(rec.Body.String(), `"`+c.code+`"`) {
			t.Fatalf("%v: %d %s", c.body, rec.Code, rec.Body)
		}
	}
	var count int
	if err := testPool(t).QueryRow(context.Background(),
		`SELECT count(*) FROM users WHERE email IN ('nope@example.com','anon@example.com','x@example.com')`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rejected requests created %d accounts", count)
	}
}

func TestRegistrationDisabled(t *testing.T) {
	enabled := newIdentityHarness(t)
	if rec := enabled.do("GET", "/v1/auth/register/status", nil); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"enabled":true}` || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("enabled status: %d %q %q", rec.Code, rec.Body, rec.Header().Get("Cache-Control"))
	}

	// Solve a challenge while registration is still open, then close it: the
	// valid proof must not be accepted either.
	open := enabled.newRegistration("late@example.com", "late-password-12")

	h := newIdentityHarnessWithOptions(t, Options{RegistrationDisabled: true})
	if rec := h.do("GET", "/v1/auth/register/status", nil); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"enabled":false}` {
		t.Fatalf("disabled status: %d %s", rec.Code, rec.Body)
	}
	if rec := h.do("POST", "/v1/auth/register/challenge", nil); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), `"registration_disabled"`) {
		t.Fatalf("challenge: %d %s", rec.Code, rec.Body)
	}
	if rec := h.do("POST", "/v1/auth/register", open); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), `"registration_disabled"`) {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}

	// The admin can still add participants.
	admin := h.loginAdmin(t, "closed-admin@example.com", "admin-password-12")
	rec := h.doAs(admin, "POST", "/v1/admin/participants", map[string]string{"email": "invited@example.com"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create with registration closed: %d %s", rec.Code, rec.Body)
	}
	var created createdResponse
	decodeResponse(t, rec, &created)
	if login := h.loginParticipant("invited@example.com", created.TemporaryPassword); login.Code != http.StatusOK {
		t.Fatalf("invited login: %d %s", login.Code, login.Body)
	}
}
