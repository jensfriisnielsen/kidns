// Package webui is the kidns web UI: a small, server-rendered htmx front end over
// the same store and session the JSON API uses. Everything it needs at runtime
// (templates, CSS, htmx) is embedded in the binary, so the tailnet-only host
// needs no outbound access to render it.
package webui

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/netx"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

//go:embed templates/*.html assets
var files embed.FS

// contentPages are the pages that render inside the base layout; each gets its
// own parsed template set (base + that page) so every one can define `content`
// without colliding with the others.
var contentPages = []string{"dashboard", "profiles", "devices", "users", "activity", "notfound"}

// UI serves the HTML front end.
type UI struct {
	st       *store.Store
	tc       *technitium.Client
	sched    *scheduler.Scheduler
	password string
	sessions *auth.SessionStore

	pages  map[string]*template.Template
	static http.Handler
	mux    *http.ServeMux
}

// New builds the UI. A template/asset error is returned rather than panicking so
// the caller can fall back to API-only.
func New(st *store.Store, tc *technitium.Client, sched *scheduler.Scheduler, passwordHash string, sessions *auth.SessionStore) (*UI, error) {
	pages := make(map[string]*template.Template, len(contentPages)+1)
	for _, name := range contentPages {
		t, err := template.New("").ParseFS(files, "templates/base.html", "templates/"+name+".html")
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", name, err)
		}
		pages[name] = t
	}
	login, err := template.New("").ParseFS(files, "templates/login.html")
	if err != nil {
		return nil, fmt.Errorf("parsing login: %w", err)
	}
	pages["login"] = login

	assets, err := fs.Sub(files, "assets")
	if err != nil {
		return nil, err
	}
	u := &UI{
		st:       st,
		tc:       tc,
		sched:    sched,
		password: passwordHash,
		sessions: sessions,
		pages:    pages,
		static:   http.FileServer(http.FS(assets)),
	}
	u.routes()
	return u, nil
}

func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) { u.mux.ServeHTTP(w, r) }

func (u *UI) routes() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", u.loginForm)
	mux.HandleFunc("POST /login", u.loginSubmit)
	mux.HandleFunc("POST /logout", u.logout)
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", u.static))
	mux.Handle("GET /{$}", u.requireAuth(u.dashboard))
	mux.Handle("GET /profiles", u.requireAuth(u.profilesPage))
	mux.Handle("GET /devices", u.requireAuth(u.devicesPage))
	mux.Handle("GET /users", u.requireAuth(u.usersPage))
	mux.Handle("GET /activity", u.requireAuth(u.activityPage))
	mux.HandleFunc("/", u.notFound)
	u.mux = mux
}

// ---------- session plumbing ----------

type ctxKey int

const sessionCtxKey ctxKey = 0

func sessionFrom(r *http.Request) auth.Session {
	s, _ := r.Context().Value(sessionCtxKey).(auth.Session)
	return s
}

func (u *UI) requireAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(auth.CookieName)
		if err != nil {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.Path), http.StatusSeeOther)
			return
		}
		sess, ok := u.sessions.Lookup(c.Value)
		if !ok {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.Path), http.StatusSeeOther)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), sessionCtxKey, sess)))
	})
}

func clientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

// identity is who a rendered page belongs to.
func (u *UI) render(w http.ResponseWriter, r *http.Request, status int, kind string, data any) {
	if p, ok := data.(page); ok && p.User == "" {
		p.User = sessionFrom(r).Username
		data = p
	}
	tmpl, ok := u.pages[kind]
	if !ok {
		http.Error(w, "no such page: "+kind, http.StatusInternalServerError)
		return
	}
	name := "base"
	if kind == "login" {
		name = "login"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("webui: rendering %s: %v", kind, err)
	}
}

func (u *UI) notFound(w http.ResponseWriter, r *http.Request) {
	u.render(w, r, http.StatusNotFound, "notfound", page{Title: "Not found"})
}

func (u *UI) fail(w http.ResponseWriter, r *http.Request, err error) {
	u.render(w, r, http.StatusInternalServerError, "notfound", page{Title: "Error", Error: err.Error()})
}

// ---------- auth handlers ----------

func (u *UI) loginForm(w http.ResponseWriter, r *http.Request) {
	u.render(w, r, http.StatusOK, "login", page{Title: "Sign in", Next: r.URL.Query().Get("next")})
}

