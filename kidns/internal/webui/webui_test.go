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

func TestDevicesPageHidesWriteControlsFromNonAdmins(t *testing.T) {
	f := newFixture(t)

	adminCookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/devices", adminCookie).Body.String()
	for _, want := range []string{`name="csrf"`, "Add a device", "/devices/"} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin devices page missing %q", want)
		}
	}

	userCookie, _ := userLogin(t, f)
	ubody := getAs(f.ui, "/devices", userCookie).Body.String()
	for _, unwanted := range []string{`name="csrf"`, "Add a device"} {
		if strings.Contains(ubody, unwanted) {
			t.Fatalf("non-admin devices page leaked write controls: %q", unwanted)
		}
	}
	if !strings.Contains(ubody, "Lea iPad") {
		t.Fatalf("non-admin page should still list devices")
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

func TestUsersPageHidesRoleControlFromNonAdmins(t *testing.T) {
	f := newFixture(t)

	adminCookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/users", adminCookie).Body.String()
	for _, want := range []string{`name="csrf"`, `name="role"`, "/users/"} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin people page missing %q", want)
		}
	}

	userCookie, _ := userLogin(t, f)
	ubody := getAs(f.ui, "/users", userCookie).Body.String()
	for _, unwanted := range []string{`name="csrf"`, `name="role"`} {
		if strings.Contains(ubody, unwanted) {
			t.Fatalf("non-admin people page leaked the role control: %q", unwanted)
		}
	}
	if !strings.Contains(ubody, "lea") {
		t.Fatalf("non-admin page should still list people")
	}
}
