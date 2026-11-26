// Package auth holds the glue service's session, identity and password
// primitives, shared by the JSON API and the HTML UI so there is exactly one
// cookie, one session table and one password check.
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
// the tailnet.
const SessionTTL = 30 * 24 * time.Hour

// BreakGlassUsername is the identity behind the shared password. It exists so a
// Keycloak outage cannot lock anyone out of their own DNS; it is always an
// admin.
const BreakGlassUsername = "admin"

// Session is who a cookie belongs to. CSRF is a per-session token minted at
// login; the HTML forms carry it and the UI checks it on every mutating POST,
// so a form submitted from another origin (or a stale page) is refused.
type Session struct {
	Username string
	Role     string
	Expiry   time.Time
	CSRF     string
}

// SessionStore is an in-memory, process-local session table. Restarting the
// service invalidates sessions, which is acceptable for a household tool.
type SessionStore struct {
	mu       sync.Mutex
	sessions map[string]Session
}

func NewSessionStore() *SessionStore {
	return &SessionStore{sessions: map[string]Session{}}
}

// Create issues a session token for an authenticated identity, along with the
// per-session CSRF token the HTML forms will carry.
func (s *SessionStore) Create(username, role string) (string, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", err
	}
	csrf, err := randomHex(32)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[token] = Session{Username: username, Role: role, Expiry: time.Now().Add(SessionTTL), CSRF: csrf}
	return token, nil
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// Lookup returns the session a token identifies, if it is still valid.
func (s *SessionStore) Lookup(token string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return Session{}, false
	}
	if time.Now().After(sess.Expiry) {
		delete(s.sessions, token)
		return Session{}, false
	}
	return sess, true
}

// Valid reports whether a token currently identifies a session.
func (s *SessionStore) Valid(token string) bool {
	_, ok := s.Lookup(token)
	return ok
}

// Revoke deletes a session immediately (sign out).
func (s *SessionStore) Revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// IsAdmin reports whether a role may administer everything.
func IsAdmin(role string) bool { return role == "admin" }

// VerifyPassword compares a submitted password against a hex sha256 hash in
// constant time. An empty hash never matches.
//
// Deliberately stdlib-only (no bcrypt/argon2 dependency): behind Tailscale, for
// a household password, a non-adaptive hash is an acceptable tradeoff. Swap in
// golang.org/x/crypto/bcrypt later without changing callers.
func VerifyPassword(hash, password string) bool {
	if hash == "" {
		return false
	}
	sum := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(hash)) == 1
}

// HashPassword returns the hex sha256 of a password, for storing a local one.
func HashPassword(password string) string {
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:])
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

// ClearCookieNamed expires an arbitrary cookie (used for the short-lived OIDC
// state cookie once the callback has consumed it).
func ClearCookieNamed(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}
