package webui

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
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
	samPassword    = "sam-secret"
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
	// sam is a plain user who owns NOTHING, for the "no rights" side of the
	// ownership gates (lea owns the seeded profile).
	sam *store.User
}

func newFixture(t *testing.T) fixture { return newFixtureWith(t, nil) }

// newFixtureWith builds the standard fixture and lets a test tweak the UI options
// (the trusted-proxy tests need that).
func newFixtureWith(t *testing.T, tweak func(*Options)) fixture {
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
	// Creating a user with a ProfileID makes them that profile's owner and default.
	lea := &store.User{Username: "lea", Role: store.RoleUser, ProfileID: &p.ID, PasswordHash: auth.HashPassword(leaPassword)}
	if err := st.CreateUser(lea); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	sam := &store.User{Username: "sam", Role: store.RoleUser, PasswordHash: auth.HashPassword(samPassword)}
	if err := st.CreateUser(sam); err != nil {
		t.Fatalf("seed second user: %v", err)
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

	opt := Options{
		Store:        st,
		Technitium:   tc,
		Scheduler:    sched,
		PasswordHash: auth.HashPassword(sharedPassword),
		Sessions:     auth.NewSessionStore(),
	}
	if tweak != nil {
		tweak(&opt)
	}
	ui, err := New(opt)
	if err != nil {
		t.Fatalf("new ui: %v", err)
	}
	return fixture{ui: ui, st: st, p: p, lea: lea, sam: sam}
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

// ---------- device editing (phase 2b) ----------

// loginAndCSRF signs in and returns the session cookie plus the server-side CSRF
// token the forms would carry.
func loginAndCSRF(t *testing.T, f fixture, form url.Values) (*http.Cookie, string) {
	t.Helper()
	rec := do(f.ui, postForm("/login", form))
	c := sessionCookie(rec)
	if c == nil {
		t.Fatalf("login with %v did not set a session cookie", form)
	}
	sess, ok := f.ui.sessions.Lookup(c.Value)
	if !ok {
		t.Fatal("session not found after login")
	}
	return c, sess.CSRF
}

func adminLogin(t *testing.T, f fixture) (*http.Cookie, string) {
	t.Helper()
	return loginAndCSRF(t, f, url.Values{"password": {sharedPassword}})
}

func userLogin(t *testing.T, f fixture) (*http.Cookie, string) {
	t.Helper()
	return loginAndCSRF(t, f, url.Values{"username": {"lea"}, "password": {leaPassword}})
}

// samLogin signs in as the plain user who owns no profiles.
func samLogin(t *testing.T, f fixture) (*http.Cookie, string) {
	t.Helper()
	return loginAndCSRF(t, f, url.Values{"username": {"sam"}, "password": {samPassword}})
}

func postAs(ui *UI, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := postForm(path, form)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	ui.ServeHTTP(rec, req)
	return rec
}

func getAs(ui *UI, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	ui.ServeHTTP(rec, req)
	return rec
}

func profileIDForm(id int64) string { return strconv.FormatInt(id, 10) }

func TestAdminCreatesDeviceThroughTheForm(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)
	before := deviceCount(t, f.st)
	ip := net.IPv4(10, 20, 30, 50).String()

	rec := postAs(f.ui, "/devices", url.Values{
		"csrf":       {csrf},
		"name":       {"New Phone"},
		"ip":         {ip},
		"mac":        {"11:22:33:44:55:66"},
		"owner":      {"lea"},
		"profile_id": {profileIDForm(f.p.ID)},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/devices" {
		t.Fatalf("create: code=%d location=%q, want 303 /devices", rec.Code, rec.Header().Get("Location"))
	}
	if got := deviceCount(t, f.st); got != before+1 {
		t.Fatalf("device count = %d, want %d", got, before+1)
	}
	d, err := f.st.GetDeviceByIP(ip)
	if err != nil {
		t.Fatalf("device was not created: %v", err)
	}
	if d.Name != "New Phone" || d.Owner != "lea" || d.ProfileID != f.p.ID || d.MAC != "11:22:33:44:55:66" {
		t.Fatalf("created device = %+v", d)
	}
}

func TestNonAdminCannotChangeDevices(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := userLogin(t, f) // lea is a plain user
	before := deviceCount(t, f.st)

	rec := postAs(f.ui, "/devices", url.Values{
		"csrf":       {csrf},
		"name":       {"Sneaky"},
		"ip":         {net.IPv4(10, 20, 30, 51).String()},
		"profile_id": {profileIDForm(f.p.ID)},
	}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin create: code=%d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "administrator") {
		t.Fatalf("non-admin page should explain the refusal")
	}
	if got := deviceCount(t, f.st); got != before {
		t.Fatalf("non-admin created a device (count = %d, want %d)", got, before)
	}
}

func TestDeviceWriteRejectedWithoutCSRF(t *testing.T) {
	f := newFixture(t)
	cookie, _ := adminLogin(t, f)
	before := deviceCount(t, f.st)

	for _, form := range []url.Values{
		{"name": {"No Token"}, "ip": {net.IPv4(10, 20, 30, 52).String()}, "profile_id": {profileIDForm(f.p.ID)}},
		{"csrf": {"not-the-token"}, "name": {"Bad Token"}, "ip": {net.IPv4(10, 20, 30, 53).String()}, "profile_id": {profileIDForm(f.p.ID)}},
	} {
		if rec := postAs(f.ui, "/devices", form, cookie); rec.Code != http.StatusForbidden {
			t.Fatalf("missing/bad CSRF: code=%d, want 403", rec.Code)
		}
	}
	if got := deviceCount(t, f.st); got != before {
		t.Fatalf("a CSRF-less write created a device (count = %d, want %d)", got, before)
	}
}

func TestDuplicateIPIsRejectedWithABanner(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)
	before := deviceCount(t, f.st)

	rec := postAs(f.ui, "/devices", url.Values{
		"csrf":       {csrf},
		"name":       {"Clash"},
		"ip":         {knownAddr}, // already the Lea iPad's address
		"profile_id": {profileIDForm(f.p.ID)},
	}, cookie)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate IP: code=%d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("expected an 'already exists' banner")
	}
	if got := deviceCount(t, f.st); got != before {
		t.Fatalf("duplicate IP created a device (count = %d, want %d)", got, before)
	}
}

