package webui

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/oidc"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

const testClientID = "kidns-test"

// fakeIDP is a minimal OpenID Provider: discovery, JWKS and a token endpoint
// that hands back an RS256-signed ID token. It lets the whole authorization-code
// flow be exercised - real discovery, real signature verification, real claim
// mapping - without a live Keycloak.
type fakeIDP struct {
	*httptest.Server
	key      *rsa.PrivateKey
	kid      string
	clientID string

	sub      string
	username string
	groups   []string
	idToken  string
}

func newFakeIDP(t *testing.T, clientID string) *fakeIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating key: %v", err)
	}
	f := &fakeIDP{
		key:      key,
		kid:      "test-key",
		clientID: clientID,
		sub:      "subject-1",
		username: "lea",
		groups:   []string{"kidns-admin"},
	}

	mux := http.NewServeMux()
	f.Server = httptest.NewServer(mux)

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                f.Server.URL,
			"authorization_endpoint":                f.Server.URL + "/auth",
			"token_endpoint":                        f.Server.URL + "/token",
			"jwks_uri":                              f.Server.URL + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"kid": f.kid,
				"use": "sig",
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(f.key.PublicKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(f.key.PublicKey.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "test-access-token",
			"token_type":   "Bearer",
			"expires_in":   3600,
			"id_token":     f.idToken,
		})
	})

	f.idToken = f.signIDToken(t)
	t.Cleanup(f.Server.Close)
	return f
}

func (f *fakeIDP) signIDToken(t *testing.T) string {
	t.Helper()
	now := time.Now()
	header, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": f.kid, "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss":                f.Server.URL,
		"sub":                f.sub,
		"aud":                f.clientID,
		"exp":                now.Add(time.Hour).Unix(),
		"iat":                now.Unix(),
		"preferred_username": f.username,
		"email":              f.username + "@example.test",
		"groups":             f.groups,
	})
	signing := b64(header) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("signing id token: %v", err)
	}
	return signing + "." + b64(sig)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// newOIDCUI builds a UI wired to the fake provider, with a `kids` profile so the
// first-login default profile has something to point at.
func newOIDCUI(t *testing.T, idp *fakeIDP) (*UI, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kidns.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	if err := st.CreateProfile(&store.Profile{Name: "kids", TechnitiumGroup: "kids"}); err != nil {
		t.Fatalf("seed profile: %v", err)
	}

	provider, err := oidc.New(context.Background(), oidc.Config{
		Issuer:       idp.Server.URL,
		ClientID:     testClientID,
		ClientSecret: "secret",
		RedirectURL:  "http://kidns.test/auth/callback",
		AdminGroup:   "kidns-admin",
	})
	if err != nil {
		t.Fatalf("building oidc provider: %v", err)
	}

	tc := technitium.NewClient("http://tech.test:5380", "token", "app", "cls")
	ui, err := New(Options{
		Store:          st,
		Technitium:     tc,
		Scheduler:      scheduler.New(st, tc, time.Minute),
		PasswordHash:   auth.HashPassword("unused"),
		Sessions:       auth.NewSessionStore(),
		OIDC:           provider,
		DefaultRole:    store.RoleUser,
		DefaultProfile: "kids",
	})
	if err != nil {
		t.Fatalf("new ui: %v", err)
	}
	return ui, st
}

