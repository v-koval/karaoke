package jobs

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"karaoke/internal/auth"
)

const (
	maxStaffBody    = 16 << 10
	maxInternalBody = 1 << 20
)

// Handler serves the staff job routes (/v1/jobs, session + CSRF) and the
// worker protocol (/internal/v1, worker bearer token only).
type Handler struct {
	api       API
	tokenHash [32]byte
}

// NewHandler requires the shared WORKER_TOKEN; an empty token disables every
// internal route (all requests are 401).
func NewHandler(api API, workerToken string) *Handler {
	h := &Handler{api: api}
	if workerToken != "" {
		h.tokenHash = sha256.Sum256([]byte(workerToken))
	}
	return h
}

func (h *Handler) Register(mux *http.ServeMux) {
	staff := func(f http.HandlerFunc) http.Handler { return auth.RequireEditor(f) }
	mux.Handle("GET /v1/jobs", staff(h.list))
	mux.Handle("POST /v1/jobs/{id}/cancel", staff(h.cancel))
	mux.Handle("POST /v1/jobs/{id}/retry", staff(h.retry))

	mux.Handle("POST /internal/v1/jobs/claim", h.worker(h.claim))
	mux.Handle("POST /internal/v1/jobs/{id}/heartbeat", h.worker(h.heartbeat))
	mux.Handle("POST /internal/v1/jobs/{id}/checkpoint", h.worker(h.checkpoint))
	mux.Handle("POST /internal/v1/jobs/{id}/complete", h.worker(h.complete))
	mux.Handle("POST /internal/v1/jobs/{id}/fail", h.worker(h.fail))
	mux.Handle("POST /internal/v1/jobs/{id}/revision", h.worker(h.revision))
	mux.Handle("POST /internal/v1/assets/sign", h.worker(h.sign))
}

// worker admits only "Authorization: Bearer <WORKER_TOKEN>". Both sides are
// hashed before the constant-time comparison so neither content nor length
// leaks through timing.
func (h *Handler) worker(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var zero [32]byte
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		presented := sha256.Sum256([]byte(raw))
		if !ok || raw == "" || h.tokenHash == zero || subtle.ConstantTimeCompare(presented[:], h.tokenHash[:]) != 1 {
			writeProblem(w, http.StatusUnauthorized, "unauthenticated", "Worker authentication required")
			return
		}
		next(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeProblem(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

var kindStatus = map[Kind]int{
	KindInvalid:   http.StatusUnprocessableEntity,
	KindNotFound:  http.StatusNotFound,
	KindConflict:  http.StatusConflict,
	KindForbidden: http.StatusForbidden,
}

// writeError maps service errors. Unexpected errors are logged with the
// route only; request bodies (which carry lease tokens) are never logged.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var je *Error
	if errors.As(err, &je) {
		if st, ok := kindStatus[je.Kind]; ok {
			if len(je.Fields) > 0 {
				writeJSON(w, st, map[string]any{"code": je.Code, "message": je.Message, "fields": je.Fields})
				return
			}
			writeProblem(w, st, je.Code, je.Message)
			return
		}
	}
	log.Printf("jobs: %s %s: %v", r.Method, r.URL.Path, err)
	writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
}

// decode reads exactly one JSON object with no unknown fields.
func decode(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return false
	}
	return true
}

func actor(r *http.Request) auth.User {
	u, _ := auth.UserFrom(r.Context())
	return u
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	items, err := h.api.List(r.Context(), actor(r), r.URL.Query().Get("production_id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	if items == nil {
		items = []Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request) {
	j, err := h.api.Cancel(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (h *Handler) retry(w http.ResponseWriter, r *http.Request) {
	j, err := h.api.Retry(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (h *Handler) claim(w http.ResponseWriter, r *http.Request) {
	var in struct {
		WorkerID string   `json:"worker_id"`
		Kinds    []string `json:"kinds"`
	}
	if !decode(w, r, maxStaffBody, &in) {
		return
	}
	c, ok, err := h.api.Claim(r.Context(), in.WorkerID, in.Kinds)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *Handler) heartbeat(w http.ResponseWriter, r *http.Request) {
	var in struct {
		LeaseToken string `json:"lease_token"`
	}
	if !decode(w, r, maxStaffBody, &in) {
		return
	}
	l, err := h.api.Heartbeat(r.Context(), r.PathValue("id"), in.LeaseToken)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (h *Handler) checkpoint(w http.ResponseWriter, r *http.Request) {
	var in CheckpointInput
	if !decode(w, r, maxInternalBody, &in) {
		return
	}
	if err := h.api.Checkpoint(r.Context(), r.PathValue("id"), in); err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": r.PathValue("id"), "progress": in.Progress})
}

func (h *Handler) complete(w http.ResponseWriter, r *http.Request) {
	var in CompleteInput
	if !decode(w, r, maxInternalBody, &in) {
		return
	}
	if err := h.api.Complete(r.Context(), r.PathValue("id"), in); err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": r.PathValue("id"), "status": "succeeded"})
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request) {
	var in FailInput
	if !decode(w, r, maxStaffBody, &in) {
		return
	}
	j, err := h.api.Fail(r.Context(), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": j.ID, "status": j.Status, "attempts": j.Attempts, "available_at": j.AvailableAt})
}

func (h *Handler) sign(w http.ResponseWriter, r *http.Request) {
	var in SignInput
	if !decode(w, r, maxStaffBody, &in) {
		return
	}
	req, err := h.api.Sign(r.Context(), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (h *Handler) revision(w http.ResponseWriter, r *http.Request) {
	var in struct {
		LeaseToken string `json:"lease_token"`
	}
	if !decode(w, r, maxStaffBody, &in) {
		return
	}
	rev, err := h.api.Revision(r.Context(), r.PathValue("id"), in.LeaseToken)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rev)
}
