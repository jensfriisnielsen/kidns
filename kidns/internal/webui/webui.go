// Package webui is the kidns web UI: a small, server-rendered htmx front end over
// the same store and session the JSON API uses. Everything it needs at runtime
// (templates, CSS, htmx) is embedded in the binary, so the tailnet-only host
// needs no outbound access to render it.
package webui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/netx"
	"github.com/jensfriisnielsen/kidns/internal/oidc"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

//go:embed templates/*.html assets
var files embed.FS

// contentPages are the pages that render inside the base layout; each gets its
// own parsed template set (base + that page) so every one can define `content`
// without colliding with the others.
var contentPages = []string{"dashboard", "profiles", "schedule", "devices", "users", "activity", "notfound", "forbidden"}

// oidcStateCookieName carries the anti-CSRF state between /auth/login and the
// provider's callback.
const oidcStateCookieName = "kidns_oidc_state"

// Options configures the UI.
type Options struct {
	Store          *store.Store
	Technitium     *technitium.Client
	Scheduler      *scheduler.Scheduler
	PasswordHash   string
	Sessions       *auth.SessionStore
	OIDC           *oidc.Provider // nil = single-sign-on disabled
	DefaultRole    string         // role for a new user when nothing else sets one ("" = user)
	DefaultProfile string         // profile for a new user (empty = none)
	// TrustedProxies lists the CIDRs (or bare addresses) of reverse proxies whose
	// X-Forwarded-For may be believed. Empty means "believe nobody", which is right
	// when clients reach the service directly.
	TrustedProxies []string
}

// UI serves the HTML front end.
type UI struct {
	st       *store.Store
	tc       *technitium.Client
	sched    *scheduler.Scheduler
	password string
	sessions *auth.SessionStore

	oidc           *oidc.Provider
	defaultRole    string
	defaultProfile string

	// trustedProxies are the parsed TrustedProxies CIDRs; see clientIP.
	trustedProxies []*net.IPNet

	pages  map[string]*template.Template
	static http.Handler
	mux    *http.ServeMux
}

// templateFuncs are the small helpers the profile forms need: "has" ticks a checkbox
// whose id is in the selected set, "join" renders a domain list into a textarea, and
// "dayOptions" builds the day <select> of the schedule editor.
var templateFuncs = template.FuncMap{
	"has": func(ids []int64, id int64) bool {
		for _, x := range ids {
			if x == id {
				return true
			}
		}
		return false
	},
	// hasName is the same check for a list of usernames (the profile owners).
	"hasName": func(names []string, name string) bool {
		for _, n := range names {
			if n == name {
				return true
			}
		}
		return false
	},
	"join":       strings.Join,
	"dayOptions": dayOptions,
}

// dayOption is one <option> of the schedule editor's day select. The empty value is the
// "not set" line.
type dayOption struct {
	Value    string
	Label    string
	Selected bool
}

// scheduleDays is Monday-first (matching the rest of the UI); the values are Go's
// time.Weekday numbers (Sunday = 0), which is what the store uses.
var scheduleDays = []struct{ value, label string }{
	{"1", "mon"}, {"2", "tue"}, {"3", "wed"}, {"4", "thu"}, {"5", "fri"}, {"6", "sat"}, {"0", "sun"},
}

func dayOptions(selected int) []dayOption {
	out := make([]dayOption, 0, len(scheduleDays)+1)
	out = append(out, dayOption{Value: "", Label: "—", Selected: selected < 0})
	for _, d := range scheduleDays {
		v, _ := strconv.Atoi(d.value)
		out = append(out, dayOption{Value: d.value, Label: d.label, Selected: v == selected})
	}
	return out
}

// New builds the UI. A template/asset error is returned rather than panicking so
// the caller can fall back to API-only.
func New(opt Options) (*UI, error) {
	pages := make(map[string]*template.Template, len(contentPages)+1)
	for _, name := range contentPages {
		t, err := template.New("").Funcs(templateFuncs).ParseFS(files, "templates/base.html", "templates/"+name+".html")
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
	trusted, err := parseProxies(opt.TrustedProxies)
	if err != nil {
		return nil, err
	}
	u := &UI{
		st:             opt.Store,
		tc:             opt.Technitium,
		sched:          opt.Scheduler,
		password:       opt.PasswordHash,
		sessions:       opt.Sessions,
		oidc:           opt.OIDC,
		defaultRole:    opt.DefaultRole,
		defaultProfile: opt.DefaultProfile,
		trustedProxies: trusted,
		pages:          pages,
		static:         http.FileServer(http.FS(assets)),
	}
	u.routes()
	return u, nil
}

// parseProxies turns the configured trusted-proxy entries (CIDRs, or bare
// addresses which are read as a single host) into networks. A bad entry is a
// startup error rather than a silent "trust everything".
func parseProxies(entries []string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if _, n, err := net.ParseCIDR(e); err == nil {
			out = append(out, n)
			continue
		}
		ip := net.ParseIP(e)
		if ip == nil {
			return nil, fmt.Errorf("trusted proxy %q is neither an address nor a CIDR", e)
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return out, nil
}

func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) { u.mux.ServeHTTP(w, r) }

func (u *UI) routes() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", u.loginForm)
	mux.HandleFunc("POST /login", u.loginSubmit)
	mux.HandleFunc("POST /logout", u.logout)
	mux.HandleFunc("GET /auth/login", u.oidcLogin)
	mux.HandleFunc("GET /auth/callback", u.oidcCallback)
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", u.static))
	mux.Handle("GET /{$}", u.requireAuth(u.dashboard))
	mux.Handle("GET /profiles", u.requireAuth(u.profilesPage))
	// Creating and cloning profiles is open to any signed-in person - the creator
	// owns what they make, which is how someone builds their own set. Changing an
	// existing profile is for its owners or an administrator; granting ownership
	// stays an administrator's decision.
	mux.Handle("POST /profiles", u.requireAuth(u.requireCSRF(u.profileCreate)))
	mux.Handle("POST /profiles/{id}", u.requireAuth(u.requireCSRF(u.requireProfileOwner(u.profileUpdate))))
	mux.Handle("POST /profiles/{id}/clone", u.requireAuth(u.requireCSRF(u.profileClone)))
	mux.Handle("POST /profiles/{id}/owners", u.requireAdmin(u.requireCSRF(u.profileOwners)))
	mux.Handle("POST /profiles/{id}/delete", u.requireAuth(u.requireCSRF(u.requireProfileOwner(u.profileDelete))))
	mux.Handle("GET /profiles/{id}/schedule", u.requireAuth(u.schedulePage))
	mux.Handle("POST /profiles/{id}/schedule", u.requireAuth(u.requireCSRF(u.requireProfileOwner(u.profileScheduleSave))))
	mux.Handle("POST /profiles/{id}/pause", u.requireAuth(u.requireCSRF(u.requireProfileOwner(u.profilePause))))
	mux.Handle("POST /profiles/{id}/resume", u.requireAuth(u.requireCSRF(u.requireProfileOwner(u.profileResume))))
	mux.Handle("POST /killswitch", u.requireAdmin(u.requireCSRF(u.killSwitchActivate)))
	mux.Handle("POST /killswitch/resume", u.requireAdmin(u.requireCSRF(u.killSwitchResume)))
	mux.Handle("GET /devices", u.requireAuth(u.devicesPage))
	mux.Handle("POST /devices", u.requireAdmin(u.requireCSRF(u.deviceCreate)))
	mux.Handle("POST /devices/{id}", u.requireAdmin(u.requireCSRF(u.deviceUpdate)))
	// Pointing a device at a profile is the device owner's own call (or an
	// administrator's); the rest of a device's fields stay admin-only.
	mux.Handle("POST /devices/{id}/profile", u.requireAuth(u.requireCSRF(u.requireDeviceOwner(u.deviceProfile))))
	mux.Handle("POST /devices/{id}/delete", u.requireAdmin(u.requireCSRF(u.deviceDelete)))
	mux.Handle("GET /users", u.requireAuth(u.usersPage))
	mux.Handle("POST /users/{id}/role", u.requireAdmin(u.requireCSRF(u.userRole)))
	mux.Handle("POST /users/{id}/profiles", u.requireAuth(u.requireCSRF(u.userProfiles)))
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

// requireAdmin gates a handler on the admin role. The shared break-glass password is
// always an admin, so a Keycloak outage can never lock the household out of its DNS.
func (u *UI) requireAdmin(next http.HandlerFunc) http.Handler {
	return u.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsAdmin(sessionFrom(r).Role) {
			u.forbidden(w, r, "You need an administrator account to make changes.")
			return
		}
		next(w, r)
	})
}

