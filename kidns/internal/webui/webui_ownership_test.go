package webui

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

// These tests cover the profile-ownership model and the login-time device
// assignment it feeds: who may change what, and what happens to a device when
// someone signs in from it.

// loginFrom signs in with an explicit source address, which is what decides the
// address a device gets adopted at.
func loginFrom(t *testing.T, ui *UI, username, password, addr string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"password": {password}}
	if username != "" {
		form.Set("username", username)
	}
	req := postForm("/login", form)
	req.RemoteAddr = at(addr)
	return do(ui, req)
}

// ---------- login-time device assignment ----------

// TestLoginAdoptsADeviceNamedAfterTheAddress: a sign-in from an address nobody
// owns creates a device AT that address, owned by the person, on their default
// profile - and it is named after the address, which is the key everything else
// is matched on.
func TestLoginAdoptsADeviceNamedAfterTheAddress(t *testing.T) {
	f := newFixture(t)
	if rec := loginFrom(t, f.ui, "lea", leaPassword, loginAddr); rec.Code != http.StatusSeeOther {
		t.Fatalf("login: code=%d, want 303", rec.Code)
	}

	dev, err := f.st.GetDeviceByIP(loginAddr)
	if err != nil {
		t.Fatalf("device was not adopted: %v", err)
	}
	if dev.Name != loginAddr {
		t.Fatalf("adopted device name = %q, want the address %q", dev.Name, loginAddr)
	}
	if dev.Owner != "lea" {
		t.Fatalf("adopted device owner = %q, want lea", dev.Owner)
	}
	if dev.ProfileID != f.p.ID {
		t.Fatalf("adopted device profile = %d, want lea's default %d", dev.ProfileID, f.p.ID)
	}

	// Signing in again must not duplicate it.
	loginFrom(t, f.ui, "lea", leaPassword, loginAddr)
	if got := deviceCount(t, f.st); got != 2 { // the seeded iPad + the adopted one
		t.Fatalf("device count = %d, want 2", got)
	}
}

// TestLoginClaimsAnUnownedDevice: a device that exists but belongs to nobody (a
// hand-added or discovered one) is CLAIMED by the person who signs in from it,
// without disturbing the profile it was configured with.
func TestLoginClaimsAnUnownedDevice(t *testing.T) {
	f := newFixture(t)
	addr := net.IPv4(10, 20, 30, 70).String()
	if err := f.st.CreateDevice(&store.Device{Name: "spare laptop", IP: addr, ProfileID: f.p.ID}); err != nil {
		t.Fatalf("seed unowned device: %v", err)
	}

	loginFrom(t, f.ui, "sam", samPassword, addr)

	dev, err := f.st.GetDeviceByIP(addr)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if dev.Owner != "sam" {
		t.Fatalf("owner = %q, want sam (the device should have been claimed)", dev.Owner)
	}
	if dev.Name != "spare laptop" || dev.ProfileID != f.p.ID {
		t.Fatalf("claiming changed the device: %+v", dev)
	}
	if got := deviceCount(t, f.st); got != 2 {
		t.Fatalf("device count = %d, want 2 (no new device)", got)
	}
}

// TestLoginLeavesAnotherPersonsDeviceAlone: a device deliberately assigned to
// someone else is never taken away by a login.
func TestLoginLeavesAnotherPersonsDeviceAlone(t *testing.T) {
	f := newFixture(t)
	addr := net.IPv4(10, 20, 30, 71).String()
	if err := f.st.CreateDevice(&store.Device{Name: "sam's phone", IP: addr, Owner: "sam", ProfileID: f.p.ID}); err != nil {
		t.Fatalf("seed device: %v", err)
	}

	loginFrom(t, f.ui, "lea", leaPassword, addr)

	dev, err := f.st.GetDeviceByIP(addr)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if dev.Owner != "sam" {
		t.Fatalf("owner = %q, want sam unchanged", dev.Owner)
	}
	if got := deviceCount(t, f.st); got != 2 {
		t.Fatalf("device count = %d, want 2", got)
	}
}

// TestLoginAdoptsWithoutAProfile: a person with no profile of their own still
// gets their device assigned to them; the device simply has no profile until one
// is set (or the service default supplies it).
func TestLoginAdoptsWithoutAProfile(t *testing.T) {
	f := newFixture(t)
	addr := net.IPv4(10, 20, 30, 72).String()

	loginFrom(t, f.ui, "sam", samPassword, addr)

	dev, err := f.st.GetDeviceByIP(addr)
	if err != nil {
		t.Fatalf("device was not adopted: %v", err)
	}
	if dev.Owner != "sam" {
		t.Fatalf("owner = %q, want sam", dev.Owner)
	}
	if dev.ProfileID != 0 {
		t.Fatalf("profile = %d, want none", dev.ProfileID)
	}
}

