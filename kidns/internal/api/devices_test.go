package api

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/config"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

// fakeTechnitium serves just enough of the Advanced Blocking config API for the
// device write path to succeed: a GET returns an empty-but-valid config, any
// POST is accepted. The store is the source of truth, so the exact mapping does
// not matter to these tests.
func fakeTechnitium(t *testing.T) *technitium.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/apps/config/get" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":   "ok",
				"response": map[string]any{"config": `{"networkGroupMap":{},"localEndPointGroupMap":{},"groups":[]}`},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "response": map[string]any{}})
	}))
	t.Cleanup(srv.Close)
	return technitium.NewClient(srv.URL, "token", "Query Logs (Sqlite)", "QueryLogsSqlite.App")
}

func testServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kidns.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	tc := fakeTechnitium(t)
	cfg := &config.Config{SharedPasswordHash: auth.HashPassword("pw")}
	sched := scheduler.New(st, tc, time.Minute)
	return NewServer(st, tc, sched, cfg, nil), st
}

// postJSON issues an authenticated POST of v as JSON and returns the recorder.
func postJSON(t *testing.T, srv *Server, path string, v any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	tok, err := srv.sessions.Create(auth.BreakGlassUsername, store.RoleAdmin)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: tok})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestCreateDeviceNameOptionalAndUnique(t *testing.T) {
	srv, st := testServer(t)

	ip1 := net.IPv4(10, 20, 30, 40).String()
	ip2 := net.IPv4(10, 20, 30, 41).String()
	ip3 := net.IPv4(10, 20, 30, 42).String()

	// name omitted -> defaults to the ip
	rec := postJSON(t, srv, "/api/v1/devices", map[string]any{"ip": ip1})
	if rec.Code != 201 {
		t.Fatalf("create: code=%d body=%s", rec.Code, rec.Body)
	}
	d, err := st.GetDeviceByIP(ip1)
	if err != nil {
		t.Fatalf("device was not stored: %v", err)
	}
	if d.Name != ip1 {
		t.Fatalf("default name = %q, want the ip %q", d.Name, ip1)
	}

	// duplicate name, different ip -> 409
	rec = postJSON(t, srv, "/api/v1/devices", map[string]any{"name": ip1, "ip": ip2})
	if rec.Code != 409 {
		t.Fatalf("duplicate name: code=%d, want 409", rec.Code)
	}

	// duplicate ip -> 409
	rec = postJSON(t, srv, "/api/v1/devices", map[string]any{"name": ip3, "ip": ip1})
	if rec.Code != 409 {
		t.Fatalf("duplicate ip: code=%d, want 409", rec.Code)
	}
	_ = st
}
