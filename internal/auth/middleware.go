package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const (
	SessionCookie = "karaoke_session"
	CSRFCookie    = "karaoke_csrf"
	CSRFHeader    = "X-CSRF-Token"

	loginPath = "/v1/auth/login"
)

type ctxKey struct{}

// PrincipalFrom returns the authenticated principal, if any.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// UserFrom returns the authenticated user, if any.
func UserFrom(ctx context.Context) (User, bool) {
	p, ok := PrincipalFrom(ctx)
	return p.User, ok
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": message})
}

func isMutating(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// Middleware resolves the session cookie into a request-context principal and
// enforces CSRF on mutating /v1/ requests (except login). Requests without a
// valid session continue anonymously; use RequireRole to reject them.
func (s *Service) Middleware(next http.Handler, options ...HandlerOptions) http.Handler {
	secureCookies := len(options) > 0 && options[0].SecureCookies
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		c, err := r.Cookie(SessionCookie)
		if err != nil || c.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		p, err := s.Authenticate(r.Context(), c.Value)
		if errors.Is(err, ErrUnauthenticated) {
			next.ServeHTTP(w, r)
			return
		}
		if errors.Is(err, ErrAccountDisabled) {
			w.Header().Set("Cache-Control", "no-store")
			ClearSessionCookies(w, r, secureCookies)
			writeError(w, http.StatusForbidden, "account_disabled", "Account disabled")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal_error", "Internal error")
			return
		}
		if p.User.MustChangePassword && !passwordGateAllowed(r.Method, r.URL.Path) {
			writeError(w, http.StatusForbidden, "password_change_required", "Password change required")
			return
		}
		if isMutating(r.Method) && !(r.Method == http.MethodPost && r.URL.Path == loginPath) {
			hdr := r.Header.Get(CSRFHeader)
			ck, cerr := r.Cookie(CSRFCookie)
			if hdr == "" || cerr != nil || subtle.ConstantTimeCompare([]byte(hdr), []byte(ck.Value)) != 1 || !s.CheckCSRF(p, hdr) {
				writeError(w, http.StatusForbidden, "csrf_failed", "CSRF validation failed")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
	})
}

// RequireRole allows only authenticated users holding one of roles.
func RequireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, ok := UserFrom(r.Context())
			if !ok {
				writeError(w, http.StatusUnauthorized, "unauthenticated", "Authentication required")
				return
			}
			for _, role := range roles {
				if u.Role == role {
					next.ServeHTTP(w, r)
					return
				}
			}
			writeError(w, http.StatusForbidden, "forbidden", "Insufficient permissions")
		})
	}
}

// RequireEditor allows admins and editors.
func RequireEditor(next http.Handler) http.Handler {
	return RequireRole(RoleAdmin, RoleEditor)(next)
}

func RequireUser(next http.Handler) http.Handler {
	return RequireRole(RoleAdmin, RoleEditor, RoleParticipant)(next)
}

func passwordGateAllowed(method, path string) bool {
	return (method == http.MethodGet && path == "/v1/auth/me") ||
		(method == http.MethodPost && (path == "/v1/auth/logout" || path == "/v1/auth/password/change"))
}
