package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var ErrNotFound = errors.New("not found")

var (
	ErrNameTaken = errors.New("name already in use")
	ErrIPTaken   = errors.New("ip already in use")
)

// Fixed-width (always 9 fractional digits, zero-padded - note the zeros rather than
// RFC3339Nano's trailing-zero-trimming nines) so that timestamps remain correctly
// lexicographically sortable as plain TEXT in SQLite (used by GetActiveOverride's range
// comparison and the ORDER BY ... DESC queries below).
const timeLayout = "2006-01-02T15:04:05.000000000Z"

func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

// parseTime accepts our own fixed-width format plus RFC3339Nano/RFC3339, since SQL-side
// DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')) values (3-digit fractional seconds) are
// a different but RFC3339-compatible width.
func parseTime(s string) (time.Time, error) {
	if t, err := time.Parse(timeLayout, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

// ---------- Profiles ----------

type Profile struct {
	ID                   int64    `json:"id"`
	Name                 string   `json:"name"`
	TechnitiumGroup      string   `json:"technitium_group"`
	Description          string   `json:"description"`
	IsUnrestricted       bool     `json:"is_unrestricted"`
	CustomBlockedDomains []string `json:"custom_blocked_domains"`
	CustomAllowedDomains []string `json:"custom_allowed_domains"`
	// Owners are the usernames this profile belongs to (see profile_owners); a
	// profile has at least one owner in normal use, and its owners are the people
	// allowed to edit it in the web UI. Populated by GetProfile/ListProfiles.
	Owners    []string  `json:"owners,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func scanProfile(row interface {
	Scan(dest ...any) error
}) (*Profile, error) {
	var p Profile
	var isUnrestricted int
	var blocked, allowed string
	var createdAt, updatedAt string
	err := row.Scan(&p.ID, &p.Name, &p.TechnitiumGroup, &p.Description, &isUnrestricted, &blocked, &allowed, &createdAt, &updatedAt)
	if err != nil {
		return nil, err
	}
	p.IsUnrestricted = isUnrestricted != 0
	if err := json.Unmarshal([]byte(blocked), &p.CustomBlockedDomains); err != nil {
		return nil, fmt.Errorf("decoding custom_blocked_domains: %w", err)
	}
	if err := json.Unmarshal([]byte(allowed), &p.CustomAllowedDomains); err != nil {
		return nil, fmt.Errorf("decoding custom_allowed_domains: %w", err)
	}
	if p.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	if p.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return nil, err
	}
	return &p, nil
}

const profileColumns = "id, name, technitium_group, description, is_unrestricted, custom_blocked_domains, custom_allowed_domains, created_at, updated_at"

func (s *Store) CreateProfile(p *Profile) error {
	blocked, err := json.Marshal(nonNilSlice(p.CustomBlockedDomains))
	if err != nil {
		return err
	}
	allowed, err := json.Marshal(nonNilSlice(p.CustomAllowedDomains))
	if err != nil {
		return err
	}
	now := formatTime(time.Now())
	res, err := s.db.Exec(
		`INSERT INTO profiles (name, technitium_group, description, is_unrestricted, custom_blocked_domains, custom_allowed_domains, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.Name, p.TechnitiumGroup, p.Description, boolToInt(p.IsUnrestricted), string(blocked), string(allowed), now, now,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	p.ID = id
	p.CreatedAt, _ = parseTime(now)
	p.UpdatedAt = p.CreatedAt
	return nil
}

func (s *Store) GetProfile(id int64) (*Profile, error) {
	row := s.db.QueryRow(`SELECT `+profileColumns+` FROM profiles WHERE id = ?`, id)
	p, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	owners, err := s.ProfileOwners(id)
	if err != nil {
		return nil, err
	}
	p.Owners = owners
	return p, nil
}

func (s *Store) ListProfiles() ([]Profile, error) {
	rows, err := s.db.Query(`SELECT ` + profileColumns + ` FROM profiles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Profile
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// One query for every profile's owners rather than one per row.
	owners, err := s.ownersByProfile()
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Owners = owners[out[i].ID]
	}
	return out, nil
}

func (s *Store) UpdateProfile(p *Profile) error {
	blocked, err := json.Marshal(nonNilSlice(p.CustomBlockedDomains))
	if err != nil {
		return err
	}
	allowed, err := json.Marshal(nonNilSlice(p.CustomAllowedDomains))
	if err != nil {
		return err
	}
	now := formatTime(time.Now())
	_, err = s.db.Exec(
		`UPDATE profiles SET name = ?, technitium_group = ?, description = ?, is_unrestricted = ?, custom_blocked_domains = ?, custom_allowed_domains = ?, updated_at = ? WHERE id = ?`,
		p.Name, p.TechnitiumGroup, p.Description, boolToInt(p.IsUnrestricted), string(blocked), string(allowed), now, p.ID,
	)
	if err == nil {
		p.UpdatedAt, _ = parseTime(now)
	}
	return err
}

func (s *Store) DeleteProfile(id int64) error {
	_, err := s.db.Exec(`DELETE FROM profiles WHERE id = ?`, id)
	return err
}

// ---------- Devices ----------

type Device struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	IP        string `json:"ip"`
	MAC       string `json:"mac"`
	ProfileID int64  `json:"profile_id"`
	// Owner is the username of the user this device belongs to ("" = unassigned).
	Owner     string    `json:"owner,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const deviceColumns = "id, name, ip, mac, profile_id, owner, created_at, updated_at"

func scanDevice(row interface {
	Scan(dest ...any) error
}) (*Device, error) {
	var d Device
	var profileID sql.NullInt64
	var createdAt, updatedAt string
	if err := row.Scan(&d.ID, &d.Name, &d.IP, &d.MAC, &profileID, &d.Owner, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	// A device may have no profile of its own (it then follows its owner's default,
	// then the service default); 0 is the house convention for "none".
	if profileID.Valid {
		d.ProfileID = profileID.Int64
	}
	var err error
	if d.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	if d.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return nil, err
	}
	return &d, nil
}

// checkDeviceUnique enforces the registry's two uniqueness rules (name is
// case-insensitive; ip is exact) for a create (excludeID 0) or an update
// (excludeID = the row being changed, so a row does not clash with itself).
func (s *Store) checkDeviceUnique(name, ip string, excludeID int64) error {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM devices WHERE name = ? COLLATE NOCASE AND id <> ? LIMIT 1`, name, excludeID).Scan(&id)
	if err == nil {
		return ErrNameTaken
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	err = s.db.QueryRow(`SELECT id FROM devices WHERE ip = ? AND id <> ? LIMIT 1`, ip, excludeID).Scan(&id)
	if err == nil {
		return ErrIPTaken
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}

func (s *Store) CreateDevice(d *Device) error {
	if d.Name == "" {
		d.Name = d.IP // the IP is the default name
	}
	if err := s.checkDeviceUnique(d.Name, d.IP, 0); err != nil {
		return err
	}
	now := formatTime(time.Now())
	res, err := s.db.Exec(
		`INSERT INTO devices (name, ip, mac, profile_id, owner, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		d.Name, d.IP, d.MAC, nullID(d.ProfileID), d.Owner, now, now,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	d.ID = id
	d.CreatedAt, _ = parseTime(now)
	d.UpdatedAt = d.CreatedAt
	return nil
}

func (s *Store) GetDevice(id int64) (*Device, error) {
	row := s.db.QueryRow(`SELECT `+deviceColumns+` FROM devices WHERE id = ?`, id)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

func (s *Store) GetDeviceByIP(ip string) (*Device, error) {
	row := s.db.QueryRow(`SELECT `+deviceColumns+` FROM devices WHERE ip = ?`, ip)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

func (s *Store) ListDevices() ([]Device, error) {
	rows, err := s.db.Query(`SELECT ` + deviceColumns + ` FROM devices ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

func (s *Store) UpdateDevice(d *Device) error {
	if d.Name == "" {
		d.Name = d.IP
	}
	if err := s.checkDeviceUnique(d.Name, d.IP, d.ID); err != nil {
		return err
	}
	now := formatTime(time.Now())
	_, err := s.db.Exec(
		`UPDATE devices SET name = ?, ip = ?, mac = ?, profile_id = ?, owner = ?, updated_at = ? WHERE id = ?`,
		d.Name, d.IP, d.MAC, nullID(d.ProfileID), d.Owner, now, d.ID,
	)
	if err == nil {
		d.UpdatedAt, _ = parseTime(now)
	}
	return err
}

// SetDeviceProfile points a device at a profile, or at none when profileID is 0
// (the device then follows its owner's default profile, then the service default).
func (s *Store) SetDeviceProfile(id int64, profileID int64) error {
	_, err := s.db.Exec(`UPDATE devices SET profile_id = ?, updated_at = ? WHERE id = ?`, nullID(profileID), formatTime(time.Now()), id)
	return err
}

func (s *Store) DeleteDevice(id int64) error {
	_, err := s.db.Exec(`DELETE FROM devices WHERE id = ?`, id)
	return err
}

// ---------- Blocklist catalog ----------

type BlocklistEntry struct {
	ID       int64  `json:"id"`
	Key      string `json:"key"`
	Label    string `json:"label"`
	Category string `json:"category"`
	URL      string `json:"url"`
	Kind     string `json:"kind"` // "hosts" | "adblock"
	// Items is the full definition (URLs and/or literal domains) when it is more
	// than just URL; URL keeps the primary URL for backward compatibility.
	Items []string `json:"items,omitempty"`
}

const blocklistColumns = "id, key, label, category, url, kind, items"

func (s *Store) ListBlocklistCatalog() ([]BlocklistEntry, error) {
	rows, err := s.db.Query(`SELECT ` + blocklistColumns + ` FROM blocklist_catalog ORDER BY category, label`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []BlocklistEntry
	for rows.Next() {
		var e BlocklistEntry
		var items string
		if err := rows.Scan(&e.ID, &e.Key, &e.Label, &e.Category, &e.URL, &e.Kind, &items); err != nil {
			return nil, err
		}
		e.Items = decodeItems(items)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) UpsertBlocklistCatalogEntry(e *BlocklistEntry) error {
	if e.Kind == "" {
		e.Kind = "hosts"
	}
	res, err := s.db.Exec(
		`INSERT INTO blocklist_catalog (key, label, category, url, kind, items) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET label = excluded.label, category = excluded.category, url = excluded.url, kind = excluded.kind, items = excluded.items`,
		e.Key, e.Label, e.Category, e.URL, e.Kind, encodeItems(e.Items),
	)
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil && id != 0 {
		e.ID = id
	}
	return nil
}

func (s *Store) GetProfileBlocklists(profileID int64) ([]BlocklistEntry, error) {
	rows, err := s.db.Query(
		`SELECT bc.id, bc.key, bc.label, bc.category, bc.url, bc.kind, bc.items
		 FROM blocklist_catalog bc
		 JOIN profile_blocklists pb ON pb.blocklist_id = bc.id
		 WHERE pb.profile_id = ?
		 ORDER BY bc.category, bc.label`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []BlocklistEntry
	for rows.Next() {
		var e BlocklistEntry
		var items string
		if err := rows.Scan(&e.ID, &e.Key, &e.Label, &e.Category, &e.URL, &e.Kind, &items); err != nil {
			return nil, err
		}
		e.Items = decodeItems(items)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) SetProfileBlocklists(profileID int64, blocklistIDs []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM profile_blocklists WHERE profile_id = ?`, profileID); err != nil {
		return err
	}
	for _, id := range blocklistIDs {
		if _, err := tx.Exec(`INSERT INTO profile_blocklists (profile_id, blocklist_id) VALUES (?, ?)`, profileID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---------- Schedule windows ----------

type ScheduleWindow struct {
	ID        int64  `json:"id"`
	ProfileID int64  `json:"profile_id"`
	DayOfWeek int    `json:"day_of_week"` // 0 = Sunday, matching Go's time.Weekday
	StartTime string `json:"start_time"`  // "HH:MM"
	EndTime   string `json:"end_time"`    // "HH:MM"
}

func (s *Store) ListScheduleWindows(profileID int64) ([]ScheduleWindow, error) {
	rows, err := s.db.Query(`SELECT id, profile_id, day_of_week, start_time, end_time FROM schedules WHERE profile_id = ? ORDER BY day_of_week, start_time`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ScheduleWindow
	for rows.Next() {
		var w ScheduleWindow
		if err := rows.Scan(&w.ID, &w.ProfileID, &w.DayOfWeek, &w.StartTime, &w.EndTime); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ReplaceScheduleWindows atomically replaces every window for a profile.
func (s *Store) ReplaceScheduleWindows(profileID int64, windows []ScheduleWindow) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM schedules WHERE profile_id = ?`, profileID); err != nil {
		return err
	}
	for _, w := range windows {
		if _, err := tx.Exec(
			`INSERT INTO schedules (profile_id, day_of_week, start_time, end_time) VALUES (?, ?, ?, ?)`,
			profileID, w.DayOfWeek, w.StartTime, w.EndTime,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) AddScheduleWindow(w *ScheduleWindow) error {
	res, err := s.db.Exec(`INSERT INTO schedules (profile_id, day_of_week, start_time, end_time) VALUES (?, ?, ?, ?)`, w.ProfileID, w.DayOfWeek, w.StartTime, w.EndTime)
	if err != nil {
		return err
	}
	w.ID, err = res.LastInsertId()
	return err
}

func (s *Store) DeleteScheduleWindow(id int64) error {
	_, err := s.db.Exec(`DELETE FROM schedules WHERE id = ?`, id)
	return err
}

// ---------- Overrides ----------

type Override struct {
	ID        int64     `json:"id"`
	ProfileID int64     `json:"profile_id"`
	Kind      string    `json:"kind"` // "pause" | "allow_until"
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
	Note      string    `json:"note"`
	Active    bool      `json:"active"`
}

func scanOverride(row interface {
	Scan(dest ...any) error
}) (*Override, error) {
	var o Override
	var active int
	var startsAt, endsAt string
	if err := row.Scan(&o.ID, &o.ProfileID, &o.Kind, &startsAt, &endsAt, &o.Note, &active); err != nil {
		return nil, err
	}
	o.Active = active != 0
	var err error
	if o.StartsAt, err = parseTime(startsAt); err != nil {
		return nil, err
	}
	if o.EndsAt, err = parseTime(endsAt); err != nil {
		return nil, err
	}
	return &o, nil
}

const overrideColumns = "id, profile_id, kind, starts_at, ends_at, note, active"

func (s *Store) CreateOverride(o *Override) error {
	res, err := s.db.Exec(
		`INSERT INTO overrides (profile_id, kind, starts_at, ends_at, note, active) VALUES (?, ?, ?, ?, ?, 1)`,
		o.ProfileID, o.Kind, formatTime(o.StartsAt), formatTime(o.EndsAt), o.Note,
	)
	if err != nil {
		return err
	}
	o.ID, err = res.LastInsertId()
	o.Active = true
	return err
}

func (s *Store) ListOverrides(profileID int64) ([]Override, error) {
	rows, err := s.db.Query(`SELECT `+overrideColumns+` FROM overrides WHERE profile_id = ? ORDER BY starts_at DESC`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Override
	for rows.Next() {
		o, err := scanOverride(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

func (s *Store) CancelOverride(id int64) error {
	_, err := s.db.Exec(`UPDATE overrides SET active = 0 WHERE id = ?`, id)
	return err
}

// GetActiveOverride returns the override (if any) that is active and covers `now`.
func (s *Store) GetActiveOverride(profileID int64, now time.Time) (*Override, error) {
	row := s.db.QueryRow(
		`SELECT `+overrideColumns+` FROM overrides
		 WHERE profile_id = ? AND active = 1 AND starts_at <= ? AND ends_at >= ?
		 ORDER BY ends_at DESC LIMIT 1`,
		profileID, formatTime(now), formatTime(now),
	)
	o, err := scanOverride(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return o, err
}

// ---------- Kill switch ----------

type KillSwitch struct {
	Active bool       `json:"active"`
	EndsAt *time.Time `json:"ends_at,omitempty"`
	Reason string     `json:"reason"`
}

func (s *Store) GetKillSwitch() (*KillSwitch, error) {
	var active int
	var endsAt sql.NullString
	var reason string
	err := s.db.QueryRow(`SELECT active, ends_at, reason FROM kill_switch WHERE id = 1`).Scan(&active, &endsAt, &reason)
	if err != nil {
		return nil, err
	}
	ks := &KillSwitch{Active: active != 0, Reason: reason}
	if endsAt.Valid && endsAt.String != "" {
		t, err := parseTime(endsAt.String)
		if err != nil {
			return nil, err
		}
		ks.EndsAt = &t
	}
	return ks, nil
}

func (s *Store) SetKillSwitch(active bool, endsAt *time.Time, reason string) error {
	var endsAtStr sql.NullString
	if endsAt != nil {
		endsAtStr = sql.NullString{String: formatTime(*endsAt), Valid: true}
	}
	_, err := s.db.Exec(`UPDATE kill_switch SET active = ?, ends_at = ?, reason = ? WHERE id = 1`, boolToInt(active), endsAtStr, reason)
	return err
}

// ---------- Alerted events (ntfy dedup) ----------

type AlertedEvent struct {
	ID        int64     `json:"id"`
	ClientIP  string    `json:"client_ip"`
	QName     string    `json:"qname"`
	QType     string    `json:"qtype"`
	EventTS   time.Time `json:"event_ts"`
	AlertedAt time.Time `json:"alerted_at"`
}

// InsertAlertedIfNew records (clientIP, qname, qtype, eventTS) if not already present,
// returning true if this call actually inserted a new row (i.e. this is a genuinely new
// event worth alerting on, not a re-poll of the same log entry).
func (s *Store) InsertAlertedIfNew(clientIP, qname, qtype string, eventTS time.Time) (bool, error) {
	res, err := s.db.Exec(
		`INSERT OR IGNORE INTO alerted_events (client_ip, qname, qtype, event_ts) VALUES (?, ?, ?, ?)`,
		clientIP, qname, qtype, formatTime(eventTS),
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *Store) PruneAlertedEvents(olderThan time.Time) error {
	_, err := s.db.Exec(`DELETE FROM alerted_events WHERE event_ts < ?`, formatTime(olderThan))
	return err
}

func (s *Store) ListAlertedEvents(limit int) ([]AlertedEvent, error) {
	rows, err := s.db.Query(`SELECT id, client_ip, qname, qtype, event_ts, alerted_at FROM alerted_events ORDER BY event_ts DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AlertedEvent
	for rows.Next() {
		var e AlertedEvent
		var eventTS, alertedAt string
		if err := rows.Scan(&e.ID, &e.ClientIP, &e.QName, &e.QType, &eventTS, &alertedAt); err != nil {
			return nil, err
		}
		if e.EventTS, err = parseTime(eventTS); err != nil {
			return nil, err
		}
		if e.AlertedAt, err = parseTime(alertedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- Generic key/value (scheduler & alerter cursors) ----------

func (s *Store) GetKV(key string) (string, bool, error) {
	var value string
	err := s.db.QueryRow(`SELECT value FROM kv WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (s *Store) SetKV(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// ---------- helpers ----------

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
