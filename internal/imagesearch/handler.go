package imagesearch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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

const (
	// maxPickBody bounds the background-pick request body.
	maxPickBody = 8 << 10
	// MaxConcurrentPicks bounds picks downloading or attaching at once: each
	// holds up to MaxCoverBytes in memory and productions.checkImage fully
	// decodes the image, so memory stays bounded by this limit.
	MaxConcurrentPicks = 2
	pickRetryAfter     = "2"
)

// ProductionReader loads a production the actor may edit; productions.Service
// implements it.
type ProductionReader interface {
	Get(ctx context.Context, actor auth.User, id string) (productions.Production, error)
}

// CoverAttacher stores a downloaded picture as a cover; productions.Service
// implements it.
type CoverAttacher interface {
	AttachFoundCover(ctx context.Context, actor auth.User, id string, in productions.FoundCover) (productions.CoverResult, error)
}

// Finder finds candidates; *Searcher implements it.
type Finder interface {
	Search(ctx context.Context, production, title, artist string) (Results, error)
}

type Options struct {
	// Enabled is IMAGE_SEARCH_ENABLED; without a Finder search stays off.
	Enabled     bool
	Finder      Finder
	Signer      *Signer
	Fetcher     *Fetcher
	Productions ProductionReader
	Covers      CoverAttacher
	// MinInterval between two searches by one user (default 5s).
	MinInterval time.Duration
	Now         func() time.Time
}

// Handler serves the editor's background image search routes (admins and editors).
type Handler struct {
	enabled     bool
	finder      Finder
	signer      *Signer
	fetcher     *Fetcher
	productions ProductionReader
	covers      CoverAttacher
	limiter     *limiter
	// picks holds one token per pick in progress. The API creates one Handler
	// per process, so the bound is process-wide.
	picks chan struct{}
	actor func(*http.Request) (auth.User, bool)
}

func NewHandler(o Options) *Handler {
	if o.MinInterval <= 0 {
		o.MinInterval = 5 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Handler{
		enabled: o.Enabled && o.Finder != nil && o.Signer != nil && o.Fetcher != nil &&
			o.Productions != nil && o.Covers != nil,
		finder:      o.Finder,
		signer:      o.Signer,
		fetcher:     o.Fetcher,
		productions: o.Productions,
		covers:      o.Covers,
		limiter:     &limiter{interval: o.MinInterval, now: o.Now, last: map[string]time.Time{}},
		picks:       make(chan struct{}, MaxConcurrentPicks),
		actor:       func(r *http.Request) (auth.User, bool) { return auth.UserFrom(r.Context()) },
	}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("GET /v1/image-search/status", auth.RequireEditor(http.HandlerFunc(h.status)))
	mux.Handle("POST /v1/productions/{id}/background-search", auth.RequireEditor(http.HandlerFunc(h.search)))
	mux.Handle("POST /v1/productions/{id}/background-pick", auth.RequireEditor(http.HandlerFunc(h.pick)))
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

// begin runs the checks shared by search and pick: authentication, then
// whether the feature is on. It reports whether the request may go on.
func (h *Handler) begin(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	user, ok := h.actor(r)
	if !ok {
		writeProblem(w, http.StatusUnauthorized, "unauthenticated", "Authentication required")
		return auth.User{}, false
	}
	if !h.enabled {
		writeProblem(w, http.StatusNotFound, "image_search_disabled", "Background image search is disabled")
		return auth.User{}, false
	}
	return user, true
}

// production loads the production the actor may edit; unknown and forbidden
// are both 404.
func (h *Handler) production(w http.ResponseWriter, r *http.Request, user auth.User) (productions.Production, bool) {
	p, err := h.productions.Get(r.Context(), user, r.PathValue("id"))
	if err != nil {
		if errors.Is(err, productions.ErrNotFound) || errors.Is(err, productions.ErrForbidden) {
			writeProblem(w, http.StatusNotFound, "not_found", "Production not found")
			return productions.Production{}, false
		}
		log.Printf("imagesearch: load production %q: %v", r.PathValue("id"), err)
		writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
		return productions.Production{}, false
	}
	return p, true
}

func emptyResults() Results { return Results{Album: []Candidate{}, ByTitle: []Candidate{}} }

// search answers candidates for the production's own title and artist; the
// client sends nothing that goes out. Order of checks: authentication,
// disabled, production, rate limit.
func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	user, ok := h.begin(w, r)
	if !ok {
		return
	}
	p, ok := h.production(w, r, user)
	if !ok {
		return
	}
	if strings.TrimSpace(p.Title) == "" {
		// Nothing to search for: no outbound call and no rate-limit slot used.
		writeJSON(w, http.StatusOK, emptyResults())
		return
	}
	if !h.limiter.allow(user.ID) {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(h.limiter.interval.Seconds()))))
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "Too many image searches, try again shortly")
		return
	}
	started := time.Now()
	res, err := h.finder.Search(r.Context(), p.ID, p.Title, p.Artist)
	elapsed := time.Since(started).Round(time.Millisecond)
	if r.Context().Err() != nil {
		// The client is gone: nobody reads an answer.
		log.Printf("imagesearch: search production=%s outcome=cancelled elapsed=%s", p.ID, elapsed)
		return
	}
	if err != nil {
		// Never log the title or artist, nor err (it could carry them).
		log.Printf("imagesearch: search production=%s outcome=unavailable elapsed=%s", p.ID, elapsed)
		writeProblem(w, http.StatusBadGateway, "image_search_unavailable", "Background image search is unavailable")
		return
	}
	if res.Album == nil {
		res.Album = []Candidate{}
	}
	if res.ByTitle == nil {
		res.ByTitle = []Candidate{}
	}
	log.Printf("imagesearch: search production=%s outcome=ok album=%d by_title=%d elapsed=%s",
		p.ID, len(res.Album), len(res.ByTitle), elapsed)
	writeJSON(w, http.StatusOK, res)
}

