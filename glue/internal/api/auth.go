package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

const sessionCookieName = "glue_session"
const sessionTTL = 30 * 24 * time.Hour // household tool, one shared login: long-lived sessions are fine

type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time // token -> expiry
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: map[string]time.Time{}}
}

func (s *sessionStore) create() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[token] = time.Now().Add(sessionTTL)
	return token, nil
}

func (s *sessionStore) valid(token string) bool {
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

type loginRequest struct {
	Password string `json:"password"`
}

// handleLogin checks the submitted password against the configured shared password hash
// (sha256, stored as hex - see config.Config.SharedPasswordHash / glue.nix's secretsFile
// docs) using a constant-time comparison, then issues a session cookie.
//
// This is deliberately stdlib-only (no bcrypt/argon2 dependency we can't vendor-verify in
// this environment). For a single shared household password behind Tailscale/LAN, a
// non-adaptive hash is an acceptable tradeoff; if you want slower, salted hashing later,
// swap this comparison for golang.org/x/crypto/bcrypt without changing the API shape.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	sum := sha256.Sum256([]byte(req.Password))
	given := hex.EncodeToString(sum[:])

	if subtle.ConstantTimeCompare([]byte(given), []byte(s.cfg.SharedPasswordHash)) != 1 {
		writeError(w, http.StatusUnauthorized, "incorrect password")
		return
	}

	token, err := s.sessions.create()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create session")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil || !s.sessions.valid(cookie.Value) {
			writeError(w, http.StatusUnauthorized, "not authenticated")
			return
		}
		next.ServeHTTP(w, r)
	})
}
