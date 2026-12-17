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
	account  AccountAPI
	secure   bool
	clientIP *auth.ClientIPResolver
}

func NewHandler(api API, opts ...HandlerOptions) *Handler {
	account, _ := api.(AccountAPI)
	h := &Handler{api: api, account: account, clientIP: auth.NewClientIPResolver(nil)}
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
	case "/v1/auth/register/status", "/v1/auth/register/challenge", "/v1/auth/register", "/v1/auth/password/change", "/v1/admin/participants":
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
	mux.Handle("GET /v1/auth/register/status", http.HandlerFunc(h.registrationStatus))
	mux.Handle("POST /v1/auth/register/challenge", http.HandlerFunc(h.issueChallenge))
	mux.Handle("POST /v1/auth/register", http.HandlerFunc(h.register))
	user := auth.RequireUser
	admin := auth.RequireRole(auth.RoleAdmin)
	mux.Handle("POST /v1/auth/password/change", user(http.HandlerFunc(h.changePassword)))
	mux.Handle("GET /v1/admin/participants", admin(http.HandlerFunc(h.listParticipants)))
	mux.Handle("POST /v1/admin/participants", admin(http.HandlerFunc(h.createParticipant)))
	mux.Handle("PATCH /v1/admin/participants/{id}", admin(http.HandlerFunc(h.setParticipantActive)))
	mux.Handle("POST /v1/admin/participants/{id}/password-reset", admin(http.HandlerFunc(h.resetParticipantPassword)))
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

// registrationEnabled is true unless the identity service says otherwise, so
// registration-only test doubles keep the historical behavior.
func (h *Handler) registrationEnabled() bool {
	if svc, ok := h.api.(interface{ RegistrationEnabled() bool }); ok {
		return svc.RegistrationEnabled()
	}
	return true
}

// registrationStatus tells the login and registration pages whether to offer
// self-registration. Anonymous: it reveals only the deployment setting.
func (h *Handler) registrationStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": h.registrationEnabled()})
}

func writeRegistrationDisabled(w http.ResponseWriter) {
	writeProblem(w, http.StatusForbidden, "registration_disabled", "Self-registration is disabled; ask an administrator")
}

func (h *Handler) issueChallenge(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIdentityBodyBytes))
	if err != nil || len(bytes.TrimSpace(body)) != 0 {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}
	client := h.clientIP.RateLimitClient(r)
	challenge, err := h.api.IssueChallenge(r.Context(), client)
	switch {
	case errors.Is(err, ErrRegistrationDisabled):
		writeRegistrationDisabled(w)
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
	client := h.clientIP.RateLimitClient(r)
	result, err := h.api.Register(r.Context(), client, req)
	switch {
	case errors.Is(err, ErrRegistrationDisabled):
		writeRegistrationDisabled(w)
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

func (h *Handler) accountService(w http.ResponseWriter, r *http.Request) AccountAPI {
	if h.account != nil {
		return h.account
	}
	log.Printf("identity: %s %s: account API unavailable", r.Method, r.URL.Path)
	writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
	return nil
}

func writeAccountError(w http.ResponseWriter, r *http.Request, err error, retry time.Duration) {
	switch {
	case errors.Is(err, auth.ErrRateLimited):
		w.Header().Set("Retry-After", retryAfterSeconds(retry))
		writeProblem(w, http.StatusTooManyRequests, "rate_limited", "Too many requests; try again later")
	case errors.Is(err, auth.ErrPasswordServiceBusy):
		w.Header().Set("Retry-After", "2")
		writeProblem(w, http.StatusServiceUnavailable, "password_service_busy", "Service busy; try again shortly")
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeProblem(w, http.StatusUnauthorized, "invalid_credentials", "Invalid current password")
	case errors.Is(err, ErrForbidden):
		writeProblem(w, http.StatusForbidden, "forbidden", "Insufficient permissions")
	case errors.Is(err, ErrNotFound):
		writeProblem(w, http.StatusNotFound, "not_found", "Not found")
	case errors.Is(err, auth.ErrPasswordLength):
		writeProblem(w, http.StatusUnprocessableEntity, "invalid_password", "Password must contain 12-128 characters")
	case errors.Is(err, ErrInvalidEmail):
		writeProblem(w, http.StatusUnprocessableEntity, "invalid_email", "Invalid email address")
	case errors.Is(err, ErrParticipantExists):
		writeProblem(w, http.StatusConflict, "account_exists", "An account with this email already exists")
	default:
		log.Printf("identity: %s %s: %v", r.Method, r.URL.Path, err)
		writeProblem(w, http.StatusInternalServerError, "internal_error", "Internal error")
	}
}

func (h *Handler) changePassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	account := h.accountService(w, r)
	if account == nil {
		return
	}
	var req ChangePasswordRequest
	if !decodeIdentityJSON(w, r, &req) {
		return
	}
	actor, _ := auth.UserFrom(r.Context())
	client := h.clientIP.RateLimitClient(r)
	result, err := account.ChangePassword(r.Context(), actor, client, req)
	if err != nil {
		var retry time.Duration
		if svc, ok := h.api.(interface {
			PasswordRetryAfter(string, string) time.Duration
		}); ok {
			retry = svc.PasswordRetryAfter(actor.ID, client)
		}
		writeAccountError(w, r, err, retry)
		return
	}
	auth.WriteSessionCookies(w, r, result.Session, h.secure)
	writeJSON(w, http.StatusOK, result.User)
}

func (h *Handler) listParticipants(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	account := h.accountService(w, r)
	if account == nil {
		return
	}
	actor, _ := auth.UserFrom(r.Context())
	accounts, err := account.ListParticipants(r.Context(), actor)
	if err != nil {
		var retry time.Duration
		if svc, ok := h.api.(interface{ AdminRetryAfter(string) time.Duration }); ok {
			retry = svc.AdminRetryAfter(actor.ID)
		}
		writeAccountError(w, r, err, retry)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Items []ParticipantAccount `json:"items"`
	}{Items: accounts})
}

