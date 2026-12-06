package library

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"karaoke/internal/auth"
	"karaoke/internal/catalog"
)

type Handler struct{ api API }

func NewHandler(api API) *Handler { return &Handler{api: api} }

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("GET /v1/favorites", libraryRoute(h.listFavorites))
	mux.Handle("PUT /v1/favorites/{productionID}", libraryRoute(h.addFavorite))
	mux.Handle("DELETE /v1/favorites/{productionID}", libraryRoute(h.removeFavorite))
	mux.Handle("GET /v1/history", libraryRoute(h.listHistory))
	mux.Handle("POST /v1/history/{productionID}", libraryRoute(h.recordOpen))
	mux.Handle("DELETE /v1/history/{productionID}", libraryRoute(h.deleteHistoryEntry))
	mux.Handle("DELETE /v1/history", libraryRoute(h.clearHistory))
}

func libraryRoute(handler func(http.ResponseWriter, *http.Request)) http.Handler {
	return auth.RequireUser(http.HandlerFunc(handler))
}

func isLibraryPath(path string) bool {
	if path == "/v1/favorites" || path == "/v1/history" {
		return true
	}
	parts := strings.Split(path, "/")
	return len(parts) == 4 && parts[0] == "" && parts[1] == "v1" &&
		(parts[2] == "favorites" || parts[2] == "history") && parts[3] != ""
}

// NoStore applies the library cache contract outside authentication middleware,
// including forced-password, CSRF, account-disabled, and session-store errors.
func NoStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isLibraryPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func libraryLimit(r *http.Request) (int, error) {
	query := r.URL.Query()
	if _, present := query["limit"]; !present {
		return 0, nil // Service applies the omitted-limit default.
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil {
		return 0, ErrInvalidLimit
	}
	// A present value, including zero, must be valid on its own.
	if limit == 0 {
		return 0, ErrInvalidLimit
	}
	return normalizeLibraryLimit(limit)
}

func (h *Handler) listFavorites(w http.ResponseWriter, r *http.Request) {
	limit, err := libraryLimit(r)
	if err != nil {
		writeLibraryError(w, r, err)
		return
	}
	actor, _ := auth.UserFrom(r.Context())
	result, err := h.api.ListFavorites(r.Context(), actor, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeLibraryError(w, r, err)
		return
	}
	writeLibraryJSON(w, http.StatusOK, result)
}

func (h *Handler) addFavorite(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFrom(r.Context())
	created, err := h.api.AddFavorite(r.Context(), actor, r.PathValue("productionID"))
	if err != nil {
		writeLibraryError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	w.WriteHeader(status)
}

func (h *Handler) removeFavorite(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFrom(r.Context())
	if err := h.api.RemoveFavorite(r.Context(), actor, r.PathValue("productionID")); err != nil {
		writeLibraryError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listHistory(w http.ResponseWriter, r *http.Request) {
	limit, err := libraryLimit(r)
	if err != nil {
		writeLibraryError(w, r, err)
		return
	}
	actor, _ := auth.UserFrom(r.Context())
	result, err := h.api.ListHistory(r.Context(), actor, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeLibraryError(w, r, err)
		return
	}
	writeLibraryJSON(w, http.StatusOK, result)
}

func (h *Handler) recordOpen(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFrom(r.Context())
	result, err := h.api.RecordOpen(r.Context(), actor, r.PathValue("productionID"))
	if err != nil {
		writeLibraryError(w, r, err)
		return
	}
	writeLibraryJSON(w, http.StatusOK, result)
}

func (h *Handler) deleteHistoryEntry(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFrom(r.Context())
	if err := h.api.DeleteHistory(r.Context(), actor, r.PathValue("productionID")); err != nil {
		writeLibraryError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) clearHistory(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFrom(r.Context())
	if err := h.api.ClearHistory(r.Context(), actor); err != nil {
		writeLibraryError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeLibraryJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeLibraryError(w http.ResponseWriter, r *http.Request, err error) {
	code, message := "internal_error", "Internal error"
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, catalog.ErrInvalidCursor):
		code, message, status = "invalid_cursor", "Invalid cursor", http.StatusBadRequest
	case errors.Is(err, ErrInvalidLimit):
		code, message, status = "invalid_limit", "Invalid limit", http.StatusBadRequest
	case errors.Is(err, ErrNotFound):
		code, message, status = "not_found", "Production not found", http.StatusNotFound
	default:
		log.Printf("library: %s %s: %v", r.Method, r.URL.Path, err)
	}
	writeLibraryJSON(w, status, map[string]string{"code": code, "message": message})
}