// TestLoginFallsBackToTheServiceDefaultProfile: with no profile of their own, the
// person's adopted device starts on the service-wide default profile.
func TestLoginFallsBackToTheServiceDefaultProfile(t *testing.T) {
	f := newFixtureWith(t, func(o *Options) { o.DefaultProfile = "kids" })
	addr := net.IPv4(10, 20, 30, 73).String()

	loginFrom(t, f.ui, "sam", samPassword, addr)

	dev, err := f.st.GetDeviceByIP(addr)
	if err != nil {
		t.Fatalf("device was not adopted: %v", err)
	}
	if dev.ProfileID != f.p.ID {
		t.Fatalf("profile = %d, want the service default %d", dev.ProfileID, f.p.ID)
	}
}

// TestTrustedProxyAddressIsUsed: behind Traefik every request arrives from the
// proxy, so with the proxy trusted the device must be adopted at the REAL client
// address from X-Forwarded-For - not at the proxy's.
func TestTrustedProxyAddressIsUsed(t *testing.T) {
	proxyAddr := net.IPv4(10, 20, 30, 80).String()
	clientAddr := net.IPv4(10, 20, 30, 81).String()
	f := newFixtureWith(t, func(o *Options) { o.TrustedProxies = []string{proxyAddr} })

	req := postForm("/login", url.Values{"username": {"lea"}, "password": {leaPassword}})
	req.RemoteAddr = at(proxyAddr)
	req.Header.Set("X-Forwarded-For", clientAddr)
	if rec := do(f.ui, req); rec.Code != http.StatusSeeOther {
		t.Fatalf("login: code=%d, want 303", rec.Code)
	}

	if _, err := f.st.GetDeviceByIP(clientAddr); err != nil {
		t.Fatalf("no device at the client address: %v", err)
	}
	if _, err := f.st.GetDeviceByIP(proxyAddr); err == nil {
		t.Fatal("a device was adopted at the PROXY's address")
	}
}

// TestForwardedForIgnoredFromAnUntrustedPeer: the header is only believed from a
// configured proxy. The port is reachable directly over the tailnet, so believing
// it from anyone would let a client claim someone else's address.
func TestForwardedForIgnoredFromAnUntrustedPeer(t *testing.T) {
	spoofed := net.IPv4(10, 20, 30, 82).String()
	realPeer := net.IPv4(10, 20, 30, 83).String()
	f := newFixture(t) // no trusted proxies

	req := postForm("/login", url.Values{"username": {"lea"}, "password": {leaPassword}})
	req.RemoteAddr = at(realPeer)
	req.Header.Set("X-Forwarded-For", spoofed)
	do(f.ui, req)

	if _, err := f.st.GetDeviceByIP(realPeer); err != nil {
		t.Fatalf("no device at the real peer address: %v", err)
	}
	if _, err := f.st.GetDeviceByIP(spoofed); err == nil {
		t.Fatal("a spoofed X-Forwarded-For address was believed")
	}
}

// TestBestForwardedForHopWins: a client that sends its own X-Forwarded-For must
// not be able to displace the hop our proxy appended (which is right-most).
func TestBestForwardedForHopWins(t *testing.T) {
	proxyAddr := net.IPv4(10, 20, 30, 84).String()
	realClient := net.IPv4(10, 20, 30, 85).String()
	spoofed := net.IPv4(10, 20, 30, 86).String()
	f := newFixtureWith(t, func(o *Options) { o.TrustedProxies = []string{proxyAddr} })

	req := postForm("/login", url.Values{"username": {"lea"}, "password": {leaPassword}})
	req.RemoteAddr = at(proxyAddr)
	req.Header.Set("X-Forwarded-For", spoofed+", "+realClient)
	do(f.ui, req)

	if _, err := f.st.GetDeviceByIP(realClient); err != nil {
		t.Fatalf("no device at the address our proxy appended: %v", err)
	}
	if _, err := f.st.GetDeviceByIP(spoofed); err == nil {
		t.Fatal("the spoofed left-most hop was believed")
	}
}

// ---------- profile ownership ----------

