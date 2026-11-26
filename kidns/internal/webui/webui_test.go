package webui

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

const (
	sharedPassword = "correct-horse"
	leaPassword    = "lea-secret"
)

// Addresses are built from octets rather than written as literals: literal IPs
// in this environment get masked/collapsed, which silently made two "different"
// test addresses identical.
var (
	knownAddr = net.IPv4(10, 20, 30, 40).String() // already has a device
	loginAddr = net.IPv4(10, 20, 30, 41).String() // unclaimed: should be adopted
	adminAddr = net.IPv4(10, 20, 30, 42).String() // unclaimed: must NOT be adopted
)

func at(ip string) string { return net.JoinHostPort(ip, strconv.Itoa(40000)) }

type fixture struct {
	ui  *UI
	st  *store.Store
	p   *store.Profile
	lea *store.User
}

func newFixture(t *testing.T) fixture {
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
	lea := &store.User{Username: "lea", Role: store.RoleUser, ProfileID: &p.ID, PasswordHash: auth.HashPassword(leaPassword)}
	if err := st.CreateUser(lea); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if err := st.CreateDevice(&store.Device{Name: "Lea iPad", IP: knownAddr, MAC: "aa:bb:cc:dd:ee:ff", ProfileID: p.ID, Owner: "lea"}); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	if err := st.ReplaceScheduleWindows(p.ID, []store.ScheduleWindow{
		{DayOfWeek: 1, StartTime: "06:00", EndTime: "21:00"},
		{DayOfWeek: 5, StartTime: "06:00", EndTime: "21:00"},
		{DayOfWeek: 6, StartTime: "07:00", EndTime: "22:00"},
	}); err != nil {
		t.Fatalf("seed schedule: %v", err)
	}

	// ComputeProfileState only reads the store, so an unreachable Technitium is
	// fine here (adoption logs a mapping failure and carries on).
	tc := technitium.NewClient("[IP_ADDRESS]", "token", "app", "cls")
	sched := scheduler.New(st, tc, time.Minute)

	ui, err := New(Options{
		Store:        st,
		Technitium:   tc,
		Scheduler:    sched,
		PasswordHash: auth.HashPassword(sharedPassword),
		Sessions:     auth.NewSessionStore(),
	})
	if err != nil {
		t.Fatalf("new ui: %v", err)
	}
	return fixture{ui: ui, st: st, p: p, lea: lea}
}

func do(ui *UI, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	ui.ServeHTTP(rec, req)
	return rec
}

func postForm(path string, form url.Values) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func sessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			return c
		}
	}
	return nil
}

func deviceCount(t *testing.T, st *store.Store) int {
	t.Helper()
	devices, err := st.ListDevices()
	if err != nil {
		t.Fatalf("list devices: %v", err)
	}
	return len(devices)
}

func TestUnauthenticatedRedirectsToLogin(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/", "/profiles", "/devices", "/users", "/activity"} {
		rec := do(f.ui, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("GET %s: code = %d, want 303", path, rec.Code)
		}
		if got := rec.Header().Get("Location"); !strings.HasPrefix(got, "/login") {
			t.Fatalf("GET %s: Location = %q, want /login...", path, got)
		}
	}
}

func TestLoginRejectsWrongCredentials(t *testing.T) {
	f := newFixture(t)

	rec := do(f.ui, postForm("/login", url.Values{"password": {"nope"}}))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Incorrect password") {
		t.Fatalf("shared password: code=%d", rec.Code)
	}
	rec = do(f.ui, postForm("/login", url.Values{"username": {"lea"}, "password": {"nope"}}))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Incorrect username or password") {
		t.Fatalf("user password: code=%d", rec.Code)
	}
	rec = do(f.ui, postForm("/login", url.Values{"username": {"nobody"}, "password": {leaPassword}}))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown user: code=%d, want 401", rec.Code)
	}
	if sessionCookie(rec) != nil {
		t.Fatalf("a failed login must not set a cookie")
	}
}

