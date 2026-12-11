// Package lyricsref looks up reference lyrics (LRCLIB) for the editor. Only a
// production's title and artist ever leave the API, and only when an editor
// presses the search button.
package lyricsref

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxCandidates    = 5
	MaxResponseBytes = 2 << 20
	MaxLyricsRunes   = 20000
	MaxFieldRunes    = 500
	RequestTimeout   = 8 * time.Second
	UserAgent        = "karaoke-editor/1"
	maxRedirects     = 3
	maxItemsRead     = 200
)

// ErrUnavailable covers every failure of the lookup service: network,
// timeout, non-200 status, oversized or malformed response. Its text never
// contains the request URL (which carries the title).
var ErrUnavailable = errors.New("lyrics search unavailable")

// Candidate is one plain-text lyrics match.
type Candidate struct {
	Track       string `json:"track"`
	Artist      string `json:"artist"`
	Album       string `json:"album"`
	DurationMS  *int64 `json:"duration_ms"`
	PlainLyrics string `json:"plain_lyrics"`
}

// Searcher finds candidates by title and artist. durationMS (0 = unknown)
// only orders the result.
type Searcher interface {
	Search(ctx context.Context, title, artist string, durationMS int64) ([]Candidate, error)
}

// LRCLIB queries GET {base}/api/search with a private client: no cookie jar,
// no forwarded headers, redirects only to the same scheme and host.
type LRCLIB struct {
	base *url.URL
	http *http.Client
}

func NewLRCLIB(baseURL string) (*LRCLIB, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("lyrics search URL must be an absolute http(s) URL without credentials, query or fragment")
	}
	scheme, host := u.Scheme, u.Host
	// The clone keeps ProxyFromEnvironment: with an explicit HTTPS proxy the
	// proxy only sees the CONNECT host, not the path or query.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &LRCLIB{base: u, http: &http.Client{
		Timeout:   RequestTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// via includes the original request: allow maxRedirects redirects.
			if len(via) > maxRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.User != nil {
				return errors.New("redirect with credentials")
			}
			if req.URL.Scheme != scheme || req.URL.Host != host {
				return errors.New("redirect to another host")
			}
			return nil
		},
	}}, nil
}

type lrclibItem struct {
	TrackName    string   `json:"trackName"`
	ArtistName   string   `json:"artistName"`
	AlbumName    string   `json:"albumName"`
	Duration     *float64 `json:"duration"`
	Instrumental bool     `json:"instrumental"`
	PlainLyrics  *string  `json:"plainLyrics"`
}

func (l *LRCLIB) Search(ctx context.Context, title, artist string, durationMS int64) ([]Candidate, error) {
	q := url.Values{}
	q.Set("track_name", title)
	if strings.TrimSpace(artist) != "" {
		q.Set("artist_name", artist)
	}
	u := l.base.JoinPath("api", "search")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := l.http.Do(req)
	if err != nil {
		// The *url.Error text would contain the URL, hence the title.
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil || len(body) > MaxResponseBytes {
		return nil, ErrUnavailable
	}
	var items []lrclibItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, ErrUnavailable
	}
	return rank(candidates(items), durationMS), nil
}

func candidates(items []lrclibItem) []Candidate {
	out := []Candidate{}
	for i, it := range items {
		if i >= maxItemsRead {
			break
		}
		if it.Instrumental || it.PlainLyrics == nil {
			continue
		}
		text := strings.TrimSpace(cleanLyrics(*it.PlainLyrics))
		if text == "" || utf8.RuneCountInString(text) > MaxLyricsRunes {
			continue
		}
		c := Candidate{Track: cleanField(it.TrackName), Artist: cleanField(it.ArtistName), Album: cleanField(it.AlbumName), PlainLyrics: text}
		if it.Duration != nil && *it.Duration > 0 && *it.Duration < 86400 {
			ms := int64(math.Round(*it.Duration * 1000))
			c.DurationMS = &ms
		}
		out = append(out, c)
	}
	return out
}

// rank orders by distance to durationMS (unknown durations last) when it is
// known, keeping LRCLIB's order otherwise, and keeps MaxCandidates.
func rank(cs []Candidate, durationMS int64) []Candidate {
	if durationMS > 0 {
		dist := func(c Candidate) int64 {
			if c.DurationMS == nil {
				return math.MaxInt64
			}
			d := *c.DurationMS - durationMS
			if d < 0 {
				return -d
			}
			return d
		}
		sort.SliceStable(cs, func(i, j int) bool { return dist(cs[i]) < dist(cs[j]) })
	}
	if len(cs) > MaxCandidates {
		cs = cs[:MaxCandidates]
	}
	return cs
}

// cleanLyrics normalizes line breaks to \n and drops control characters other
// than \n and \t.
func cleanLyrics(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\u2028' || r == '\u2029' {
			return '\n'
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// cleanField makes a one-line field: control characters become spaces, the
// result is trimmed and cut to MaxFieldRunes.
func cleanField(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\u2028' || r == '\u2029' || unicode.IsControl(r) {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s))
	if utf8.RuneCountInString(s) > MaxFieldRunes {
		s = strings.TrimSpace(string([]rune(s)[:MaxFieldRunes]))
	}
	return s
}
