package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Session cookie name and lifetime.
const (
	sessionCookie = "catmonitor_session"
	sessionTTL    = 8 * time.Hour
)

// AuthManager handles session-based login for the console.
// Empty password = auth disabled (all APIs open, backward compatible).
type AuthManager struct {
	username string
	password string
	logger   *slog.Logger
	// secret is used to sign session cookies (derived from the password so
	// restarting with a new password invalidates all sessions).
	secret []byte
}

// NewAuthManager builds an AuthManager; empty password disables auth.
func NewAuthManager(username, password string, logger *slog.Logger) *AuthManager {
	am := &AuthManager{username: username, password: password, logger: logger}
	if password != "" {
		// HMAC key derived from username+password; changes on credential rotation.
		am.secret = []byte(username + ":" + password + ":catmonitor-session-secret")
	}
	return am

}

// Enabled reports whether authentication is active.
func (a *AuthManager) Enabled() bool { return a.password != "" }

// Login validates credentials and issues a signed session cookie.
func (a *AuthManager) Login(w http.ResponseWriter, username, password string) bool {
	if !a.Enabled() {
		return true // auth disabled, always succeeds
	}
	if username != a.username || password != a.password {
		return false
	}
	// Issue cookie: value = "username:expiry:signature"
	expiry := time.Now().Add(sessionTTL).Unix()
	payload := fmt.Sprintf("%s:%d", username, expiry)
	sig := a.sign(payload)
	value := payload + ":" + sig
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	a.logger.Info("login successful", "username", username)
	return true
}

// Logout clears the session cookie.
func (a *AuthManager) Logout(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
}

// Authenticated checks the request's session cookie.
func (a *AuthManager) Authenticated(r *http.Request) bool {
	if !a.Enabled() {
		return true // auth disabled
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	parts := strings.SplitN(cookie.Value, ":", 3)
	if len(parts) != 3 {
		return false
	}
	username, expiryStr, sig := parts[0], parts[1], parts[2]
	if username != a.username {
		return false
	}
	var expiry int64
	if _, err := fmt.Sscanf(expiryStr, "%d", &expiry); err != nil {
		return false
	}
	if time.Now().Unix() > expiry {
		return false
	}
	payload := username + ":" + expiryStr
	if !hmac.Equal([]byte(sig), []byte(a.sign(payload))) {
		return false
	}
	return true
}

// RequireAuth wraps a write-API handler to require authentication.
// Returns 401 if not authenticated (frontend shows login page).
func (a *AuthManager) RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.Authenticated(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		next(w, r)
	}
}

func (a *AuthManager) sign(payload string) string {
	mac := hmac.New(sha256.New, a.secret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
