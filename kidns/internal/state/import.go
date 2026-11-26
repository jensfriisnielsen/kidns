package state

import (
	"errors"
	"sort"
	"strings"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

// ErrUnsupported is returned when a document carries data this build cannot yet
// persist, so an import never silently drops it.
var ErrUnsupported = errors.New("unsupported state document content")

// Apply replaces the store's policy state with the document in a single
// transaction. It is a full replace, not a merge, so it is also idempotent.
func Apply(st *store.Store, d *Document) error {
	if err := Validate(d); err != nil {
		return err
	}

	ks := d.Settings.KillSwitch
	data := store.ImportData{
		KillSwitch: store.KillSwitch{Active: ks.Active, EndsAt: ks.EndsAt, Reason: ks.Reason},
	}

	for _, name := range sortedKeys(d.Blocklists) {
		data.Blocklists = append(data.Blocklists, catalogEntry(name, d.Blocklists[name]))
	}
	for _, name := range sortedKeys(d.Allowlists) {
		data.Allowlists = append(data.Allowlists, allowCatalogEntry(name, d.Allowlists[name]))
	}

	for _, p := range d.Profiles {
		ip := store.ImportProfile{
			Name:            p.Name,
			TechnitiumGroup: p.TechnitiumGroup,
			Description:     p.Description,
			IsUnrestricted:  p.IsUnrestricted,
			CustomBlocked:   p.CustomBlocked,
			CustomAllowed:   p.CustomAllowed,
			BlocklistKeys:   p.Blocklists,
			AllowlistKeys:   p.Allowlists,
		}
		for _, w := range p.Schedules {
			start, end := splitAllow(w.Allow)
			for _, day := range w.Days {
				dow, _ := DayIndex(day) // validated already
				ip.Schedules = append(ip.Schedules, store.ScheduleWindow{
					DayOfWeek: dow,
					StartTime: start,
					EndTime:   end,
				})
			}
		}
		data.Profiles = append(data.Profiles, ip)
	}

	for _, dv := range d.Devices {
		data.Devices = append(data.Devices, store.ImportDevice{
			Name:        dv.Name,
			IP:          dv.IP,
			MAC:         dv.MAC,
			ProfileName: dv.Profile,
			Owner:       dv.Owner,
		})
	}

	for _, u := range d.Users {
		data.Users = append(data.Users, store.ImportUser{
			Username:    u.Username,
			Role:        u.Role,
			ProfileName: u.Profile,
		})
	}

	return st.ReplaceAll(data)
}

func catalogEntry(name string, def ListDef) store.BlocklistEntry {
	e := store.BlocklistEntry{Key: name, Label: name, Kind: "hosts", Items: def.Items}
	e.URL = primaryURL(def.Items)
	return e
}

func allowCatalogEntry(name string, def ListDef) store.AllowlistEntry {
	e := store.AllowlistEntry{Key: name, Label: name, Kind: "hosts", Items: def.Items}
	e.URL = primaryURL(def.Items)
	return e
}

// primaryURL returns the first URL in a definition, for the legacy url column.
func primaryURL(items []string) string {
	for _, it := range items {
		if listIsURL(it) {
			return it
		}
	}
	return ""
}

func splitAllow(allow string) (start, end string) {
	parts := strings.SplitN(allow, "-", 2)
	if len(parts) != 2 {
		return "", ""
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
}

func sortedKeys(m map[string]ListDef) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
