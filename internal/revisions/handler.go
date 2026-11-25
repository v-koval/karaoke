package revisions

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"karaoke/internal/auth"
)

// MaxBodyBytes bounds a child request: three documents, each like a worker
// draft (at most 16 MiB), plus the envelope.
const MaxBodyBytes = 48 << 20

// Handler serves the revision routes; every route requires an admin or an
// editor. There is deliberately no route that updates a revision in place.
type Handler struct {
	api     API
	maxBody int64
}

func NewHandler(api API) *Handler { return &Handler{api: api, maxBody: MaxBodyBytes} }

func (h *Handler) Register(mux *http.ServeMux) {
	staff := func(f http.HandlerFunc) http.Handler { return auth.RequireEditor(f) }
	mux.Handle("GET /v1/productions/{id}/revisions", staff(h.list))
	mux.Handle("GET /v1/revisions/{id}", staff(h.get))
	mux.Handle("POST /v1/revisions/{id}/children", staff(h.createChild))
	mux.Handle("GET /v1/revisions/{id}/diff", staff(h.diff))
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

// writeError answers {code, message} plus "fields" for validation failures
// and "current_revision_id"/"current_version" for conflicts. Unexpected
// errors are logged and answered as a generic 500.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var re *Error
	if errors.As(err, &re) {
		if st, ok := kindStatus[re.Kind]; ok {
			body := map[string]any{"code": re.Code, "message": re.Message}
			if len(re.Fields) > 0 {
				body["fields"] = re.Fields
			}
			if re.Kind == KindConflict && (re.CurrentRevisionID != "" || re.CurrentVersion != 0) {
				body["current_revision_id"] = re.CurrentRevisionID
				body["current_version"] = re.CurrentVersion
			}
			writeJSON(w, st, body)
			return
		}
	}
	log.Printf("revisions: %s %s: %v", r.Method, r.URL.Path, err)
	writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
}

func actor(r *http.Request) auth.User {
	u, _ := auth.UserFrom(r.Context())
	return u
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	items, err := h.api.List(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	if items == nil {
		items = []Revision{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	rev, err := h.api.Get(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rev)
}

// createChild first authorizes the revision (read-only preflight), so a
// foreign, unknown or malformed ID is 404 whatever the body. Only then does it
// decode exactly one JSON object with no unknown fields (so settings or
// client-chosen IDs are refused) of at most maxBody bytes. The service
// authorizes again and re-checks ownership inside its transaction.
func (h *Handler) createChild(w http.ResponseWriter, r *http.Request) {
	if err := h.api.Authorize(r.Context(), actor(r), r.PathValue("id")); err != nil {
		writeError(w, r, err)
		return
	}
	var in ChildInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, h.maxBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(&in)
	if err == nil {
		if err = dec.Decode(&struct{}{}); err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("trailing data")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeProblem(w, http.StatusRequestEntityTooLarge, "too_large", "Request body is too large")
			return
		}
		writeProblem(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}
	rev, err := h.api.CreateChild(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, rev)
}

func (h *Handler) diff(w http.ResponseWriter, r *http.Request) {
	d, err := h.api.Diff(r.Context(), actor(r), r.PathValue("id"), r.URL.Query().Get("against"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}
