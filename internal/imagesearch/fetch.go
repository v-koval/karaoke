// Package imagesearch finds background pictures for a production (album covers
// from Cover Art Archive and Deezer, CC pictures from Openverse) on an editor's
// request. Only the production's title and artist leave the API, and every
// request goes through Fetcher: https to public addresses only.
package imagesearch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

const (
	UserAgent    = "karaoke-editor/1.0 ( local-install )" // MusicBrainz requires "app/version ( contact )"
	MaxRedirects = 5
)

var (
	ErrTooLarge = errors.New("response too large")
	// ErrRefused means the dial-time policy rejected the destination address.
	ErrRefused = errors.New("address refused")

	// refusedPrefixes lists non-public ranges beyond what netip classifies,
	// including IPv6 forms that embed an IPv4 address. NAT64 (64:ff9b::/96) is
	// refused wholesale, so an IPv6-only network that reaches IPv4 through DNS64
	// cannot use this fetcher (known limitation).
	refusedPrefixes = parsePrefixes(
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "2002::/16", "2001::/32", "100::/64", "2001:db8::/32",
		"fec0::/10", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
	)

	// allowAnyPort lets tests reach httptest servers on random ports. It is set
	// only from a _test.go file; production always requires port 443.
	allowAnyPort = false
)

// StatusError is a non-200 response; it never carries the URL.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("unexpected status %d", e.Code) }

func parsePrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// isPublic reports whether a dialled address is a global unicast public one.
func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range refusedPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Fetcher is a private HTTPS client: no proxy, no cookies, public addresses only.
// It is safe for concurrent use.
type Fetcher struct {
	client    *http.Client
	transport *http.Transport
	allowAddr func(netip.Addr) bool
}

func NewFetcher() *Fetcher {
	f := &Fetcher{allowAddr: isPublic}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !f.allowAddr(ap.Addr()) {
			return ErrRefused
		}
		return nil
	}}
	f.transport = &http.Transport{
		Proxy:                 nil, // a proxy would bypass the dial check
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxIdleConns:          10,
		IdleConnTimeout:       60 * time.Second,
	}
	f.client = &http.Client{Transport: f.transport, Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			req.Header.Del("Referer") // the previous URL carries the search query
			if len(via) > MaxRedirects {
				return errors.New("too many redirects")
			}
			return checkURL(req.URL)
		}}
	return f
}

func checkURL(u *url.URL) error {
	if u.Scheme != "https" || u.User != nil || u.Hostname() == "" ||
		(u.Port() != "" && u.Port() != "443" && !allowAnyPort) {
		return errors.New("only https URLs on port 443 are fetched")
	}
	return nil
}

// Get fetches rawURL and returns at most limit bytes; a longer body is ErrTooLarge.
func (f *Fetcher) Get(ctx context.Context, rawURL string, limit int64) ([]byte, string, error) {
	if limit <= 0 || limit == math.MaxInt64 {
		return nil, "", errors.New("invalid limit")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", errors.New("invalid URL")
	}
	if err := checkURL(u); err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", errors.New("invalid URL")
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := f.client.Do(req)
	if err != nil {
		// never wrap: url.Error carries the URL
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if errors.Is(err, ErrRefused) {
			return nil, "", ErrRefused
		}
		return nil, "", errors.New("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", &StatusError{Code: resp.StatusCode}
	}
	if resp.ContentLength > limit {
		return nil, "", ErrTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", errors.New("read failed")
	}
	if int64(len(body)) > limit {
		return nil, "", ErrTooLarge
	}
	return body, resp.Header.Get("Content-Type"), nil
}
