package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// isAPIPath reports whether a (cleaned or raw) URL path belongs to the API,
// which must answer JSON and never fall back to the SPA.
func isAPIPath(p string) bool {
	for _, prefix := range []string{"/v1", "/internal"} {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return p == "/healthz"
}

func writeNotFoundJSON(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": "not_found", "message": "Not found"})
}

var otherMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// jsonNotFound answers unmatched API requests with the {code, message} JSON
// problem shape. Requests whose path exists under another method still get
// the mux's 405 with its Allow header.
func jsonNotFound(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" && !matchesOtherMethod(mux, r) {
			writeNotFoundJSON(w)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func matchesOtherMethod(mux *http.ServeMux, r *http.Request) bool {
	for _, m := range otherMethods {
		if m == r.Method {
			continue
		}
		probe := r.Clone(r.Context())
		probe.Method = m
		if _, pattern := mux.Handler(probe); pattern != "" {
			return true
		}
	}
	return false
}

// within reports whether target is root itself or below it.
func within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// staticCandidate maps a slash-separated path relative to root onto the
// filesystem and reports whether the result stays inside root (before any
// symlink is resolved).
func staticCandidate(root, rel string) (string, bool) {
	candidate := filepath.Join(root, filepath.FromSlash(rel))
	return candidate, within(root, candidate)
}

// SPAHandler serves the built single-page app in dist: existing regular files
// as static assets, and index.html for client-side routes (paths without a
// file extension). Only GET and HEAD are allowed. Paths are cleaned and every
// resolved file (symlinks included) must stay inside dist; backslashes, colons
// and NUL are refused so Windows path syntax cannot reach the filesystem. API
// paths are never answered with the SPA.
func SPAHandler(dist string) http.Handler {
	root, err := filepath.Abs(dist)
	if err != nil {
		root = filepath.Clean(dist)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		realRoot = root
	}
	index := filepath.Join(root, "index.html")

	serve := func(w http.ResponseWriter, r *http.Request, name string, isIndex bool) bool {
		f, err := os.Open(name)
		if err != nil {
			return false
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		switch {
		case isIndex:
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			// Vite fingerprints everything under assets/.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if strings.ContainsAny(r.URL.Path, "\\:\x00") {
			http.NotFound(w, r)
			return
		}
		clean := path.Clean("/" + r.URL.Path)
		if isAPIPath(clean) {
			writeNotFoundJSON(w)
			return
		}
		if rel := strings.TrimPrefix(clean, "/"); rel != "" && rel != "index.html" {
			candidate, ok := staticCandidate(root, rel)
			if !ok {
				http.NotFound(w, r)
				return
			}
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
				if real, err := filepath.EvalSymlinks(candidate); err != nil || !within(realRoot, real) {
					http.NotFound(w, r)
					return
				}
				if serve(w, r, candidate, false) {
					return
				}
			}
			// A missing file (anything with an extension) is a real 404, so
			// a broken asset URL never receives HTML.
			if path.Ext(clean) != "" {
				http.NotFound(w, r)
				return
			}
		}
		if !serve(w, r, index, true) {
			http.NotFound(w, r)
		}
	})
}