// requireCSRF verifies the per-session token every mutating form carries. It must run
// after requireAuth, which is what puts the session (and its token) into the context.
func (u *UI) requireCSRF(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || !u.validCSRF(r) {
			u.forbidden(w, r, "That form could not be verified. Reload the page and try again.")
			return
		}
		next(w, r)
	}
}

// forbidden renders the shared "not allowed" page used by the admin and CSRF gates.
// It is page-agnostic: both the device and the people write routes funnel through it.
func (u *UI) forbidden(w http.ResponseWriter, r *http.Request, msg string) {
	u.render(w, r, http.StatusForbidden, "forbidden", page{Title: "Not allowed", Error: msg})
}

func (u *UI) validCSRF(r *http.Request) bool {
	sess := sessionFrom(r)
	got := r.PostFormValue("csrf")
	if sess.CSRF == "" || got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(sess.CSRF)) == 1
}

// clientIP returns the address a request really came from.
//
// Behind a reverse proxy (mon serves this UI through Traefik, from a podman
// container) r.RemoteAddr is the PROXY's address, so every sign-in looked like it
// came from the proxy - which is how login-time device adoption silently
// mis-attributed addresses. When the immediate peer is a configured trusted proxy
// the address comes from X-Forwarded-For instead: right-most entry first, skipping
// hops that are themselves trusted proxies. The header is never believed from an
// untrusted peer, because the port is reachable directly over the tailnet and this
// address decides which device a person's sign-in claims.
func (u *UI) clientIP(r *http.Request) net.IP {
	peer := remoteIP(r.RemoteAddr)
	if peer == nil || !u.trustsProxy(peer) {
		return peer
	}
	parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := net.ParseIP(strings.TrimSpace(parts[i]))
		if ip == nil || u.trustsProxy(ip) {
			continue
		}
		return ip
	}
	return peer
}

// remoteIP parses the host part of an http.Request RemoteAddr ("host:port").
func remoteIP(remoteAddr string) net.IP {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	return net.ParseIP(host)
}

func (u *UI) trustsProxy(ip net.IP) bool {
	for _, n := range u.trustedProxies {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// mayEditProfile reports whether the signed-in person may change a profile: an
// administrator always may, anyone else only the profiles they own.
func (u *UI) mayEditProfile(r *http.Request, profileID int64) (bool, error) {
	sess := sessionFrom(r)
	if auth.IsAdmin(sess.Role) {
		return true, nil
	}
	user, err := u.st.GetUserByUsername(sess.Username)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil // a break-glass identity with no row of its own owns nothing
	}
	if err != nil {
		return false, err
	}
	return u.st.UserOwnsProfile(profileID, user.ID)
}

// requireProfileOwner gates a profile write on the right to make it: the profile's
// own owners, or an administrator. It needs the session, so it runs inside
// requireAuth and alongside requireCSRF.
func (u *UI) requireProfileOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			u.forbidden(w, r, "That profile could not be identified.")
			return
		}
		ok, err := u.mayEditProfile(r, id)
		if err != nil {
			u.fail(w, r, err)
			return
		}
		if !ok {
			u.forbidden(w, r, "Only a profile's owners or an administrator can change it.")
			return
		}
		next(w, r)
	}
}

// maySetDeviceProfile reports whether the signed-in person may point a device at a
// profile: an administrator, or the device's owner. This is the "my device, my
// profile" path that login-time adoption builds on.
func (u *UI) maySetDeviceProfile(r *http.Request, dev *store.Device) bool {
	sess := sessionFrom(r)
	if auth.IsAdmin(sess.Role) {
		return true
	}
	return dev.Owner != "" && dev.Owner == sess.Username
}

// requireDeviceOwner gates the device-profile write on being that device's owner or
// an administrator.
func (u *UI) requireDeviceOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			u.forbidden(w, r, "That device could not be identified.")
			return
		}
		dev, err := u.st.GetDevice(id)
		if errors.Is(err, store.ErrNotFound) {
			u.forbidden(w, r, "That device no longer exists.")
			return
		} else if err != nil {
			u.fail(w, r, err)
			return
		}
		if !u.maySetDeviceProfile(r, dev) {
			u.forbidden(w, r, "Only a device's owner or an administrator can change its profile.")
			return
		}
		next(w, r)
	}
}

// identity is who a rendered page belongs to.
func (u *UI) render(w http.ResponseWriter, r *http.Request, status int, kind string, data any) {
	if p, ok := data.(page); ok {
		sess := sessionFrom(r)
		if p.User == "" {
			p.User = sess.Username
		}
		p.CSRF = sess.CSRF
		p.CanEdit = auth.IsAdmin(sess.Role)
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
	u.render(w, r, http.StatusOK, "login", page{
		Title:       "Sign in",
		Next:        r.URL.Query().Get("next"),
		OIDCEnabled: u.oidc != nil,
	})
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

// ---------- single sign-on (OIDC) ----------

// oidcLogin starts the authorization-code flow.
func (u *UI) oidcLogin(w http.ResponseWriter, r *http.Request) {
	if u.oidc == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	state, err := randomState()
	if err != nil {
		u.render(w, r, http.StatusInternalServerError, "login", page{Title: "Sign in", Error: "Could not start sign-in."})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})
	http.Redirect(w, r, u.oidc.AuthCodeURL(state), http.StatusSeeOther)
}

// oidcCallback finishes the flow: verify state, exchange the code, map the
// identity onto a user, then sign that user in.
func (u *UI) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if u.oidc == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		u.loginFailed(w, r, "Sign-in was refused: "+e)
		return
	}
	cookie, err := r.Cookie(oidcStateCookieName)
	if err != nil || cookie.Value == "" || q.Get("state") != cookie.Value {
		u.loginFailed(w, r, "Sign-in could not be verified. Please try again.")
		return
	}
	auth.ClearCookieNamed(w, oidcStateCookieName)

	ident, err := u.oidc.Exchange(r.Context(), q.Get("code"))
	if err != nil {
		log.Printf("webui: oidc exchange failed: %v", err)
		u.loginFailed(w, r, "Sign-in failed. Please try again.")
		return
	}

	user, err := u.userForIdentity(ident)
	if err != nil {
		log.Printf("webui: mapping OIDC identity %q: %v", ident.Username, err)
		u.loginFailed(w, r, "This account is not allowed to sign in here.")
		return
	}

	token, err := u.sessions.Create(user.Username, user.Role)
	if err != nil {
		u.loginFailed(w, r, "Could not create a session.")
		return
	}
	auth.SetCookie(w, token)
	u.recordLogin(r, user.Username)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// userForIdentity maps a verified IdP identity onto a user row, provisioning one
