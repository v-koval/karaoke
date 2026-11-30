package packages

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"karaoke/internal/auth"
)

const maxBody = 128 << 10

// Handler serves the SoundFont, preview, render and package routes:
//
//	GET  /v1/soundfonts                     admin, editor (to select one)
//	POST /v1/soundfonts/upload              admin
//	POST /v1/soundfonts/complete            admin
//	GET  /v1/soundfonts/{id}/url            admin
//	POST /v1/revisions/{id}/previews        owner editor, admin
//	GET  /v1/jobs/{id}/preview-url          owner editor, admin
//	POST /v1/revisions/{id}/render          owner editor, admin
//	GET  /v1/productions/{id}/packages      owner editor, admin
//	GET  /v1/packages/{id}                  owner editor, admin
//	GET  /v1/packages/{id}/files/{path...}  owner editor, admin (302 to a signed URL)
//	GET  /v1/packages/{id}/download         owner editor, admin (streamed ZIP)
type Handler struct{ api API }

func NewHandler(api API) *Handler { return &Handler{api: api} }

func (h *Handler) Register(mux *http.ServeMux) {
	staff := func(f http.HandlerFunc) http.Handler { return auth.RequireEditor(f) }
	admin := func(f http.HandlerFunc) http.Handler { return auth.RequireRole(auth.RoleAdmin)(f) }
	mux.Handle("GET /v1/soundfonts", staff(h.listSoundFonts))
	mux.Handle("POST /v1/soundfonts/upload", admin(h.requestUpload))
	mux.Handle("POST /v1/soundfonts/complete", admin(h.completeUpload))
	mux.Handle("GET /v1/soundfonts/{id}/url", admin(h.soundFontURL))
	mux.Handle("POST /v1/revisions/{id}/previews", staff(h.preview))
	mux.Handle("GET /v1/jobs/{id}/preview-url", staff(h.previewURL))
	mux.Handle("POST /v1/revisions/{id}/render", staff(h.render))
	mux.Handle("GET /v1/productions/{id}/packages", staff(h.listPackages))
	mux.Handle("GET /v1/packages/{id}", staff(h.getPackage))
	mux.Handle("GET /v1/packages/{id}/files/{path...}", staff(h.file))
	mux.Handle("GET /v1/packages/{id}/file-url/{path...}", staff(h.fileURL))
	mux.Handle("GET /v1/packages/{id}/download", staff(h.download))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

var kindStatus = map[Kind]int{
	KindInvalid:    http.StatusUnprocessableEntity,
	KindNotFound:   http.StatusNotFound,
	KindConflict:   http.StatusConflict,
	KindTooLarge:   http.StatusRequestEntityTooLarge,
	KindForbidden:  http.StatusForbidden,
	KindBadRequest: http.StatusBadRequest,
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var pe *Error
	if errors.As(err, &pe) {
		if st, ok := kindStatus[pe.Kind]; ok {
			body := map[string]any{"code": pe.Code, "message": pe.Message}
			if pe.ExistingID != "" {
				body["existing_id"] = pe.ExistingID
			}
			writeJSON(w, st, body)
			return
		}
	}
	log.Printf("packages: %s %s: %v", r.Method, r.URL.Path, err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error", "message": "Internal error"})
}

// decode reads exactly one JSON object with no unknown fields.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "message": "Invalid request body"})
		return false
	}
	return true
}

func actor(r *http.Request) auth.User {
	u, _ := auth.UserFrom(r.Context())
	return u
}

func (h *Handler) listSoundFonts(w http.ResponseWriter, r *http.Request) {
	items, err := h.api.ListSoundFonts(r.Context(), actor(r))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) requestUpload(w http.ResponseWriter, r *http.Request) {
	var in SoundFontUploadRequest
	if !decode(w, r, &in) {
		return
	}
	t, err := h.api.RequestSoundFontUpload(r.Context(), actor(r), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (h *Handler) completeUpload(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &in) {
		return
	}
	res, err := h.api.CompleteSoundFontUpload(r.Context(), actor(r), in.Key)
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

func (h *Handler) soundFontURL(w http.ResponseWriter, r *http.Request) {
	u, err := h.api.SoundFontURL(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// preview and render authorize the revision before reading the body, so
// foreign, unknown and malformed IDs are 404 whatever the body.
func (h *Handler) preview(w http.ResponseWriter, r *http.Request) {
	if err := h.api.AuthorizeRevision(r.Context(), actor(r), r.PathValue("id")); err != nil {
		writeError(w, r, err)
		return
	}
	var in PreviewRequest
	if !decode(w, r, &in) {
		return
	}
	if err := validateRequestJSONNulls(in.AccompanimentMode, in.accompanimentModeNull, in.soundFontIDNull); err != nil {
		writeError(w, r, err)
		return
	}
	res, err := h.api.RequestPreview(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
}

func (h *Handler) previewURL(w http.ResponseWriter, r *http.Request) {
	u, err := h.api.PreviewURL(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request) {
	if err := h.api.AuthorizeRevision(r.Context(), actor(r), r.PathValue("id")); err != nil {
		writeError(w, r, err)
		return
	}
	var in RenderRequest
	if !decode(w, r, &in) {
		return
	}
	if err := validateRequestJSONNulls(in.AccompanimentMode, in.accompanimentModeNull, in.soundFontIDNull); err != nil {
		writeError(w, r, err)
		return
	}
	res, err := h.api.RequestRender(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
}

func (h *Handler) listPackages(w http.ResponseWriter, r *http.Request) {
	items, err := h.api.ListPackages(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) getPackage(w http.ResponseWriter, r *http.Request) {
	p, err := h.api.GetPackage(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) file(w http.ResponseWriter, r *http.Request) {
	u, err := h.api.FileURL(r.Context(), actor(r), r.PathValue("id"), r.PathValue("path"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u.URL, http.StatusFound)
}

// fileURL answers the same short-lived signed URL as file, as JSON, for media
// elements: the browser then loads the object without needing the session
// cookie (some engines omit cookies on media requests).
func (h *Handler) fileURL(w http.ResponseWriter, r *http.Request) {
	u, err := h.api.FileURL(r.Context(), actor(r), r.PathValue("id"), r.PathValue("path"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, u)
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	d, err := h.api.Download(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+d.Filename+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if err := d.Write(r.Context(), w); err != nil {
		// Headers are sent: abort the connection so no truncated or corrupt
		// archive is ever completed.
		log.Printf("packages: download %s aborted: %v", r.URL.Path, err)
		panic(http.ErrAbortHandler)
	}
}
