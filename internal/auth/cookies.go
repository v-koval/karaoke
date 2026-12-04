package auth

import (
	"net/http"
	"time"
)

// WriteSessionCookies writes the HttpOnly session cookie and its readable CSRF
// companion. Tokens are transported only in these cookies, never in JSON.
func WriteSessionCookies(w http.ResponseWriter, r *http.Request, result LoginResult, secure bool) {
	secure = secure || r.TLS != nil
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: result.SessionToken, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: secure, Expires: result.ExpiresAt, MaxAge: result.MaxAge,
	})
	http.SetCookie(w, &http.Cookie{
		Name: CSRFCookie, Value: result.CSRFToken, Path: "/", HttpOnly: false,
		SameSite: http.SameSiteLaxMode, Secure: secure, Expires: result.ExpiresAt, MaxAge: result.MaxAge,
	})
}

// ClearSessionCookies expires both session-related cookies on every path where
// they were originally written.
func ClearSessionCookies(w http.ResponseWriter, r *http.Request, secure bool) {
	secure = secure || r.TLS != nil
	expires := time.Unix(0, 0)
	for _, name := range []string{SessionCookie, CSRFCookie} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: "", Path: "/", HttpOnly: name == SessionCookie,
			SameSite: http.SameSiteLaxMode, Secure: secure, Expires: expires, MaxAge: -1,
		})
	}
}