type pickRequest struct {
	Token string `json:"token"`
}

type pickResponse struct {
	Cover   productions.Cover       `json:"cover"`
	Created bool                    `json:"created"`
	Source  productions.CoverSource `json:"source"`
}

// pick downloads the picture a candidate token names and attaches it as a
// cover. Order of checks: authentication, disabled, body, token, production.
func (h *Handler) pick(w http.ResponseWriter, r *http.Request) {
	user, ok := h.begin(w, r)
	if !ok {
		return
	}
	var in pickRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPickBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}
	id := r.PathValue("id")
	pk, err := h.signer.Verify(in.Token, id)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_token", "The picture is no longer available; search again")
		return
	}
	p, ok := h.production(w, r, user)
	if !ok {
		return
	}
	select {
	case h.picks <- struct{}{}:
		defer func() { <-h.picks }()
	default:
		w.Header().Set("Retry-After", pickRetryAfter)
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "Too many pictures are being added, try again shortly")
		return
	}
	body, _, err := h.fetcher.Get(r.Context(), pk.URL, productions.MaxCoverBytes)
	if r.Context().Err() != nil {
		log.Printf("imagesearch: pick production=%s source=%s outcome=cancelled", p.ID, pk.Source)
		return
	}
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			writeProblem(w, http.StatusUnprocessableEntity, "image_too_large", "The picture is larger than 10 MiB")
			return
		}
		// err never carries the URL (see Fetcher.Get); log only its status.
		outcome := "download_failed"
		var se *StatusError
		if errors.As(err, &se) {
			outcome += " status=" + strconv.Itoa(se.Code)
		}
		log.Printf("imagesearch: pick production=%s source=%s outcome=%s", p.ID, pk.Source, outcome)
		writeProblem(w, http.StatusBadGateway, "image_download_failed", "The picture could not be downloaded")
		return
	}
	res, err := h.covers.AttachFoundCover(r.Context(), user, p.ID, productions.FoundCover{
		Bytes: body, Source: pk.Source, Title: pk.Title, Credit: pk.Credit, License: pk.License, Landing: pk.Landing,
	})
	if err != nil {
		h.attachError(w, r, p.ID, pk.Source, err)
		return
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	// The stored source, which may be an earlier attribution of the same bytes.
	source := productions.CoverSource{Source: pk.Source, Title: pk.Title, Credit: pk.Credit, License: pk.License, LandingURL: pk.Landing}
	if res.Source != nil {
		source = *res.Source
	}
	log.Printf("imagesearch: pick production=%s source=%s outcome=ok created=%t stored_source=%s", p.ID, pk.Source, res.Created, source.Source)
	writeJSON(w, status, pickResponse{Cover: res.Cover, Created: res.Created, Source: source})
}

// attachError maps AttachFoundCover failures. The productions handler's own
// mapping does not fit here (too_large is 413 and forbidden 403 there), so the
// few kinds a pick can meet are mapped explicitly.
func (h *Handler) attachError(w http.ResponseWriter, r *http.Request, production, source string, err error) {
	var pe *productions.Error
	if errors.As(err, &pe) {
		switch {
		case pe.Kind == productions.KindNotFound || pe.Kind == productions.KindForbidden:
			writeProblem(w, http.StatusNotFound, "not_found", "Production not found")
			return
		case pe.Kind == productions.KindTooLarge:
			writeProblem(w, http.StatusUnprocessableEntity, "image_too_large", "The picture is larger than 10 MiB")
			return
		case pe.Code == "invalid_source":
			// Cannot happen with a verified token; treat it as a bad token.
			writeProblem(w, http.StatusBadRequest, "invalid_token", "The picture is no longer available; search again")
			return
		case pe.Kind == productions.KindInvalid:
			// invalid_image, image_too_large (dimensions)
			writeProblem(w, http.StatusUnprocessableEntity, pe.Code, pe.Message)
			return
		case pe.Kind == productions.KindConflict:
			writeProblem(w, http.StatusConflict, pe.Code, pe.Message)
			return
		}
	}
	if r.Context().Err() != nil {
		log.Printf("imagesearch: pick production=%s source=%s outcome=cancelled", production, source)
		return
	}
	// Only the error's type: storage errors can carry endpoints or keys.
	log.Printf("imagesearch: pick production=%s source=%s outcome=attach_failed error_type=%T", production, source, err)
	writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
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
