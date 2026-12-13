// Package httpapi builds the API HTTP handler.
package httpapi

import (
	"net/http"

	"karaoke/internal/auth"
	"karaoke/internal/catalog"
	"karaoke/internal/identity"
	"karaoke/internal/imagesearch"
	"karaoke/internal/jobs"
	"karaoke/internal/library"
	"karaoke/internal/lyricsref"
	"karaoke/internal/packages"
	"karaoke/internal/productions"
	"karaoke/internal/revisions"
)

// Dependencies are the collaborators the router wires into routes. Later
// tasks add fields here rather than growing NewRouter's parameter list.
type Dependencies struct {
	// Auth, when set, mounts /v1/auth routes and session/CSRF middleware.
	Auth *auth.Service
	// SecureCookies forces Secure session/CSRF cookies (see config.SecureCookies).
	SecureCookies bool
	// ClientIP is shared by login, challenge, and registration rate limiting.
	ClientIP *auth.ClientIPResolver
	// Identity mounts anonymous registration challenge and registration routes.
	Identity identity.API
	// Productions, when set together with Auth, mounts /v1/productions routes.
	Productions productions.API
	// Jobs, when set together with Auth, mounts the staff /v1/jobs routes and
	// the worker /internal/v1 routes. Internal routes accept only
	// "Authorization: Bearer <WorkerToken>" (never a staff session).
	Jobs        jobs.API
	WorkerToken string
	// Revisions, when set together with Auth, mounts the staff revision
	// routes (/v1/productions/{id}/revisions and /v1/revisions/...).
	Revisions revisions.API
	// Packages, when set together with Auth, mounts SoundFont (admin
	// management, staff listing), preview, render and package routes.
	Packages packages.API
	// Catalog mounts only the participant-safe latest-package catalog list.
	Catalog catalog.API
	// CatalogPlayer explicitly mounts the player route. It is normally the same
	// configured service as Catalog, but list-only services never mount it implicitly.
	CatalogPlayer catalog.PlayerAPI
	// Library mounts only the current actor's favorites and history routes.
	Library library.API
	// LyricsSearch mounts the editor's reference lyrics routes
	// (/v1/lyrics-search/status and /v1/productions/{id}/lyrics-search).
	LyricsSearch *lyricsref.Handler
	// ImageSearch mounts the editor's background image search routes
	// (/v1/image-search/status, /v1/productions/{id}/background-search and
	// /v1/productions/{id}/background-pick).
	ImageSearch *imagesearch.Handler
	// WebDist, when set, serves the built SPA from that directory for every
	// non-API GET/HEAD request (see SPAHandler). API paths (/v1, /internal,
	// /healthz) are never answered with the SPA.
	WebDist string
}

func NewRouter(deps Dependencies) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	if deps.Auth == nil {
		return withSPA(jsonNotFound(mux), deps.WebDist)
	}
	auth.NewHandler(deps.Auth, auth.HandlerOptions{SecureCookies: deps.SecureCookies}).Register(mux)
	if deps.Identity != nil {
		identity.NewHandler(deps.Identity, identity.HandlerOptions{
			SecureCookies: deps.SecureCookies, ClientIP: deps.ClientIP,
		}).Register(mux)
	}
	if deps.Productions != nil {
		productions.NewHandler(deps.Productions).Register(mux)
	}
	if deps.Jobs != nil {
		jobs.NewHandler(deps.Jobs, deps.WorkerToken).Register(mux)
	}
	if deps.Revisions != nil {
		revisions.NewHandler(deps.Revisions).Register(mux)
	}
	if deps.Packages != nil {
		packages.NewHandler(deps.Packages).Register(mux)
	}
	if deps.Catalog != nil {
		catalog.NewHandler(deps.Catalog, deps.CatalogPlayer).Register(mux)
	}
	if deps.Library != nil {
		library.NewHandler(deps.Library).Register(mux)
	}
	if deps.LyricsSearch != nil {
		deps.LyricsSearch.Register(mux)
	}
	if deps.ImageSearch != nil {
		deps.ImageSearch.Register(mux)
	}
	// Future routes: wrap with auth.RequireEditor, or auth.RequireRole("admin")
	// for admin-only routes.
	handler := deps.Auth.Middleware(jsonNotFound(mux), auth.HandlerOptions{SecureCookies: deps.SecureCookies})
	if deps.Identity != nil {
		handler = identity.NoStore(handler)
	}
	if deps.Library != nil {
		// Library cache protection must also cover auth-middleware failures.
		handler = library.NoStore(handler)
	}
	if deps.Catalog != nil {
		// Catalog cache protection also covers auth-middleware failures.
		handler = catalog.NoStore(handler)
	}
	return withSPA(handler, deps.WebDist)
}

// withSPA routes API paths to api and everything else to the SPA, when one
// is configured.
func withSPA(api http.Handler, webDist string) http.Handler {
	if webDist == "" {
		return api
	}
	spa := SPAHandler(webDist)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			api.ServeHTTP(w, r)
			return
		}
		spa.ServeHTTP(w, r)
	})
}
