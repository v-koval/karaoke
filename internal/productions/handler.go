package productions

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"karaoke/internal/auth"
)

const maxBodyBytes = 16 << 10

// Handler serves /v1/productions. Every route requires an admin or editor;
// deleting a source requires an admin.
type Handler struct{ api API }

func NewHandler(api API) *Handler { return &Handler{api: api} }

func (h *Handler) Register(mux *http.ServeMux) {
	staff := func(f http.HandlerFunc) http.Handler { return auth.RequireEditor(f) }
	mux.Handle("GET /v1/pipeline/options", staff(h.pipelineOptions))
	mux.Handle("POST /v1/productions", staff(h.create))
	mux.Handle("GET /v1/productions", staff(h.list))
	mux.Handle("GET /v1/productions/{id}", staff(h.get))
	mux.Handle("PATCH /v1/productions/{id}", staff(h.update))
	mux.Handle("POST /v1/productions/{id}/source-upload", staff(h.sourceUpload))
	mux.Handle("POST /v1/productions/{id}/source-complete", staff(h.sourceComplete))
	mux.Handle("DELETE /v1/productions/{id}/source", auth.RequireRole(auth.RoleAdmin)(http.HandlerFunc(h.deleteSource)))
	mux.Handle("POST /v1/productions/{id}/unpublish", auth.RequireRole(auth.RoleAdmin)(http.HandlerFunc(h.unpublish)))
	mux.Handle("POST /v1/productions/{id}/republish", auth.RequireRole(auth.RoleAdmin)(http.HandlerFunc(h.republish)))
	mux.Handle("DELETE /v1/productions/{id}", auth.RequireRole(auth.RoleAdmin)(http.HandlerFunc(h.deleteProduction)))
	mux.Handle("GET /v1/productions/{id}/source-url", staff(h.sourceURL))
	mux.Handle("POST /v1/productions/{id}/cover-upload", staff(h.coverUpload))
	mux.Handle("POST /v1/productions/{id}/cover-complete", staff(h.coverComplete))
	mux.Handle("GET /v1/productions/{id}/covers", staff(h.listCovers))
	mux.Handle("POST /v1/productions/{id}/reprocess", staff(h.reprocess))
	mux.Handle("GET /v1/productions/{id}/recognized-lyrics", staff(h.recognizedLyrics))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeProblem uses the same {code, message} shape as the auth endpoints.
func writeProblem(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

var kindStatus = map[Kind]int{
	KindInvalid:   http.StatusUnprocessableEntity,
	KindNotFound:  http.StatusNotFound,
	KindConflict:  http.StatusConflict,
	KindTooLarge:  http.StatusRequestEntityTooLarge,
	KindForbidden: http.StatusForbidden,
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var pe *Error
	if errors.As(err, &pe) {
		if st, ok := kindStatus[pe.Kind]; ok {
			writeProblem(w, st, pe.Code, pe.Message)
			return
		}
	}
	log.Printf("productions: %s %s: %v", r.Method, r.URL.Path, err)
	writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
}

// decode reads exactly one JSON object with no unknown fields.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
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

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var in CreateInput
	if !decode(w, r, &in) {
		return
	}
	p, err := h.api.Create(r.Context(), actor(r), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	items, err := h.api.List(r.Context(), actor(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	if items == nil {
		items = []Production{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	p, err := h.api.Get(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	var in UpdateInput
	if !decode(w, r, &in) {
		return
	}
	p, err := h.api.Update(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) sourceUpload(w http.ResponseWriter, r *http.Request) {
	var in UploadRequest
	if !decode(w, r, &in) {
		return
	}
	tk, err := h.api.RequestUpload(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, tk)
}

func (h *Handler) sourceComplete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Key == "" {
		writeProblem(w, http.StatusUnprocessableEntity, "invalid_key", "key is required")
		return
	}
	res, err := h.api.CompleteUpload(r.Context(), actor(r), r.PathValue("id"), in.Key)
	if err != nil {
		writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, res)
}

func (h *Handler) deleteSource(w http.ResponseWriter, r *http.Request) {
	res, err := h.api.DeleteSource(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	if res.CleanupPending {
		writeJSON(w, http.StatusAccepted, res)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) unpublish(w http.ResponseWriter, r *http.Request) {
	p, err := h.api.Unpublish(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) republish(w http.ResponseWriter, r *http.Request) {
	p, err := h.api.Republish(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// deleteProduction answers 204: the rows are gone; storage cleanup finishes
// in the background (deletion janitor).
func (h *Handler) deleteProduction(w http.ResponseWriter, r *http.Request) {
	if _, err := h.api.Delete(r.Context(), actor(r), r.PathValue("id")); err != nil {
		writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) sourceURL(w http.ResponseWriter, r *http.Request) {
	u, err := h.api.SourceURL(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (h *Handler) coverUpload(w http.ResponseWriter, r *http.Request) {
	var in CoverUploadRequest
	if !decode(w, r, &in) {
		return
	}
	tk, err := h.api.RequestCoverUpload(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, tk)
}

func (h *Handler) coverComplete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Key == "" {
		writeProblem(w, http.StatusUnprocessableEntity, "invalid_key", "key is required")
		return
	}
	res, err := h.api.CompleteCoverUpload(r.Context(), actor(r), r.PathValue("id"), in.Key)
	if err != nil {
		writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, res)
}

func (h *Handler) listCovers(w http.ResponseWriter, r *http.Request) {
	items, err := h.api.ListCovers(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	if items == nil {
		items = []ListedCover{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) pipelineOptions(w http.ResponseWriter, r *http.Request) {
	o, err := h.api.PipelineOptions(r.Context(), actor(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (h *Handler) reprocess(w http.ResponseWriter, r *http.Request) {
	var in ReprocessInput
	if !decode(w, r, &in) {
		return
	}
	job, err := h.api.Reprocess(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (h *Handler) recognizedLyrics(w http.ResponseWriter, r *http.Request) {
	rl, err := h.api.RecognizedLyrics(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, rl)
}
