package identity

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"karaoke/internal/auth"
)

// clientRecordingAPI records the client identity every handler passes to the
// per-IP rate limiters.
type clientRecordingAPI struct{ clients []string }

func (a *clientRecordingAPI) IssueChallenge(_ context.Context, client string) (Challenge, error) {
	a.clients = append(a.clients, client)
	return Challenge{ID: "challenge-id", Challenge: "challenge", Difficulty: 18}, nil
}

func (a *clientRecordingAPI) Register(_ context.Context, client string, _ RegistrationRequest) (RegistrationResult, error) {
	a.clients = append(a.clients, client)
	return RegistrationResult{}, auth.ErrPasswordServiceBusy
}

func (a *clientRecordingAPI) ChangePassword(_ context.Context, _ auth.User, client string, _ ChangePasswordRequest) (RegistrationResult, error) {
	a.clients = append(a.clients, client)
	return RegistrationResult{}, auth.ErrPasswordServiceBusy
}

func (a *clientRecordingAPI) ListParticipants(context.Context, auth.User) ([]ParticipantAccount, error) {
	return nil, nil
}

func (a *clientRecordingAPI) SetParticipantActive(context.Context, auth.User, string, bool) error {
	return nil
}

func (a *clientRecordingAPI) ResetParticipantPassword(context.Context, auth.User, string, string) (string, error) {
	return "", nil
}

func (a *clientRecordingAPI) CreateParticipant(context.Context, auth.User, string) (CreatedParticipant, error) {
	return CreatedParticipant{}, nil
}

func TestIdentityHandlersUseGroupedRateLimitClient(t *testing.T) {
	api := &clientRecordingAPI{}
	resolver := auth.NewClientIPResolver([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	h := NewHandler(api, HandlerOptions{ClientIP: resolver})
	mux := http.NewServeMux()
	h.Register(mux)
	request := func(path, body, remote, xff string) *http.Request {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	mux.ServeHTTP(httptest.NewRecorder(), request("/v1/auth/register/challenge", "", "[2001:db8:1:2::10]:1", ""))
	mux.ServeHTTP(httptest.NewRecorder(), request("/v1/auth/register",
		`{"email":"a@example.com","password":"long-enough-password","challenge_id":"x","challenge":"y","nonce":"0"}`,
		"10.0.0.2:1", "2001:db8:1:2::20"))
	// The password route needs RequireUser; call the handler directly.
	h.changePassword(httptest.NewRecorder(), request("/v1/auth/password/change",
		`{"current_password":"old-password-value","new_password":"new-password-value"}`, "[::ffff:192.0.2.7]:1", ""))
	want := []string{"2001:db8:1:2::/64", "2001:db8:1:2::/64", "192.0.2.7"}
	if len(api.clients) != len(want) {
		t.Fatalf("clients=%q want %q", api.clients, want)
	}
	for i := range want {
		if api.clients[i] != want[i] {
			t.Fatalf("clients=%q want %q", api.clients, want)
		}
	}
}
