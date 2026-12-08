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

func TestClientIPReadsAllForwardedFieldLines(t *testing.T) {
	resolver := NewClientIPResolver([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	t.Run("attacker first line rotation", func(t *testing.T) {
		for _, attacker := range []string{"203.0.113.99", "203.0.113.100"} {
			r := httptest.NewRequest("POST", "/v1/auth/login", nil)
			r.RemoteAddr = "10.0.0.2:1234"
			r.Header.Add("X-Forwarded-For", attacker)
			r.Header.Add("X-Forwarded-For", "198.51.100.8")
			if got := resolver.ClientIP(r); got != "198.51.100.8" {
				t.Fatalf("attacker %s controlled result %s", attacker, got)
			}
		}
	})
	t.Run("malformed later line fails closed", func(t *testing.T) {
		r := httptest.NewRequest("POST", "/v1/auth/login", nil)
		r.RemoteAddr = "10.0.0.2:1234"
		r.Header.Add("X-Forwarded-For", "203.0.113.99")
		r.Header.Add("X-Forwarded-For", "not-an-ip")
		if got := resolver.ClientIP(r); got != "10.0.0.2" {
			t.Fatalf("got %s want socket address", got)
		}
	})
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

func TestRateLimitClientGroupsAddresses(t *testing.T) {
	resolver := NewClientIPResolver([]netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8:ffff::/48"),
	})
	key := func(remote, xff string) string {
		r := httptest.NewRequest("POST", "/v1/auth/login", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return resolver.RateLimitClient(r)
	}
	for _, tc := range []struct{ name, remote, xff, want string }{
		{"IPv4", "192.0.2.10:1234", "", "192.0.2.10"},
		{"IPv4-mapped IPv6 unmapped", "[::ffff:192.0.2.10]:1234", "", "192.0.2.10"},
		{"IPv6 masked to /64", "[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:443", "", "2001:db8:1:2::/64"},
		{"IPv6 zone dropped", "[fe80::1%eth0]:443", "", "fe80::/64"},
		{"trusted IPv4 proxy, IPv6 client", "10.0.0.2:1234", "2001:db8:5:6:7:8:9:a", "2001:db8:5:6::/64"},
		{"trusted IPv6 proxy, mapped client", "[2001:db8:ffff::1]:1234", "::ffff:198.51.100.8", "198.51.100.8"},
		{"untrusted peer header ignored", "[2001:db8:9:9::1]:1234", "203.0.113.99", "2001:db8:9:9::/64"},
		{"unparseable peer", "not-an-address", "", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := key(tc.remote, tc.xff); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
	same1 := key("[2001:db8:1:2::1]:1", "")
	same2 := key("[2001:db8:1:2:ffff:ffff:ffff:ffff]:2", "")
	if same1 != same2 {
		t.Fatalf("one /64 produced different keys: %q %q", same1, same2)
	}
	if other := key("[2001:db8:1:3::1]:1", ""); other == same1 {
		t.Fatalf("different /64s share key %q", other)
	}
	if key("10.0.0.2:1", "2001:db8:1:2::abcd") != same1 {
		t.Fatal("forwarded and direct clients in one /64 must share a key")
	}
	// ClientIP still reports the full address for diagnostics.
	r := httptest.NewRequest("POST", "/", nil)
	r.RemoteAddr = "[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:443"
	if got := resolver.ClientIP(r); got != "2001:db8:1:2:aaaa:bbbb:cccc:dddd" {
		t.Fatalf("ClientIP=%q", got)
	}
}

func TestLoginIPLimitGroupsIPv6Slash64(t *testing.T) {
	st := newFakeStore()
	now := time.Unix(1000, 0)
	svc := NewService(st, Options{
		Now: func() time.Time { return now },
		RateLimits: RateLimits{
			Login:   RatePolicy{Limit: 10, Window: time.Minute},
			LoginIP: RatePolicy{Limit: 2, Window: time.Minute},
		},
	})
	mux := http.NewServeMux()
	NewHandler(svc).Register(mux)
	login := func(remote, email string) int {
		r := httptest.NewRequest("POST", "/v1/auth/login", strings.NewReader(`{"email":"`+email+`","password":"wrong"}`))
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	// Rotating addresses inside one /64 shares the per-IP budget.
	for i, remote := range []string{"[2001:db8:1:2::1]:1", "[2001:db8:1:2::2]:1"} {
		if code := login(remote, "nobody@example.com"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, code)
		}
	}
	if code := login("[2001:db8:1:2:ffff::3]:1", "other@example.com"); code != http.StatusTooManyRequests {
		t.Fatalf("rotated address in same /64: %d, want 429", code)
	}
	if code := login("[2001:db8:1:3::1]:1", "nobody@example.com"); code != http.StatusUnauthorized {
		t.Fatalf("different /64: %d, want 401", code)
	}
}
