package auth

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"time"
)

// Handler serves the /v1/auth endpoints.
type Handler struct {
	svc  *Service
	opts HandlerOptions
}

// HandlerOptions configures cookie issuing.
type HandlerOptions struct {
	// SecureCookies marks the session and CSRF cookies Secure on every
	// response (SECURE_COOKIES=true), for deployments where TLS ends at a
	// proxy and the API itself sees plain HTTP. Without it cookies are Secure
	// only on direct TLS connections; forwarded-protocol headers are never
	// trusted because clients can send them.
	SecureCookies bool
}

func NewHandler(svc *Service, opts ...HandlerOptions) *Handler {
	h := &Handler{svc: svc}
	if len(opts) > 0 {
		h.opts = opts[0]
	}
	return h
}

// Register adds the auth routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/auth/login", h.login)
	mux.Handle("POST /v1/auth/logout", RequireRole(RoleAdmin, RoleEditor)(http.HandlerFunc(h.logout)))
	mux.Handle("GET /v1/auth/me", RequireRole(RoleAdmin, RoleEditor)(http.HandlerFunc(h.me)))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (h *Handler) setCookies(w http.ResponseWriter, r *http.Request, session, csrf string, expires time.Time, maxAge int) {
	secure := h.opts.SecureCookies || r.TLS != nil
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: session, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: secure, Expires: expires, MaxAge: maxAge})
	http.SetCookie(w, &http.Cookie{Name: CSRFCookie, Value: csrf, Path: "/", HttpOnly: false,
		SameSite: http.SameSiteLaxMode, Secure: secure, Expires: expires, MaxAge: maxAge})
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}
	res, err := h.svc.Login(r.Context(), LoginInput{Email: body.Email, Password: body.Password, Client: clientIP(r)})
	switch {
	case errors.Is(err, ErrRateLimited):
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many login attempts; try again later")
		return
	case errors.Is(err, ErrPasswordServiceBusy):
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "password_service_busy", "Service busy; try again shortly")
		return
	case errors.Is(err, ErrInvalidCredentials):
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "Invalid email or password")
		return
	case err != nil:
		log.Printf("auth: login failed: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Internal error")
		return
	}
	h.setCookies(w, r, res.SessionToken, res.CSRFToken, res.ExpiresAt, int(h.svc.TTL().Seconds()))
	writeJSON(w, http.StatusOK, res.User)
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFrom(r.Context())
	if err := h.svc.Logout(r.Context(), p); err != nil {
		log.Printf("auth: logout failed: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Internal error")
		return
	}
	h.setCookies(w, r, "", "", time.Unix(0, 0), -1)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	u, _ := UserFrom(r.Context())
	writeJSON(w, http.StatusOK, u)
}