// TestCloneCopiesAProfileAndMakesItYours: any signed-in person may clone any
// profile; the clone is theirs, gets its own Technitium group, and copies the
// rules and schedule.
func TestCloneCopiesAProfileAndMakesItYours(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := samLogin(t, f) // sam owns nothing, but may clone

	rec := postAs(f.ui, "/profiles/"+strconv.FormatInt(f.p.ID, 10)+"/clone",
		url.Values{"csrf": {csrf}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/profiles" {
		t.Fatalf("clone: code=%d location=%q, want 303 /profiles", rec.Code, rec.Header().Get("Location"))
	}

	clone := profileNamed(t, f.st, "kids copy")
	if clone.TechnitiumGroup == f.p.TechnitiumGroup {
		t.Fatalf("the clone shares the original's Technitium group %q", clone.TechnitiumGroup)
	}
	if clone.TechnitiumGroup != "kids-copy" {
		t.Fatalf("clone group = %q, want kids-copy (slugged from its own name)", clone.TechnitiumGroup)
	}
	if len(clone.CustomAllowedDomains) != 1 || clone.CustomAllowedDomains[0] != "minecraft.net" {
		t.Fatalf("clone custom allowed = %v, want the original's", clone.CustomAllowedDomains)
	}
	if windows, _ := f.st.ListScheduleWindows(clone.ID); len(windows) != 3 {
		t.Fatalf("clone has %d schedule windows, want 3", len(windows))
	}
	if owns, _ := f.st.UserOwnsProfile(clone.ID, f.sam.ID); !owns {
		t.Fatal("the clone should belong to the person who cloned it")
	}
	if owns, _ := f.st.UserOwnsProfile(clone.ID, f.lea.ID); owns {
		t.Fatal("the clone must not belong to the original's owner")
	}
}

// TestCloneTakesANameAndRejectsDuplicates.
func TestCloneTakesANameAndRejectsDuplicates(t *testing.T) {
	f := newFixture(t)
	cookie, csrf := samLogin(t, f)
	path := "/profiles/" + strconv.FormatInt(f.p.ID, 10) + "/clone"

	rec := postAs(f.ui, path, url.Values{"csrf": {csrf}, "name": {"Sam's strict"}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("named clone: code=%d, want 303", rec.Code)
	}
	profileNamed(t, f.st, "Sam's strict")

	// A name that already exists (case-insensitively) is refused.
	rec = postAs(f.ui, path, url.Values{"csrf": {csrf}, "name": {"sam's STRICT"}}, cookie)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate clone: code=%d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatal("expected a duplicate-name banner")
	}
}

// TestAdminGrantsProfileOwnership: ownership is an administrator's grant; the
// owner of a profile may not hand it out.
func TestAdminGrantsProfileOwnership(t *testing.T) {
	f := newFixture(t)
	orphan := &store.Profile{Name: "orphan", TechnitiumGroup: "orphan"}
	if err := f.st.CreateProfile(orphan); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	path := "/profiles/" + strconv.FormatInt(orphan.ID, 10) + "/owners"

	// The profile's own (non-existent) owners' side: a plain user cannot grant.
	samCookie, samCSRF := samLogin(t, f)
	if rec := postAs(f.ui, path, url.Values{"csrf": {samCSRF}, "owner": {"sam"}}, samCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin grant: code=%d, want 403", rec.Code)
	}
	if owns, _ := f.st.UserOwnsProfile(orphan.ID, f.sam.ID); owns {
		t.Fatal("a plain user granted themselves a profile")
	}

	// An administrator can, for several people at once.
	adminCookie, adminCSRF := adminLogin(t, f)
	rec := postAs(f.ui, path, url.Values{"csrf": {adminCSRF}, "owner": {"sam", "lea"}}, adminCookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("admin grant: code=%d, want 303", rec.Code)
	}
	for _, u := range []*store.User{f.sam, f.lea} {
		if owns, _ := f.st.UserOwnsProfile(orphan.ID, u.ID); !owns {
			t.Fatalf("%s should own the profile now", u.Username)
		}
	}

	// An unknown name is refused rather than silently dropped.
	rec = postAs(f.ui, path, url.Values{"csrf": {adminCSRF}, "owner": {"nobody"}}, adminCookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown owner: code=%d, want 400", rec.Code)
	}
}

// TestPersonPicksTheirOwnDefaultProfile: a person may choose which of their own
// profiles new devices start on, but not one they do not own.
func TestPersonPicksTheirOwnDefaultProfile(t *testing.T) {
	f := newFixture(t)
	teen := &store.Profile{Name: "teen", TechnitiumGroup: "teen"}
	if err := f.st.CreateProfile(teen); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	if err := f.st.AddProfileOwner(teen.ID, f.lea.ID); err != nil {
		t.Fatalf("grant ownership: %v", err)
	}
	foreign := &store.Profile{Name: "foreign", TechnitiumGroup: "foreign"}
	if err := f.st.CreateProfile(foreign); err != nil {
		t.Fatalf("seed profile: %v", err)
	}

	cookie, csrf := userLogin(t, f)
	path := "/users/" + strconv.FormatInt(f.lea.ID, 10) + "/profiles"

	rec := postAs(f.ui, path, url.Values{"csrf": {csrf}, "default_profile_id": {strconv.FormatInt(teen.ID, 10)}}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("set default: code=%d, want 303", rec.Code)
	}
	if got, _ := f.st.GetUser(f.lea.ID); got.ProfileID == nil || *got.ProfileID != teen.ID {
		t.Fatalf("default = %v, want teen (%d)", got.ProfileID, teen.ID)
	}

	// A profile she does not own cannot become her default.
	rec = postAs(f.ui, path, url.Values{"csrf": {csrf}, "default_profile_id": {strconv.FormatInt(foreign.ID, 10)}}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign default: code=%d, want 403", rec.Code)
	}
	if got, _ := f.st.GetUser(f.lea.ID); got.ProfileID == nil || *got.ProfileID != teen.ID {
		t.Fatal("a refused change altered the default")
	}

	// Nor may she change somebody else's.
	if rec := postAs(f.ui, "/users/"+strconv.FormatInt(f.sam.ID, 10)+"/profiles",
		url.Values{"csrf": {csrf}, "default_profile_id": {strconv.FormatInt(teen.ID, 10)}}, cookie); rec.Code != http.StatusForbidden {
		t.Fatalf("another person's default: code=%d, want 403", rec.Code)
	}
}

// TestAdminSetsSomeonesOwnedProfilesAndDefault covers the administrator side of
// the People page: the owned set and the default in one submission, with a
// default outside that set refused.
func TestAdminSetsSomeonesOwnedProfilesAndDefault(t *testing.T) {
	f := newFixture(t)
	teen := &store.Profile{Name: "teen", TechnitiumGroup: "teen"}
	if err := f.st.CreateProfile(teen); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	cookie, csrf := adminLogin(t, f)
	path := "/users/" + strconv.FormatInt(f.sam.ID, 10) + "/profiles"

	rec := postAs(f.ui, path, url.Values{
		"csrf":               {csrf},
		"profile_id":         {strconv.FormatInt(f.p.ID, 10), strconv.FormatInt(teen.ID, 10)},
		"default_profile_id": {strconv.FormatInt(teen.ID, 10)},
	}, cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("admin save: code=%d, want 303", rec.Code)
	}
	owned, err := f.st.OwnedProfileIDs(f.sam.ID)
	if err != nil {
		t.Fatalf("owned: %v", err)
	}
	if len(owned) != 2 {
		t.Fatalf("owned = %v, want both profiles", owned)
	}
	if got, _ := f.st.GetUser(f.sam.ID); got.ProfileID == nil || *got.ProfileID != teen.ID {
		t.Fatal("the chosen default did not land")
	}

	// A default that is not in the owned set is refused outright.
	rec = postAs(f.ui, path, url.Values{
		"csrf":               {csrf},
		"profile_id":         {strconv.FormatInt(f.p.ID, 10)},
		"default_profile_id": {strconv.FormatInt(teen.ID, 10)},
	}, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("default outside the set: code=%d, want 400", rec.Code)
	}
}

// TestDeviceOwnerCanSetTheirDevicesProfile: the device's own owner may point it at
// a profile; someone else may not (the rest of a device stays admin-only).
func TestDeviceOwnerCanSetTheirDevicesProfile(t *testing.T) {
	f := newFixture(t)
	dev, err := f.st.GetDeviceByIP(knownAddr)
	if err != nil {
		t.Fatalf("seed device: %v", err)
	}
	teen := &store.Profile{Name: "teen", TechnitiumGroup: "teen"}
	if err := f.st.CreateProfile(teen); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	path := "/devices/" + strconv.FormatInt(dev.ID, 10) + "/profile"

	// sam is not this device's owner.
	samCookie, samCSRF := samLogin(t, f)
	if rec := postAs(f.ui, path, url.Values{"csrf": {samCSRF}, "profile_id": {strconv.FormatInt(teen.ID, 10)}}, samCookie); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner set the profile: code=%d, want 403", rec.Code)
	}
	if got, _ := f.st.GetDevice(dev.ID); got.ProfileID != f.p.ID {
		t.Fatal("a non-owner changed the device's profile")
	}

	// lea owns the device.
	leaCookie, leaCSRF := userLogin(t, f)
	rec := postAs(f.ui, path, url.Values{"csrf": {leaCSRF}, "profile_id": {strconv.FormatInt(teen.ID, 10)}}, leaCookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("owner set the profile: code=%d, want 303", rec.Code)
	}
	if got, _ := f.st.GetDevice(dev.ID); got.ProfileID != teen.ID {
		t.Fatalf("device profile = %d, want %d", got.ProfileID, teen.ID)
	}

	// A device may also be left with no profile at all.
	rec = postAs(f.ui, path, url.Values{"csrf": {leaCSRF}, "profile_id": {""}}, leaCookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("clearing the profile: code=%d, want 303", rec.Code)
	}
	if got, _ := f.st.GetDevice(dev.ID); got.ProfileID != 0 {
		t.Fatalf("device profile = %d, want none", got.ProfileID)
	}
}