// TestOIDCLoginFlow drives the whole flow: start, state cookie, callback,
// signature-verified ID token, claim mapping, provisioning and session.
func TestOIDCLoginFlow(t *testing.T) {
	idp := newFakeIDP(t, testClientID)
	ui, st := newOIDCUI(t, idp)

	// The login page offers SSO when a provider is configured.
	if body := do(ui, httptest.NewRequest(http.MethodGet, "/login", nil)).Body.String(); !strings.Contains(body, "/auth/login") {
		t.Fatal("login page does not offer single sign-on")
	}

	// Starting the flow redirects to the provider and sets the state cookie.
	rec := do(ui, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("start: code = %d, want 303", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || !strings.Contains(loc.Path, "/auth") {
		t.Fatalf("start: not redirected to the authorization endpoint")
	}
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatal("start: no state parameter")
	}
	var stateCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == oidcStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("start: no state cookie")
	}

	// A wrong state must be refused.
	bad := httptest.NewRequest(http.MethodGet, "/auth/callback?code=x&state=not-the-state", nil)
	bad.AddCookie(stateCookie)
	if rec := do(ui, bad); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad state: code = %d, want 401", rec.Code)
	}

	// The real callback.
	cb := httptest.NewRequest(http.MethodGet, "/auth/callback?code=good-code&state="+url.QueryEscape(state), nil)
	cb.AddCookie(stateCookie)
	rec = do(ui, cb)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("callback: code = %d, want 303", rec.Code)
	}
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			session = c
		}
	}
	if session == nil || session.Value == "" {
		t.Fatal("callback did not establish a session")
	}

	// The person was provisioned from the IdP, made an admin by group, and given
	// the configured default profile.
	user, err := st.GetUserByUsername("lea")
	if err != nil {
		t.Fatalf("user was not provisioned: %v", err)
	}
	if user.Role != store.RoleAdmin {
		t.Fatalf("role = %q, want admin (group kidns-admin)", user.Role)
	}
	if user.OIDCSubject != idp.sub {
		t.Fatalf("subject = %q, want %q", user.OIDCSubject, idp.sub)
	}
	if user.ProfileID == nil {
		t.Fatal("provisioned user has no default profile")
	}

	// The session works.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(session)
	rec = do(ui, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated page: code = %d, want 200", rec.Code)
	}

	// Signing in again reuses the same row rather than creating a second person.
	rec = do(ui, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	state2 := ""
	for _, c := range rec.Result().Cookies() {
		if c.Name == oidcStateCookieName {
			state2 = c.Value
		}
	}
	cb2 := httptest.NewRequest(http.MethodGet, "/auth/callback?code=good-code&state="+url.QueryEscape(state2), nil)
	cb2.AddCookie(&http.Cookie{Name: oidcStateCookieName, Value: state2})
	if rec := do(ui, cb2); rec.Code != http.StatusSeeOther {
		t.Fatalf("second callback: code = %d, want 303", rec.Code)
	}
	users, err := st.ListUsers()
	if err != nil {
		t.Fatalf("listing users: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("user count = %d, want 1 (no duplicate on re-login)", len(users))
	}
}

// TestOIDCDefaultRoleAppliedWithoutAdminGroup: a person who is NOT in the admin
// group is provisioned with the configured default role (and default profile).
func TestOIDCDefaultRoleAppliedWithoutAdminGroup(t *testing.T) {
	idp := newFakeIDP(t, testClientID)
	idp.groups = nil // no admin group membership
	idp.idToken = idp.signIDToken(t)
	ui, st := newOIDCUI(t, idp)

	rec := do(ui, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	state := ""
	for _, c := range rec.Result().Cookies() {
		if c.Name == oidcStateCookieName {
			state = c.Value
		}
	}
	cb := httptest.NewRequest(http.MethodGet, "/auth/callback?code=good-code&state="+url.QueryEscape(state), nil)
	cb.AddCookie(&http.Cookie{Name: oidcStateCookieName, Value: state})
	if rec := do(ui, cb); rec.Code != http.StatusSeeOther {
		t.Fatalf("callback: code = %d, want 303", rec.Code)
	}

	user, err := st.GetUserByUsername("lea")
	if err != nil {
		t.Fatalf("user was not provisioned: %v", err)
	}
	if user.Role != store.RoleUser {
		t.Fatalf("role = %q, want %q (the configured default)", user.Role, store.RoleUser)
	}
	if user.ProfileID == nil {
		t.Fatal("provisioned user has no default profile")
	}
}

// TestOIDCRefusesRebindingAnExistingName guards the account-takeover case: a name
// already linked to a different subject must not be silently rebound.
func TestOIDCRefusesRebindingAnExistingName(t *testing.T) {
	idp := newFakeIDP(t, testClientID)
	ui, st := newOIDCUI(t, idp)

	if err := st.CreateUser(&store.User{Username: "lea", Role: store.RoleUser, OIDCSubject: "someone-else"}); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	rec := do(ui, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	state := ""
	for _, c := range rec.Result().Cookies() {
		if c.Name == oidcStateCookieName {
			state = c.Value
		}
	}
	cb := httptest.NewRequest(http.MethodGet, "/auth/callback?code=good-code&state="+url.QueryEscape(state), nil)
	cb.AddCookie(&http.Cookie{Name: oidcStateCookieName, Value: state})
	if rec := do(ui, cb); rec.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401 (rebinding must be refused)", rec.Code)
	}
}
