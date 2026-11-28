package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ---------- Users ----------

// Roles. Only two: everything that is not an admin is a plain user.
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

// User is a person who can sign in. Identity comes from OIDC (OIDCSubject) with
// an optional local password (PasswordHash) as break-glass; neither is ever
// exported to the git state document.
//
// ProfileID is the person's DEFAULT profile - the one a device they adopt at
// sign-in starts on. It is not a column any more: it is the `is_default` row in
// profile_owners, joined in by every read (see userSelect). The person's full set
// of profiles is what they own (ListUserProfiles).
type User struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	Role         string `json:"role"`
	ProfileID    *int64 `json:"profile_id,omitempty"`
	OIDCSubject  string `json:"-"` // never serialised outward
	PasswordHash string `json:"-"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// userSelect is the one SELECT every user read uses: the user's columns plus the
// profile they have marked as their default. Keeping it in one place is what lets
// scanUser stay a plain eight-column Scan.
const userSelect = `SELECT u.id, u.username, u.role, d.profile_id, u.oidc_subject, u.password_hash, u.created_at, u.updated_at
	 FROM users u LEFT JOIN profile_owners d ON d.user_id = u.id AND d.is_default = 1`

func scanUser(row interface {
	Scan(dest ...any) error
}) (*User, error) {
	var u User
	var profileID sql.NullInt64
	var oidcSubject sql.NullString
	var createdAt, updatedAt string
	if err := row.Scan(&u.ID, &u.Username, &u.Role, &profileID, &oidcSubject, &u.PasswordHash, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	if profileID.Valid {
		id := profileID.Int64
		u.ProfileID = &id
	}
	if oidcSubject.Valid {
		u.OIDCSubject = oidcSubject.String
	}
	var err error
	if u.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	if u.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return nil, err
	}
	return &u, nil
}

// CreateUser inserts a person. A non-nil ProfileID records that profile as owned
// and default for them, so a caller that knows the person's starting profile (the
// first-OIDC-login provisioning path) needs no second call.
func (s *Store) CreateUser(u *User) error {
	if u.Role == "" {
		u.Role = RoleUser
	}
	now := formatTime(time.Now())
	res, err := s.db.Exec(
		`INSERT INTO users (username, role, oidc_subject, password_hash, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		u.Username, u.Role, nullIfEmpty(u.OIDCSubject), u.PasswordHash, now, now,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	u.ID = id
	u.CreatedAt, _ = parseTime(now)
	u.UpdatedAt = u.CreatedAt
	if u.ProfileID != nil {
		return s.AddProfileOwner(*u.ProfileID, u.ID)
	}
	return nil
}

func (s *Store) GetUser(id int64) (*User, error) {
	u, err := scanUser(s.db.QueryRow(userSelect+` WHERE u.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) GetUserByUsername(username string) (*User, error) {
	u, err := scanUser(s.db.QueryRow(userSelect+` WHERE u.username = ?`, username))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) GetUserByOIDCSubject(subject string) (*User, error) {
	if subject == "" {
		return nil, ErrNotFound
	}
	u, err := scanUser(s.db.QueryRow(userSelect+` WHERE u.oidc_subject = ?`, subject))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(userSelect + ` ORDER BY u.username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// UpdateUser writes a person's own columns. Their profile set is managed through
// AddProfileOwner/SetUserProfiles instead: a non-nil ProfileID is recorded as
// their default (the provisioning path relies on that), a nil one leaves the
// existing ownership alone rather than silently clearing it.
func (s *Store) UpdateUser(u *User) error {
	if u.Role == "" {
		u.Role = RoleUser
	}
	now := formatTime(time.Now())
	_, err := s.db.Exec(
		`UPDATE users SET username = ?, role = ?, oidc_subject = ?, password_hash = ?, updated_at = ? WHERE id = ?`,
		u.Username, u.Role, nullIfEmpty(u.OIDCSubject), u.PasswordHash, now, u.ID,
	)
	if err != nil {
		return err
	}
	u.UpdatedAt, _ = parseTime(now)
	if u.ProfileID != nil {
		return s.SetUserDefaultProfile(u.ID, *u.ProfileID)
	}
	return nil
}

func (s *Store) DeleteUser(id int64) error {
	_, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, id)
	return err
}

// SetUserOIDCSubject binds a user to an OIDC subject (login-time provisioning).
func (s *Store) SetUserOIDCSubject(id int64, subject string) error {
	_, err := s.db.Exec(`UPDATE users SET oidc_subject = ?, updated_at = ? WHERE id = ?`, subject, formatTime(time.Now()), id)
	return err
}

// SetUserRole changes a user's role. Only the two known roles are accepted, so a
// bad form value can never write an arbitrary string into the column. Changing a
// role does not touch any live session (roles are copied into the session at
// login), so the affected person picks up the new role on their next sign-in.
func (s *Store) SetUserRole(id int64, role string) error {
	if role != RoleAdmin && role != RoleUser {
		return fmt.Errorf("store: unknown role %q", role)
	}
	_, err := s.db.Exec(`UPDATE users SET role = ?, updated_at = ? WHERE id = ?`, role, formatTime(time.Now()), id)
	return err
}

// ---------- Source IP tracking ----------

// SourceIP is one address a user has been seen at.
type SourceIP struct {
	IP        string    `json:"ip"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// RecordSourceIP notes that userID was seen at ip. Repeated sightings only move
// last_seen, so the table stays one row per (user, address).
func (s *Store) RecordSourceIP(userID int64, ip string, now time.Time) error {
	if ip == "" {
		return nil
	}
	ts := formatTime(now)
	_, err := s.db.Exec(
		`INSERT INTO user_source_ips (user_id, ip, first_seen, last_seen) VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_id, ip) DO UPDATE SET last_seen = excluded.last_seen`,
		userID, ip, ts, ts,
	)
	return err
}

func (s *Store) ListSourceIPs(userID int64) ([]SourceIP, error) {
	rows, err := s.db.Query(`SELECT ip, first_seen, last_seen FROM user_source_ips WHERE user_id = ? ORDER BY last_seen DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SourceIP
	for rows.Next() {
		var e SourceIP
		var first, last string
		if err := rows.Scan(&e.IP, &first, &last); err != nil {
			return nil, err
		}
		var err error
		if e.FirstSeen, err = parseTime(first); err != nil {
			return nil, err
		}
		if e.LastSeen, err = parseTime(last); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ForgetSourceIP drops one address from a user's tracked set.
func (s *Store) ForgetSourceIP(userID int64, ip string) error {
	_, err := s.db.Exec(`DELETE FROM user_source_ips WHERE user_id = ? AND ip = ?`, userID, ip)
	return err
}

// GetUserBySourceIP resolves an address back to the user most recently seen at
// it, which is how a device's owner can be inferred from the network.
func (s *Store) GetUserBySourceIP(ip string) (*User, error) {
	u, err := scanUser(s.db.QueryRow(
		`SELECT u.id, u.username, u.role, d.profile_id, u.oidc_subject, u.password_hash, u.created_at, u.updated_at
		 FROM user_source_ips s
		 JOIN users u ON u.id = s.user_id
		 LEFT JOIN profile_owners d ON d.user_id = u.id AND d.is_default = 1
		 WHERE s.ip = ? ORDER BY s.last_seen DESC LIMIT 1`, ip))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

// ---------- helpers ----------

func nullInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// nullID maps the house convention "0 means no profile" onto a NULL column.
func nullID(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