// on first login. An admin can pre-create the person by name; a name already
// linked to a DIFFERENT subject is refused rather than rebound.
func (u *UI) userForIdentity(ident oidc.Identity) (*store.User, error) {
	if user, err := u.st.GetUserByOIDCSubject(ident.Subject); err == nil {
		return user, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	user, err := u.st.GetUserByUsername(ident.Username)
	switch {
	case err == nil:
		if user.OIDCSubject != "" && user.OIDCSubject != ident.Subject {
			return nil, fmt.Errorf("username %q is already linked to another identity", ident.Username)
		}
		user.OIDCSubject = ident.Subject
		if err := u.st.UpdateUser(user); err != nil {
			return nil, err
		}
		return user, nil
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}

	role := u.defaultRole
	if role == "" {
		role = store.RoleUser
	}
	if u.oidc.IsAdmin(ident) {
		role = store.RoleAdmin // an admin group always wins over the default
	}
	user = &store.User{Username: ident.Username, Role: role, OIDCSubject: ident.Subject}
	if u.defaultProfile != "" {
		p, err := u.profileByName(u.defaultProfile)
		if err != nil {
			log.Printf("webui: default profile %q unusable: %v", u.defaultProfile, err)
		} else {
			id := p.ID
			user.ProfileID = &id
		}
	}
	if err := u.st.CreateUser(user); err != nil {
		return nil, err
	}
	log.Printf("webui: provisioned %q from OIDC (role %s)", user.Username, user.Role)
	return user, nil
}

func (u *UI) profileByName(name string) (*store.Profile, error) {
	profiles, err := u.st.ListProfiles()
	if err != nil {
		return nil, err
	}
	for i := range profiles {
		if profiles[i].Name == name {
			return &profiles[i], nil
		}
	}
	return nil, store.ErrNotFound
}

func randomState() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// recordLogin remembers where a user signed in from, and adopts that address as
// their device if nothing owns it yet - the "auto-discovered on login" path.
// Only addresses on our own networks are considered; a phone on mobile data is
// ignored so it can never become a device's home address. The address itself comes
// from clientIP, which knows about the reverse proxy in front of the UI.
func (u *UI) recordLogin(r *http.Request, username string) {
	ip := u.clientIP(r)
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

// adoptDevice binds a signing-in person to the address they came from, so a
// device ends up assigned to whoever uses it without anyone filling in a form:
//
//   - an address nobody has claimed becomes a new device named after the address
//     itself, owned by the person, on their default profile;
//   - an address that already has a device CLAIMS that device for them - but only
//     when it has no owner, because a device deliberately assigned to someone else
//     is never taken away by a login;
//   - a person with no profile of their own falls back to the service default
//     profile, and a device with no profile at all is left unmapped in Technitium
//     (unfiltered) rather than guessed at.
func (u *UI) adoptDevice(ctx context.Context, ipStr string, user *store.User) {
	existing, err := u.st.GetDeviceByIP(ipStr)
	switch {
	case err == nil:
		if existing.Owner == "" {
			existing.Owner = user.Username
			if err := u.st.UpdateDevice(existing); err != nil {
				log.Printf("webui: claiming device %s for %s: %v", ipStr, user.Username, err)
				return
			}
			log.Printf("webui: device %s (%s) now belongs to %s", existing.Name, ipStr, user.Username)
		}
		return
	case !errors.Is(err, store.ErrNotFound):
		log.Printf("webui: looking up device %s: %v", ipStr, err)
		return
	}

	// The device is named after its address: that is the key everything else is
	// matched on, and it is what someone would type to find it. The name can be
	// changed on the Devices page afterwards.
	dev := &store.Device{Name: ipStr, IP: ipStr, Owner: user.Username}
	profile := u.profileForUser(user)
	if profile != nil {
		dev.ProfileID = profile.ID
	}
	if err := u.st.CreateDevice(dev); err != nil {
		log.Printf("webui: adopting device %s: %v", ipStr, err)
		return
	}
	if profile == nil {
		log.Printf("webui: adopted device %s for %s with no profile; it is unfiltered until one is set", ipStr, user.Username)
		return
	}
	if err := u.tc.SetDeviceMapping(ctx, ipStr, profile.TechnitiumGroup); err != nil {
		log.Printf("webui: device %s saved, but mapping it in Technitium failed: %v", ipStr, err)
	}
}

// profileForUser resolves the profile a person's newly adopted device starts on:
// their own default profile, then the service-wide default profile, then nothing
// (the device stays unfiltered until someone points it at a profile).
func (u *UI) profileForUser(user *store.User) *store.Profile {
	if user.ProfileID != nil {
		if p, err := u.st.GetProfile(*user.ProfileID); err == nil {
			return p
		} else if !errors.Is(err, store.ErrNotFound) {
			log.Printf("webui: reading %s's default profile: %v", user.Username, err)
		}
	}
	if u.defaultProfile != "" {
		p, err := u.profileByName(u.defaultProfile)
		if err == nil {
			return p
		}
		log.Printf("webui: service default profile %q unusable: %v", u.defaultProfile, err)
	}
	return nil
}

// sessionUserID resolves the signed-in person to their user id, or 0 for an
// identity with no row of its own (the break-glass admin).
func (u *UI) sessionUserID(r *http.Request) (int64, error) {
	user, err := u.st.GetUserByUsername(sessionFrom(r).Username)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return user.ID, nil
}

// ---------- pages ----------

func (u *UI) dashboard(w http.ResponseWriter, r *http.Request) {
	u.renderDashboard(w, r, http.StatusOK, page{})
}

// renderDashboard loads the kill switch, the profile rows and the counts, then renders
// the overview. The kill-switch handlers call it again (with an Error and the values the
// user typed) on a rejected submission.
func (u *UI) renderDashboard(w http.ResponseWriter, r *http.Request, status int, p page) {
	now := time.Now()

	ks, err := u.st.GetKillSwitch()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	rows, blocking, err := u.profileRows(r, now)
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

	p.Kill = ks
	if ks.EndsAt != nil {
		p.KillEnds = ks.EndsAt.Local().Format("15:04")
	}
	p.Profiles = rows
	p.DeviceCount = len(devices)
	p.BlockedCount = blocking
	p.UserCount = len(users)
	if p.Title == "" {
		p.Title = "Overview"
	}
	p.Nav = "dashboard"
	u.render(w, r, status, "dashboard", p)
}

func (u *UI) profilesPage(w http.ResponseWriter, r *http.Request) {
	u.renderProfiles(w, r, http.StatusOK, page{})
}

// renderProfiles loads the profile list plus the named blocklist/allowlist catalogs and
// renders the page. Write handlers call it again (with an Error and the values the user
// typed) to re-display the page instead of losing their input on a rejected submission.
func (u *UI) renderProfiles(w http.ResponseWriter, r *http.Request, status int, p page) {
	rows, _, err := u.profileRows(r, time.Now())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	blocklists, err := u.st.ListBlocklistCatalog()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	allowlists, err := u.st.ListAllowlistCatalog()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	p.Profiles = rows
	p.BlocklistCatalog = blocklists
	p.AllowlistCatalog = allowlists
	if p.Title == "" {
		p.Title = "Profiles"
	}
	p.Nav = "profiles"
	u.render(w, r, status, "profiles", p)
}

func (u *UI) devicesPage(w http.ResponseWriter, r *http.Request) {
	u.renderDevices(w, r, http.StatusOK, page{})
}

// renderDevices loads the device list, the profile choices and the known people, then
// renders the page. Write handlers call it again (with an Error and the values the user
// typed) to re-display the page instead of losing their input on a rejected submission.
func (u *UI) renderDevices(w http.ResponseWriter, r *http.Request, status int, p page) {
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
	users, err := u.st.ListUsers()
	if err != nil {
		u.fail(w, r, err)
		return
	}

	names := make(map[int64]string, len(profiles))
	for _, pf := range profiles {
		names[pf.ID] = pf.Name
	}
	sess := sessionFrom(r)
	admin := auth.IsAdmin(sess.Role)
	rows := make([]deviceRow, 0, len(devices))
	for _, d := range devices {
		selected := d.ProfileID
		if p.EditID == d.ID && p.EditProfileID != 0 {
			selected = p.EditProfileID // keep the profile the user just picked
		}
		rows = append(rows, deviceRow{
			ID:                d.ID,
			Name:              d.Name,
			IP:                d.IP,
			MAC:               d.MAC,
			Profile:           names[d.ProfileID],
			ProfileID:         d.ProfileID,
			SelectedProfileID: selected,
			Owner:             d.Owner,
			CanSetProfile:     admin || (d.Owner != "" && d.Owner == sess.Username),
		})
	}
	people := make([]string, 0, len(users))
	for _, uu := range users {
		people = append(people, uu.Username)
	}

	p.Devices = rows
	p.ProfileOptions = profiles
	p.People = people
	if admin {
		p.Discovered, p.DiscoverError = u.discoveredClients(r.Context(), devices, names)
	}
	if p.Title == "" {
		p.Title = "Devices"
	}
	p.Nav = "devices"
	u.render(w, r, status, "devices", p)
}

// discoverWindow is how far back "seen on your network" looks. A client that has not
// asked for a name in a day is not really recently seen; and because the query-log API
// has no cursor (one page of 1000 rows), QueryLogsNewest keeps the newest rows.
const discoverWindow = 24 * time.Hour

// discoveredClients aggregates the recent query log by client address, newest first,
// with addresses no device owns at the top. Only addresses on our own networks count -
// the same rule the login-time adoption uses. A Technitium hiccup never fails the page:
// the section renders a note instead.
func (u *UI) discoveredClients(ctx context.Context, devices []store.Device, profileNames map[int64]string) ([]discoveredRow, string) {
	if u.tc == nil {
		return nil, ""
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	now := time.Now()
	entries, err := u.tc.QueryLogsNewest(ctx, now.Add(-discoverWindow), now)
	if err != nil {
		log.Printf("webui: discovery: %v", err)
		return nil, "Could not read the query log from Technitium just now."
	}

	deviceByIP := make(map[string]store.Device, len(devices))
	for _, d := range devices {
		deviceByIP[d.IP] = d
	}

	type seen struct {
		last    time.Time
		queries int
	}
	byIP := make(map[string]*seen)
	for _, e := range entries {
		ip := net.ParseIP(e.ClientIP)
		if ip == nil || !netx.IsLAN(ip) {
			continue
		}
		s := byIP[e.ClientIP]
		if s == nil {
			s = &seen{}
			byIP[e.ClientIP] = s
		}
		s.queries++
		if e.Timestamp.After(s.last) {
			s.last = e.Timestamp
		}
	}

	rows := make([]discoveredRow, 0, len(byIP))
	for ip, s := range byIP {
		row := discoveredRow{IP: ip, Seen: seenLabel(s.last, now), Queries: s.queries, last: s.last}
		if d, ok := deviceByIP[ip]; ok {
			row.Known = true
			row.DeviceName = d.Name
			row.Profile = profileNames[d.ProfileID]
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Known != rows[j].Known {
			return !rows[i].Known // unknowns first
		}
		return rows[i].last.After(rows[j].last)
	})
	return rows, ""
}

// seenLabel renders "last seen" as a clock time, adding the weekday when it was not
// today. The sort above compares these strings, so keep the format zero-padded.
func seenLabel(t, now time.Time) string {
	if t.IsZero() {
		return "—"
	}
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

// withError sets the banner message on a page while keeping any echoed form values.
func withError(p page, msg string) page {
	p.Error = msg
	return p
}

// ---------- device writes (admin only) ----------

func (u *UI) deviceCreate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	ip := strings.TrimSpace(r.PostFormValue("ip"))
	mac := strings.TrimSpace(r.PostFormValue("mac"))
	owner := strings.TrimSpace(r.PostFormValue("owner"))
	profileID, _ := strconv.ParseInt(r.PostFormValue("profile_id"), 10, 64)

	echo := page{AddName: name, AddIP: ip, AddMAC: mac, AddOwner: owner, AddProfileID: profileID}
	switch {
	case name == "" || ip == "":
		u.renderDevices(w, r, http.StatusBadRequest, withError(echo, "A device needs a name and an IP address."))
		return
	case net.ParseIP(ip) == nil:
		u.renderDevices(w, r, http.StatusBadRequest, withError(echo, "That is not a valid IP address."))
		return
	}

	// A profile is optional: a device with none follows its owner's default profile.
	group := ""
	if profileID != 0 {
		profile, err := u.st.GetProfile(profileID)
		if errors.Is(err, store.ErrNotFound) {
			u.renderDevices(w, r, http.StatusBadRequest, withError(echo, "That profile does not exist."))
			return
		} else if err != nil {
			u.fail(w, r, err)
			return
		}
		group = profile.TechnitiumGroup
	}

	if _, err := u.st.GetDeviceByIP(ip); err == nil {
		u.renderDevices(w, r, http.StatusConflict, withError(echo, fmt.Sprintf("A device with the address %s already exists.", ip)))
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		u.fail(w, r, err)
		return
	}

	d := &store.Device{Name: name, IP: ip, MAC: mac, Owner: owner, ProfileID: profileID}
	if err := u.st.CreateDevice(d); err != nil {
		u.fail(w, r, err)
		return
	}
	u.syncDevice(r.Context(), d.IP, group)
	http.Redirect(w, r, "/devices", http.StatusSeeOther)
}

func (u *UI) deviceUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderDevices(w, r, http.StatusBadRequest, page{Error: "Unknown device."})
		return
	}
	d, err := u.st.GetDevice(id)
	if errors.Is(err, store.ErrNotFound) {
		u.renderDevices(w, r, http.StatusNotFound, page{Error: "That device no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	ip := strings.TrimSpace(r.PostFormValue("ip"))
	mac := strings.TrimSpace(r.PostFormValue("mac"))
	owner := strings.TrimSpace(r.PostFormValue("owner"))
	profileID, _ := strconv.ParseInt(r.PostFormValue("profile_id"), 10, 64)

	echo := page{EditID: id, EditName: name, EditIP: ip, EditMAC: mac, EditOwner: owner, EditProfileID: profileID}
	switch {
	case name == "" || ip == "":
		u.renderDevices(w, r, http.StatusBadRequest, withError(echo, "A device needs a name and an IP address."))
		return
	case net.ParseIP(ip) == nil:
		u.renderDevices(w, r, http.StatusBadRequest, withError(echo, "That is not a valid IP address."))
		return
	}

	// A profile is optional: a device with none follows its owner's default profile.
	group := ""
	if profileID != 0 {
		profile, err := u.st.GetProfile(profileID)
		if errors.Is(err, store.ErrNotFound) {
			u.renderDevices(w, r, http.StatusBadRequest, withError(echo, "That profile does not exist."))
			return
		} else if err != nil {
			u.fail(w, r, err)
			return
		}
		group = profile.TechnitiumGroup
	}

	if ip != d.IP {
		if other, err := u.st.GetDeviceByIP(ip); err == nil && other.ID != id {
			u.renderDevices(w, r, http.StatusConflict, withError(echo, fmt.Sprintf("Another device already uses the address %s.", ip)))
			return
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			u.fail(w, r, err)
			return
		}
	}

	oldIP := d.IP
	d.Name, d.IP, d.MAC, d.Owner, d.ProfileID = name, ip, mac, owner, profileID
	if err := u.st.UpdateDevice(d); err != nil {
		u.fail(w, r, err)
		return
	}
	if oldIP != ip {
		u.clearDeviceMapping(r.Context(), oldIP)
	}
	u.syncDevice(r.Context(), d.IP, group)
	http.Redirect(w, r, "/devices", http.StatusSeeOther)
}

// deviceProfile is the one-control "change which profile this device uses" action.
func (u *UI) deviceProfile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderDevices(w, r, http.StatusBadRequest, page{Error: "Unknown device."})
		return
	}
	d, err := u.st.GetDevice(id)
	if errors.Is(err, store.ErrNotFound) {
		u.renderDevices(w, r, http.StatusNotFound, page{Error: "That device no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	profileID, _ := strconv.ParseInt(r.PostFormValue("profile_id"), 10, 64)
	group := ""
	if profileID != 0 {
		profile, err := u.st.GetProfile(profileID)
		if errors.Is(err, store.ErrNotFound) {
			u.renderDevices(w, r, http.StatusBadRequest, page{Error: "That profile does not exist."})
			return
		} else if err != nil {
			u.fail(w, r, err)
			return
		}
		group = profile.TechnitiumGroup
	}

	if err := u.st.SetDeviceProfile(id, profileID); err != nil {
		u.fail(w, r, err)
		return
	}
	u.syncDevice(r.Context(), d.IP, group)
	http.Redirect(w, r, "/devices", http.StatusSeeOther)
}

func (u *UI) deviceDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderDevices(w, r, http.StatusBadRequest, page{Error: "Unknown device."})
		return
	}
	d, err := u.st.GetDevice(id)
	if errors.Is(err, store.ErrNotFound) {
		u.renderDevices(w, r, http.StatusNotFound, page{Error: "That device no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	if err := u.st.DeleteDevice(id); err != nil {
		u.fail(w, r, err)
		return
	}
	u.clearDeviceMapping(r.Context(), d.IP)
	http.Redirect(w, r, "/devices", http.StatusSeeOther)
}

// syncDevice points a device's address at its profile's Technitium group and nudges the
// scheduler. An EMPTY group means the device has no profile of its own, so any existing
// mapping is removed and the address falls back to Technitium's default. Both calls are
// best-effort: the store is the source of truth, and a Technitium hiccup must not lose a
// save (the same posture as adoptDevice).
func (u *UI) syncDevice(ctx context.Context, ip, group string) {
	if group == "" {
		u.clearDeviceMapping(ctx, ip)
	} else if err := u.tc.SetDeviceMapping(ctx, ip, group); err != nil {
		log.Printf("webui: device %s saved, but mapping it in Technitium failed: %v", ip, err)
	}
	if err := u.sched.ApplyNow(ctx); err != nil {
		log.Printf("webui: immediate apply after a device change failed: %v", err)
	}
}

func (u *UI) clearDeviceMapping(ctx context.Context, ip string) {
	if err := u.tc.RemoveDeviceMapping(ctx, ip); err != nil {
		log.Printf("webui: clearing the Technitium mapping for %s failed: %v", ip, err)
	}
}

// ---------- profile writes (admin only) ----------

// parseIDs reads a repeated form field (e.g. "blocklist_id") into a de-duplicated id set.
func parseIDs(r *http.Request, field string) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, raw := range r.PostForm[field] {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// parseDomainLines splits a textarea into trimmed, lowercased, de-duplicated domains.
// Blank lines are ignored so pasting a list with trailing newlines just works.
func parseDomainLines(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(s, "\n") {
		d := strings.ToLower(strings.TrimSpace(line))
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// slugify turns a profile name into a Technitium group name: lowercase letters, digits
// and single dashes. The group is fixed at creation (renaming a profile leaves the group
// alone, so existing device mappings keep working).
func slugify(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = "profile"
	}
	return s
}

// uniqueGroup returns base, or base-2/base-3... when that group already exists, so a new
// profile never silently adopts another profile's Advanced Blocking group.
func (u *UI) uniqueGroup(base string) (string, error) {
	profiles, err := u.st.ListProfiles()
	if err != nil {
		return "", err
	}
	taken := make(map[string]bool, len(profiles))
	for _, p := range profiles {
		taken[p.TechnitiumGroup] = true
	}
	if !taken[base] {
		return base, nil
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d", base, i)
		if !taken[candidate] {
			return candidate, nil
		}
	}
}

// applyNow nudges the scheduler after a profile change. Best-effort like syncDevice: the
// store is the source of truth and a Technitium hiccup must not lose a save.
func (u *UI) applyNow(ctx context.Context) {
	if err := u.sched.ApplyNow(ctx); err != nil {
		log.Printf("webui: immediate apply after a profile change failed: %v", err)
	}
}

func (u *UI) profileCreate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	description := strings.TrimSpace(r.PostFormValue("description"))
	unrestricted := r.PostFormValue("is_unrestricted") != ""
	blockIDs := parseIDs(r, "blocklist_id")
	allowIDs := parseIDs(r, "allowlist_id")
	customBlocked := r.PostFormValue("custom_blocked")
	customAllowed := r.PostFormValue("custom_allowed")

	echo := page{
		AddProfileName: name, AddProfileDescription: description,
		AddProfileUnrestricted: unrestricted,
		AddProfileBlocklistIDs: blockIDs, AddProfileAllowlistIDs: allowIDs,
		AddProfileCustomBlocked: customBlocked, AddProfileCustomAllowed: customAllowed,
	}
	if name == "" {
		u.renderProfiles(w, r, http.StatusBadRequest, withError(echo, "A profile needs a name."))
		return
	}
	profiles, err := u.st.ListProfiles()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	for _, p := range profiles {
		if strings.EqualFold(p.Name, name) {
			u.renderProfiles(w, r, http.StatusConflict, withError(echo, fmt.Sprintf("A profile called %q already exists.", name)))
			return
		}
	}
	group, err := u.uniqueGroup(slugify(name))
	if err != nil {
		u.fail(w, r, err)
		return
	}

	p := &store.Profile{
		Name: name, TechnitiumGroup: group, Description: description,
		IsUnrestricted:       unrestricted,
		CustomBlockedDomains: parseDomainLines(customBlocked),
		CustomAllowedDomains: parseDomainLines(customAllowed),
	}
	if err := u.st.CreateProfile(p); err != nil {
		u.fail(w, r, err)
		return
	}
	if err := u.st.SetProfileBlocklists(p.ID, blockIDs); err != nil {
		u.fail(w, r, err)
		return
	}
	if err := u.st.SetProfileAllowlists(p.ID, allowIDs); err != nil {
		u.fail(w, r, err)
		return
	}
	// The person who made it owns it, which is what lets them edit it afterwards
	// without being an administrator.
	ownerID, err := u.sessionUserID(r)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	if ownerID != 0 {
		if err := u.st.AddProfileOwner(p.ID, ownerID); err != nil {
			u.fail(w, r, err)
			return
		}
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

// profileClone copies ANY profile into a new one that belongs to the person who
// asked for it, so "start from that one and change a couple of things" needs no
// administrator. The clone takes its own Technitium group: sharing the original's
// would couple the two profiles' devices to one Advanced Blocking entry.
func (u *UI) profileClone(w http.ResponseWriter, r *http.Request) {
	srcID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderProfiles(w, r, http.StatusBadRequest, page{Error: "Unknown profile."})
		return
	}
	src, err := u.st.GetProfile(srcID)
	if errors.Is(err, store.ErrNotFound) {
		u.renderProfiles(w, r, http.StatusNotFound, page{Error: "That profile no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		name = src.Name + " copy"
	}
	profiles, err := u.st.ListProfiles()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	for _, other := range profiles {
		if strings.EqualFold(other.Name, name) {
			u.renderProfiles(w, r, http.StatusConflict, withError(page{}, fmt.Sprintf("A profile called %q already exists.", name)))
			return
		}
	}
	group, err := u.uniqueGroup(slugify(name))
	if err != nil {
		u.fail(w, r, err)
		return
	}
	ownerID, err := u.sessionUserID(r)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	if _, err := u.st.CloneProfile(srcID, name, group, ownerID); err != nil {
		u.fail(w, r, err)
		return
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

// profileOwners (administrator-only) sets which people a profile belongs to.
// Ownership is what lets someone edit a profile, so handing it out stays with an
// administrator.
func (u *UI) profileOwners(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderProfiles(w, r, http.StatusBadRequest, page{Error: "Unknown profile."})
		return
	}
	if _, err := u.st.GetProfile(id); errors.Is(err, store.ErrNotFound) {
		u.renderProfiles(w, r, http.StatusNotFound, page{Error: "That profile no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	users, err := u.st.ListUsers()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	byName := make(map[string]int64, len(users))
	for _, uu := range users {
		byName[uu.Username] = uu.ID
	}

	var ids []int64
	for _, name := range r.PostForm["owner"] {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		uid, ok := byName[name]
		if !ok {
			u.renderProfiles(w, r, http.StatusBadRequest, withError(page{}, fmt.Sprintf("No such person: %q.", name)))
			return
		}
		ids = append(ids, uid)
	}
	if err := u.st.SetProfileOwners(id, ids); err != nil {
		u.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

// userProfiles sets the profiles a person owns and which of them is their default.
// An administrator may change both; anyone else may only pick their own default
// from the profiles they already own, because ownership is an administrator grant.
func (u *UI) userProfiles(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderUsers(w, r, http.StatusBadRequest, page{Error: "Unknown person."})
		return
	}
	target, err := u.st.GetUser(id)
	if errors.Is(err, store.ErrNotFound) {
		u.renderUsers(w, r, http.StatusNotFound, page{Error: "That person no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	sess := sessionFrom(r)
	admin := auth.IsAdmin(sess.Role)
	if !admin && sess.Username != target.Username {
		u.forbidden(w, r, "Only an administrator can change another person's profiles.")
		return
	}

	defaultID, _ := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("default_profile_id")), 10, 64)

	if !admin {
		if defaultID == 0 {
			u.renderUsers(w, r, http.StatusBadRequest, page{Error: "Pick one of your profiles as the default."})
			return
		}
		owns, err := u.st.UserOwnsProfile(defaultID, id)
		if err != nil {
			u.fail(w, r, err)
			return
		}
		if !owns {
			u.renderUsers(w, r, http.StatusForbidden, page{Error: "You can only default to a profile you own."})
			return
		}
		if err := u.st.SetUserDefaultProfile(id, defaultID); err != nil {
			u.fail(w, r, err)
			return
		}
		http.Redirect(w, r, "/users", http.StatusSeeOther)
		return
	}

	if err := u.st.SetUserProfiles(id, parseIDs(r, "profile_id"), defaultID); err != nil {
		u.renderUsers(w, r, http.StatusBadRequest, page{Error: err.Error()})
		return
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
}

func (u *UI) profileUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderProfiles(w, r, http.StatusBadRequest, page{Error: "Unknown profile."})
		return
	}
	p, err := u.st.GetProfile(id)
	if errors.Is(err, store.ErrNotFound) {
		u.renderProfiles(w, r, http.StatusNotFound, page{Error: "That profile no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	description := strings.TrimSpace(r.PostFormValue("description"))
	unrestricted := r.PostFormValue("is_unrestricted") != ""
	blockIDs := parseIDs(r, "blocklist_id")
	allowIDs := parseIDs(r, "allowlist_id")
	customBlocked := r.PostFormValue("custom_blocked")
	customAllowed := r.PostFormValue("custom_allowed")

	echo := page{
		ProfileEditID: id, ProfileName: name, ProfileDescription: description,
		ProfileUnrestricted: unrestricted,
		ProfileBlocklistIDs: blockIDs, ProfileAllowlistIDs: allowIDs,
		ProfileCustomBlocked: customBlocked, ProfileCustomAllowed: customAllowed,
	}
	if name == "" {
		u.renderProfiles(w, r, http.StatusBadRequest, withError(echo, "A profile needs a name."))
		return
	}
	profiles, err := u.st.ListProfiles()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	for _, other := range profiles {
		if other.ID != id && strings.EqualFold(other.Name, name) {
			u.renderProfiles(w, r, http.StatusConflict, withError(echo, fmt.Sprintf("A profile called %q already exists.", name)))
			return
		}
	}

	// technitium_group is deliberately left untouched: renaming the group would orphan
	// the Advanced Blocking entry and every device mapped to it.
	p.Name = name
	p.Description = description
	p.IsUnrestricted = unrestricted
	p.CustomBlockedDomains = parseDomainLines(customBlocked)
	p.CustomAllowedDomains = parseDomainLines(customAllowed)
	if err := u.st.UpdateProfile(p); err != nil {
		u.fail(w, r, err)
		return
	}
	if err := u.st.SetProfileBlocklists(id, blockIDs); err != nil {
		u.fail(w, r, err)
		return
	}
	if err := u.st.SetProfileAllowlists(id, allowIDs); err != nil {
		u.fail(w, r, err)
		return
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

func (u *UI) profileDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderProfiles(w, r, http.StatusBadRequest, page{Error: "Unknown profile."})
		return
	}
	p, err := u.st.GetProfile(id)
	if errors.Is(err, store.ErrNotFound) {
		u.renderProfiles(w, r, http.StatusNotFound, page{Error: "That profile no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	// Refuse while devices still point at it: deleting would leave them mapped to a group
	// that no longer exists. Move them to another profile first.
	devices, err := u.st.ListDevices()
	if err != nil {
		u.fail(w, r, err)
		return
	}
	for _, d := range devices {
		if d.ProfileID == id {
			u.renderProfiles(w, r, http.StatusConflict, withError(page{},
				fmt.Sprintf("Move %s to another profile before deleting %q.", d.Name, p.Name)))
			return
		}
	}

	if err := u.st.DeleteProfile(id); err != nil {
		u.fail(w, r, err)
		return
	}
	if err := u.tc.RemoveGroup(r.Context(), p.TechnitiumGroup); err != nil {
		log.Printf("webui: profile %q deleted, but removing its Technitium group failed: %v", p.Name, err)
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

// ---------- kill switch and temporary overrides (admin only) ----------

// parseMinutes reads a positive number of minutes from a form, capped at a week so a
// mistyped number cannot pause blocking indefinitely.
func parseMinutes(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 || n > 7*24*60 {
		return 0, false
	}
	return n, true
}

const minutesHint = "Give a number of minutes between 1 and 10080 (one week)."

// killSwitchActivate pauses blocking for every profile for the given number of minutes.
func (u *UI) killSwitchActivate(w http.ResponseWriter, r *http.Request) {
	minutesRaw := strings.TrimSpace(r.PostFormValue("minutes"))
	reason := strings.TrimSpace(r.PostFormValue("reason"))
	echo := page{PauseMinutes: minutesRaw, PauseNote: reason}

	minutes, ok := parseMinutes(minutesRaw)
	if !ok {
		u.renderDashboard(w, r, http.StatusBadRequest, withError(echo, minutesHint))
		return
	}

	endsAt := time.Now().Add(time.Duration(minutes) * time.Minute)
	if err := u.st.SetKillSwitch(true, &endsAt, reason); err != nil {
		u.fail(w, r, err)
		return
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// killSwitchResume turns the kill switch off.
func (u *UI) killSwitchResume(w http.ResponseWriter, r *http.Request) {
	if err := u.st.SetKillSwitch(false, nil, ""); err != nil {
		u.fail(w, r, err)
		return
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// profilePause creates a temporary "pause" override for one profile.
func (u *UI) profilePause(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderProfiles(w, r, http.StatusBadRequest, page{Error: "Unknown profile."})
		return
	}
	if _, err := u.st.GetProfile(id); errors.Is(err, store.ErrNotFound) {
		u.renderProfiles(w, r, http.StatusNotFound, page{Error: "That profile no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	minutes, ok := parseMinutes(r.PostFormValue("minutes"))
	if !ok {
		u.renderProfiles(w, r, http.StatusBadRequest, withError(page{}, minutesHint))
		return
	}

	now := time.Now()
	ov := &store.Override{
		ProfileID: id,
		Kind:      "pause",
		StartsAt:  now,
		EndsAt:    now.Add(time.Duration(minutes) * time.Minute),
		Note:      strings.TrimSpace(r.PostFormValue("note")),
	}
	if err := u.st.CreateOverride(ov); err != nil {
		u.fail(w, r, err)
		return
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

// profileResume cancels whatever override is in force for a profile.
func (u *UI) profileResume(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderProfiles(w, r, http.StatusBadRequest, page{Error: "Unknown profile."})
		return
	}
	ov, err := u.st.GetActiveOverride(id, time.Now())
	if errors.Is(err, store.ErrNotFound) || (err == nil && ov == nil) {
		u.renderProfiles(w, r, http.StatusConflict, withError(page{}, "That profile is not paused right now."))
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}
	if err := u.st.CancelOverride(ov.ID); err != nil {
		u.fail(w, r, err)
		return
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

// ---------- schedule editor (admin only) ----------

// scheduleRow is one editable day + window line. A row with no times is ignored on save,
// and Day == -1 marks a row the user has not filled in yet.
type scheduleRow struct {
	Day   int
	Start string
	End   string
}

// blankScheduleRows is how many empty lines the editor appends so a profile with no
// windows (or an extra window) can be filled in without JavaScript.
const blankScheduleRows = 2

func (u *UI) schedulePage(w http.ResponseWriter, r *http.Request) {
	u.renderSchedule(w, r, http.StatusOK, page{})
}

// renderSchedule loads the profile and its windows (or the rows the user just submitted,
// on a rejected save) and renders the weekly editor.
func (u *UI) renderSchedule(w http.ResponseWriter, r *http.Request, status int, p page) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderProfiles(w, r, http.StatusBadRequest, page{Error: "Unknown profile."})
		return
	}
	prof, err := u.st.GetProfile(id)
	if errors.Is(err, store.ErrNotFound) {
		u.renderProfiles(w, r, http.StatusNotFound, page{Error: "That profile no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	rows := p.ScheduleRows
	if rows == nil {
		windows, err := u.st.ListScheduleWindows(id)
		if err != nil {
			u.fail(w, r, err)
			return
		}
		for _, w := range windows {
			rows = append(rows, scheduleRow{Day: w.DayOfWeek, Start: w.StartTime, End: w.EndTime})
		}
		for i := 0; i < blankScheduleRows; i++ {
			rows = append(rows, scheduleRow{Day: -1})
		}
	}

	p.ScheduleProfileID = prof.ID
	p.ScheduleProfileName = prof.Name
	p.ScheduleRows = rows

	// The editor is for the profile's owners (and administrators); everyone else
	// signed in sees the windows but no write controls.
	mayEdit, err := u.mayEditProfile(r, id)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	p.CanEditProfile = mayEdit
	if !mayEdit && p.Error == "" {
		p.Error = "Only a profile's owners or an administrator can change this schedule."
	}
	if p.Title == "" {
		p.Title = "Schedule · " + prof.Name
	}
	p.Nav = "profiles"
	u.render(w, r, status, "schedule", p)
}

// profileScheduleSave replaces every window for a profile from the grid. Rows with both
// times blank are dropped, so saving an empty grid means "blocked always".
func (u *UI) profileScheduleSave(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderProfiles(w, r, http.StatusBadRequest, page{Error: "Unknown profile."})
		return
	}
	if _, err := u.st.GetProfile(id); errors.Is(err, store.ErrNotFound) {
		u.renderProfiles(w, r, http.StatusNotFound, page{Error: "That profile no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	days := r.PostForm["schedule_day"]
	starts := r.PostForm["schedule_start"]
	ends := r.PostForm["schedule_end"]

	echo := make([]scheduleRow, 0, len(days))
	var windows []store.ScheduleWindow
	for i := range days {
		start := strings.TrimSpace(nth(starts, i))
		end := strings.TrimSpace(nth(ends, i))
		day := strings.TrimSpace(nth(days, i))
		row := scheduleRow{Day: -1, Start: start, End: end}
		if day != "" {
			if d, err := strconv.Atoi(day); err == nil {
				row.Day = d
			}
		}
		echo = append(echo, row)

		if start == "" && end == "" {
			continue // an untouched line
		}
		if row.Day < 0 || start == "" || end == "" {
			u.renderSchedule(w, r, http.StatusBadRequest, withError(page{ScheduleRows: echo},
				"Each window needs a day, a start time and an end time."))
			return
		}
		if !hhmmValue(start) || !hhmmValue(end) {
			u.renderSchedule(w, r, http.StatusBadRequest, withError(page{ScheduleRows: echo},
				"Times must look like 06:00 (HH:MM)."))
			return
		}
		if start == end {
			u.renderSchedule(w, r, http.StatusBadRequest, withError(page{ScheduleRows: echo},
				"A window needs two different times - leave the line empty to drop it."))
			return
		}
		windows = append(windows, store.ScheduleWindow{ProfileID: id, DayOfWeek: row.Day, StartTime: start, EndTime: end})
	}

	if err := u.st.ReplaceScheduleWindows(id, windows); err != nil {
		u.fail(w, r, err)
		return
	}
	u.applyNow(r.Context())
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

// nth returns field[i] or "" when the form omitted it (a partially submitted grid).
func nth(field []string, i int) string {
	if i < len(field) {
		return field[i]
	}
	return ""
}

// hhmmValue reports whether s is a plain "HH:MM" in 00:00-23:59.
func hhmmValue(s string) bool {
	if len(s) != 5 || s[2] != ':' {
		return false
	}
	h, err1 := strconv.Atoi(s[0:2])
	m, err2 := strconv.Atoi(s[3:5])
	return err1 == nil && err2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59
}

func (u *UI) usersPage(w http.ResponseWriter, r *http.Request) {
	u.renderUsers(w, r, http.StatusOK, page{})
}

// renderUsers loads the people, their profiles and their seen-from addresses, then
// renders the page. The role write handler calls it again (with an Error) on a rejected
// submission so the page stays consistent instead of losing the action silently.
func (u *UI) renderUsers(w http.ResponseWriter, r *http.Request, status int, p page) {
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
	sess := sessionFrom(r)
	admin := auth.IsAdmin(sess.Role)
	for _, uu := range users {
		row := userRow{
			ID: uu.ID, Username: uu.Username, Role: uu.Role,
			DeviceCount:     deviceCount[uu.Username],
			CanSetOwnership: admin,
		}
		owned, err := u.st.ListUserProfiles(uu.ID)
		if err != nil {
			u.fail(w, r, err)
			return
		}
		// Nothing to choose from until they own something, so no picker.
		row.CanSetDefault = (admin || sess.Username == uu.Username) && len(owned) > 0
		for _, o := range owned {
			if o.IsDefault {
				row.DefaultProfile = o.Profile.Name
				row.DefaultProfileID = o.Profile.ID
			}
			row.OwnedProfiles = append(row.OwnedProfiles, ownedProfileRow{
				ID: o.Profile.ID, Name: o.Profile.Name, IsDefault: o.IsDefault,
			})
			row.OwnedIDs = append(row.OwnedIDs, o.Profile.ID)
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
	p.Users = rows
	p.ProfileOptions = profiles
	if p.Title == "" {
		p.Title = "People"
	}
	p.Nav = "users"
	u.render(w, r, status, "users", p)
}

// userRole is the admin-only "set this person's role" action. Only the two known roles
// are accepted; the store re-validates before writing. A role change lands on the
// person's NEXT sign-in, because the role is copied into their session at login.
func (u *UI) userRole(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		u.renderUsers(w, r, http.StatusBadRequest, page{Error: "Unknown person."})
		return
	}
	if _, err := u.st.GetUser(id); errors.Is(err, store.ErrNotFound) {
		u.renderUsers(w, r, http.StatusNotFound, page{Error: "That person no longer exists."})
		return
	} else if err != nil {
		u.fail(w, r, err)
		return
	}

	role := strings.TrimSpace(r.PostFormValue("role"))
	if role != store.RoleAdmin && role != store.RoleUser {
		u.renderUsers(w, r, http.StatusBadRequest, page{Error: "Pick either 'user' or 'admin'."})
		return
	}
	if err := u.st.SetUserRole(id, role); err != nil {
		u.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/users", http.StatusSeeOther)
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

	// OIDCEnabled shows the single-sign-on button on the login page.
	OIDCEnabled bool

	Username string // echoed back on a failed login

	Kill   *store.KillSwitch
	Alerts []store.AlertedEvent

	// KillEnds is the kill switch's expiry as a wall-clock "15:04" string, and
	// PauseMinutes/PauseNote echo a rejected kill-switch form.
	KillEnds     string
	PauseMinutes string
	PauseNote    string

	Profiles     []profileRow
	Devices      []deviceRow
	Users        []userRow
	DeviceCount  int
	UserCount    int
	BlockedCount int

	// Discovered is the "seen on your network" list: clients in the recent query log,
	// unknown ones first so they can be adopted. DiscoverError carries a note when the
	// log could not be read (the rest of the page still renders).
	Discovered    []discoveredRow
	DiscoverError string

	// CSRF is the per-session form token; CanEdit hides the write controls from
	// non-admins. Both are filled in by render() for every page.
	CSRF    string
	CanEdit bool

	// CanEditProfile is the per-profile variant used by pages that are about ONE
	// profile (the schedule editor), where the gate is ownership rather than the
	// admin role.
	CanEditProfile bool

	// ProfileOptions and People populate the device form's select and owner datalist.
	ProfileOptions []store.Profile
	People         []string

	// BlocklistCatalog and AllowlistCatalog are the named lists a profile can tick.
	BlocklistCatalog []store.BlocklistEntry
	AllowlistCatalog []store.AllowlistEntry

	// Values echoed back into the profile forms after a rejected submission; ProfileEditID
	// names the profile whose edit form should reopen.
	ProfileEditID           int64
	ProfileName             string
	ProfileDescription      string
	ProfileUnrestricted     bool
	ProfileBlocklistIDs     []int64
	ProfileAllowlistIDs     []int64
	ProfileCustomBlocked    string
	ProfileCustomAllowed    string
	AddProfileName          string
	AddProfileDescription   string
	AddProfileUnrestricted  bool
	AddProfileBlocklistIDs  []int64
	AddProfileAllowlistIDs  []int64
	AddProfileCustomBlocked string
	AddProfileCustomAllowed string

	// Schedule editor: the profile being edited and one row per day/window line.
	ScheduleProfileID   int64
	ScheduleProfileName string
	ScheduleRows        []scheduleRow

	// Values echoed back into the "add device" form after a rejected submission.
	AddName      string
	AddIP        string
	AddMAC       string
	AddOwner     string
	AddProfileID int64

	// Values echoed back into a row's edit form; EditID names the row to reopen.
	EditID        int64
	EditName      string
	EditIP        string
	EditMAC       string
	EditOwner     string
	EditProfileID int64
}

type profileRow struct {
	ID             int64
	Name           string
	Description    string
	IsUnrestricted bool
	Blocking       bool
	Blocklists     []string
	Allowlists     []string
	BlocklistIDs   []int64
	AllowlistIDs   []int64
	CustomBlocked  []string
	CustomAllowed  []string
	Schedule       string
	DeviceCount    int

	// Owners are the people this profile belongs to; CanEdit is set when the
	// signed-in person may change it (an owner, or an administrator). Cloning is
	// open to anyone, so CanClone is always set.
	Owners   []string
	CanEdit  bool
	CanClone bool

	// ActiveOverride is set when a temporary override ("pause for an hour") is in
	// force; OverrideID names it so the page can offer "Resume now".
	ActiveOverride string
	OverrideID     int64
}

type deviceRow struct {
	ID                int64
	Name              string
	IP                string
	MAC               string
	Profile           string
	ProfileID         int64
	SelectedProfileID int64
	Owner             string

	// CanSetProfile is set when the signed-in person may point this device at a
	// profile: its owner, or an administrator.
	CanSetProfile bool
}

// discoveredRow is one client address seen in the query log. Known is set when a device
// already owns the address; the template only offers "Adopt" for the rest.
type discoveredRow struct {
	IP         string
	Seen       string
	Queries    int
	Known      bool
	DeviceName string
	Profile    string

	last time.Time // sort key only; the template shows Seen
}

type userRow struct {
	ID          int64
	Username    string
	Role        string
	DeviceCount int
	SourceIPs   []sourceIPRow

	// OwnedProfiles is what this person owns, with the default flagged;
	// DefaultProfile (and its id) is the one their newly adopted devices start on.
	OwnedProfiles    []ownedProfileRow
	OwnedIDs         []int64
	DefaultProfile   string
	DefaultProfileID int64

	// CanSetOwnership is the administrator-only "which profiles does this person
	// own" editor; CanSetDefault lets the person themselves pick their default.
	CanSetOwnership bool
	CanSetDefault   bool
}

type ownedProfileRow struct {
	ID        int64
	Name      string
	IsDefault bool
}

type sourceIPRow struct {
	IP       string
	LastSeen time.Time
}

func (u *UI) profileRows(r *http.Request, now time.Time) ([]profileRow, int, error) {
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

	// Which profiles the signed-in person may change: all of them for an admin,
	// otherwise exactly the ones they own.
	sess := sessionFrom(r)
	admin := auth.IsAdmin(sess.Role)
	owned := map[int64]bool{}
	if !admin {
		uid, err := u.sessionUserID(r)
		if err != nil {
			return nil, 0, err
		}
		if uid != 0 {
			ids, err := u.st.OwnedProfileIDs(uid)
			if err != nil {
				return nil, 0, err
			}
			for _, id := range ids {
				owned[id] = true
			}
		}
	}

	rows := make([]profileRow, 0, len(profiles))
	blocking := 0
	for _, p := range profiles {
		blockingNow, ov, err := u.sched.ComputeProfileState(p, now)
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
			ID:             p.ID,
			Name:           p.Name,
			Description:    p.Description,
			IsUnrestricted: p.IsUnrestricted,
			Blocking:       blockingNow,
			CustomBlocked:  p.CustomBlockedDomains,
			CustomAllowed:  p.CustomAllowedDomains,
			Schedule:       scheduleSummary(windows),
			DeviceCount:    deviceCount[p.ID],
			Owners:         p.Owners,
			CanEdit:        admin || owned[p.ID],
			CanClone:       true, // anyone may clone any profile into their own
		}
		if ov != nil {
			row.OverrideID = ov.ID
			row.ActiveOverride = "paused until " + ov.EndsAt.Local().Format("15:04")
		}
		for _, e := range bl {
			row.Blocklists = append(row.Blocklists, e.Key)
			row.BlocklistIDs = append(row.BlocklistIDs, e.ID)
		}
		for _, e := range al {
			row.Allowlists = append(row.Allowlists, e.Key)
			row.AllowlistIDs = append(row.AllowlistIDs, e.ID)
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
		window := k.start + "-" + k.end
		if k.start > k.end {
			window += "+1" // wraps midnight into the next day
		}
		parts = append(parts, strings.Join(names, ",")+" "+window)
	}
	return strings.Join(parts, "; ")
}
