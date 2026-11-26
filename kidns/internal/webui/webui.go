// Package webui is the kidns web UI: a small, server-rendered htmx front end over
// the same store and session the JSON API uses. Everything it needs at runtime
// (templates, CSS, htmx) is embedded in the binary, so the tailnet-only host
// needs no outbound access to render it.
package webui

import (
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
)

//go:embed templates/*.html assets
var files embed.FS

// contentPages are the pages that render inside the base layout; each gets its
// own parsed template set (base + that page) so every one can define `content`
// without colliding with the others.
var contentPages = []string{"dashboard", "profiles", "devices", "activity", "notfound"}

// UI serves the HTML front end.
type UI struct {
	st       *store.Store
	sched    *scheduler.Scheduler
	password string
	sessions *auth.SessionStore

	pages  map[string]*template.Template
	static http.Handler
	mux    *http.ServeMux
}

// New builds the UI. A template/asset error is returned rather than panicking so
// the caller can fall back to API-only.
func New(st *store.Store, sched *scheduler.Scheduler, passwordHash string, sessions *auth.SessionStore) (*UI, error) {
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
	mux.Handle("GET /activity", u.requireAuth(u.activityPage))
	mux.HandleFunc("/", u.notFound)
	u.mux = mux
}

// ---------- middleware / helpers ----------

func (u *UI) requireAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(auth.CookieName)
		if err != nil || !u.sessions.Valid(c.Value) {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.Path), http.StatusSeeOther)
			return
		}
		next(w, r)
	})
}

// render executes a page. `kind` names the page (see contentPages, plus "login");
// the base layout is used for content pages, the standalone template for login.
func (u *UI) render(w http.ResponseWriter, status int, kind string, data any) {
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
	u.render(w, http.StatusNotFound, "notfound", page{Title: "Not found"})
}

// ---------- handlers ----------

func (u *UI) loginForm(w http.ResponseWriter, r *http.Request) {
	u.render(w, http.StatusOK, "login", page{Title: "Sign in", Next: r.URL.Query().Get("next")})
}

func (u *UI) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		u.render(w, http.StatusBadRequest, "login", page{Title: "Sign in", Error: "Could not read the form."})
		return
	}
	if !auth.VerifyPassword(u.password, r.PostFormValue("password")) {
		u.render(w, http.StatusUnauthorized, "login", page{Title: "Sign in", Error: "Incorrect password.", Next: r.PostFormValue("next")})
		return
	}
	token, err := u.sessions.Create()
	if err != nil {
		u.render(w, http.StatusInternalServerError, "login", page{Title: "Sign in", Error: "Could not create a session."})
		return
	}
	auth.SetCookie(w, token)
	next := r.PostFormValue("next")
	if next == "" || !strings.HasPrefix(next, "/") {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (u *UI) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.CookieName); err == nil {
		u.sessions.Revoke(c.Value)
	}
	auth.ClearCookie(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (u *UI) dashboard(w http.ResponseWriter, r *http.Request) {
	now := time.Now()

	ks, err := u.st.GetKillSwitch()
	if err != nil {
		u.fail(w, err)
		return
	}
	rows, blocking, err := u.profileRows(now)
	if err != nil {
		u.fail(w, err)
		return
	}
	devices, err := u.st.ListDevices()
	if err != nil {
		u.fail(w, err)
		return
	}

	u.render(w, http.StatusOK, "dashboard", page{
		Title: "Overview", Nav: "dashboard",
		Kill: ks, Profiles: rows,
		DeviceCount:  len(devices),
		BlockedCount: blocking,
	})
}

func (u *UI) profilesPage(w http.ResponseWriter, r *http.Request) {
	rows, _, err := u.profileRows(time.Now())
	if err != nil {
		u.fail(w, err)
		return
	}
	u.render(w, http.StatusOK, "profiles", page{Title: "Profiles", Nav: "profiles", Profiles: rows})
}

func (u *UI) devicesPage(w http.ResponseWriter, r *http.Request) {
	devices, err := u.st.ListDevices()
	if err != nil {
		u.fail(w, err)
		return
	}
	profiles, err := u.st.ListProfiles()
	if err != nil {
		u.fail(w, err)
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
		})
	}
	u.render(w, http.StatusOK, "devices", page{Title: "Devices", Nav: "devices", Devices: rows})
}

func (u *UI) activityPage(w http.ResponseWriter, r *http.Request) {
	alerts, err := u.st.ListAlertedEvents(100)
	if err != nil {
		u.fail(w, err)
		return
	}
	u.render(w, http.StatusOK, "activity", page{Title: "Activity", Nav: "activity", Alerts: alerts})
}

func (u *UI) fail(w http.ResponseWriter, err error) {
	u.render(w, http.StatusInternalServerError, "notfound", page{Title: "Error", Error: err.Error()})
}

// ---------- view models ----------

type page struct {
	Title string
	Nav   string
	Error string
	Next  string

	Kill  *store.KillSwitch
	Alerts []store.AlertedEvent

	Profiles     []profileRow
	Devices      []deviceRow
	DeviceCount  int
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
