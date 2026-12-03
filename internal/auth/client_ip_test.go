package auth

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestClientIPTrustsOnlyConfiguredProxyHops(t *testing.T) {
	resolver := NewClientIPResolver([]netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8::/32"),
	})
	for _, tc := range []struct{ name, remote, xff, forwarded, want string }{
		{"direct spoof ignored", "192.0.2.10:1234", "203.0.113.99", "", "192.0.2.10"},
		{"one trusted hop", "10.0.0.2:1234", "203.0.113.99", "", "203.0.113.99"},
		{"right to left untrusted boundary", "10.0.0.2:1234", "198.51.100.8, 192.0.2.20", "", "192.0.2.20"},
		{"all trusted", "10.0.0.2:1234", "203.0.113.99, 10.1.2.3", "", "203.0.113.99"},
		{"malformed fails closed", "10.0.0.2:1234", "not-an-ip", "", "10.0.0.2"},
		{"Forwarded ignored", "10.0.0.2:1234", "", "for=203.0.113.99", "10.0.0.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/v1/auth/login", nil)
			r.RemoteAddr = tc.remote
			r.Header.Set("X-Forwarded-For", tc.xff)
			r.Header.Set("Forwarded", tc.forwarded)
			if got := resolver.ClientIP(r); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestHandlerUsesInjectedClientIPResolver(t *testing.T) {
	st := newFakeStore()
	st.addUser("person@example.com", RoleParticipant, true)
	now := time.Unix(1000, 0)
	svc := NewService(st, Options{
		Now:      func() time.Time { return now },
		ClientIP: NewClientIPResolver([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}),
		RateLimits: RateLimits{
			Login:   RatePolicy{Limit: 10, Window: time.Minute},
			LoginIP: RatePolicy{Limit: 1, Window: time.Minute},
		},
	})
	mux := http.NewServeMux()
	NewHandler(svc).Register(mux)

	login := func(xff string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"email":"person@example.com","password":"wrong"}`))
		r.RemoteAddr = "10.0.0.2:1234"
		r.Header.Set("X-Forwarded-For", xff)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := login("203.0.113.99"); w.Code != http.StatusUnauthorized {
		t.Fatalf("first client: %d %s", w.Code, w.Body)
	}
	if w := login("203.0.113.100"); w.Code != http.StatusUnauthorized {
		t.Fatalf("independent forwarded client: %d %s", w.Code, w.Body)
	}
	if w := login("203.0.113.99"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("original forwarded client must be limited: %d %s", w.Code, w.Body)
	}
}