// TestPeoplePageShowsOwnershipAndDefaults.
func TestPeoplePageShowsOwnershipAndDefaults(t *testing.T) {
	f := newFixture(t)

	adminCookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/users", adminCookie).Body.String()
	for _, want := range []string{"Owns", "Save profiles", "Default profile", "kids"} {
		if !strings.Contains(body, want) {
			t.Fatalf("admin people page missing %q", want)
		}
	}

	// lea owns "kids": she gets a default picker but not the ownership editor.
	leaCookie, _ := userLogin(t, f)
	lbody := getAs(f.ui, "/users", leaCookie).Body.String()
	if !strings.Contains(lbody, "Set default") {
		t.Fatal("an owner should be able to pick their own default")
	}
	if strings.Contains(lbody, "Save profiles") {
		t.Fatal("ownership editing should be an administrator's tool")
	}

	// sam owns nothing: nothing for him to pick.
	samCookie, _ := samLogin(t, f)
	sbody := getAs(f.ui, "/users", samCookie).Body.String()
	if strings.Contains(sbody, "Set default") || strings.Contains(sbody, "Save profiles") {
		t.Fatal("someone who owns no profiles should get no profile controls")
	}
}

// TestProfilePageShowsOwnersAndCloneAffordance.
func TestProfilePageShowsOwnersAndCloneAffordance(t *testing.T) {
	f := newFixture(t)
	cookie, _ := samLogin(t, f)
	body := getAs(f.ui, "/profiles", cookie).Body.String()
	if !strings.Contains(body, "Clone") {
		t.Fatal("the profiles page should offer Clone")
	}
	if !strings.Contains(body, "Owners") || !strings.Contains(body, "lea") {
		t.Fatal("the profiles page should name a profile's owners")
	}
}

