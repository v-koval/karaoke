// Package httpapi builds the API HTTP handler.
package httpapi

import (
	"net/http"

	"karaoke/internal/auth"
)

// Dependencies are the collaborators the router wires into routes. Later
// tasks add fields here rather than growing NewRouter's parameter list.
type Dependencies struct {
	// Auth, when set, mounts /v1/auth routes and session/CSRF middleware.
	Auth *auth.Service
}

func NewRouter(deps Dependencies) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	if deps.Auth == nil {
		return mux
	}
	auth.NewHandler(deps.Auth).Register(mux)
	// Future routes: wrap with auth.RequireEditor, or auth.RequireRole("admin")
	// for admin-only routes such as soundfont management.
	return deps.Auth.Middleware(mux)
}