// loginSubmit accepts either a username + that user's local password, or no
// username and the household (break-glass admin) password.
func (u *UI) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		u.render(w, r, http.StatusBadRequest, "login", page{Title: "Sign in", Error: "Could not read the form."})
		return
	}
	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")

	var sessUser, sessRole string
	switch {
	case username != "":
		user, err := u.st.GetUserByUsername(username)
		if err != nil || !auth.VerifyPassword(user.PasswordHash, password) {
			u.loginFailed(w, r, "Incorrect username or password.")
			return
		}
		sessUser, sessRole = user.Username, user.Role
	case auth.VerifyPassword(u.password, password):
		sessUser, sessRole = auth.BreakGlassUsername, store.RoleAdmin
	default:
		u.loginFailed(w, r, "Incorrect password.")
		return
	}

	token, err := u.sessions.Create(sessUser, sessRole)
	if err != nil {
		u.render(w, r, http.StatusInternalServerError, "login", page{Title: "Sign in", Error: "Could not create a session."})
		return
	}
	auth.SetCookie(w, token)
	u.recordLogin(r, sessUser)

	next := r.PostFormValue("next")
	if next == "" || !strings.HasPrefix(next, "/") {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (u *UI) loginFailed(w http.ResponseWriter, r *http.Request, msg string) {
	u.render(w, r, http.StatusUnauthorized, "login", page{
		Title: "Sign in", Error: msg, Next: r.PostFormValue("next"),
		Username: r.PostFormValue("username"),
	})
}

func (u *UI) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.CookieName); err == nil {
		u.sessions.Revoke(c.Value)
	}
	auth.ClearCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// recordLogin remembers where a user signed in from, and adopts that address as
// their device if nothing owns it yet - the "auto-discovered on login" path.
// Only addresses on our own networks are considered; a phone on mobile data is
// ignored so it can never become a device's home address.
func (u *UI) recordLogin(r *http.Request, username string) {
	ip := clientIP(r)
	if ip == nil || !netx.IsLAN(ip) {
		return
	}
	ipStr := ip.String()

	user, err := u.st.GetUserByUsername(username)
	if err != nil {
		return // break-glass admin may have no row of its own
	}
	if err := u.st.RecordSourceIP(user.ID, ipStr, time.Now()); err != nil {
		log.Printf("webui: recording source IP for %s: %v", username, err)
	}

	u.adoptDevice(r.Context(), ipStr, user)
}

// adoptDevice registers a device for an address nobody has claimed yet, pointing
// the address at the user's profile in Technitium. Returns true if it acted.
func (u *UI) adoptDevice(ctx context.Context, ipStr string, user *store.User) bool {
	if _, err := u.st.GetDeviceByIP(ipStr); err == nil {
		return false // already known; never override a manual assignment
	} else if !errors.Is(err, store.ErrNotFound) {
		log.Printf("webui: looking up device %s: %v", ipStr, err)
		return false
	}

	var profile *store.Profile
	if user.ProfileID != nil {
		p, err := u.st.GetProfile(*user.ProfileID)
		if err != nil {
			log.Printf("webui: user %s has no usable profile: %v", user.Username, err)
			return false
		}
		profile = p
	} else {
		return false // without a profile there is nothing to point at
	}

	dev := &store.Device{Name: user.Username + "'s device", IP: ipStr, Owner: user.Username, ProfileID: profile.ID}
	if err := u.st.CreateDevice(dev); err != nil {
		log.Printf("webui: adopting device %s: %v", ipStr, err)
		return false
	}
	if err := u.tc.SetDeviceMapping(ctx, ipStr, profile.TechnitiumGroup); err != nil {
		log.Printf("webui: device %s saved, but mapping it in Technitium failed: %v", ipStr, err)
	}
	return true
}

// ---------- pages ----------

func (u *UI) dashboard(w http.ResponseWriter, r *http.Request) {
	now := time.Now()

	ks, err := u.st.GetKillSwitch()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	rows, blocking, err := u.profileRows(now)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	devices, err := u.st.ListDevices()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	users, err := u.st.ListUsers()
	if err != nil {
		u.fail(w, r, err)
		return
	}

	u.render(w, r, http.StatusOK, "dashboard", page{
		Title: "Overview", Nav: "dashboard",
		Kill: ks, Profiles: rows,
		DeviceCount:  len(devices),
		BlockedCount: blocking,
		UserCount:    len(users),
	})
}

func (u *UI) profilesPage(w http.ResponseWriter, r *http.Request) {
	rows, _, err := u.profileRows(time.Now())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	u.render(w, r, http.StatusOK, "profiles", page{Title: "Profiles", Nav: "profiles", Profiles: rows})
}

func (u *UI) devicesPage(w http.ResponseWriter, r *http.Request) {
	devices, err := u.st.ListDevices()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	profiles, err := u.st.ListProfiles()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	names := make(map[int64]string, len(profiles))
	for _, p := range profiles {
		names[p.ID] = p.Name
	}
	rows := make([]deviceRow, 0, len(devices))
	for _, d := range devices {
		rows = append(rows, deviceRow{
			Name:    d.Name,
			IP:      d.IP,
			MAC:     d.MAC,
			Profile: names[d.ProfileID],
			Owner:   d.Owner,
		})
	}
	u.render(w, r, http.StatusOK, "devices", page{Title: "Devices", Nav: "devices", Devices: rows})
}

