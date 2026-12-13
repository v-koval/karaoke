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
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

const (
	UserAgent    = "karaoke-editor/1 (+local)"
	MaxRedirects = 5
)

var (
	ErrTooLarge = errors.New("response too large")
	errRefused  = errors.New("address refused")
	cgnat       = netip.MustParsePrefix("100.64.0.0/10")

	// allowAnyPort lets tests reach httptest servers on random ports. It is set
	// only from a _test.go file; production always requires port 443.
	allowAnyPort = false
)

// StatusError is a non-200 response; it never carries the URL.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("unexpected status %d", e.Code) }

// isPublic reports whether a dialled address is a global unicast public one.
func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !a.IsLoopback() && !a.IsLinkLocalUnicast() &&
		!(a.Is4() && cgnat.Contains(a)) && a != netip.IPv4Unspecified()
}

// Fetcher is a private HTTPS client: no proxy, no cookies, public addresses only.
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
			return errRefused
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
		return nil, "", errors.New("request failed") // never wrap: url.Error carries the URL
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", &StatusError{Code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", errors.New("read failed")
	}
	if int64(len(body)) > limit {
		return nil, "", ErrTooLarge
	}
	return body, resp.Header.Get("Content-Type"), nil
}
