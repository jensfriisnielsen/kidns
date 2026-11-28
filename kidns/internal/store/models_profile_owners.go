package store

import (
	"fmt"
	"sort"
)

// ---------- Profile ownership ----------
//
// A profile belongs to one or more people (its owners) and a person may own
// several profiles. Exactly one of a person's owned profiles is their DEFAULT -
// the profile a device they adopt at sign-in starts on. Ownership is the
// permission model for the web UI (see internal/webui): a profile's owners may
// edit it, and any owner may clone any profile into one of their own.

// OwnedProfile is one profile a person owns, with whether it is their default.
type OwnedProfile struct {
	Profile   Profile
	IsDefault bool
}

// SetUserProfiles replaces the set of profiles a person owns and which of them is
// their default, in one transaction. defaultID must be one of profileIDs; 0 means
// "the first one", and an empty set clears the person's ownership outright (their
// adopted devices then fall back to the service default profile).
func (s *Store) SetUserProfiles(userID int64, profileIDs []int64, defaultID int64) error {
	seen := make(map[int64]bool, len(profileIDs))
	ids := make([]int64, 0, len(profileIDs))
	for _, id := range profileIDs {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if defaultID == 0 && len(ids) > 0 {
		defaultID = ids[0]
	}
	if defaultID != 0 && !seen[defaultID] {
		return fmt.Errorf("store: default profile %d is not one of the owned profiles", defaultID)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM profile_owners WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, id := range ids {
		isDefault := 0
		if id == defaultID {
			isDefault = 1
		}
		if _, err := tx.Exec(
			`INSERT INTO profile_owners (profile_id, user_id, is_default) VALUES (?, ?, ?)`,
			id, userID, isDefault,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AddProfileOwner makes userID an owner of profileID. The profile also becomes
// their default when they own nothing yet - a person always has exactly one
// default as soon as they own anything.
func (s *Store) AddProfileOwner(profileID, userID int64) error {
	if profileID == 0 || userID == 0 {
		return fmt.Errorf("store: owner needs both a profile and a user (got %d, %d)", profileID, userID)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var existing int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM profile_owners WHERE profile_id = ? AND user_id = ?`, profileID, userID).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return tx.Commit()
	}
	var defaults int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM profile_owners WHERE user_id = ? AND is_default = 1`, userID).Scan(&defaults); err != nil {
		return err
	}
	isDefault := 0
	if defaults == 0 {
		isDefault = 1
	}
	if _, err := tx.Exec(
		`INSERT INTO profile_owners (profile_id, user_id, is_default) VALUES (?, ?, ?)`,
		profileID, userID, isDefault,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// SetUserDefaultProfile marks profileID as userID's default, adding the ownership
// row if they did not have one. Any previous default is cleared in the same
// transaction (the partial unique index allows exactly one per person).
func (s *Store) SetUserDefaultProfile(userID, profileID int64) error {
	if userID == 0 || profileID == 0 {
		return fmt.Errorf("store: default profile needs both a user and a profile (got %d, %d)", userID, profileID)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`UPDATE profile_owners SET is_default = 0 WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO profile_owners (profile_id, user_id, is_default) VALUES (?, ?, 1)
		 ON CONFLICT(profile_id, user_id) DO UPDATE SET is_default = 1`,
		profileID, userID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveProfileOwner drops an ownership row. When the row was the person's
// default, one of their remaining profiles is promoted so they never end up
// owning profiles without a default.
func (s *Store) RemoveProfileOwner(profileID, userID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM profile_owners WHERE profile_id = ? AND user_id = ?`, profileID, userID); err != nil {
		return err
	}
	var defaults int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM profile_owners WHERE user_id = ? AND is_default = 1`, userID).Scan(&defaults); err != nil {
		return err
	}
	if defaults == 0 {
		if _, err := tx.Exec(
			`UPDATE profile_owners SET is_default = 1 WHERE user_id = ? AND profile_id =
			   (SELECT MIN(profile_id) FROM profile_owners WHERE user_id = ?)`,
			userID, userID,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListUserProfiles returns the profiles a person owns, their default first and
// the rest by name.
func (s *Store) ListUserProfiles(userID int64) ([]OwnedProfile, error) {
	rows, err := s.db.Query(`SELECT profile_id, is_default FROM profile_owners WHERE user_id = ? ORDER BY profile_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type owned struct {
		id        int64
		isDefault bool
	}
	var ids []owned
	for rows.Next() {
		var o owned
		var flag int
		if err := rows.Scan(&o.id, &flag); err != nil {
			return nil, err
		}
		o.isDefault = flag != 0
		ids = append(ids, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]OwnedProfile, 0, len(ids))
	for _, o := range ids {
		p, err := s.GetProfile(o.id)
		if err != nil {
			return nil, err
		}
		out = append(out, OwnedProfile{Profile: *p, IsDefault: o.isDefault})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].IsDefault != out[b].IsDefault {
			return out[a].IsDefault
		}
		return out[a].Profile.Name < out[b].Profile.Name
	})
	return out, nil
}

// OwnedProfileIDs returns the ids of the profiles a person owns, ascending.
func (s *Store) OwnedProfileIDs(userID int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT profile_id FROM profile_owners WHERE user_id = ? ORDER BY profile_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// UserOwnsProfile reports whether a person owns a specific profile - the check the
// web UI makes before letting them edit it.
func (s *Store) UserOwnsProfile(profileID, userID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(1) FROM profile_owners WHERE profile_id = ? AND user_id = ?`, profileID, userID).Scan(&n)
	return n > 0, err
}

// UserOwnsAnyProfile reports whether a person owns at least one profile.
func (s *Store) UserOwnsAnyProfile(userID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(1) FROM profile_owners WHERE user_id = ?`, userID).Scan(&n)
	return n > 0, err
}

// ProfileOwners returns the usernames that own a profile, sorted.
func (s *Store) ProfileOwners(profileID int64) ([]string, error) {
	rows, err := s.db.Query(
		`SELECT u.username FROM profile_owners o JOIN users u ON u.id = o.user_id
		 WHERE o.profile_id = ? ORDER BY u.username`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// SetProfileOwners replaces the set of people who own a profile, in one
// transaction. A person's default flag is preserved while they still own the
// profile; when the profile that was someone's default slips out of their hands,
// another of their profiles is promoted so they never own profiles without one.
func (s *Store) SetProfileOwners(profileID int64, userIDs []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	wasDefault := map[int64]bool{}
	affected := map[int64]bool{}
	rows, err := tx.Query(`SELECT user_id, is_default FROM profile_owners WHERE profile_id = ?`, profileID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var uid int64
		var flag int
		if err := rows.Scan(&uid, &flag); err != nil {
			rows.Close()
			return err
		}
		affected[uid] = true
		if flag != 0 {
			wasDefault[uid] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	if _, err := tx.Exec(`DELETE FROM profile_owners WHERE profile_id = ?`, profileID); err != nil {
		return err
	}
	seen := map[int64]bool{}
	for _, uid := range userIDs {
		if uid == 0 || seen[uid] {
			continue
		}
		seen[uid] = true
		flag := 0
		if wasDefault[uid] {
			flag = 1
		}
		if _, err := tx.Exec(
			`INSERT INTO profile_owners (profile_id, user_id, is_default) VALUES (?, ?, ?)`,
			profileID, uid, flag,
		); err != nil {
			return err
		}
		affected[uid] = true
	}

	// Everyone who owns anything ends up with exactly one default.
	for uid := range affected {
		var defaults int
		if err := tx.QueryRow(`SELECT COUNT(1) FROM profile_owners WHERE user_id = ? AND is_default = 1`, uid).Scan(&defaults); err != nil {
			return err
		}
		if defaults > 0 {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE profile_owners SET is_default = 1 WHERE user_id = ? AND profile_id =
			   (SELECT MIN(profile_id) FROM profile_owners WHERE user_id = ?)`,
			uid, uid,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProfileOwnerIDs returns the user ids owning a profile, ascending.
func (s *Store) ProfileOwnerIDs(profileID int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT user_id FROM profile_owners WHERE profile_id = ? ORDER BY user_id`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ownersByProfile returns profile id -> sorted owner usernames, in one query, for
// the list views that render ownership (ListProfiles, the state snapshot).
func (s *Store) ownersByProfile() (map[int64][]string, error) {
	rows, err := s.db.Query(
		`SELECT o.profile_id, u.username FROM profile_owners o JOIN users u ON u.id = o.user_id
		 ORDER BY o.profile_id, u.username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = append(out[id], name)
	}
	return out, rows.Err()
}

// CloneProfile copies a profile's whole definition - description, unrestricted
// flag, custom domains, named lists and weekly schedule - into a NEW profile with
// the supplied name and Technitium group, owned by ownerID. The Technitium group
// is deliberately never shared: a clone is its own Advanced Blocking group, so
// retargeting one never disturbs the original's devices.
func (s *Store) CloneProfile(srcID int64, name, technitiumGroup string, ownerID int64) (*Profile, error) {
	src, err := s.GetProfile(srcID)
	if err != nil {
		return nil, err
	}
	blocklists, err := s.GetProfileBlocklists(srcID)
	if err != nil {
		return nil, err
	}
	allowlists, err := s.GetProfileAllowlists(srcID)
	if err != nil {
		return nil, err
	}
	windows, err := s.ListScheduleWindows(srcID)
	if err != nil {
		return nil, err
	}

	clone := &Profile{
		Name:                 name,
		TechnitiumGroup:      technitiumGroup,
		Description:          src.Description,
		IsUnrestricted:       src.IsUnrestricted,
		CustomBlockedDomains: append([]string(nil), src.CustomBlockedDomains...),
		CustomAllowedDomains: append([]string(nil), src.CustomAllowedDomains...),
	}
	if err := s.CreateProfile(clone); err != nil {
		return nil, err
	}

	blockIDs := make([]int64, 0, len(blocklists))
	for _, e := range blocklists {
		blockIDs = append(blockIDs, e.ID)
	}
	if err := s.SetProfileBlocklists(clone.ID, blockIDs); err != nil {
		return nil, err
	}
	allowIDs := make([]int64, 0, len(allowlists))
	for _, e := range allowlists {
		allowIDs = append(allowIDs, e.ID)
	}
	if err := s.SetProfileAllowlists(clone.ID, allowIDs); err != nil {
		return nil, err
	}
	if err := s.ReplaceScheduleWindows(clone.ID, windows); err != nil {
		return nil, err
	}
	if ownerID != 0 {
		if err := s.AddProfileOwner(clone.ID, ownerID); err != nil {
			return nil, err
		}
	}
	return clone, nil
}
