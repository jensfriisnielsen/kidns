// Package state is the git-synced representation of the glue service's policy
// state.
//
// The running SQLite database is the runtime source of truth; this package
// renders it to a single human-editable YAML document (the "state document") and
// can rebuild a database from that document. A Syncer mirrors the document into
// a git repository so every change is versioned, reviewable and recoverable.
//
// The document is deliberately flat and readable (inspired by Control D's
// control panel): named block/allow lists at the top, profiles that reference
// them by name, and devices that point at a profile.
package state

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// SchemaVersion is the version of the on-disk state document. Bump it on any
// incompatible change so old documents are rejected loudly, not misread.
const SchemaVersion = 1

// Document is the whole state file.
type Document struct {
	Version    int                `yaml:"version"`
	Settings   Settings           `yaml:"settings"`
	Blocklists map[string]ListDef `yaml:"blocklists,omitempty"`
	Allowlists map[string]ListDef `yaml:"allowlists,omitempty"`
	Profiles   []Profile          `yaml:"profiles"`
	Devices    []Device           `yaml:"devices"`
	Users      []User             `yaml:"users"`
}

// Settings holds the global, non-per-profile knobs.
type Settings struct {
	KillSwitch KillSwitch `yaml:"kill_switch"`
}

// KillSwitch is the global "pause everything" switch. EndsAt nil means it stays
// active until explicitly cleared.
type KillSwitch struct {
	Active bool       `yaml:"active"`
	EndsAt *time.Time `yaml:"ends_at,omitempty"`
	Reason string     `yaml:"reason,omitempty"`
}

// ListDef is a named blocklist/allowlist definition. On the wire it is EITHER a
// single string (one URL) OR a list whose entries are each a URL or a literal
// domain. Internally it is always a slice; rendering canonicalises a
// single-entry definition back to the scalar form.
type ListDef struct {
	Items []string
}

// UnmarshalYAML accepts both the scalar and the sequence form.
func (d *ListDef) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		var s string
		if err := value.Decode(&s); err != nil {
			return err
		}
		if strings.TrimSpace(s) == "" {
			d.Items = nil
		} else {
			d.Items = []string{s}
		}
		return nil
	case yaml.SequenceNode:
		var items []string
		if err := value.Decode(&items); err != nil {
			return err
		}
		d.Items = items
		return nil
	default:
		return fmt.Errorf("line %d: a list definition must be a URL string or a list of entries", value.Line)
	}
}

// MarshalYAML renders a one-entry definition back to a plain scalar so the
// common "name: <url>" case stays terse; anything else becomes a list.
func (d ListDef) MarshalYAML() (any, error) {
	if len(d.Items) == 1 {
		return d.Items[0], nil
	}
	if d.Items == nil {
		return []string{}, nil
	}
	return d.Items, nil
}

// Profile is a named ruleset that devices are assigned to. Owners are the
// usernames it belongs to: a profile has one or more owners, and they are the
// people who may edit it (a profile without owners is administrable only).
type Profile struct {
	Name            string           `yaml:"name"`
	TechnitiumGroup string           `yaml:"technitium_group"`
	Description     string           `yaml:"description,omitempty"`
	IsUnrestricted  bool             `yaml:"is_unrestricted,omitempty"`
	Owners          []string         `yaml:"owners,omitempty"`
	Blocklists      []string         `yaml:"blocklists,omitempty"`
	Allowlists      []string         `yaml:"allowlists,omitempty"`
	CustomBlocked   []string         `yaml:"custom_blocked,omitempty"`
	CustomAllowed   []string         `yaml:"custom_allowed,omitempty"`
	Schedules       []ScheduleWindow `yaml:"schedules,omitempty"`
}

// ScheduleWindow is a per-day allow window: blocking is *disabled* inside it.
// Several days can share a window.
type ScheduleWindow struct {
	Days  []string `yaml:"days"`
	Allow string   `yaml:"allow"` // "HH:MM-HH:MM"
}

// Device is a client, identified by the IP it presents to the DNS server (MAC is
// metadata only - Technitium is not the DHCP server, so MAC cannot be resolved
// to an IP automatically). Profile is optional: a device with no profile of its
// own follows its owner's default profile, then the service-wide default.
type Device struct {
	Name    string `yaml:"name"`
	MAC     string `yaml:"mac,omitempty"`
	IP      string `yaml:"ip"`
	Owner   string `yaml:"owner,omitempty"`
	Profile string `yaml:"profile,omitempty"`
}

// User is a person who can log into the UI. DefaultProfile is the profile they
// have marked as their default - the one a device they adopt at sign-in starts on
// - and it must be one they own. Ownership itself lives on the profile (its
// `owners` list), so the relation is expressed in exactly one place.
// Runtime-only fields (SourceIPs) are never written to git.
type User struct {
	Username       string   `yaml:"username"`
	Role           string   `yaml:"role,omitempty"`
	DefaultProfile string   `yaml:"default_profile,omitempty"`
	SourceIPs      []string `yaml:"source_ips,omitempty"`
}

