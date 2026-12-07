package catalog

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"karaoke/internal/auth"
)

type Handler struct {
	api       API
	playerAPI PlayerAPI
}

func NewHandler(api API, player ...PlayerAPI) *Handler {
	h := &Handler{api: api}
	if len(player) != 0 {
		h.playerAPI = player[0]
	}
	return h
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("GET /v1/catalog", noStore(auth.RequireUser(http.HandlerFunc(h.list))))
	if h.playerAPI != nil {
		mux.Handle("GET /v1/catalog/{productionID}/player", noStore(auth.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.player(w, r, h.playerAPI)
		}))))
	}
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func isCatalogPath(path string) bool {
	if path == "/v1/catalog" {
		return true
	}
	parts := strings.Split(path, "/")
	return len(parts) == 5 && parts[0] == "" && parts[1] == "v1" && parts[2] == "catalog" &&
		parts[3] != "" && parts[4] == "player"
}

// NoStore applies the catalog cache contract outside authentication middleware,
// including forced-password, disabled-account and session-store failures.
func NoStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isCatalogPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	filter := ListFilter{
		Query: query.Get("q"), Language: query.Get("language"), AccompanimentMode: query.Get("accompaniment_mode"),
		Sort: query.Get("sort"), Cursor: query.Get("cursor"),
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			writeCatalogError(w, r, ErrInvalidFilter)
			return
		}
		filter.Limit = limit
	}
	actor, _ := auth.UserFrom(r.Context())
	result, err := h.api.List(r.Context(), actor, filter)
	if err != nil {
		writeCatalogError(w, r, err)
		return
	}
	writeCatalogJSON(w, http.StatusOK, result)
}

func (h *Handler) player(w http.ResponseWriter, r *http.Request, api PlayerAPI) {
	if r.URL.RawQuery != "" {
		writeCatalogJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "message": "Invalid player request"})
		return
	}
	actor, _ := auth.UserFrom(r.Context())
	descriptor, err := api.Player(r.Context(), actor, r.PathValue("productionID"), 0)
	if err != nil {
		writeCatalogError(w, r, err)
		return
	}
	writeCatalogJSON(w, http.StatusOK, descriptor)
}

func writeCatalogJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeCatalogError(w http.ResponseWriter, r *http.Request, err error) {
	code, message := "internal_error", "Internal error"
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrNotFound):
		code, message, status = "not_found", "Production not found", http.StatusNotFound
	case errors.Is(err, ErrInvalidCursor):
		code, message, status = "invalid_cursor", "Invalid cursor", http.StatusBadRequest
	case errors.Is(err, ErrInvalidFilter):
		code, message, status = "invalid_filter", "Invalid catalog filters", http.StatusBadRequest
	default:
		log.Printf("catalog: %s %s: %v", r.Method, r.URL.Path, err)
	}
	writeCatalogJSON(w, status, map[string]string{"code": code, "message": message})
}