func (u *UI) usersPage(w http.ResponseWriter, r *http.Request) {
	users, err := u.st.ListUsers()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	profiles, err := u.st.ListProfiles()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	profileName := make(map[int64]string, len(profiles))
	for _, p := range profiles {
		profileName[p.ID] = p.Name
	}
	devices, err := u.st.ListDevices()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	deviceCount := map[string]int{}
	for _, d := range devices {
		if d.Owner != "" {
			deviceCount[d.Owner]++
		}
	}

	rows := make([]userRow, 0, len(users))
	for _, uu := range users {
		row := userRow{Username: uu.Username, Role: uu.Role, DeviceCount: deviceCount[uu.Username]}
		if uu.ProfileID != nil {
			row.Profile = profileName[*uu.ProfileID]
		}
		ips, err := u.st.ListSourceIPs(uu.ID)
		if err != nil {
			u.fail(w, r, err)
			return
		}
		for _, s := range ips {
			row.SourceIPs = append(row.SourceIPs, sourceIPRow{IP: s.IP, LastSeen: s.LastSeen})
		}
		rows = append(rows, row)
	}
	u.render(w, r, http.StatusOK, "users", page{Title: "Users", Nav: "users", Users: rows})
}

func (u *UI) activityPage(w http.ResponseWriter, r *http.Request) {
	alerts, err := u.st.ListAlertedEvents(100)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	u.render(w, r, http.StatusOK, "activity", page{Title: "Activity", Nav: "activity", Alerts: alerts})
}

// ---------- view models ----------

type page struct {
	Title string
	Nav   string
	Error string
	Next  string
	User  string

	Username string // echoed back on a failed login

	Kill   *store.KillSwitch
	Alerts []store.AlertedEvent

	Profiles     []profileRow
	Devices      []deviceRow
	Users        []userRow
	DeviceCount  int
	UserCount    int
	BlockedCount int
}

type profileRow struct {
	Name           string
	IsUnrestricted bool
	Blocking       bool
	Blocklists     []string
	Allowlists     []string
	CustomBlocked  []string
	CustomAllowed  []string
	Schedule       string
	DeviceCount    int
}

type deviceRow struct {
	Name    string
	IP      string
	MAC     string
	Profile string
	Owner   string
}

type userRow struct {
	Username    string
	Role        string
	Profile     string
	DeviceCount int
	SourceIPs   []sourceIPRow
}

type sourceIPRow struct {
	IP       string
	LastSeen time.Time
}

func (u *UI) profileRows(now time.Time) ([]profileRow, int, error) {
	profiles, err := u.st.ListProfiles()
	if err != nil {
		return nil, 0, err
	}
	devices, err := u.st.ListDevices()
	if err != nil {
		return nil, 0, err
	}
	deviceCount := make(map[int64]int, len(profiles))
	for _, d := range devices {
		deviceCount[d.ProfileID]++
	}

	rows := make([]profileRow, 0, len(profiles))
	blocking := 0
	for _, p := range profiles {
		blockingNow, _, err := u.sched.ComputeProfileState(p, now)
		if err != nil {
			return nil, 0, err
		}
		if blockingNow {
			blocking++
		}
		bl, err := u.st.GetProfileBlocklists(p.ID)
		if err != nil {
			return nil, 0, err
		}
		al, err := u.st.GetProfileAllowlists(p.ID)
		if err != nil {
			return nil, 0, err
		}
		windows, err := u.st.ListScheduleWindows(p.ID)
		if err != nil {
			return nil, 0, err
		}
		row := profileRow{
			Name:           p.Name,
			IsUnrestricted: p.IsUnrestricted,
			Blocking:       blockingNow,
			CustomBlocked:  p.CustomBlockedDomains,
			CustomAllowed:  p.CustomAllowedDomains,
			Schedule:       scheduleSummary(windows),
			DeviceCount:    deviceCount[p.ID],
		}
		for _, e := range bl {
			row.Blocklists = append(row.Blocklists, e.Key)
		}
		for _, e := range al {
			row.Allowlists = append(row.Allowlists, e.Key)
		}
		rows = append(rows, row)
	}
	return rows, blocking, nil
}

var dayOrder = map[int]int{0: 6, 1: 0, 2: 1, 3: 2, 4: 3, 5: 4, 6: 5} // Sunday=0 -> Monday-first
var dayName = [...]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// scheduleSummary collapses the per-day rows into a compact human string, e.g.
// "mon,tue,wed,thu,fri 06:00-21:00". An empty schedule means "blocked always".
func scheduleSummary(windows []store.ScheduleWindow) string {
	type span struct{ start, end string }
	days := map[span][]int{}
	for _, w := range windows {
		k := span{w.StartTime, w.EndTime}
		days[k] = append(days[k], w.DayOfWeek)
	}
	if len(days) == 0 {
		return ""
	}
	spans := make([]span, 0, len(days))
	for k := range days {
		spans = append(spans, k)
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })

	parts := make([]string, 0, len(spans))
	for _, k := range spans {
		ds := days[k]
		sort.Slice(ds, func(i, j int) bool { return dayOrder[ds[i]] < dayOrder[ds[j]] })
		names := make([]string, 0, len(ds))
		for _, d := range ds {
			if d >= 0 && d < len(dayName) {
				names = append(names, dayName[d])
			}
		}
		parts = append(parts, strings.Join(names, ",")+" "+k.start+"-"+k.end)
	}
	return strings.Join(parts, "; ")
}