func (h *Handler) setParticipantActive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	account := h.accountService(w, r)
	if account == nil {
		return
	}
	var req struct {
		Active *bool `json:"active"`
	}
	if !decodeIdentityJSON(w, r, &req) {
		return
	}
	if req.Active == nil {
		writeProblem(w, http.StatusUnprocessableEntity, "invalid_active", "Active must be a boolean")
		return
	}
	actor, _ := auth.UserFrom(r.Context())
	if err := account.SetParticipantActive(r.Context(), actor, r.PathValue("id"), *req.Active); err != nil {
		var retry time.Duration
		if svc, ok := h.api.(interface{ AdminRetryAfter(string) time.Duration }); ok {
			retry = svc.AdminRetryAfter(actor.ID)
		}
		writeAccountError(w, r, err, retry)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) resetParticipantPassword(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	account := h.accountService(w, r)
	if account == nil {
		return
	}
	var req struct {
		NewTemporaryPassword string `json:"new_temporary_password"`
	}
	if !decodeIdentityJSON(w, r, &req) {
		return
	}
	actor, _ := auth.UserFrom(r.Context())
	temporaryPassword, err := account.ResetParticipantPassword(r.Context(), actor, r.PathValue("id"), req.NewTemporaryPassword)
	if err != nil {
		var retry time.Duration
		if svc, ok := h.api.(interface{ AdminRetryAfter(string) time.Duration }); ok {
			retry = svc.AdminRetryAfter(actor.ID)
		}
		writeAccountError(w, r, err, retry)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		TemporaryPassword string `json:"temporary_password"`
	}{TemporaryPassword: temporaryPassword})
}

func (h *Handler) createParticipant(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	account := h.accountService(w, r)
	if account == nil {
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if !decodeIdentityJSON(w, r, &req) {
		return
	}
	actor, _ := auth.UserFrom(r.Context())
	created, err := account.CreateParticipant(r.Context(), actor, req.Email)
	if err != nil {
		var retry time.Duration
		if svc, ok := h.api.(interface{ AdminRetryAfter(string) time.Duration }); ok {
			retry = svc.AdminRetryAfter(actor.ID)
		}
		writeAccountError(w, r, err, retry)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}
