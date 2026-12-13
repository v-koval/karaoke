package imagesearch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func init() { allowAnyPort = true }

func TestPublicAddressPolicy(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.1.1",
		"0.0.0.0", "100.64.0.1", "224.0.0.1", "255.255.255.255", "::1", "fe80::1", "fc00::1", "::",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "ff02::1"} {
		if isPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s must be refused", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "93.184.216.34", "2606:4700::1111", "::ffff:8.8.8.8"} {
		if !isPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s must be allowed", s)
		}
	}
}

// testFetcher admits the loopback test server but keeps every other rule.
func testFetcher(srv *httptest.Server) *Fetcher {
	f := NewFetcher()
	f.allowAddr = func(a netip.Addr) bool { return a.IsLoopback() }
	f.transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	return f
}

func TestFetchRefusesLoopbackByDefault(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("x")) }))
	defer srv.Close()
	f := NewFetcher()
	f.transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	if _, _, err := f.Get(context.Background(), srv.URL, 10); err == nil {
		t.Fatal("loopback must be refused by the default dial policy")
	}
}

func TestFetchRefusesHTTPAndUserinfo(t *testing.T) {
	f := NewFetcher()
	for _, u := range []string{"http://example.com/a", "https://u:p@example.com/a", "ftp://example.com"} {
		if _, _, err := f.Get(context.Background(), u, 10); err == nil {
			t.Errorf("%s must be refused", u)
		}
	}
}

func TestCheckURLPort(t *testing.T) {
	allowAnyPort = false
	defer func() { allowAnyPort = true }()
	for u, ok := range map[string]bool{
		"https://example.com/a":      true,
		"https://example.com:443/a":  true,
		"https://example.com:8443/a": false,
	} {
		pu, _ := url.Parse(u)
		if got := checkURL(pu) == nil; got != ok {
			t.Errorf("%s: allowed=%v want %v", u, got, ok)
		}
	}
}

func TestFetchBoundsBody(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte(strings.Repeat("a", 11)))
	}))
	defer srv.Close()
	f := testFetcher(srv)
	if _, _, err := f.Get(context.Background(), srv.URL, 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	body, ctype, err := f.Get(context.Background(), srv.URL, 11)
	if err != nil || len(body) != 11 || ctype != "image/png" {
		t.Fatalf("got %d %q %v", len(body), ctype, err)
	}
}

func TestFetchSendsGenericHeadersOnly(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != UserAgent || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" {
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	if _, _, err := testFetcher(srv).Get(context.Background(), srv.URL, 10); err != nil {
		t.Fatal(err)
	}
}

func TestFetchRedirects(t *testing.T) {
	var srv *httptest.Server
	hops := 0
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loop":
			hops++
			http.Redirect(w, r, srv.URL+"/loop", http.StatusFound)
		case "/plain":
			http.Redirect(w, r, strings.Replace(srv.URL, "https", "http", 1)+"/ok", http.StatusFound)
		case "/two":
			http.Redirect(w, r, srv.URL+"/ok", http.StatusTemporaryRedirect)
		default:
			w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()
	f := testFetcher(srv)
	if _, _, err := f.Get(context.Background(), srv.URL+"/loop", 10); err == nil || hops > MaxRedirects+1 {
		t.Fatalf("redirect loop must stop after %d hops: %v (%d)", MaxRedirects, err, hops)
	}
	if _, _, err := f.Get(context.Background(), srv.URL+"/plain", 10); err == nil {
		t.Fatal("redirect to http must be refused")
	}
	if b, _, err := f.Get(context.Background(), srv.URL+"/two", 10); err != nil || string(b) != "ok" {
		t.Fatalf("one redirect must be followed: %q %v", b, err)
	}
}

func TestFetchNon200IsAnError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(424) }))
	defer srv.Close()
	_, _, err := testFetcher(srv).Get(context.Background(), srv.URL, 10)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 424 {
		t.Fatalf("want StatusError 424, got %v", err)
	}
}
