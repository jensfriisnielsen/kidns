// Package api is the glue service's REST API (and, eventually, embedded mobile UI).
package api

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/config"
	"github.com/jensfriisnielsen/kidns/internal/oidc"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/tailscale"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
	"github.com/jensfriisnielsen/kidns/internal/webui"
)

type Server struct {
	st    *store.Store
	tc    *technitium.Client
	sched *scheduler.Scheduler
	cfg   *config.Config
	idp   *oidc.Provider

	sessions *auth.SessionStore
	mux      *http.ServeMux
}

func NewServer(st *store.Store, tc *technitium.Client, sched *scheduler.Scheduler, cfg *config.Config, idp *oidc.Provider) *Server {
	s := &Server{
		st:       st,
		tc:       tc,
		sched:    sched,
		cfg:      cfg,
		idp:      idp,
		sessions: auth.NewSessionStore(),
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return withLogging(s.mux)
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start))
	})
}

func (s *Server) routes() {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/v1/login", s.handleLogin)
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)

	mux.Handle("GET /api/v1/devices", s.auth(http.HandlerFunc(s.listDevices)))
	mux.Handle("POST /api/v1/devices", s.auth(http.HandlerFunc(s.createDevice)))
	mux.Handle("GET /api/v1/devices/{id}", s.auth(http.HandlerFunc(s.getDevice)))
	mux.Handle("PATCH /api/v1/devices/{id}", s.auth(http.HandlerFunc(s.updateDevice)))
	mux.Handle("DELETE /api/v1/devices/{id}", s.auth(http.HandlerFunc(s.deleteDevice)))
	mux.Handle("POST /api/v1/devices/{id}/profile", s.auth(http.HandlerFunc(s.switchDeviceProfile)))

	mux.Handle("GET /api/v1/profiles", s.auth(http.HandlerFunc(s.listProfiles)))
	mux.Handle("POST /api/v1/profiles", s.auth(http.HandlerFunc(s.createProfile)))
	mux.Handle("GET /api/v1/profiles/{id}", s.auth(http.HandlerFunc(s.getProfile)))
	mux.Handle("PATCH /api/v1/profiles/{id}", s.auth(http.HandlerFunc(s.updateProfile)))
	mux.Handle("DELETE /api/v1/profiles/{id}", s.auth(http.HandlerFunc(s.deleteProfile)))
	mux.Handle("GET /api/v1/profiles/{id}/status", s.auth(http.HandlerFunc(s.getProfileStatus)))

	mux.Handle("GET /api/v1/profiles/{id}/schedule", s.auth(http.HandlerFunc(s.getSchedule)))
	mux.Handle("PUT /api/v1/profiles/{id}/schedule", s.auth(http.HandlerFunc(s.replaceSchedule)))
	mux.Handle("POST /api/v1/profiles/{id}/schedule/windows", s.auth(http.HandlerFunc(s.addScheduleWindow)))
	mux.Handle("DELETE /api/v1/profiles/{id}/schedule/windows/{windowId}", s.auth(http.HandlerFunc(s.deleteScheduleWindow)))

	mux.Handle("GET /api/v1/profiles/{id}/overrides", s.auth(http.HandlerFunc(s.listOverrides)))
	mux.Handle("POST /api/v1/profiles/{id}/overrides", s.auth(http.HandlerFunc(s.createOverride)))
	mux.Handle("DELETE /api/v1/overrides/{id}", s.auth(http.HandlerFunc(s.cancelOverride)))

	// Not in the original plan table, but necessary glue: assigning curated blocklists
	// (from the /blocklists catalog) onto a specific profile.
	mux.Handle("PUT /api/v1/profiles/{id}/blocklists", s.auth(http.HandlerFunc(s.setProfileBlocklists)))

	mux.Handle("GET /api/v1/killswitch", s.auth(http.HandlerFunc(s.getKillSwitch)))
	mux.Handle("POST /api/v1/killswitch", s.auth(http.HandlerFunc(s.activateKillSwitch)))
	mux.Handle("DELETE /api/v1/killswitch", s.auth(http.HandlerFunc(s.deactivateKillSwitch)))

	mux.Handle("GET /api/v1/blocklists", s.auth(http.HandlerFunc(s.listBlocklistCatalog)))
	mux.Handle("POST /api/v1/blocklists", s.auth(http.HandlerFunc(s.upsertBlocklistCatalogEntry)))

	mux.Handle("GET /api/v1/activity", s.auth(http.HandlerFunc(s.getActivity)))
	mux.Handle("GET /api/v1/activity/alerts", s.auth(http.HandlerFunc(s.getAlertHistory)))

	// HTML UI, on the same store/session as the API. Mounted at the root; the
	// more specific /api/v1/... patterns above still win. A template error
	// disables only the UI, never the API.
	var ts *tailscale.Client
	if s.cfg.TailscaleAPIToken != "" {
		ts = tailscale.NewClient(s.cfg.TailscaleAPIToken, s.cfg.TailscaleTailnet)
	}
	if ui, err := webui.New(webui.Options{
		Store:          s.st,
		Technitium:     s.tc,
		Scheduler:      s.sched,
		PasswordHash:   s.cfg.SharedPasswordHash,
		Sessions:       s.sessions,
		OIDC:           s.idp,
		DefaultRole:    s.cfg.DefaultRole,
		DefaultProfile: s.cfg.DefaultProfile,
		Tailscale:      ts,
	}); err != nil {
		log.Printf("api: web UI disabled: %v", err)
	} else {
		mux.Handle("/", ui)
	}

	s.mux = mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---------- shared helpers ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			log.Printf("api: encoding response: %v", err)
		}
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func idParam(r *http.Request, name string) (int64, error) {
	return strconv.ParseInt(r.PathValue(name), 10, 64)
}

// applyNowBestEffort triggers an immediate scheduler sync after a store change, logging
// (not failing the request on) any error - the next tick will retry regardless.
func (s *Server) applyNowBestEffort(r *http.Request) {
	if err := s.sched.ApplyNow(r.Context()); err != nil {
		log.Printf("api: immediate scheduler apply after %s %s: %v", r.Method, r.URL.Path, err)
	}
}
