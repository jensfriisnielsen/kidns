package state_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jensfriisnielsen/kidns/internal/state"
	"github.com/jensfriisnielsen/kidns/internal/store"
)

// exampleDoc is the shape from the design plan: named lists at the top,
// profiles referencing them by name, multi-day schedule windows, one device.
// The IPs are TEST-NET-1 (RFC 5737) documentation addresses.
const exampleDoc = `version: 1
settings:
  kill_switch:
    active: false
blocklists:
  ads: https://example.test/hosts.txt
  adult:
    - https://example.test/a-hosts
    - https://example.test/b-hosts
  social:
    - https://example.test/social-hosts
    - x.com
allowlists:
  school:
    - https://example.test/school-allow.txt
    - classroom.google.com
profiles:
  - name: kids
    technitium_group: kids
    blocklists: [ads, adult, social]
    allowlists: [school]
    custom_blocked: []
    custom_allowed: [minecraft.net]
    schedules:
      - days: [mon, tue, wed, thu, fri]
        allow: "06:00-21:00"
      - days: [sat, sun]
        allow: "07:00-22:00"
devices:
  - name: Lea iPad
    mac: "aa:bb:cc:dd:ee:ff"
    ip: "192.0.2.10"
    profile: kids
users: []
`

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kidns.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestParseAndApplyThenSnapshotRoundTrips(t *testing.T) {
	doc, err := state.Parse([]byte(exampleDoc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if len(doc.Blocklists) != 3 {
		t.Fatalf("want 3 blocklists, got %d", len(doc.Blocklists))
	}
	if got := doc.Blocklists["social"].Items; len(got) != 2 || got[1] != "x.com" {
		t.Fatalf("social blocklist = %v, want [url, x.com]", got)
	}
	if len(doc.Profiles) != 1 || len(doc.Profiles[0].Schedules) != 2 {
		t.Fatalf("unexpected profiles/schedules: %+v", doc.Profiles)
	}

	st := openStore(t)
	if err := state.Apply(st, doc); err != nil {
		t.Fatalf("apply: %v", err)
	}

	snap, err := state.Snapshot(st)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	out1, err := state.Render(snap)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	out1b, err := state.Render(snap)
	if err != nil {
		t.Fatalf("render again: %v", err)
	}
	if !bytes.Equal(out1, out1b) {
		t.Fatalf("render is not deterministic:\n%s\n---\n%s", out1, out1b)
	}

	// Re-parsing our own output and applying it again is a fixed point.
	doc2, err := state.Parse(out1)
	if err != nil {
		t.Fatalf("reparse rendered output: %v", err)
	}

	// Schedule days render Monday-first (human week order), not alphabetically.
	for _, p := range doc2.Profiles {
		if p.Name != "kids" {
			continue
		}
		for _, w := range p.Schedules {
			if w.Allow == "06:00-21:00" {
				if got := strings.Join(w.Days, ","); got != "mon,tue,wed,thu,fri" {
					t.Fatalf("weekday window days = %q, want mon,tue,wed,thu,fri", got)
				}
			}
		}
	}
	if err := state.Apply(st, doc2); err != nil {
		t.Fatalf("re-apply: %v", err)
	}
	snap2, err := state.Snapshot(st)
	if err != nil {
		t.Fatalf("snapshot 2: %v", err)
	}
	out2, err := state.Render(snap2)
	if err != nil {
		t.Fatalf("render 2: %v", err)
	}
	if !bytes.Equal(out1, out2) {
		t.Fatalf("round trip is not stable:\n--- first ---\n%s\n--- second ---\n%s", out1, out2)
	}

	mustContain(t, string(out1), "name: kids")
	mustContain(t, string(out1), "allow: 06:00-21:00")
	mustContain(t, string(out1), "192.0.2.10")
	mustContain(t, string(out1), "x.com")
	mustContain(t, string(out1), "users: []")
}

func TestScalarAndListFormsAreEquivalent(t *testing.T) {
	scalar, err := state.Parse([]byte("version: 1\nsettings: {kill_switch: {active: false}}\nblocklists: {ads: https://a.test/x}\nprofiles: []\ndevices: []\nusers: []\n"))
	if err != nil {
		t.Fatalf("scalar form: %v", err)
	}
	list, err := state.Parse([]byte("version: 1\nsettings: {kill_switch: {active: false}}\nblocklists: {ads: [https://a.test/x]}\nprofiles: []\ndevices: []\nusers: []\n"))
	if err != nil {
		t.Fatalf("list form: %v", err)
	}
	if scalar.Blocklists["ads"].Items[0] != list.Blocklists["ads"].Items[0] {
		t.Fatalf("scalar and list forms disagree")
	}
	out, err := state.Render(scalar)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	mustContain(t, string(out), "ads: https://a.test/x")
}

func TestValidateRejectsBrokenDocuments(t *testing.T) {
	cases := map[string]string{
		"bad version":       "version: 99\nsettings: {kill_switch: {active: false}}\nprofiles: []\ndevices: []\n",
		"unknown list ref":  "version: 1\nsettings: {kill_switch: {active: false}}\nprofiles:\n  - {name: k, technitium_group: k, blocklists: [nope]}\ndevices: []\nusers: []\n",
		"bad day":           "version: 1\nsettings: {kill_switch: {active: false}}\nprofiles:\n  - {name: k, technitium_group: k, schedules: [{days: [funday], allow: '06:00-07:00'}]}\ndevices: []\nusers: []\n",
		"bad window ends":   "version: 1\nsettings: {kill_switch: {active: false}}\nprofiles:\n  - {name: k, technitium_group: k, schedules: [{days: [mon], allow: '07:00-07:00'}]}\ndevices: []\nusers: []\n",
		"device no profile": "version: 1\nsettings: {kill_switch: {active: false}}\nprofiles: []\ndevices:\n  - {name: d, ip: '192.0.2.10', profile: ghost}\nusers: []\n",
		"duplicate ip":      "version: 1\nsettings: {kill_switch: {active: false}}\nprofiles:\n  - {name: k, technitium_group: k}\ndevices:\n  - {name: a, ip: '192.0.2.10', profile: k}\n  - {name: b, ip: '192.0.2.10', profile: k}\nusers: []\n",
		"bad list entry":    "version: 1\nsettings: {kill_switch: {active: false}}\nblocklists: {ads: 'not a domain'}\nprofiles: []\ndevices: []\nusers: []\n",
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := state.Parse([]byte(doc)); err == nil {
				t.Fatalf("expected an error for %q", name)
			}
		})
	}
}

