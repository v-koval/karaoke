package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"karaoke/internal/auth"
)

const maxIdentityBodyBytes = 4 << 10

type HandlerOptions struct {
	SecureCookies bool
	ClientIP      *auth.ClientIPResolver
}

type Handler struct {
	api      API
	secure   bool
	clientIP *auth.ClientIPResolver
}

func NewHandler(api API, opts ...HandlerOptions) *Handler {
	h := &Handler{api: api, clientIP: auth.NewClientIPResolver(nil)}
	if len(opts) > 0 {
		h.secure = opts[0].SecureCookies
		if opts[0].ClientIP != nil {
			h.clientIP = opts[0].ClientIP
		}
	}
	return h
}

func isIdentityPath(path string) bool {
	switch path {
	case "/v1/auth/register/challenge", "/v1/auth/register", "/v1/auth/password/change", "/v1/admin/participants":
		return true
	}
	parts := strings.Split(path, "/")
	if len(parts) == 5 && parts[0] == "" && parts[1] == "v1" && parts[2] == "admin" &&
		parts[3] == "participants" && parts[4] != "" {
		return true
	}
	return len(parts) == 6 && parts[0] == "" && parts[1] == "v1" && parts[2] == "admin" &&
		parts[3] == "participants" && parts[4] != "" && parts[5] == "password-reset"
}

// NoStore applies the identity cache contract outside authentication
// middleware, including responses that middleware generates before routing.
func NoStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isIdentityPath(r.URL.Path) {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("POST /v1/auth/register/challenge", http.HandlerFunc(h.issueChallenge))
	mux.Handle("POST /v1/auth/register", http.HandlerFunc(h.register))
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeProblem(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

func decodeIdentityJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxIdentityBodyBytes))
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil || decoder.Decode(&struct{}{}) != io.EOF ||
		bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return false
	}
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	if err := strict.Decode(dst); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return false
	}
	return true
}

func retryAfterSeconds(retry time.Duration) string {
	seconds := int64(1)
	if retry > 0 {
		seconds = int64((retry-1)/time.Second + 1)
	}
	return strconv.FormatInt(seconds, 10)
}

func (h *Handler) issueChallenge(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIdentityBodyBytes))
	if err != nil || len(bytes.TrimSpace(body)) != 0 {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}
	client := h.clientIP.ClientIP(r)
	challenge, err := h.api.IssueChallenge(r.Context(), client)
	switch {
	case errors.Is(err, auth.ErrRateLimited):
		var retry time.Duration
		if svc, ok := h.api.(interface{ ChallengeRetryAfter(string) time.Duration }); ok {
			retry = svc.ChallengeRetryAfter(client)
		}
		w.Header().Set("Retry-After", retryAfterSeconds(retry))
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "Too many challenge requests; try again later")
	case err != nil:
		log.Printf("identity: %s %s: %v", r.Method, r.URL.Path, err)
		writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
	default:
		writeJSON(w, http.StatusOK, challenge)
	}
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req RegistrationRequest
	if !decodeIdentityJSON(w, r, &req) {
		return
	}
	client := h.clientIP.ClientIP(r)
	result, err := h.api.Register(r.Context(), client, req)
	switch {
	case errors.Is(err, auth.ErrRateLimited):
		var retry time.Duration
		if svc, ok := h.api.(interface {
			RegistrationRetryAfter(string, string) time.Duration
		}); ok {
			retry = svc.RegistrationRetryAfter(client, req.Email)
		}
		w.Header().Set("Retry-After", retryAfterSeconds(retry))
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "Too many registration attempts; try again later")
	case errors.Is(err, auth.ErrPasswordServiceBusy):
		w.Header().Set("Retry-After", "2")
		writeProblem(w, http.StatusServiceUnavailable, "password_service_busy", "Service busy; try again shortly")
	case errors.Is(err, ErrInvalidChallenge):
		writeProblem(w, http.StatusBadRequest, "invalid_challenge", "Invalid or expired registration challenge")
	case errors.Is(err, ErrRegistrationUnavailable):
		writeProblem(w, http.StatusConflict, "registration_unavailable", "Registration is unavailable")
	case errors.Is(err, ErrInvalidEmail):
		writeProblem(w, http.StatusUnprocessableEntity, "invalid_email", "Invalid email address")
	case errors.Is(err, auth.ErrPasswordLength):
		writeProblem(w, http.StatusUnprocessableEntity, "invalid_password", "Password must contain 12-128 characters")
	case err != nil:
		log.Printf("identity: %s %s: %v", r.Method, r.URL.Path, err)
		writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
	default:
		auth.WriteSessionCookies(w, r, result.Session, h.secure)
		writeJSON(w, http.StatusCreated, result.User)
	}
}