// dayNames is indexed by time.Weekday (Sunday = 0), matching the store schema's
// day_of_week column.
var dayNames = [...]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// DayName returns the canonical 3-letter name for a day-of-week index.
func DayName(dow int) string {
	if dow < 0 || dow >= len(dayNames) {
		return ""
	}
	return dayNames[dow]
}

// DayIndex returns the day-of-week index for a canonical name, plus whether it
// was recognised.
func DayIndex(name string) (int, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	for i, n := range dayNames {
		if n == name {
			return i, true
		}
	}
	return 0, false
}

// sortedUniqueCopy returns a sorted de-duplicated copy, leaving the input alone.
func sortedUniqueCopy(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// sortDays de-duplicates and orders day names Monday-first, so a rendered
// schedule reads the way a person writes one (mon..sun).
func sortDays(days []string) []string {
	seen := make(map[string]struct{}, len(days))
	out := make([]string, 0, len(days))
	for _, d := range days {
		d = strings.ToLower(strings.TrimSpace(d))
		if _, ok := DayIndex(d); !ok {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return dayOrder(out[i]) < dayOrder(out[j]) })
	return out
}

// dayOrder maps a day name to a Monday-first index.
func dayOrder(name string) int {
	i, _ := DayIndex(name)
	return (i + 6) % 7
}

// listIsURL reports whether an entry is an upstream list URL (as opposed to a
// literal domain).
func listIsURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// normalise canonicalises ordering so that rendering the same logical state
// always produces byte-identical YAML (which is what lets the Syncer decide
// "unchanged, don't commit" by hashing the output).
func (d *Document) normalise() {
	for name, def := range d.Blocklists {
		def.Items = sortedUniqueCopy(def.Items)
		d.Blocklists[name] = def
	}
	for name, def := range d.Allowlists {
		def.Items = sortedUniqueCopy(def.Items)
		d.Allowlists[name] = def
	}
	for i := range d.Profiles {
		p := &d.Profiles[i]
		p.Owners = sortedUniqueCopy(p.Owners)
		p.Blocklists = sortedUniqueCopy(p.Blocklists)
		p.Allowlists = sortedUniqueCopy(p.Allowlists)
		p.CustomBlocked = sortedUniqueCopy(p.CustomBlocked)
		p.CustomAllowed = sortedUniqueCopy(p.CustomAllowed)
		for j := range p.Schedules {
			p.Schedules[j].Days = sortDays(p.Schedules[j].Days)
		}
		sort.Slice(p.Schedules, func(a, b int) bool {
			return p.Schedules[a].Allow < p.Schedules[b].Allow
		})
	}
	sort.Slice(d.Profiles, func(a, b int) bool { return d.Profiles[a].Name < d.Profiles[b].Name })
	sort.Slice(d.Devices, func(a, b int) bool {
		if d.Devices[a].Name != d.Devices[b].Name {
			return d.Devices[a].Name < d.Devices[b].Name
		}
		return d.Devices[a].IP < d.Devices[b].IP
	})
	sort.Slice(d.Users, func(a, b int) bool { return d.Users[a].Username < d.Users[b].Username })
}

// validDomain does a light sanity check on a literal domain entry.
func validDomain(s string) bool {
	if s == "" || strings.ContainsAny(s, " \t") {
		return false
	}
	if strings.Contains(s, "://") {
		return false
	}
	return true
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// validAllow parses an "HH:MM-HH:MM" allow window. The two ends must differ; a start
// after the end is fine and means the window wraps midnight (21:00-06:00).
func validAllow(s string) bool {
	parts := strings.Split(s, "-")
	if len(parts) != 2 {
		return false
	}
	start, end := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	if !hhmm(start) || !hhmm(end) {
		return false
	}
	return start != end
}

func hhmm(s string) bool {
	if len(s) != 5 || s[2] != ':' {
		return false
	}
	for i, c := range s {
		if i == 2 {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	hh, mm := s[0:2], s[3:5]
	return hh >= "00" && hh <= "23" && mm >= "00" && mm <= "59"
}

// Validate checks the document for structural and referential integrity,
// returning the first problem found.
func Validate(d *Document) error {
	if d.Version != SchemaVersion {
		return fmt.Errorf("unsupported state version %d (this build understands version %d)", d.Version, SchemaVersion)
	}

	for name, def := range d.Blocklists {
		if err := validateListDef("blocklist", name, def); err != nil {
			return err
		}
	}
	for name, def := range d.Allowlists {
		if err := validateListDef("allowlist", name, def); err != nil {
			return err
		}
	}

	// People first: a profile lists its owners by username and a person's default
	// profile must be one they own, so the whole population must be known before
	// either relation can be checked.
	seenUser := map[string]bool{}
	for _, u := range d.Users {
		if u.Username == "" {
			return fmt.Errorf("a user is missing its username")
		}
		if seenUser[u.Username] {
			return fmt.Errorf("duplicate user %q", u.Username)
		}
		seenUser[u.Username] = true
		switch u.Role {
		case "", "admin", "user":
		default:
			return fmt.Errorf("user %q has an invalid role %q (want admin or user)", u.Username, u.Role)
		}
	}

	seenProfile := map[string]bool{}
	seenGroup := map[string]bool{}
	ownedBy := map[string]map[string]bool{} // profile name -> its owner usernames
	for _, p := range d.Profiles {
		if p.Name == "" {
			return fmt.Errorf("a profile is missing its name")
		}
		if seenProfile[p.Name] {
			return fmt.Errorf("duplicate profile name %q", p.Name)
		}
		seenProfile[p.Name] = true
		if p.TechnitiumGroup == "" {
			return fmt.Errorf("profile %q is missing technitium_group", p.Name)
		}
		if seenGroup[p.TechnitiumGroup] {
			return fmt.Errorf("duplicate technitium_group %q", p.TechnitiumGroup)
		}
		seenGroup[p.TechnitiumGroup] = true

		for _, owner := range p.Owners {
			if !seenUser[owner] {
				return fmt.Errorf("profile %q is owned by undefined user %q", p.Name, owner)
			}
			if ownedBy[p.Name] == nil {
				ownedBy[p.Name] = map[string]bool{}
			}
			ownedBy[p.Name][owner] = true
		}

		for _, k := range p.Blocklists {
			if _, ok := d.Blocklists[k]; !ok {
				return fmt.Errorf("profile %q references undefined blocklist %q", p.Name, k)
			}
		}
		for _, k := range p.Allowlists {
			if _, ok := d.Allowlists[k]; !ok {
				return fmt.Errorf("profile %q references undefined allowlist %q", p.Name, k)
			}
		}
		for _, w := range p.Schedules {
			if len(w.Days) == 0 {
				return fmt.Errorf("profile %q has a schedule window with no days", p.Name)
			}
			for _, day := range w.Days {
				if _, ok := DayIndex(day); !ok {
					return fmt.Errorf("profile %q has an invalid day %q (want mon..sun)", p.Name, day)
				}
			}
			if !validAllow(w.Allow) {
				return fmt.Errorf("profile %q has an invalid allow window %q (want HH:MM-HH:MM with the two ends different; start after end wraps midnight)", p.Name, w.Allow)
			}
		}
	}

	// A person's default profile must be one they own: that is what makes it a
	// meaningful default for their newly adopted devices.
	for _, u := range d.Users {
		if u.DefaultProfile == "" {
			continue
		}
		if !seenProfile[u.DefaultProfile] {
			return fmt.Errorf("user %q defaults to undefined profile %q", u.Username, u.DefaultProfile)
		}
		if !ownedBy[u.DefaultProfile][u.Username] {
			return fmt.Errorf("user %q defaults to profile %q, which they do not own", u.Username, u.DefaultProfile)
		}
	}

	seenDevice := map[string]bool{}
	seenName := map[string]bool{}
	for _, dv := range d.Devices {
		if dv.Name == "" {
			return fmt.Errorf("a device is missing its name")
		}
		if seenName[strings.ToLower(dv.Name)] {
			return fmt.Errorf("two devices share the name %q", dv.Name)
		}
		seenName[strings.ToLower(dv.Name)] = true
		// A device may deliberately have no profile of its own.
		if dv.Profile != "" && !seenProfile[dv.Profile] {
			return fmt.Errorf("device %q references undefined profile %q", dv.Name, dv.Profile)
		}
		if dv.Owner != "" && !seenUser[dv.Owner] {
			return fmt.Errorf("device %q references undefined owner %q", dv.Name, dv.Owner)
		}
		if dv.IP != "" {
			if seenDevice[dv.IP] {
				return fmt.Errorf("two devices share the IP %q", dv.IP)
			}
			seenDevice[dv.IP] = true
		}
	}

	return nil
}

func validateListDef(kind, name string, def ListDef) error {
	if name == "" {
		return fmt.Errorf("a %s has an empty name", kind)
	}
	if len(def.Items) == 0 {
		return fmt.Errorf("%s %q has no entries", kind, name)
	}
	for _, it := range def.Items {
		if it == "" {
			return fmt.Errorf("%s %q has an empty entry", kind, name)
		}
		if listIsURL(it) {
			if !validURL(it) {
				return fmt.Errorf("%s %q has a malformed URL %q", kind, name, it)
			}
			continue
		}
		if !validDomain(it) {
			return fmt.Errorf("%s %q has an invalid entry %q (want a URL or a bare domain)", kind, name, it)
		}
	}
	return nil
}
