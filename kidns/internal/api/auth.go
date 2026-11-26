package api

import (
	"net/http"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/store"
)

type loginRequest struct {
	Password string `json:"password"`
}

// handleLogin checks the submitted password against the configured shared
// password hash, then issues a session cookie. The session/IP/password
// primitives live in internal/auth so the HTML UI shares them.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if !auth.VerifyPassword(s.cfg.SharedPasswordHash, req.Password) {
		writeError(w, http.StatusUnauthorized, "incorrect password")
		return
	}

	token, err := s.sessions.Create(auth.BreakGlassUsername, store.RoleAdmin)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create session")
		return
	}

	auth.SetCookie(w, token)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(auth.CookieName)
		if err != nil || !s.sessions.Valid(cookie.Value) {
			writeError(w, http.StatusUnauthorized, "not authenticated")
			return
		}
		next.ServeHTTP(w, r)
	})
}