func TestUnknownKeysAreRejected(t *testing.T) {
	_, err := state.Parse([]byte("version: 1\nsettings: {kill_switch: {active: false}}\nprofiless: []\nprofiles: []\ndevices: []\nusers: []\n"))
	if err == nil || !strings.Contains(err.Error(), "profiless") {
		t.Fatalf("want a strict unknown-field error, got %v", err)
	}
}

// A window whose start is after its end wraps midnight and must be accepted and round-trip.
func TestOvernightWindowRoundTrips(t *testing.T) {
	st := openStore(t)
	doc, err := state.Parse([]byte("version: 1\nsettings: {kill_switch: {active: false}}\nprofiles:\n  - {name: kids, technitium_group: kids, schedules: [{days: [mon, tue], allow: '21:00-06:00'}]}\ndevices: []\nusers: []\n"))
	if err != nil {
		t.Fatalf("parse an overnight window: %v", err)
	}
	if err := state.Apply(st, doc); err != nil {
		t.Fatalf("apply: %v", err)
	}
	snap, err := state.Snapshot(st)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	out, err := state.Render(snap)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(string(out), "21:00-06:00") {
		t.Fatalf("overnight window did not survive the round trip:\n%s", out)
	}
}

// TestUsersAndOwnersRoundTrip covers the ownership model in the document: a
// profile lists its OWNERS, a person carries their DEFAULT profile, and a device
// may have no profile of its own.
func TestUsersAndOwnersRoundTrip(t *testing.T) {
	st := openStore(t)
	doc, err := state.Parse([]byte(`version: 1
settings: {kill_switch: {active: false}}
blocklists: {ads: https://example.test/hosts}
profiles:
  - {name: kids, technitium_group: kids, blocklists: [ads], owners: [lea, parent]}
devices:
  - {name: Lea iPad, ip: "[IP_ADDRESS]", profile: kids, owner: lea}
  - {name: Spare tablet, owner: lea}
users:
  - {username: lea, role: user, default_profile: kids}
  - {username: parent, role: admin}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := state.Apply(st, doc); err != nil {
		t.Fatalf("apply: %v", err)
	}

	// The relations survived into the store.
	profiles, err := st.ListProfiles()
	if err != nil {
		t.Fatalf("list profiles: %v", err)
	}
	if len(profiles) != 1 || len(profiles[0].Owners) != 2 {
		t.Fatalf("profile owners = %+v, want lea and parent", profiles)
	}
	users, err := st.ListUsers()
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	var lea *store.User
	for i := range users {
		if users[i].Username == "lea" {
			lea = &users[i]
		}
	}
	if lea == nil || lea.ProfileID == nil || *lea.ProfileID != profiles[0].ID {
		t.Fatalf("lea's default profile did not round trip: %+v", lea)
	}
	if devices, err := st.ListDevices(); err != nil || len(devices) != 2 {
		t.Fatalf("devices = %v (%v), want 2", devices, err)
	} else {
		var withoutProfile int
		for _, d := range devices {
			if d.ProfileID == 0 {
				withoutProfile++
			}
		}
		if withoutProfile != 1 {
			t.Fatalf("expected exactly one profile-less device, got %d", withoutProfile)
		}
	}

	snap, err := state.Snapshot(st)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	out, err := state.Render(snap)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, want := range []string{"username: lea", "username: parent", "role: admin", "owner: lea", "owners:", "default_profile: kids"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("rendered document missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "profile: \"\"") {
		t.Fatalf("a profile-less device should render no profile key:\n%s", out)
	}

	// The rendered document round-trips to the same state.
	again, err := state.Parse(out)
	if err != nil {
		t.Fatalf("reparse: %v", err)
	}
	if err := state.Apply(st, again); err != nil {
		t.Fatalf("re-apply: %v", err)
	}
	snap2, err := state.Snapshot(st)
	if err != nil {
		t.Fatalf("snapshot 2: %v", err)
	}
	out2, err := state.Render(snap2)
	if err != nil {
		t.Fatalf("render 2: %v", err)
	}
	if !bytes.Equal(out, out2) {
		t.Fatalf("user/owner round trip is not stable:\n%s\n---\n%s", out, out2)
	}

	// A device owner that does not exist is rejected.
	if _, err := state.Parse([]byte(`version: 1
settings: {kill_switch: {active: false}}
profiles:
  - {name: kids, technitium_group: kids}
devices:
  - {name: ghost, ip: "[IP_ADDRESS]", profile: kids, owner: nobody}
users:
  - {username: lea, role: user}
`)); err == nil {
		t.Fatalf("a device owned by an unknown user should not validate")
	}

	// A profile owned by someone who does not exist is rejected.
	if _, err := state.Parse([]byte(`version: 1
settings: {kill_switch: {active: false}}
profiles:
  - {name: kids, technitium_group: kids, owners: [ghost]}
devices: []
users:
  - {username: lea, role: user}
`)); err == nil {
		t.Fatalf("a profile owned by an unknown user should not validate")
	}

	// A default profile the person does not own is rejected.
	if _, err := state.Parse([]byte(`version: 1
settings: {kill_switch: {active: false}}
profiles:
  - {name: kids, technitium_group: kids, owners: [lea]}
devices: []
users:
  - {username: lea, role: user, default_profile: adults}
`)); err == nil {
		t.Fatalf("a default profile that is not owned (or does not exist) should not validate")
	}

	// A profile-less device is fine.
	if _, err := state.Parse([]byte(`version: 1
settings: {kill_switch: {active: false}}
profiles:
  - {name: kids, technitium_group: kids, owners: [lea]}
devices:
  - {name: Spare, ip: "[IP_ADDRESS]", owner: lea}
users:
  - {username: lea, role: user, default_profile: kids}
`)); err != nil {
		t.Fatalf("a device with no profile of its own should validate: %v", err)
	}
}

// TestDeviceNamesAreUniqueAndRoundTrip: two devices may not share a name
// (case-insensitively), and a device's custom name survives a render/apply
// round trip.
func TestDeviceNamesAreUniqueAndRoundTrip(t *testing.T) {
	// Two devices whose names differ only in case are rejected by Validate.
	if _, err := state.Parse([]byte(`version: 1
settings: {kill_switch: {active: false}}
profiles: []
devices:
  - {name: Lea iPad, ip: "[IP_ADDRESS]"}
  - {name: lea ipad, ip: "[IP_ADDRESS_TWO]"}
users: []
`)); err == nil {
		t.Fatal("a document with a case-insensitive duplicate device name should not validate")
	}

	// A custom name survives the round trip.
	st := openStore(t)
	doc, err := state.Parse([]byte(`version: 1
settings: {kill_switch: {active: false}}
profiles:
  - {name: kids, technitium_group: kids}
devices:
  - {name: "Lea's iPad", ip: "[IP_ADDRESS]", profile: kids}
users: []
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := state.Apply(st, doc); err != nil {
		t.Fatalf("apply: %v", err)
	}
	snap, err := state.Snapshot(st)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	out, err := state.Render(snap)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	mustContain(t, string(out), "Lea's iPad")

	again, err := state.Parse(out)
	if err != nil {
		t.Fatalf("reparse: %v", err)
	}
	if err := state.Apply(st, again); err != nil {
		t.Fatalf("re-apply: %v", err)
	}
	devices, err := st.ListDevices()
	if err != nil || len(devices) != 1 {
		t.Fatalf("devices = %v (%v), want 1", devices, err)
	}
	if devices[0].Name != "Lea's iPad" {
		t.Fatalf("device name = %q, want %q", devices[0].Name, "Lea's iPad")
	}
}

// TestCommitterCommitsOnlyOnChange exercises the git plumbing against a real
// local repository (no network): the first Commit creates and pushes a commit,
// an identical second Commit is a no-op.
func TestCommitterCommitsOnlyOnChange(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	remote := t.TempDir()

	run := func(d string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}

	run(remote, "init", "--bare", "-b", "main")
	run(dir, "init", "-b", "main")
	run(dir, "remote", "add", "origin", remote)

	com := &state.Committer{Dir: dir, File: "state.yaml", Branch: "main", Remote: "origin", AuthorName: "kidns", AuthorEmail: "kidns@localhost"}

	committed, err := com.Commit(context.Background(), []byte("version: 1\n"))
	if err != nil {
		t.Fatalf("first commit: %v", err)
	}
	if !committed {
		t.Fatalf("first commit should have created a commit")
	}

	out, err := exec.Command("git", "-C", remote, "show", "main:state.yaml").Output()
	if err != nil {
		t.Fatalf("reading pushed file: %v", err)
	}
	if string(out) != "version: 1\n" {
		t.Fatalf("pushed content = %q", out)
	}

	committed, err = com.Commit(context.Background(), []byte("version: 1\n"))
	if err != nil {
		t.Fatalf("second commit: %v", err)
	}
	if committed {
		t.Fatalf("identical content should not create a commit")
	}
}

func mustContain(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("expected output to contain %q:\n%s", needle, haystack)
	}
}
