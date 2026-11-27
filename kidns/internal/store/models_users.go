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

const userColumns = "id, username, role, profile_id, oidc_subject, password_hash, created_at, updated_at"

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

func (s *Store) CreateUser(u *User) error {
	if u.Role == "" {
		u.Role = RoleUser
	}
	now := formatTime(time.Now())
	res, err := s.db.Exec(
		`INSERT INTO users (username, role, profile_id, oidc_subject, password_hash, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		u.Username, u.Role, nullInt64(u.ProfileID), nullIfEmpty(u.OIDCSubject), u.PasswordHash, now, now,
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
	return nil
}

func (s *Store) GetUser(id int64) (*User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userColumns+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) GetUserByUsername(username string) (*User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userColumns+` FROM users WHERE username = ?`, username))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) GetUserByOIDCSubject(subject string) (*User, error) {
	if subject == "" {
		return nil, ErrNotFound
	}
	u, err := scanUser(s.db.QueryRow(`SELECT `+userColumns+` FROM users WHERE oidc_subject = ?`, subject))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`SELECT ` + userColumns + ` FROM users ORDER BY username`)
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

func (s *Store) UpdateUser(u *User) error {
	if u.Role == "" {
		u.Role = RoleUser
	}
	now := formatTime(time.Now())
	_, err := s.db.Exec(
		`UPDATE users SET username = ?, role = ?, profile_id = ?, oidc_subject = ?, password_hash = ?, updated_at = ? WHERE id = ?`,
		u.Username, u.Role, nullInt64(u.ProfileID), nullIfEmpty(u.OIDCSubject), u.PasswordHash, now, u.ID,
	)
	if err == nil {
		u.UpdatedAt, _ = parseTime(now)
	}
	return err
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
		`SELECT `+prefixColumns("u", userColumns)+`
		 FROM user_source_ips s JOIN users u ON u.id = s.user_id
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

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// prefixColumns qualifies a comma-separated column list with a table alias.
func prefixColumns(alias, cols string) string {
	out := make([]string, 0, 8)
	start := 0
	for i := 0; i <= len(cols); i++ {
		if i == len(cols) || cols[i] == ',' {
			col := cols[start:i]
			start = i + 1
			trimmed := ""
			for _, r := range col {
				if r != ' ' {
					trimmed += string(r)
				}
			}
			if trimmed != "" {
				out = append(out, fmt.Sprintf("%s.%s", alias, trimmed))
			}
		}
	}
	joined := ""
	for i, c := range out {
		if i > 0 {
			joined += ", "
		}
		joined += c
	}
	return joined
}
