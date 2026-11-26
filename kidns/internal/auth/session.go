// Package auth holds the glue service's session and password primitives, shared
// by the JSON API and the HTML UI so there is exactly one cookie and one
// password check.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

// CookieName is the session cookie shared by the API and the web UI.
const CookieName = "glue_session"

// SessionTTL is deliberately long: this is a household tool reachable only over
// the tailnet, and today there is one shared login (per-user OIDC lands later).
const SessionTTL = 30 * 24 * time.Hour

// SessionStore is an in-memory, process-local session table. Restarting the
// service invalidates sessions, which is acceptable for a household tool.
type SessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time
}

func NewSessionStore() *SessionStore {
	return &SessionStore{sessions: map[string]time.Time{}}
}

func (s *SessionStore) Create() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[token] = time.Now().Add(SessionTTL)
	return token, nil
}

func (s *SessionStore) Valid(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expiry, ok := s.sessions[token]
	if !ok {
		return false
	}
	if time.Now().After(expiry) {
		delete(s.sessions, token)
		return false
	}
	return true
}

func (s *SessionStore) Revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// VerifyPassword compares a submitted password against the configured hex sha256
// hash in constant time.
//
// Deliberately stdlib-only (no bcrypt/argon2 dependency): behind Tailscale/LAN,
// for a single shared household password, a non-adaptive hash is an acceptable
// tradeoff. Swap in golang.org/x/crypto/bcrypt later without changing callers.
func VerifyPassword(hash, password string) bool {
	if hash == "" {
		return false
	}
	sum := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(hash)) == 1
}

// SetCookie issues the (HttpOnly, SameSite=Lax) session cookie.
func SetCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(SessionTTL.Seconds()),
	})
}

// ClearCookie expires the session cookie.
func ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}