func TestAdminUpdatesDeviceDetails(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)
	d, err := f.st.GetDeviceByIP(knownAddr)
	if err != nil {
		t.Fatalf("seed device: %v", err)
	}

	rec := postAs(f.ui, "/devices/"+strconv.FormatInt(d.ID, 10), url.Values{
		"csrf":       {csrf},
		"name":       {"iPad (renamed)"},
		"ip":         {knownAddr},
		"mac":        {""},
		"owner":      {""},
		"profile_id": {profileIDForm(f.p.ID)},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("update: code=%d, want 303", rec.Code)
	}
	got, err := f.st.GetDevice(d.ID)
	if err != nil {
		t.Fatalf("reload device: %v", err)
	}
	if got.Name != "iPad (renamed)" || got.Owner != "" || got.MAC != "" {
		t.Fatalf("device after update = %+v", got)
	}
}

func TestAdminSwitchesDeviceProfile(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)
	d, err := f.st.GetDeviceByIP(knownAddr)
	if err != nil {
		t.Fatalf("seed device: %v", err)
	}
	teens := &store.Profile{Name: "teens", TechnitiumGroup: "teens"}
	if err := f.st.CreateProfile(teens); err != nil {
		t.Fatalf("seed second profile: %v", err)
	}

	rec := postAs(f.ui, "/devices/"+strconv.FormatInt(d.ID, 10)+"/profile", url.Values{
		"csrf":       {csrf},
		"profile_id": {profileIDForm(teens.ID)},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("profile switch: code=%d, want 303", rec.Code)
	}
	got, err := f.st.GetDevice(d.ID)
	if err != nil {
		t.Fatalf("reload device: %v", err)
	}
	if got.ProfileID != teens.ID {
		t.Fatalf("device profile = %d, want %d", got.ProfileID, teens.ID)
	}
}

func TestAdminDeletesDevice(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)
	d, err := f.st.GetDeviceByIP(knownAddr)
	if err != nil {
		t.Fatalf("seed device: %v", err)
	}
	before := deviceCount(t, f.st)

	rec := postAs(f.ui, "/devices/"+strconv.FormatInt(d.ID, 10)+"/delete", url.Values{"csrf": {csrf}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: code=%d, want 303", rec.Code)
	}
	if _, err := f.st.GetDevice(d.ID); err == nil {
		t.Fatal("device still exists after delete")
	}
	if got := deviceCount(t, f.st); got != before-1 {
		t.Fatalf("device count = %d, want %d", got, before-1)
	}
}

// TestDevicesPageGatesWriteControls: an admin gets the full page; the device's
// owner gets ONLY the "which profile is this on" control; someone with no devices
// gets nothing to write at all.
func TestDevicesPageGatesWriteControls(t *testing.T) {
	f := newFixture(t)

	adminCookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/devices", adminCookie).Body.String()
	for _, want := range []string{`name="csrf"`, "Add a device", "Seen on your network", "/devices/"} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin devices page missing %q", want)
		}
	}

	// lea owns the seeded device, so she may repoint it - and nothing else.
	ownerCookie, _ := userLogin(t, f)
	obody := getAs(f.ui, "/devices", ownerCookie).Body.String()
	if !strings.Contains(obody, `action="/devices/`) {
		t.Fatal("a device's owner should be able to change its profile")
	}
	for _, unwanted := range []string{"Add a device", "Seen on your network", "Delete", "Save changes"} {
		if strings.Contains(obody, unwanted) {
			t.Fatalf("device owner page leaked %q", unwanted)
		}
	}
	if !strings.Contains(obody, "Lea iPad") {
		t.Fatal("the owner page should still list devices")
	}

	// sam owns no devices and no profiles: no write controls whatsoever.
	samCookie, _ := samLogin(t, f)
	sbody := getAs(f.ui, "/devices", samCookie).Body.String()
	for _, unwanted := range []string{`name="csrf"`, "Add a device", "Seen on your network"} {
		if strings.Contains(sbody, unwanted) {
			t.Fatalf("non-owner devices page leaked %q", unwanted)
		}
	}
}

// ---------- device discovery (query log) ----------

