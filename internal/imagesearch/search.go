package imagesearch

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Candidate is one picture offered to the editor (JSON as in the spec).
type Candidate struct {
	Token      string `json:"token"`
	Source     string `json:"source"`
	Thumbnail  string `json:"thumbnail"` // data: URL
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Title      string `json:"title"`
	Credit     string `json:"credit"`
	License    string `json:"license"`
	LandingURL string `json:"landing_url"`
}

type Results struct {
	Album   []Candidate `json:"album"`
	ByTitle []Candidate `json:"by_title"`
}

const (
	MaxAlbum, MaxByTitle = 4, 4
	SearchBudget         = 20 * time.Second
	MBInterval           = 1100 * time.Millisecond
	// MBAttempts is how often a MusicBrainz search is tried when it answers 503
	// (its server is often globally busy, with Retry-After: 1); each try goes
	// through the gate, so tries are at least MBInterval apart.
	MBAttempts       = 6
	MaxJSONBytes     = 2 << 20
	MaxThumbBytes    = 256 << 10
	ThumbTimeout     = 4 * time.Second
	MaxThumbAttempts = 8 // per source, so a slow host cannot starve later sources
	MaxTitleRunes    = 200
)

var ErrUnavailable = errors.New("image search unavailable")

var (
	// errThumbTimeout means a thumbnail's own deadline fired while the search
	// was still alive: its host is stalled.
	errThumbTimeout = errors.New("thumbnail timed out")
	errNotImage     = errors.New("thumbnail is not a jpeg, png or webp image")
)

// gate spaces calls by at least interval; callers queue on the mutex.
type gate struct {
	mu       sync.Mutex
	interval time.Duration
	last     time.Time
	now      func() time.Time
	sleep    func(ctx context.Context, d time.Duration) error
}

func newGate(interval time.Duration) *gate {
	return &gate{interval: interval, now: time.Now, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gate) wait(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.last.IsZero() {
		if d := g.interval - g.now().Sub(g.last); d > 0 {
			if err := g.sleep(ctx, d); err != nil {
				return err
			}
		}
	}
	g.last = g.now()
	return nil
}

// Searcher finds candidates. The API creates one per process, so its gate
// spaces MusicBrainz requests process-wide.
type Searcher struct {
	fetch        *Fetcher
	signer       *Signer
	ep           Endpoints
	mbGate       *gate // spaces MusicBrainz requests by MBInterval process-wide
	thumbTimeout time.Duration
}

func NewSearcher(f *Fetcher, s *Signer, ep Endpoints) *Searcher {
	return &Searcher{fetch: f, signer: s, ep: ep, mbGate: newGate(MBInterval), thumbTimeout: ThumbTimeout}
}

// Search runs the sources in order within SearchBudget. It returns
// ErrUnavailable only when every source failed.
func (s *Searcher) Search(parent context.Context, production, title, artist string) (Results, error) {
	ctx, cancel := context.WithTimeout(parent, SearchBudget)
	defer cancel()
	res := Results{Album: []Candidate{}, ByTitle: []Candidate{}}
	title, artist = clean(title, MaxTitleRunes), clean(artist, MaxTitleRunes)
	if title == "" {
		return res, nil
	}
	failed := 0
	run := func(name string, list []found, err error, into *[]Candidate, limit int, dedupeTitles bool) {
		if err != nil {
			failed++
			log.Printf("imagesearch: %s failed: %v", name, err)
			return
		}
		s.take(ctx, production, list, into, limit, dedupeTitles)
	}
	list, err := s.musicBrainz(ctx, title, artist)
	run("musicbrainz", list, err, &res.Album, MaxAlbum, false)
	if len(res.Album) < MaxAlbum {
		list, err = s.deezer(ctx, title, artist)
		run("deezer", list, err, &res.Album, MaxAlbum, true)
	}
	list, err = s.openverse(ctx, title)
	run("openverse", list, err, &res.ByTitle, MaxByTitle, false)
	if err := parent.Err(); err != nil {
		return res, err
	}
	if failed == 3 {
		return res, ErrUnavailable
	}
	return res, nil
}

// take turns found results into candidates until into holds limit entries,
// trying at most MaxThumbAttempts thumbnails. After the first thumbnail
// timeout the source's host is treated as stalled and take stops, keeping what
// it already took, so a stalled host costs at most one ThumbTimeout per source.
// dedupeTitles (used for Deezer) skips results whose non-empty title equals,
// case-insensitively, any album already chosen, including earlier Deezer picks.
func (s *Searcher) take(ctx context.Context, production string, list []found, into *[]Candidate, limit int, dedupeTitles bool) {
	seen := map[string]bool{}
	attempts := 0
	for _, f := range list {
		if len(*into) >= limit || attempts >= MaxThumbAttempts || ctx.Err() != nil {
			return
		}
		f.title = clean(f.title, MaxTitleRunes)
		f.credit = clean(f.credit, MaxTitleRunes)
		f.landing = httpsOnly(clean(f.landing, 2048))
		if seen[f.dedupeKey] || (dedupeTitles && hasTitle(*into, f.title)) ||
			httpsOnly(f.fullURL) == "" || httpsOnly(f.thumbURL) == "" {
			continue
		}
		attempts++
		thumb, err := s.thumbnail(ctx, f.thumbURL)
		if errors.Is(err, errThumbTimeout) {
			return
		}
		if err != nil {
			continue
		}
		seen[f.dedupeKey] = true
		*into = append(*into, Candidate{
			Token: s.signer.Sign(Pick{Production: production, Source: f.source, URL: f.fullURL,
				Title: f.title, Credit: f.credit, License: f.license, Landing: f.landing}),
			Source: f.source, Thumbnail: thumb, Width: f.width, Height: f.height,
			Title: f.title, Credit: f.credit, License: f.license, LandingURL: f.landing,
		})
	}
}

func hasTitle(cs []Candidate, title string) bool {
	if title == "" {
		return false
	}
	for _, c := range cs {
		if strings.EqualFold(c.Title, title) {
			return true
		}
	}
	return false
}

// thumbnail fetches a small JPEG, PNG or WebP within its own deadline and
// returns it as a data: URL.
// It returns errThumbTimeout when its own deadline fired and ctx is still alive.
func (s *Searcher) thumbnail(ctx context.Context, u string) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, s.thumbTimeout)
	defer cancel()
	body, _, err := s.fetch.Get(tctx, u, MaxThumbBytes)
	if err != nil {
		if ctx.Err() == nil && errors.Is(tctx.Err(), context.DeadlineExceeded) {
			return "", errThumbTimeout
		}
		return "", err
	}
	mime := http.DetectContentType(body)
	if mime != "image/jpeg" && mime != "image/png" && mime != "image/webp" {
		return "", errNotImage
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(body), nil
}
