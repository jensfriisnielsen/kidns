package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// ImportProfile is a profile plus its resolved list assignments and schedule, as
// produced from the git-synced state document. Lists are referenced by their
// catalog KEY (the document's map key), resolved to ids during ReplaceAll.
type ImportProfile struct {
	Name            string
	TechnitiumGroup string
	Description     string
	IsUnrestricted  bool
	CustomBlocked   []string
	CustomAllowed   []string
	BlocklistKeys   []string
	AllowlistKeys   []string
	Schedules       []ScheduleWindow
}

// ImportDevice is a device whose profile is referenced by NAME (the document's
// key); ReplaceAll resolves it to the profile id.
type ImportDevice struct {
	Name        string
	IP          string
	MAC         string
	ProfileName string
	// Owner is a username (the document references users by name).
	Owner string
}

// ImportUser is a user from the state document. PasswordHash/OIDCSubject are
// internal and never come from the document (they are preserved separately, if
// at all, by the caller).
type ImportUser struct {
	Username    string
	Role        string
	ProfileName string
}

// ImportData is a complete, self-contained snapshot used to rebuild the policy
// tables (disaster-recovery import of the state document).
type ImportData struct {
	KillSwitch KillSwitch
	Blocklists []BlocklistEntry
	Allowlists []AllowlistEntry
	Profiles   []ImportProfile
	Devices    []ImportDevice
	Users      []ImportUser
}

// ReplaceAll atomically swaps the entire policy state (lists, profiles,
// schedules, devices, kill switch) for the supplied snapshot, in a single
// transaction. Overrides are transient runtime state and are dropped (their rows
// cascade away with the profiles). Devices kept their MAC/ip; users are not yet
// persisted (see the state package's schema notes).
func (s *Store) ReplaceAll(d ImportData) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Clear first. Deleting profiles cascades schedules/overrides and the join
	// rows; the explicit deletes keep the intent obvious and defend against a
	// missing cascade.
	for _, stmt := range []string{
		`DELETE FROM profile_blocklists`,
		`DELETE FROM profile_allowlists`,
		`DELETE FROM user_source_ips`,
		`DELETE FROM users`,
		`DELETE FROM devices`,
		`DELETE FROM blocklist_catalog`,
		`DELETE FROM allowlist_catalog`,
		`DELETE FROM profiles`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("clearing state (%s): %w", stmt, err)
		}
	}

	var endsAt sql.NullString
	if d.KillSwitch.EndsAt != nil {
		endsAt = sql.NullString{String: formatTime(*d.KillSwitch.EndsAt), Valid: true}
	}
	if _, err := tx.Exec(
		`UPDATE kill_switch SET active = ?, ends_at = ?, reason = ? WHERE id = 1`,
		boolToInt(d.KillSwitch.Active), endsAt, d.KillSwitch.Reason,
	); err != nil {
		return fmt.Errorf("writing kill switch: %w", err)
	}

	blocklistID := make(map[string]int64, len(d.Blocklists))
	for _, e := range d.Blocklists {
		res, err := tx.Exec(
			`INSERT INTO blocklist_catalog (key, label, category, url, kind, items) VALUES (?, ?, ?, ?, ?, ?)`,
			e.Key, e.Label, e.Category, e.URL, e.Kind, encodeItems(e.Items),
		)
		if err != nil {
			return fmt.Errorf("inserting blocklist %q: %w", e.Key, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		blocklistID[e.Key] = id
	}

	allowlistID := make(map[string]int64, len(d.Allowlists))
	for _, e := range d.Allowlists {
		res, err := tx.Exec(
			`INSERT INTO allowlist_catalog (key, label, category, url, kind, items) VALUES (?, ?, ?, ?, ?, ?)`,
			e.Key, e.Label, e.Category, e.URL, e.Kind, encodeItems(e.Items),
		)
		if err != nil {
			return fmt.Errorf("inserting allowlist %q: %w", e.Key, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		allowlistID[e.Key] = id
	}

	now := formatTime(time.Now())
	profileID := make(map[string]int64, len(d.Profiles))
	for _, p := range d.Profiles {
		blocked, err := json.Marshal(nonNilSlice(p.CustomBlocked))
		if err != nil {
			return err
		}
		allowed, err := json.Marshal(nonNilSlice(p.CustomAllowed))
		if err != nil {
			return err
		}
		res, err := tx.Exec(
			`INSERT INTO profiles (name, technitium_group, description, is_unrestricted, custom_blocked_domains, custom_allowed_domains, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			p.Name, p.TechnitiumGroup, p.Description, boolToInt(p.IsUnrestricted), string(blocked), string(allowed), now, now,
		)
		if err != nil {
			return fmt.Errorf("inserting profile %q: %w", p.Name, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		profileID[p.Name] = id

		for _, key := range p.BlocklistKeys {
			bid, ok := blocklistID[key]
			if !ok {
				return fmt.Errorf("profile %q references unknown blocklist %q", p.Name, key)
			}
			if _, err := tx.Exec(`INSERT INTO profile_blocklists (profile_id, blocklist_id) VALUES (?, ?)`, id, bid); err != nil {
				return err
			}
		}
		for _, key := range p.AllowlistKeys {
			aid, ok := allowlistID[key]
			if !ok {
				return fmt.Errorf("profile %q references unknown allowlist %q", p.Name, key)
			}
			if _, err := tx.Exec(`INSERT INTO profile_allowlists (profile_id, allowlist_id) VALUES (?, ?)`, id, aid); err != nil {
				return err
			}
		}
		for _, w := range p.Schedules {
			if _, err := tx.Exec(
				`INSERT INTO schedules (profile_id, day_of_week, start_time, end_time) VALUES (?, ?, ?, ?)`,
				id, w.DayOfWeek, w.StartTime, w.EndTime,
			); err != nil {
				return err
			}
		}
	}

	for _, u := range d.Users {
		var pid any
		if u.ProfileName != "" {
			id, ok := profileID[u.ProfileName]
			if !ok {
				return fmt.Errorf("user %q references unknown profile %q", u.Username, u.ProfileName)
			}
			pid = id
		}
		role := u.Role
		if role == "" {
			role = RoleUser
		}
		if _, err := tx.Exec(
			`INSERT INTO users (username, role, profile_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			u.Username, role, pid, now, now,
		); err != nil {
			return fmt.Errorf("inserting user %q: %w", u.Username, err)
		}
	}

	for _, dv := range d.Devices {
		pid, ok := profileID[dv.ProfileName]
		if !ok {
			return fmt.Errorf("device %q references unknown profile %q", dv.Name, dv.ProfileName)
		}
		if _, err := tx.Exec(
			`INSERT INTO devices (name, ip, mac, profile_id, owner, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			dv.Name, dv.IP, dv.MAC, pid, dv.Owner, now, now,
		); err != nil {
			return fmt.Errorf("inserting device %q: %w", dv.Name, err)
		}
	}

	return tx.Commit()
}
