package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"karaoke/internal/auth"
	"karaoke/internal/productions"
)

// makeDist builds dist/{index.html,assets/app.js} next to a secret file that
// must never be reachable.
func makeDist(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dist := filepath.Join(root, "dist")
	if err := os.MkdirAll(filepath.Join(dist, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		filepath.Join(dist, "index.html"):          "<!doctype html><title>SPA-INDEX</title>",
		filepath.Join(dist, "assets", "app.js"):    "console.log('APP-JS')",
		filepath.Join(root, "secret.txt"):          "TOP-SECRET",
		filepath.Join(root, "dist-other", "x.txt"): "SIBLING-SECRET",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dist
}

func serve(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/", nil)
	req.URL.Path = target // bypass client-side cleaning so raw traversal reaches the handler
	req.RequestURI = target
	h.ServeHTTP(rec, req)
	return rec
}

func TestSPAServesStaticAsset(t *testing.T) {
	rec := serve(SPAHandler(makeDist(t)), http.MethodGet, "/assets/app.js")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "APP-JS") {
		t.Fatalf("asset %d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("content-type %q", ct)
	}
}

func TestSPAFallsBackToIndexForClientRoutes(t *testing.T) {
	h := SPAHandler(makeDist(t))
	for _, p := range []string{"/", "/productions", "/productions/abc/edit", "/login"} {
		rec := serve(h, http.MethodGet, p)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "SPA-INDEX") {
			t.Errorf("%s: %d %q", p, rec.Code, rec.Body)
		}
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: content-type %q", p, rec.Header().Get("Content-Type"))
		}
	}
}

func TestSPAMissingFileWithExtensionIs404(t *testing.T) {
	rec := serve(SPAHandler(makeDist(t)), http.MethodGet, "/assets/missing.js")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "SPA-INDEX") {
		t.Fatalf("missing asset %d %q", rec.Code, rec.Body)
	}
}

func TestSPAIndexIsNotCached(t *testing.T) {
	rec := serve(SPAHandler(makeDist(t)), http.MethodGet, "/productions")
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("index cache-control %q", cc)
	}
}

func TestSPAHead(t *testing.T) {
	h := SPAHandler(makeDist(t))
	for _, p := range []string{"/assets/app.js", "/productions"} {
		rec := serve(h, http.MethodHead, p)
		if rec.Code != 200 || rec.Body.Len() != 0 {
			t.Errorf("HEAD %s: %d len %d", p, rec.Code, rec.Body.Len())
		}
	}
}

func TestSPARejectsOtherMethods(t *testing.T) {
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rec := serve(SPAHandler(makeDist(t)), m, "/productions")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
			t.Errorf("%s: allow %q", m, allow)
		}
	}
}

func TestSPAPathTraversalCannotEscapeDist(t *testing.T) {
	h := SPAHandler(makeDist(t))
	for _, p := range []string{
		"/../secret.txt", "/../../secret.txt", "/assets/../../secret.txt",
		`/..\secret.txt`, `/assets\..\..\secret.txt`, "/../dist-other/x.txt",
		"/%2e%2e/secret.txt", "/..%2fsecret.txt", "/index.html::$DATA", "/C:/Windows/win.ini",
	} {
		rec := serve(h, http.MethodGet, p)
		body := rec.Body.String()
		if strings.Contains(body, "SECRET") {
			t.Errorf("%s escaped dist: %d %q", p, rec.Code, body)
		}
		if rec.Code != 200 && rec.Code != 404 {
			t.Errorf("%s: unexpected status %d", p, rec.Code)
		}
	}
}

func TestSPADoesNotServeDirectoriesOrListings(t *testing.T) {
	rec := serve(SPAHandler(makeDist(t)), http.MethodGet, "/assets/")
	if strings.Contains(rec.Body.String(), "app.js") {
		t.Fatalf("directory listing %q", rec.Body)
	}
}

func TestRouterServesSPAButKeepsAPIErrorsJSON(t *testing.T) {
	dist := makeDist(t)
	r := NewRouter(Dependencies{Auth: auth.NewService(emptyStore{}, auth.Options{}), Productions: noProductions{}, WebDist: dist})

	rec := serve(r, http.MethodGet, "/productions/new")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "SPA-INDEX") {
		t.Fatalf("client route %d %q", rec.Code, rec.Body)
	}
	rec = serve(r, http.MethodGet, "/assets/app.js")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "APP-JS") {
		t.Fatalf("asset %d", rec.Code)
	}
	for _, tc := range []struct{ method, path string }{
		{"GET", "/v1/does-not-exist"}, {"GET", "/v1"}, {"POST", "/v1/nope"}, {"GET", "/internal/v1/nope"},
	} {
		rec = serve(r, tc.method, tc.path)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s %s: %d %q %q", tc.method, tc.path, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
			continue
		}
		var problem map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || problem["code"] != "not_found" {
			t.Errorf("%s %s: body %q", tc.method, tc.path, rec.Body)
		}
	}
	// Existing API routes keep their behaviour.
	rec = serve(r, http.MethodGet, "/v1/productions")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("api route %d", rec.Code)
	}
	rec = serve(r, http.MethodDelete, "/v1/productions")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("api wrong method %d", rec.Code)
	}
	rec = serve(r, http.MethodGet, "/healthz")
	if rec.Code != 200 || rec.Body.String() != `{"status":"ok"}` {
		t.Fatalf("healthz %d %q", rec.Code, rec.Body)
	}
	rec = serve(r, http.MethodPost, "/productions")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("spa post %d", rec.Code)
	}
}

func TestRouterWithoutWebDistIsAPIOnly(t *testing.T) {
	r := NewRouter(Dependencies{Auth: auth.NewService(emptyStore{}, auth.Options{})})
	rec := serve(r, http.MethodGet, "/productions")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("client route without dist %d", rec.Code)
	}
	rec = serve(r, http.MethodGet, "/v1/unknown")
	if rec.Code != http.StatusNotFound || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("unknown api %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

var _ productions.API = noProductions{}
