package lyricsref

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"karaoke/internal/auth"
	"karaoke/internal/productions"
)

// maxQueryDurationMS bounds the optional duration_ms ordering hint (7 days).
const maxQueryDurationMS = 7 * 24 * 60 * 60 * 1000

// ProductionReader loads a production the actor may edit; productions.Service
// implements it.
type ProductionReader interface {
	Get(ctx context.Context, actor auth.User, id string) (productions.Production, error)
}

type Options struct {
	// Enabled is LYRICS_SEARCH_ENABLED; without a Searcher search stays off.
	Enabled     bool
	Searcher    Searcher
	Productions ProductionReader
	// MinInterval between two searches by one user (default 2s).
	MinInterval time.Duration
	Now         func() time.Time
}

// Handler serves the editor's reference lyrics routes (admins and editors).
type Handler struct {
	enabled     bool
	searcher    Searcher
	productions ProductionReader
	limiter     *limiter
	actor       func(*http.Request) (auth.User, bool)
}

func NewHandler(o Options) *Handler {
	if o.MinInterval <= 0 {
		o.MinInterval = 2 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Handler{
		enabled:     o.Enabled && o.Searcher != nil,
		searcher:    o.Searcher,
		productions: o.Productions,
		limiter:     &limiter{interval: o.MinInterval, now: o.Now, last: map[string]time.Time{}},
		actor:       func(r *http.Request) (auth.User, bool) { return auth.UserFrom(r.Context()) },
	}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("GET /v1/lyrics-search/status", auth.RequireEditor(http.HandlerFunc(h.status)))
	mux.Handle("GET /v1/productions/{id}/lyrics-search", auth.RequireEditor(http.HandlerFunc(h.search)))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeProblem(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

func (h *Handler) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": h.enabled})
}

// search answers the candidates for the production's own title and artist.
// The client chooses nothing that is sent out; duration_ms only orders the
// result. Order of checks: disabled, bad hint, authorization, rate limit.
func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	user, ok := h.actor(r)
	if !ok {
		writeProblem(w, http.StatusUnauthorized, "unauthenticated", "Authentication required")
		return
	}
	if !h.enabled {
		writeProblem(w, http.StatusNotFound, "lyrics_search_disabled", "Lyrics search is disabled")
		return
	}
	var duration int64
	if v := r.URL.Query().Get("duration_ms"); v != "" {
		// ParseInt would accept a leading sign; only plain digits are valid.
		n, err := strconv.ParseInt(v, 10, 64)
		if v[0] < '0' || v[0] > '9' || err != nil || n < 0 || n > maxQueryDurationMS {
			writeProblem(w, http.StatusBadRequest, "invalid_request", "duration_ms must be an integer between 0 and 604800000")
			return
		}
		duration = n
	}
	p, err := h.productions.Get(r.Context(), user, r.PathValue("id"))
	if err != nil {
		if errors.Is(err, productions.ErrNotFound) || errors.Is(err, productions.ErrForbidden) {
			writeProblem(w, http.StatusNotFound, "not_found", "Production not found")
			return
		}
		log.Printf("lyricsref: load production %q: %v", r.PathValue("id"), err)
		writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
		return
	}
	if strings.TrimSpace(p.Title) == "" {
		// Nothing to search for: no outbound call and no rate-limit slot used.
		writeJSON(w, http.StatusOK, map[string]any{"candidates": []Candidate{}})
		return
	}
	if !h.limiter.allow(user.ID) {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(h.limiter.interval.Seconds()))))
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "Too many lyrics searches, try again shortly")
		return
	}
	started := time.Now()
	found, err := h.searcher.Search(r.Context(), p.Title, p.Artist, duration)
	elapsed := time.Since(started).Round(time.Millisecond)
	if err != nil {
		// Never log the title or artist, nor err (it could carry them).
		log.Printf("lyricsref: search production=%s outcome=unavailable elapsed=%s", p.ID, elapsed)
		writeProblem(w, http.StatusBadGateway, "lyrics_search_unavailable", "Lyrics search is unavailable")
		return
	}
	if found == nil {
		found = []Candidate{}
	}
	log.Printf("lyricsref: search production=%s outcome=ok candidates=%d elapsed=%s", p.ID, len(found), elapsed)
	writeJSON(w, http.StatusOK, map[string]any{"candidates": found})
}

// limiter allows one search per key per interval. Counters live in the API
// process, like the other rate limits (one API replica).
type limiter struct {
	mu       sync.Mutex
	interval time.Duration
	now      func() time.Time
	last     map[string]time.Time
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	if prev, ok := l.last[key]; ok && t.Sub(prev) < l.interval {
		return false
	}
	l.last[key] = t
	// Keys are staff user ids, a small set: 10000 is only a safety bound.
	if len(l.last) > 10000 {
		for k, v := range l.last {
			if t.Sub(v) >= l.interval {
				delete(l.last, k)
			}
		}
	}
	return true
}
