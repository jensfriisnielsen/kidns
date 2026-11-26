package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

const testPassword = "correct-horse"

func newTestUI(t *testing.T) *UI {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kidns.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	p := &store.Profile{Name: "kids", TechnitiumGroup: "kids", CustomAllowedDomains: []string{"minecraft.net"}}
	if err := st.CreateProfile(p); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	if err := st.CreateDevice(&store.Device{Name: "Lea iPad", IP: "[IP_ADDRESS]", MAC: "aa:bb:cc:dd:ee:ff", ProfileID: p.ID}); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	if err := st.ReplaceScheduleWindows(p.ID, []store.ScheduleWindow{
		{DayOfWeek: 1, StartTime: "06:00", EndTime: "21:00"},
		{DayOfWeek: 5, StartTime: "06:00", EndTime: "21:00"},
		{DayOfWeek: 6, StartTime: "07:00", EndTime: "22:00"},
	}); err != nil {
		t.Fatalf("seed schedule: %v", err)
	}

	// ComputeProfileState only reads the store, so an unreachable Technitium
	// client is fine here.
	tc := technitium.NewClient("http://[IP_ADDRESS]:1", "token", "app", "cls")
	sched := scheduler.New(st, tc, time.Minute)

	sum := sha256.Sum256([]byte(testPassword))
	ui, err := New(st, sched, hex.EncodeToString(sum[:]), auth.NewSessionStore())
	if err != nil {
		t.Fatalf("new ui: %v", err)
	}
	return ui
}

func do(ui *UI, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	ui.ServeHTTP(rec, req)
	return rec
}

func TestUnauthenticatedRedirectsToLogin(t *testing.T) {
	ui := newTestUI(t)
	for _, path := range []string{"/", "/profiles", "/devices", "/activity"} {
		rec := do(ui, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("GET %s: code = %d, want 303", path, rec.Code)
		}
		if got := rec.Header().Get("Location"); !strings.HasPrefix(got, "/login") {
			t.Fatalf("GET %s: Location = %q, want /login...", path, got)
		}
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	ui := newTestUI(t)
	form := url.Values{"password": {"nope"}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := do(ui, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Incorrect password") {
		t.Fatalf("expected the error message in the body")
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("a failed login must not set a cookie")
	}
}

func TestLoginThenRenderPages(t *testing.T) {
	ui := newTestUI(t)

	// Login form renders.
	if rec := do(ui, httptest.NewRequest(http.MethodGet, "/login", nil)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Sign in") {
		t.Fatalf("login form: code=%d", rec.Code)
	}

	// Successful login sets the session cookie and redirects.
	form := url.Values{"password": {testPassword}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := do(ui, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: code = %d, want 303", rec.Code)
	}
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			session = c
		}
	}
	if session == nil || session.Value == "" {
		t.Fatalf("login did not set a %s cookie", auth.CookieName)
	}

	cases := []struct {
		path string
		want []string
	}{
		{"/", []string{"Overview", "kids", "blocking"}},
		{"/profiles", []string{"Profiles", "kids", "minecraft.net", "06:00-21:00"}},
		{"/devices", []string{"Devices", "Lea iPad", "aa:bb:cc:dd:ee:ff"}},
		{"/activity", []string{"Activity", "No alerts recorded"}},
		{"/assets/style.css", []string{"--accent"}},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.AddCookie(session)
		rec := do(ui, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: code = %d, want 200", c.path, rec.Code)
		}
		body := rec.Body.String()
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Fatalf("GET %s: body missing %q", c.path, w)
			}
		}
	}
}

func TestLogoutRevokesTheSession(t *testing.T) {
	ui := newTestUI(t)

	form := url.Values{"password": {testPassword}}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var session *http.Cookie
	for _, c := range do(ui, req).Result().Cookies() {
		if c.Name == auth.CookieName {
			session = c
		}
	}
	if session == nil {
		t.Fatal("no session cookie from login")
	}

	lr := httptest.NewRequest(http.MethodPost, "/logout", nil)
	lr.AddCookie(session)
	if rec := do(ui, lr); rec.Code != http.StatusSeeOther {
		t.Fatalf("logout: code = %d, want 303", rec.Code)
	}

	after := httptest.NewRequest(http.MethodGet, "/", nil)
	after.AddCookie(session)
	if rec := do(ui, after); rec.Code != http.StatusSeeOther {
		t.Fatalf("after logout: code = %d, want 303 (session should be revoked)", rec.Code)
	}
}

func TestScheduleSummaryIsMondayFirst(t *testing.T) {
	got := scheduleSummary([]store.ScheduleWindow{
		{DayOfWeek: 6, StartTime: "07:00", EndTime: "22:00"},
		{DayOfWeek: 5, StartTime: "06:00", EndTime: "21:00"},
		{DayOfWeek: 1, StartTime: "06:00", EndTime: "21:00"},
	})
	want := "mon,fri 06:00-21:00; sat 07:00-22:00"
	if got != want {
		t.Fatalf("scheduleSummary = %q, want %q", got, want)
	}
}