// TestAdoptedDeviceProfileCanBeChangedOverTheNormalFlow is the end-to-end shape of
// the feature: sign in from a new address, get a device, then point it at a profile
// as its owner - with the store as the only assertion.
func TestAdoptedDeviceProfileCanBeChangedOverTheNormalFlow(t *testing.T) {
	f := newFixture(t)
	addr := net.IPv4(10, 20, 30, 90).String()

	loginFrom(t, f.ui, "lea", leaPassword, addr)
	dev, err := f.st.GetDeviceByIP(addr)
	if err != nil {
		t.Fatalf("device was not adopted: %v", err)
	}
	if dev.Owner != "lea" {
		t.Fatalf("owner = %q, want lea", dev.Owner)
	}

	leaCookie, leaCSRF := userLogin(t, f)
	owned, err := f.st.ListUserProfiles(f.lea.ID)
	if err != nil || len(owned) == 0 {
		t.Fatalf("lea should own a profile: %v", err)
	}
	rec := postAs(f.ui, "/devices/"+strconv.FormatInt(dev.ID, 10)+"/profile",
		url.Values{"csrf": {leaCSRF}, "profile_id": {strconv.FormatInt(owned[0].Profile.ID, 10)}}, leaCookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("set profile: code=%d, want 303", rec.Code)
	}
	if got, _ := f.st.GetDevice(dev.ID); got.ProfileID != owned[0].Profile.ID {
		t.Fatal("the adopted device did not end up on the profile")
	}
	_ = time.Now()
}
