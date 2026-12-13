package imagesearch

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func init() { allowAnyPort = true }

func TestPublicAddressPolicy(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.1.1",
		"0.0.0.0", "100.64.0.1", "224.0.0.1", "255.255.255.255", "::1", "fe80::1", "fc00::1", "::",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "ff02::1",
		"64:ff9b::a00:1", "64:ff9b:1::a00:1", "2002:a00:1::1", "2001:0:a00:1::1", "::7f00:1", "100::1", "2001:db8::1",
		"0.1.2.3", "240.0.0.1", "198.18.0.1", "198.19.255.1", "192.0.0.8",
		"fec0::1", "feff::1", "192.0.2.1", "198.51.100.7", "203.0.113.200"} {
		if isPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s must be refused", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "93.184.216.34", "2606:4700::1111", "::ffff:8.8.8.8", "1.1.1.1", "198.20.0.1"} {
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
	if _, _, err := f.Get(context.Background(), srv.URL, 10); !errors.Is(err, ErrRefused) {
		t.Fatalf("loopback must be refused by the default dial policy, got %v", err)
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

// TestCheckURLPort mutates a package global: it must not use t.Parallel.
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

func noURL(t *testing.T, err error, srv *httptest.Server) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	host := strings.TrimPrefix(srv.URL, "https://")
	if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), host) {
		t.Fatalf("error leaks the URL: %v", err)
	}
}

func TestFetchDropsReferer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			http.Redirect(w, r, "/b", http.StatusFound)
			return
		}
		if r.Header.Get("Referer") != "" {
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	if _, _, err := testFetcher(srv).Get(context.Background(), srv.URL+"/a?q=secret", 10); err != nil {
		t.Fatal(err)
	}
}

func TestFetchRedirectLimitIsExactlyFive(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if n == 0 {
			w.Write([]byte("ok"))
			return
		}
		http.Redirect(w, r, srv.URL+"/"+strconv.Itoa(n-1), http.StatusFound)
	}))
	defer srv.Close()
	f := testFetcher(srv)
	if b, _, err := f.Get(context.Background(), srv.URL+"/5", 10); err != nil || string(b) != "ok" {
		t.Fatalf("5 redirects must succeed: %v", err)
	}
	_, _, err := f.Get(context.Background(), srv.URL+"/6", 10)
	noURL(t, err, srv)
}

func TestFetchRedialIsChecked(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			http.Redirect(w, r, srv.URL+"/b", http.StatusFound)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	f := testFetcher(srv)
	f.transport.DisableKeepAlives = true
	dials := 0
	f.allowAddr = func(a netip.Addr) bool { dials++; return dials == 1 && a.IsLoopback() }
	_, _, err := f.Get(context.Background(), srv.URL+"/a", 10)
	noURL(t, err, srv)
	if dials < 2 {
		t.Fatalf("the redirect target must be dialled and checked again, dials=%d", dials)
	}
}

func TestFetchErrorsNeverContainURL(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(srv.URL, "https", "http", 1), http.StatusFound)
	}))
	defer srv.Close()
	f := NewFetcher() // default policy: loopback refused
	f.transport.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	_, _, err := f.Get(context.Background(), srv.URL, 10)
	noURL(t, err, srv)
	_, _, err = testFetcher(srv).Get(context.Background(), srv.URL, 10)
	noURL(t, err, srv)
}

func TestFetchContextAndLimit(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte(strings.Repeat("a", 100)))
	}))
	defer srv.Close()
	f := testFetcher(srv)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := f.Get(ctx, srv.URL, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	for _, l := range []int64{0, -1, math.MaxInt64} {
		if _, _, err := f.Get(context.Background(), srv.URL, l); err == nil {
			t.Errorf("limit %d must be refused", l)
		}
	}
	if _, _, err := f.Get(context.Background(), srv.URL, 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
}

func TestFetchBodyReadReturnsContextError(t *testing.T) {
	flushed := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		close(flushed)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-flushed; time.Sleep(100 * time.Millisecond); cancel() }()
	if _, _, err := testFetcher(srv).Get(ctx, srv.URL, 1000); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled from the body read, got %v", err)
	}
}

// MusicBrainz asks for "Application/version ( contact )" and refuses other forms.
func TestUserAgentFollowsMusicBrainzFormat(t *testing.T) {
	if UserAgent != "karaoke-editor/1.0 ( local-install )" {
		t.Fatalf("UserAgent = %q", UserAgent)
	}
}