// TestLoginAsUserAdoptsDevice is the phase-3 behaviour: signing in with a name
// records where you came from and adopts that address as your device.
func TestLoginAsUserAdoptsDevice(t *testing.T) {
	f := newFixture(t)
	before := deviceCount(t, f.st)

	req := postForm("/login", url.Values{"username": {"lea"}, "password": {leaPassword}})
	req.RemoteAddr = at(loginAddr)
	rec := do(f.ui, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: code = %d, want 303", rec.Code)
	}
	session := sessionCookie(rec)
	if session == nil {
		t.Fatal("login did not set a session cookie")
	}

	// The address was recorded against the person.
	ips, err := f.st.ListSourceIPs(f.lea.ID)
	if err != nil {
		t.Fatalf("list source IPs: %v", err)
	}
	var found bool
	for _, e := range ips {
		if e.IP == loginAddr {
			found = true
		}
	}
	if !found {
		t.Fatalf("login address was not recorded for lea (%d tracked)", len(ips))
	}

	// The address was adopted as a device owned by them, on their profile.
	dev, err := f.st.GetDeviceByIP(loginAddr)
	if err != nil {
		t.Fatalf("device was not adopted: %v", err)
	}
	if dev.Owner != "lea" || dev.ProfileID != f.p.ID {
		t.Fatalf("adopted device = owner %q profile %d, want lea/%d", dev.Owner, dev.ProfileID, f.p.ID)
	}
	if got := deviceCount(t, f.st); got != before+1 {
		t.Fatalf("device count = %d, want %d", got, before+1)
	}

	// Signing in again from the same address must not duplicate the device.
	req2 := postForm("/login", url.Values{"username": {"lea"}, "password": {leaPassword}})
	req2.RemoteAddr = at(loginAddr)
	do(f.ui, req2)
	if got := deviceCount(t, f.st); got != before+1 {
		t.Fatalf("second login created another device (count = %d)", got)
	}

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/", "lea"},
		{"/users", "lea"},
		{"/devices", "Lea iPad"},
		{"/profiles", "minecraft.net"},
		{"/activity", "No alerts recorded"},
		{"/assets/style.css", "--accent"},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.AddCookie(session)
		got := do(f.ui, r)
		if got.Code != http.StatusOK {
			t.Fatalf("GET %s: code = %d, want 200", tc.path, got.Code)
		}
		if !strings.Contains(got.Body.String(), tc.want) {
			t.Fatalf("GET %s: body missing %q", tc.path, tc.want)
		}
	}
}

// TestLoginWithSharedPasswordIsBreakGlass covers the no-username path: the
// household password signs you in as the admin, and adopts nothing.
func TestLoginWithSharedPasswordIsBreakGlass(t *testing.T) {
	f := newFixture(t)
	before := deviceCount(t, f.st)

	req := postForm("/login", url.Values{"password": {sharedPassword}})
	req.RemoteAddr = at(adminAddr)
	rec := do(f.ui, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("shared-password login: code = %d, want 303", rec.Code)
	}
	session := sessionCookie(rec)
	if session == nil {
		t.Fatal("no session cookie")
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(session)
	if got := do(f.ui, r); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "admin") {
		t.Fatalf("admin session should render the header user chip (code=%d)", got.Code)
	}

	if got := deviceCount(t, f.st); got != before {
		t.Fatalf("break-glass admin adopted a device (count = %d, want %d)", got, before)
	}
	if _, err := f.st.GetDeviceByIP(adminAddr); err == nil {
		t.Fatalf("break-glass admin must not adopt devices")
	}
}

func TestLogoutRevokesTheSession(t *testing.T) {
	f := newFixture(t)

	rec := do(f.ui, postForm("/login", url.Values{"password": {sharedPassword}}))
	session := sessionCookie(rec)
	if session == nil {
		t.Fatal("no session cookie from login")
	}

	lr := httptest.NewRequest(http.MethodPost, "/logout", nil)
	lr.AddCookie(session)
	if got := do(f.ui, lr); got.Code != http.StatusSeeOther {
		t.Fatalf("logout: code = %d, want 303", got.Code)
	}

	after := httptest.NewRequest(http.MethodGet, "/", nil)
	after.AddCookie(session)
	if got := do(f.ui, after); got.Code != http.StatusSeeOther {
		t.Fatalf("after logout: code = %d, want 303 (session should be revoked)", got.Code)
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