// fakeQueryLog points the UI's Technitium client at a local server serving the given
// query-log entries, and returns a counter of how often the log endpoint was hit.
func fakeQueryLog(t *testing.T, f fixture, entries []technitium.LogEntry) *int32 {
	t.Helper()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/logs/query" {
			http.NotFound(w, r)
			return
		}
		atomic.AddInt32(&hits, 1)
		type raw struct {
			Timestamp    string `json:"timestamp"`
			ClientIP     string `json:"clientIpAddress"`
			QName        string `json:"qname"`
			QType        string `json:"qtype"`
			ResponseType string `json:"responseType"`
		}
		var out struct {
			Status   string `json:"status"`
			Response struct {
				Entries []raw `json:"entries"`
			} `json:"response"`
		}
		out.Status = "ok"
		for _, e := range entries {
			out.Response.Entries = append(out.Response.Entries, raw{
				Timestamp:    e.Timestamp.UTC().Format(time.RFC3339),
				ClientIP:     e.ClientIP,
				QName:        e.QName,
				QType:        e.QType,
				ResponseType: "NoError",
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	f.ui.tc = technitium.NewClient(srv.URL, "token", "app", "cls")
	return &hits
}

// TestDevicesPageShowsDiscoveredClients: the admin page lists clients from the recent
// query log, flags the ones no device owns, and leaves public addresses out.
func TestDevicesPageShowsDiscoveredClients(t *testing.T) {
	f := newFixture(t)
	unknownAddr := net.IPv4(10, 20, 30, 50).String()
	publicAddr := net.IPv4(203, 0, 113, 7).String()
	now := time.Now()
	fakeQueryLog(t, f, []technitium.LogEntry{
		{Timestamp: now.Add(-2 * time.Minute), ClientIP: knownAddr, QName: "example.test", QType: "A"},
		{Timestamp: now.Add(-1 * time.Minute), ClientIP: unknownAddr, QName: "example.test", QType: "AAAA"},
		{Timestamp: now.Add(-1 * time.Minute), ClientIP: unknownAddr, QName: "other.test", QType: "A"},
		{Timestamp: now.Add(-1 * time.Minute), ClientIP: publicAddr, QName: "example.test", QType: "A"},
	})

	cookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/devices", cookie).Body.String()

	for _, want := range []string{
		"Seen on your network",
		unknownAddr,
		"not set up",
		"Lea iPad",
		`name="ip" value="` + unknownAddr + `"`,
		`data-label="Queries">2<`,
		`class="attention"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin devices page missing %q", want)
		}
	}
	if strings.Contains(body, publicAddr) {
		t.Fatalf("a public address leaked into the discovery list")
	}
}

// TestDevicesPageDiscoverySurvivesTechnitiumFailure: a broken query log must not take the
// whole devices page down; the section renders a note instead.
func TestDevicesPageDiscoverySurvivesTechnitiumFailure(t *testing.T) {
	f := newFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close() // nothing is listening now
	f.ui.tc = technitium.NewClient(srv.URL, "token", "app", "cls")

	cookie, _ := adminLogin(t, f)
	rec := getAs(f.ui, "/devices", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("devices page with a dead query log: code = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Could not read the query log") {
		t.Fatalf("devices page should explain the missing query log")
	}
	if !strings.Contains(rec.Body.String(), "Lea iPad") {
		t.Fatalf("the device table should still render")
	}
}

// TestNonAdminDoesNotQueryTheLog: discovery is admin-only, so a plain user's page load
// must not hit Technitium's log endpoint at all.
func TestNonAdminDoesNotQueryTheLog(t *testing.T) {
	f := newFixture(t)
	hits := fakeQueryLog(t, f, []technitium.LogEntry{
		{Timestamp: time.Now().Add(-time.Minute), ClientIP: knownAddr, QName: "example.test", QType: "A"},
	})

	cookie, _ := userLogin(t, f)
	body := getAs(f.ui, "/devices", cookie).Body.String()
	if strings.Contains(body, "Seen on your network") {
		t.Fatalf("non-admin page leaked the discovery section")
	}
	if got := atomic.LoadInt32(hits); got != 0 {
		t.Fatalf("non-admin page queried the query log %d times, want 0", got)
	}
}

// ---------- role editing (people management) ----------

// TestNewUserDefaultsToUserRole pins the default: a user created without an explicit
// role is a plain user, never an admin.
func TestNewUserDefaultsToUserRole(t *testing.T) {
	f := newFixture(t)
	u := &store.User{Username: "newbie"}
	if err := f.st.CreateUser(u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	got, err := f.st.GetUserByUsername("newbie")
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if got.Role != store.RoleUser {
		t.Fatalf("default role = %q, want %q", got.Role, store.RoleUser)
	}
}

func TestAdminGrantsRoleThroughTheUI(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)
	if f.lea.Role != store.RoleUser {
		t.Fatalf("fixture precondition: lea should start as user, got %q", f.lea.Role)
	}

	rec := postAs(f.ui, "/users/"+strconv.FormatInt(f.lea.ID, 10)+"/role",
		url.Values{"csrf": {csrf}, "role": {store.RoleAdmin}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/users" {
		t.Fatalf("grant role: code=%d location=%q, want 303 /users", rec.Code, rec.Header().Get("Location"))
	}
	got, err := f.st.GetUser(f.lea.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if got.Role != store.RoleAdmin {
		t.Fatalf("role after grant = %q, want admin", got.Role)
	}

	// And back down again: demoting is symmetric.
	rec = postAs(f.ui, "/users/"+strconv.FormatInt(f.lea.ID, 10)+"/role",
		url.Values{"csrf": {csrf}, "role": {store.RoleUser}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("revoke role: code=%d, want 303", rec.Code)
	}
	if got, _ := f.st.GetUser(f.lea.ID); got.Role != store.RoleUser {
		t.Fatalf("role after revoke = %q, want user", got.Role)
	}
}

func TestNonAdminCannotGrantRoles(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := userLogin(t, f) // lea is a plain user

	rec := postAs(f.ui, "/users/"+strconv.FormatInt(f.lea.ID, 10)+"/role",
		url.Values{"csrf": {csrf}, "role": {store.RoleAdmin}}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin grant: code=%d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "administrator") {
		t.Fatalf("non-admin page should explain the refusal")
	}
	if got, _ := f.st.GetUser(f.lea.ID); got.Role != store.RoleUser {
		t.Fatalf("non-admin changed a role to %q", got.Role)
	}
}

func TestRoleWriteRejectedWithoutCSRF(t *testing.T) {
	f := newFixture(t)
	cookie, _ := adminLogin(t, f)

	for _, form := range []url.Values{
		{"role": {store.RoleAdmin}},
		{"csrf": {"not-the-token"}, "role": {store.RoleAdmin}},
	} {
		rec := postAs(f.ui, "/users/"+strconv.FormatInt(f.lea.ID, 10)+"/role", form, cookie)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("missing/bad CSRF: code=%d, want 403", rec.Code)
		}
	}
	if got, _ := f.st.GetUser(f.lea.ID); got.Role != store.RoleUser {
		t.Fatalf("a CSRF-less write changed a role to %q", got.Role)
	}
}

func TestUnknownRoleIsRejected(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/users/"+strconv.FormatInt(f.lea.ID, 10)+"/role",
		url.Values{"csrf": {csrf}, "role": {"superuser"}}, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown role: code=%d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Pick either") {
		t.Fatalf("expected a 'Pick either' banner")
	}
	if got, _ := f.st.GetUser(f.lea.ID); got.Role != store.RoleUser {
		t.Fatalf("unknown role wrote %q", got.Role)
	}
}

// TestUsersPageGatesTheRoleAndProfileControls: roles are an administrator's tool,
// and profile ownership is too - a person only gets a default picker for their own
// profiles.
func TestUsersPageGatesTheRoleAndProfileControls(t *testing.T) {
	f := newFixture(t)
	roleForm := `action="/users/` + strconv.FormatInt(f.lea.ID, 10) + `/role"`

	adminCookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/users", adminCookie).Body.String()
	for _, want := range []string{roleForm, `name="role"`, "Save profiles", "kids"} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin people page missing %q", want)
		}
	}

	// lea may pick her own default (she owns "kids"), but not her role.
	ownerCookie, _ := userLogin(t, f)
	obody := getAs(f.ui, "/users", ownerCookie).Body.String()
	if !strings.Contains(obody, "Set default") {
		t.Fatal("an owner should get a default picker")
	}
	if strings.Contains(obody, roleForm) || strings.Contains(obody, `name="role"`) {
		t.Fatal("the role control is an administrator's tool")
	}
	if !strings.Contains(obody, "lea") {
		t.Fatal("the people page should still list people")
	}

	// sam owns nothing: no profile controls, no role control, no CSRF to carry.
	samCookie, _ := samLogin(t, f)
	sbody := getAs(f.ui, "/users", samCookie).Body.String()
	for _, unwanted := range []string{`name="csrf"`, roleForm, "Set default", "Save profiles"} {
		if strings.Contains(sbody, unwanted) {
			t.Fatalf("non-admin people page leaked %q", unwanted)
		}
	}
}

// seedCatalogs puts one named blocklist and one named allowlist in the catalog so the
// profile forms have something to tick.
func seedCatalogs(t *testing.T, st *store.Store) (block, allow int64) {
	t.Helper()
	b := &store.BlocklistEntry{Key: "ads", Label: "Ads", Category: "ads", URL: "https://example.invalid/ads.txt", Kind: "hosts"}
	if err := st.UpsertBlocklistCatalogEntry(b); err != nil {
		t.Fatalf("seed blocklist catalog: %v", err)
	}
	a := &store.AllowlistEntry{Key: "school", Label: "School", Category: "school", URL: "https://example.invalid/school.txt", Kind: "hosts"}
	if err := st.UpsertAllowlistCatalogEntry(a); err != nil {
		t.Fatalf("seed allowlist catalog: %v", err)
	}
	return b.ID, a.ID
}

func TestAdminCreatesProfileThroughTheForm(t *testing.T) {
	f := newFixture(t)
	blockID, allowID := seedCatalogs(t, f.st)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/profiles", url.Values{
		"csrf":           {csrf},
		"name":           {"Teens"},
		"description":    {"phones after school"},
		"blocklist_id":   {strconv.FormatInt(blockID, 10)},
		"allowlist_id":   {strconv.FormatInt(allowID, 10)},
		"custom_blocked": {"Ads.Example.com\n\nads.example.com\n"},
		"custom_allowed": {"minecraft.net"},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/profiles" {
		t.Fatalf("create: code=%d location=%q, want 303 /profiles", rec.Code, rec.Header().Get("Location"))
	}

	profiles, err := f.st.ListProfiles()
	if err != nil {
		t.Fatalf("list profiles: %v", err)
	}
	var created *store.Profile
	for i := range profiles {
		if profiles[i].Name == "Teens" {
			created = &profiles[i]
		}
	}
	if created == nil {
		t.Fatal("profile was not created")
	}
	if created.TechnitiumGroup != "teens" {
		t.Fatalf("technitium group = %q, want %q", created.TechnitiumGroup, "teens")
	}
	if created.Description != "phones after school" {
		t.Fatalf("description = %q", created.Description)
	}
	if len(created.CustomBlockedDomains) != 1 || created.CustomBlockedDomains[0] != "ads.example.com" {
		t.Fatalf("custom blocked = %v, want one lowercased deduped domain", created.CustomBlockedDomains)
	}
	bl, err := f.st.GetProfileBlocklists(created.ID)
	if err != nil || len(bl) != 1 || bl[0].Key != "ads" {
		t.Fatalf("blocklists = %v (err %v), want [ads]", bl, err)
	}
	al, err := f.st.GetProfileAllowlists(created.ID)
	if err != nil || len(al) != 1 || al[0].Key != "school" {
		t.Fatalf("allowlists = %v (err %v), want [school]", al, err)
	}
}

func TestAdminEditsProfile(t *testing.T) {
	f := newFixture(t)
	blockID, allowID := seedCatalogs(t, f.st)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(f.p.ID, 10), url.Values{
		"csrf":            {csrf},
		"name":            {"Kids"},
		"description":     {"tablets"},
		"is_unrestricted": {"1"},
		"blocklist_id":    {strconv.FormatInt(blockID, 10)},
		"allowlist_id":    {strconv.FormatInt(allowID, 10)},
		"custom_allowed":  {"Minecraft.net\nminecraft.net"},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/profiles" {
		t.Fatalf("update: code=%d location=%q, want 303 /profiles", rec.Code, rec.Header().Get("Location"))
	}

	p, err := f.st.GetProfile(f.p.ID)
	if err != nil {
		t.Fatalf("get profile: %v", err)
	}
	if p.Name != "Kids" || !p.IsUnrestricted || p.Description != "tablets" {
		t.Fatalf("updated profile = %+v", p)
	}
	if p.TechnitiumGroup != "kids" {
		t.Fatalf("technitium group changed to %q", p.TechnitiumGroup)
	}
	if len(p.CustomAllowedDomains) != 1 || p.CustomAllowedDomains[0] != "minecraft.net" {
		t.Fatalf("custom allowed = %v", p.CustomAllowedDomains)
	}
	bl, _ := f.st.GetProfileBlocklists(f.p.ID)
	if len(bl) != 1 {
		t.Fatalf("blocklists = %v, want one", bl)
	}
	al, _ := f.st.GetProfileAllowlists(f.p.ID)
	if len(al) != 1 {
		t.Fatalf("allowlists = %v, want one", al)
	}
}

func TestProfileCreateRejectsDuplicateName(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/profiles", url.Values{"csrf": {csrf}, "name": {"KIDS"}}, cookie)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate name: code=%d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatalf("expected an 'already exists' banner")
	}
}

func TestProfileGroupNameStaysUnique(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	// The fixture already owns the group "kids", so a same-slug name must not adopt it.
	rec := postAs(f.ui, "/profiles", url.Values{"csrf": {csrf}, "name": {"Kids!"}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: code=%d, want 303", rec.Code)
	}
	profiles, _ := f.st.ListProfiles()
	var got string
	for _, p := range profiles {
		if p.Name == "Kids!" {
			got = p.TechnitiumGroup
		}
	}
	if got != "kids-2" {
		t.Fatalf("technitium group = %q, want kids-2", got)
	}
}

func TestProfileDeleteRefusedWhileDevicesAssigned(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(f.p.ID, 10)+"/delete",
		url.Values{"csrf": {csrf}}, cookie)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete with devices: code=%d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Move") {
		t.Fatalf("expected a 'Move ... before deleting' banner")
	}
	if _, err := f.st.GetProfile(f.p.ID); err != nil {
		t.Fatalf("profile was deleted despite devices: %v", err)
	}
}

func TestAdminDeletesUnusedProfile(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	extra := &store.Profile{Name: "Spare", TechnitiumGroup: "spare"}
	if err := f.st.CreateProfile(extra); err != nil {
		t.Fatalf("seed spare profile: %v", err)
	}
	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(extra.ID, 10)+"/delete",
		url.Values{"csrf": {csrf}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/profiles" {
		t.Fatalf("delete: code=%d location=%q, want 303 /profiles", rec.Code, rec.Header().Get("Location"))
	}
	if _, err := f.st.GetProfile(extra.ID); err == nil {
		t.Fatal("profile was not deleted")
	}
}

// TestNonOwnerCannotChangeProfiles: a plain user who owns nothing may not touch a
// profile that belongs to someone else. (Creating and cloning is a separate,
// deliberately open path - see TestAnyoneCanCreateAndOwnAProfile.)
func TestNonOwnerCannotChangeProfiles(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := samLogin(t, f) // sam owns nothing
	id := strconv.FormatInt(f.p.ID, 10)

	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/profiles/" + id, url.Values{"csrf": {csrf}, "name": {"Hijacked"}}},
		{"/profiles/" + id + "/delete", url.Values{"csrf": {csrf}}},
		{"/profiles/" + id + "/schedule", url.Values{"csrf": {csrf}, "schedule_day": {"1"}, "schedule_start": {"00:00"}, "schedule_end": {"23:59"}}},
		{"/profiles/" + id + "/pause", url.Values{"csrf": {csrf}, "minutes": {"30"}}},
		{"/profiles/" + id + "/resume", url.Values{"csrf": {csrf}}},
	} {
		rec := postAs(f.ui, tc.path, tc.form, cookie)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-owner %s: code=%d, want 403", tc.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "administrator") {
			t.Fatalf("non-owner %s: the refusal should explain itself", tc.path)
		}
	}
	if p, _ := f.st.GetProfile(f.p.ID); p.Name != "kids" {
		t.Fatalf("non-owner changed the profile name to %q", p.Name)
	}
	if windows, _ := f.st.ListScheduleWindows(f.p.ID); len(windows) != 3 {
		t.Fatalf("non-owner changed the schedule (%d windows)", len(windows))
	}
}

// TestOwnerCanChangeTheirOwnProfile is the other half of the gate: lea owns the
// seeded "kids" profile and is NOT an admin, yet she may edit it.
func TestOwnerCanChangeTheirOwnProfile(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := userLogin(t, f) // lea, role user, owns "kids"
	id := strconv.FormatInt(f.p.ID, 10)

	rec := postAs(f.ui, "/profiles/"+id, url.Values{
		"csrf": {csrf}, "name": {"kids"}, "description": {"renamed by its owner"},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("owner edit: code=%d, want 303", rec.Code)
	}
	if p, _ := f.st.GetProfile(f.p.ID); p.Description != "renamed by its owner" {
		t.Fatalf("owner's edit did not land: %+v", p)
	}

	rec = postAs(f.ui, "/profiles/"+id+"/pause", url.Values{"csrf": {csrf}, "minutes": {"30"}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("owner pause: code=%d, want 303", rec.Code)
	}
	if ov, _ := f.st.GetActiveOverride(f.p.ID, time.Now()); ov == nil {
		t.Fatal("owner's pause did not create an override")
	}
}

// TestAnyoneCanCreateAndOwnAProfile: making a profile is open to any signed-in
// person and they own what they made - that is how someone builds their own set.
func TestAnyoneCanCreateAndOwnAProfile(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := samLogin(t, f)

	rec := postAs(f.ui, "/profiles", url.Values{"csrf": {csrf}, "name": {"Sam's rules"}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: code=%d, want 303 (anyone signed in may create)", rec.Code)
	}
	created := profileNamed(t, f.st, "Sam's rules")
	owns, err := f.st.UserOwnsProfile(created.ID, f.sam.ID)
	if err != nil {
		t.Fatalf("owns: %v", err)
	}
	if !owns {
		t.Fatal("the creator should own the profile they made")
	}
	if created.TechnitiumGroup != "sam-s-rules" && !strings.HasPrefix(created.TechnitiumGroup, "sam") {
		t.Fatalf("unexpected group %q", created.TechnitiumGroup)
	}
}

// profileNamed finds a profile by name in the store.
func profileNamed(t *testing.T, st *store.Store, name string) store.Profile {
	t.Helper()
	profiles, err := st.ListProfiles()
	if err != nil {
		t.Fatalf("list profiles: %v", err)
	}
	for _, p := range profiles {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no profile called %q", name)
	return store.Profile{}
}

func TestProfileWriteRejectedWithoutCSRF(t *testing.T) {
	f := newFixture(t)
	cookie, _ := adminLogin(t, f)

	for _, form := range []url.Values{
		{"name": {"No Token"}},
		{"csrf": {"not-the-token"}, "name": {"Bad Token"}},
	} {
		if rec := postAs(f.ui, "/profiles", form, cookie); rec.Code != http.StatusForbidden {
			t.Fatalf("missing/bad CSRF: code=%d, want 403", rec.Code)
		}
	}
}

// TestProfilesPageGatesWriteControls checks the three audiences: an admin gets
// everything; a profile's owner gets its edit controls but not the owners editor;
// a plain user who owns nothing gets only create + clone.
func TestProfilesPageGatesWriteControls(t *testing.T) {
	f := newFixture(t)

	adminCookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/profiles", adminCookie).Body.String()
	for _, want := range []string{"Add a profile", `name="csrf"`, `action="/profiles"`, "Save profile", "Save owners", "Clone"} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin profiles page missing %q", want)
		}
	}

	// lea OWNS "kids": she may edit it, but granting ownership is an admin's call.
	ownerCookie, _ := userLogin(t, f)
	obody := getAs(f.ui, "/profiles", ownerCookie).Body.String()
	for _, want := range []string{"Add a profile", "Save profile", "Clone"} {
		if !strings.Contains(obody, want) {
			t.Fatalf("owner's profiles page missing %q", want)
		}
	}
	if strings.Contains(obody, "Save owners") {
		t.Fatal("the owners editor should be an administrator's tool")
	}

	// sam owns nothing: create and clone only.
	samCookie, _ := samLogin(t, f)
	sbody := getAs(f.ui, "/profiles", samCookie).Body.String()
	for _, want := range []string{"Add a profile", "Clone"} {
		if !strings.Contains(sbody, want) {
			t.Fatalf("non-owner profiles page missing %q", want)
		}
	}
	for _, unwanted := range []string{"Save profile", "Save owners"} {
		if strings.Contains(sbody, unwanted) {
			t.Fatalf("non-owner profiles page leaked %q", unwanted)
		}
	}
	if !strings.Contains(sbody, "kids") {
		t.Fatal("non-owner page should still list profiles")
	}
}

func TestScheduleSummaryMarksOvernightWindows(t *testing.T) {
	got := scheduleSummary([]store.ScheduleWindow{
		{DayOfWeek: 1, StartTime: "21:00", EndTime: "06:00"},
		{DayOfWeek: 2, StartTime: "21:00", EndTime: "06:00"},
		{DayOfWeek: 3, StartTime: "06:00", EndTime: "21:00"},
	})
	want := "wed 06:00-21:00; mon,tue 21:00-06:00+1"
	if got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestAdminEditsProfileSchedule(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(f.p.ID, 10)+"/schedule", url.Values{
		"csrf":           {csrf},
		"schedule_day":   {"1", "", "6"},
		"schedule_start": {"21:00", "", "07:00"},
		"schedule_end":   {"06:00", "", "22:30"},
	}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/profiles" {
		t.Fatalf("save schedule: code=%d location=%q, want 303 /profiles", rec.Code, rec.Header().Get("Location"))
	}

	windows, err := f.st.ListScheduleWindows(f.p.ID)
	if err != nil {
		t.Fatalf("list windows: %v", err)
	}
	if len(windows) != 2 {
		t.Fatalf("windows = %v, want 2 (the blank line must be dropped)", windows)
	}
	// Monday's window wraps midnight; Saturday's does not.
	byDay := map[int]store.ScheduleWindow{}
	for _, w := range windows {
		byDay[w.DayOfWeek] = w
	}
	if w := byDay[1]; w.StartTime != "21:00" || w.EndTime != "06:00" {
		t.Fatalf("monday window = %+v, want 21:00-06:00", w)
	}
	if w := byDay[6]; w.StartTime != "07:00" || w.EndTime != "22:30" {
		t.Fatalf("saturday window = %+v, want 07:00-22:30", w)
	}
}

func TestScheduleSavedEmptyMeansBlockedAlways(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(f.p.ID, 10)+"/schedule",
		url.Values{"csrf": {csrf}, "schedule_day": {"", ""}, "schedule_start": {"", ""}, "schedule_end": {"", ""}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("empty save: code=%d, want 303", rec.Code)
	}
	if windows, _ := f.st.ListScheduleWindows(f.p.ID); len(windows) != 0 {
		t.Fatalf("windows = %v, want none", windows)
	}
}

func TestScheduleRejectsPartialAndZeroLengthRows(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)
	path := "/profiles/" + strconv.FormatInt(f.p.ID, 10) + "/schedule"
	before, _ := f.st.ListScheduleWindows(f.p.ID)

	cases := []struct {
		name string
		form url.Values
		want string
	}{
		{"times without a day", url.Values{"schedule_day": {""}, "schedule_start": {"06:00"}, "schedule_end": {"21:00"}}, "needs a day"},
		{"day without both times", url.Values{"schedule_day": {"1"}, "schedule_start": {"06:00"}, "schedule_end": {""}}, "needs a day"},
		{"unparseable time", url.Values{"schedule_day": {"1"}, "schedule_start": {"6am"}, "schedule_end": {"21:00"}}, "HH:MM"},
		{"zero-length window", url.Values{"schedule_day": {"1"}, "schedule_start": {"06:00"}, "schedule_end": {"06:00"}}, "two different times"},
	}
	for _, tc := range cases {
		form := tc.form
		form.Set("csrf", csrf)
		rec := postAs(f.ui, path, form, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: code=%d, want 400", tc.name, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s: expected %q in the banner", tc.name, tc.want)
		}
	}
	after, _ := f.st.ListScheduleWindows(f.p.ID)
	if len(after) != len(before) {
		t.Fatalf("a rejected save changed the windows: %v -> %v", before, after)
	}
}

// TestNonOwnerCannotSaveScheduleOrSeeTheEditor: the schedule editor is for a
// profile's owners; someone else sees the windows but no write controls.
func TestNonOwnerCannotSaveScheduleOrSeeTheEditor(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := samLogin(t, f) // sam owns nothing
	path := "/profiles/" + strconv.FormatInt(f.p.ID, 10) + "/schedule"
	before, _ := f.st.ListScheduleWindows(f.p.ID)

	rec := postAs(f.ui, path, url.Values{"csrf": {csrf}, "schedule_day": {"1"}, "schedule_start": {"00:00"}, "schedule_end": {"23:59"}}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner save: code=%d, want 403", rec.Code)
	}
	after, _ := f.st.ListScheduleWindows(f.p.ID)
	if len(after) != len(before) {
		t.Fatal("non-owner changed the schedule")
	}

	body := getAs(f.ui, path, cookie).Body.String()
	if strings.Contains(body, `name="csrf"`) || strings.Contains(body, "Save schedule") {
		t.Fatal("the non-owner schedule page leaked the write controls")
	}
	if !strings.Contains(body, "administrator") {
		t.Fatal("the non-owner schedule page should explain the refusal")
	}
}

// TestOwnerSeesTheScheduleEditor: the profile's owner (a plain user) gets the
// editor even though she is not an administrator.
func TestOwnerSeesTheScheduleEditor(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := userLogin(t, f) // lea owns "kids"
	path := "/profiles/" + strconv.FormatInt(f.p.ID, 10) + "/schedule"

	body := getAs(f.ui, path, cookie).Body.String()
	if !strings.Contains(body, "Save schedule") || !strings.Contains(body, `name="csrf"`) {
		t.Fatal("the owner should see the schedule editor")
	}

	rec := postAs(f.ui, path, url.Values{"csrf": {csrf}, "schedule_day": {"3"}, "schedule_start": {"08:00"}, "schedule_end": {"18:00"}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("owner save: code=%d, want 303", rec.Code)
	}
	if windows, _ := f.st.ListScheduleWindows(f.p.ID); len(windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(windows))
	}
}

func TestScheduleWriteRejectedWithoutCSRF(t *testing.T) {
	f := newFixture(t)
	cookie, _ := adminLogin(t, f)
	before, _ := f.st.ListScheduleWindows(f.p.ID)

	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(f.p.ID, 10)+"/schedule",
		url.Values{"schedule_day": {"1"}, "schedule_start": {"00:00"}, "schedule_end": {"04:00"}}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: code=%d, want 403", rec.Code)
	}
	after, _ := f.st.ListScheduleWindows(f.p.ID)
	if len(after) != len(before) {
		t.Fatal("a CSRF-less save changed the schedule")
	}
}

// TestProfilesPageLinksToTheScheduleEditor: the link follows ownership, not the
// admin role.
func TestProfilesPageLinksToTheScheduleEditor(t *testing.T) {
	f := newFixture(t)
	schedulePath := "/profiles/" + strconv.FormatInt(f.p.ID, 10) + "/schedule"

	adminCookie, _ := adminLogin(t, f)
	if body := getAs(f.ui, "/profiles", adminCookie).Body.String(); !strings.Contains(body, schedulePath) {
		t.Fatal("an administrator's profiles page should link to the schedule editor")
	}

	// lea owns "kids".
	ownerCookie, _ := userLogin(t, f)
	if body := getAs(f.ui, "/profiles", ownerCookie).Body.String(); !strings.Contains(body, schedulePath) {
		t.Fatal("an owner's profiles page should link to the schedule editor")
	}

	// sam owns nothing, so he gets no editor link for it.
	samCookie, _ := samLogin(t, f)
	if body := getAs(f.ui, "/profiles", samCookie).Body.String(); strings.Contains(body, "/schedule") {
		t.Fatal("a non-owner profiles page should not link to the schedule editor")
	}
}

func TestAdminPausesEverythingThenResumes(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/killswitch", url.Values{"csrf": {csrf}, "minutes": {"30"}, "reason": {"movie night"}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("kill switch: code=%d location=%q, want 303 /", rec.Code, rec.Header().Get("Location"))
	}
	ks, err := f.st.GetKillSwitch()
	if err != nil {
		t.Fatalf("get kill switch: %v", err)
	}
	if !ks.Active || ks.Reason != "movie night" {
		t.Fatalf("kill switch = %+v, want active with the reason", ks)
	}
	if ks.EndsAt == nil || time.Until(*ks.EndsAt) < 25*time.Minute {
		t.Fatalf("kill switch ends at %v, want ~30 minutes out", ks.EndsAt)
	}

	rec = postAs(f.ui, "/killswitch/resume", url.Values{"csrf": {csrf}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("resume: code=%d, want 303", rec.Code)
	}
	if ks, _ := f.st.GetKillSwitch(); ks.Active {
		t.Fatal("kill switch still active after resume")
	}
}

func TestKillSwitchRejectsBadMinutes(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	for _, minutes := range []string{"", "0", "-5", "abc", "99999"} {
		rec := postAs(f.ui, "/killswitch", url.Values{"csrf": {csrf}, "minutes": {minutes}}, cookie)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("minutes=%q: code=%d, want 400", minutes, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "minutes between") {
			t.Fatalf("minutes=%q: expected the minutes hint in the banner", minutes)
		}
	}
	if ks, _ := f.st.GetKillSwitch(); ks.Active {
		t.Fatal("a rejected kill switch activated it anyway")
	}
}

func TestAdminPausesOneProfileThenResumes(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)
	path := "/profiles/" + strconv.FormatInt(f.p.ID, 10)
	before := time.Now()

	rec := postAs(f.ui, path+"/pause", url.Values{"csrf": {csrf}, "minutes": {"45"}, "note": {"homework"}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/profiles" {
		t.Fatalf("pause: code=%d location=%q, want 303 /profiles", rec.Code, rec.Header().Get("Location"))
	}
	ov, err := f.st.GetActiveOverride(f.p.ID, before.Add(time.Minute))
	if err != nil {
		t.Fatalf("active override: %v", err)
	}
	if ov.Kind != "pause" || ov.Note != "homework" {
		t.Fatalf("override = %+v, want a pause with the note", ov)
	}
	if time.Until(ov.EndsAt) < 40*time.Minute {
		t.Fatalf("override ends at %v, want ~45 minutes out", ov.EndsAt)
	}
	// While paused the profile is not blocking, even outside a window.
	body := getAs(f.ui, "/profiles", cookie).Body.String()
	if !strings.Contains(body, "paused until") || !strings.Contains(body, "Resume now") {
		t.Fatal("the profiles page should offer 'Resume now' while a pause is in force")
	}

	rec = postAs(f.ui, path+"/resume", url.Values{"csrf": {csrf}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("resume: code=%d, want 303", rec.Code)
	}
	if ov, _ := f.st.GetActiveOverride(f.p.ID, time.Now()); ov != nil {
		t.Fatalf("override still active after resume: %+v", ov)
	}
}

func TestProfileResumeWithoutAPauseIsRejected(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(f.p.ID, 10)+"/resume", url.Values{"csrf": {csrf}}, cookie)
	if rec.Code != http.StatusConflict {
		t.Fatalf("resume with nothing paused: code=%d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "not paused") {
		t.Fatal("expected a 'not paused' banner")
	}
}

func TestPauseRejectsBadMinutes(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := adminLogin(t, f)

	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(f.p.ID, 10)+"/pause",
		url.Values{"csrf": {csrf}, "minutes": {"99999"}}, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d, want 400", rec.Code)
	}
	if ov, _ := f.st.GetActiveOverride(f.p.ID, time.Now()); ov != nil {
		t.Fatal("a rejected pause created an override")
	}
}

// TestKillSwitchStaysAdminOnlyAndPauseFollowsOwnership: the kill switch is a
// household-wide action (admins only); pausing one profile needs ownership of it.
func TestKillSwitchStaysAdminOnlyAndPauseFollowsOwnership(t *testing.T) {
	f := newFixture(t)
	id := strconv.FormatInt(f.p.ID, 10)

	// sam owns nothing: neither action is his.
	samCookie, samCSRF := samLogin(t, f)
	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/killswitch", url.Values{"csrf": {samCSRF}, "minutes": {"30"}}},
		{"/killswitch/resume", url.Values{"csrf": {samCSRF}}},
		{"/profiles/" + id + "/pause", url.Values{"csrf": {samCSRF}, "minutes": {"30"}}},
		{"/profiles/" + id + "/resume", url.Values{"csrf": {samCSRF}}},
	} {
		if rec := postAs(f.ui, tc.path, tc.form, samCookie); rec.Code != http.StatusForbidden {
			t.Fatalf("non-owner %s: code=%d, want 403", tc.path, rec.Code)
		}
	}

	// lea owns "kids": she may pause it, but the kill switch stays an admin's.
	leaCookie, leaCSRF := userLogin(t, f)
	if rec := postAs(f.ui, "/killswitch", url.Values{"csrf": {leaCSRF}, "minutes": {"30"}}, leaCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("kill switch: code=%d, want 403 for a non-admin", rec.Code)
	}
	if rec := postAs(f.ui, "/profiles/"+id+"/pause", url.Values{"csrf": {leaCSRF}, "minutes": {"30"}}, leaCookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("owner pause: code=%d, want 303", rec.Code)
	}

	if ks, _ := f.st.GetKillSwitch(); ks.Active {
		t.Fatal("a non-admin activated the kill switch")
	}
	if ov, _ := f.st.GetActiveOverride(f.p.ID, time.Now()); ov == nil {
		t.Fatal("the owner's pause did not take effect")
	}
}

func TestKillSwitchWritesRejectMissingCSRF(t *testing.T) {
	f := newFixture(t)
	cookie, _ := adminLogin(t, f)

	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/killswitch", url.Values{"minutes": {"30"}}},
		{"/killswitch", url.Values{"csrf": {"nope"}, "minutes": {"30"}}},
		{"/profiles/" + strconv.FormatInt(f.p.ID, 10) + "/pause", url.Values{"minutes": {"30"}}},
	} {
		if rec := postAs(f.ui, tc.path, tc.form, cookie); rec.Code != http.StatusForbidden {
			t.Fatalf("%s without a valid token: code=%d, want 403", tc.path, rec.Code)
		}
	}
	if ks, _ := f.st.GetKillSwitch(); ks.Active {
		t.Fatal("a CSRF-less write activated the kill switch")
	}
}

func TestDashboardShowsTheKillSwitchOnlyToAdmins(t *testing.T) {
	f := newFixture(t)

	adminCookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/", adminCookie).Body.String()
	if !strings.Contains(body, "Kill switch") || !strings.Contains(body, `action="/killswitch"`) {
		t.Fatal("admin overview should offer the kill switch")
	}

	userCookie, _ := userLogin(t, f)
	ubody := getAs(f.ui, "/", userCookie).Body.String()
	if strings.Contains(ubody, "Kill switch") || strings.Contains(ubody, "/killswitch") {
		t.Fatal("non-admin overview leaked the kill switch")
	}
}
