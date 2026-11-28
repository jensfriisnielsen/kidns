package state

import (
	"bytes"
	"fmt"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

// renderHeader is prepended to the rendered document. Comments are ignored on
// parse, so this is purely for the human reading the file in git.
const renderHeader = "# kidns state - git-mirrored snapshot of the DNS policy.\n" +
	"#\n" +
	"# Written by the kidns service whenever policy changes and mirrored to git so\n" +
	"# every change is versioned and reviewable. `kidns import` rebuilds a fresh\n" +
	"# database from this file (disaster recovery).\n"

// Snapshot renders the current store contents into a Document. Runtime-only
// state (temporary overrides, alert history, log cursors, tracked source IPs) is
// deliberately excluded: it is transient and would only add churn to git.
func Snapshot(st *store.Store) (*Document, error) {
	ks, err := st.GetKillSwitch()
	if err != nil {
		return nil, fmt.Errorf("reading kill switch: %w", err)
	}

	blocklists, err := st.ListBlocklistCatalog()
	if err != nil {
		return nil, fmt.Errorf("listing blocklists: %w", err)
	}
	allowlists, err := st.ListAllowlistCatalog()
	if err != nil {
		return nil, fmt.Errorf("listing allowlists: %w", err)
	}
	profiles, err := st.ListProfiles()
	if err != nil {
		return nil, fmt.Errorf("listing profiles: %w", err)
	}
	devices, err := st.ListDevices()
	if err != nil {
		return nil, fmt.Errorf("listing devices: %w", err)
	}

	doc := &Document{
		Version:  SchemaVersion,
		Settings: Settings{KillSwitch: KillSwitch{Active: ks.Active, EndsAt: ks.EndsAt, Reason: ks.Reason}},
	}

	if len(blocklists) > 0 {
		doc.Blocklists = make(map[string]ListDef, len(blocklists))
		for _, e := range blocklists {
			doc.Blocklists[e.Key] = ListDef{Items: listItems(e.URL, e.Items)}
		}
	}
	if len(allowlists) > 0 {
		doc.Allowlists = make(map[string]ListDef, len(allowlists))
		for _, e := range allowlists {
			doc.Allowlists[e.Key] = ListDef{Items: listItems(e.URL, e.Items)}
		}
	}

	profileName := make(map[int64]string, len(profiles))
	for _, p := range profiles {
		profileName[p.ID] = p.Name

		bl, err := st.GetProfileBlocklists(p.ID)
		if err != nil {
			return nil, fmt.Errorf("reading blocklists for profile %q: %w", p.Name, err)
		}
		al, err := st.GetProfileAllowlists(p.ID)
		if err != nil {
			return nil, fmt.Errorf("reading allowlists for profile %q: %w", p.Name, err)
		}
		windows, err := st.ListScheduleWindows(p.ID)
		if err != nil {
			return nil, fmt.Errorf("reading schedule for profile %q: %w", p.Name, err)
		}

		out := Profile{
			Name:            p.Name,
			TechnitiumGroup: p.TechnitiumGroup,
			Description:     p.Description,
			IsUnrestricted:  p.IsUnrestricted,
			Owners:          append([]string(nil), p.Owners...),
			CustomBlocked:   p.CustomBlockedDomains,
			CustomAllowed:   p.CustomAllowedDomains,
			Schedules:       schedulesFromWindows(windows),
		}
		for _, e := range bl {
			out.Blocklists = append(out.Blocklists, e.Key)
		}
		for _, e := range al {
			out.Allowlists = append(out.Allowlists, e.Key)
		}
		doc.Profiles = append(doc.Profiles, out)
	}

	for _, d := range devices {
		row := Device{
			Name:  d.Name,
			MAC:   d.MAC,
			IP:    d.IP,
			Owner: d.Owner,
		}
		// A device may have no profile of its own (it then follows its owner's
		// default, then the service default), so 0 renders as an absent key.
		if d.ProfileID != 0 {
			name, ok := profileName[d.ProfileID]
			if !ok {
				return nil, fmt.Errorf("device %q references missing profile id %d", d.Name, d.ProfileID)
			}
			row.Profile = name
		}
		doc.Devices = append(doc.Devices, row)
	}

	// People. Source IPs are runtime-only (they churn with DHCP/mobile), so the
	// document carries who someone is, not where they have been seen. Ownership is
	// on the profiles (their `owners` list); a person only carries their default.
	users, err := st.ListUsers()
	if err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}
	for _, u := range users {
		row := User{Username: u.Username, Role: u.Role}
		if u.ProfileID != nil {
			row.DefaultProfile = profileName[*u.ProfileID]
		}
		doc.Users = append(doc.Users, row)
	}

	return doc, nil
}

// listItems mirrors the scheduler's helper: use the explicit item list, else the
// single legacy url column.
func listItems(url string, items []string) []string {
	if len(items) > 0 {
		return items
	}
	if url != "" {
		return []string{url}
	}
	return nil
}

// schedulesFromWindows collapses per-day rows that share a window into single
// multi-day entries (the readable form the document uses).
func schedulesFromWindows(windows []store.ScheduleWindow) []ScheduleWindow {
	type span struct{ start, end string }
	days := map[span][]string{}
	for _, w := range windows {
		k := span{w.StartTime, w.EndTime}
		days[k] = append(days[k], DayName(w.DayOfWeek))
	}
	out := make([]ScheduleWindow, 0, len(days))
	for k, ds := range days {
		out = append(out, ScheduleWindow{Days: sortDays(ds), Allow: k.start + "-" + k.end})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Allow < out[b].Allow })
	return out
}

// Render validates, canonicalises and serialises a document. The output is
// deterministic for a given logical state, which is what lets the Syncer decide
// "unchanged" by comparing hashes.
func Render(d *Document) ([]byte, error) {
	if err := Validate(d); err != nil {
		return nil, err
	}
	d.normalise()

	var buf bytes.Buffer
	buf.WriteString(renderHeader)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(d); err != nil {
		return nil, fmt.Errorf("encoding state document: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Parse decodes and validates a state document. Unknown fields are rejected so a
// typo'd key fails loudly instead of being silently ignored.
func Parse(data []byte) (*Document, error) {
	var d Document
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("parsing state document: %w", err)
	}
	if err := Validate(&d); err != nil {
		return nil, err
	}
	return &d, nil
}
