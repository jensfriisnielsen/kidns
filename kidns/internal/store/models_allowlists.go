package store

// ---------- Allowlist catalog ----------
//
// Mirrors the blocklist catalog exactly (see models.go) so a named list is a
// named list regardless of whether it blocks or allows.

type AllowlistEntry struct {
	ID       int64    `json:"id"`
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Category string   `json:"category"`
	URL      string   `json:"url"`
	Kind     string   `json:"kind"` // "hosts" | "adblock"
	Items    []string `json:"items,omitempty"`
}

const allowlistColumns = "id, key, label, category, url, kind, items"

func (s *Store) ListAllowlistCatalog() ([]AllowlistEntry, error) {
	rows, err := s.db.Query(`SELECT ` + allowlistColumns + ` FROM allowlist_catalog ORDER BY category, label`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AllowlistEntry
	for rows.Next() {
		var e AllowlistEntry
		var items string
		if err := rows.Scan(&e.ID, &e.Key, &e.Label, &e.Category, &e.URL, &e.Kind, &items); err != nil {
			return nil, err
		}
		e.Items = decodeItems(items)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) GetProfileAllowlists(profileID int64) ([]AllowlistEntry, error) {
	rows, err := s.db.Query(
		`SELECT ac.id, ac.key, ac.label, ac.category, ac.url, ac.kind, ac.items
		 FROM allowlist_catalog ac
		 JOIN profile_allowlists pa ON pa.allowlist_id = ac.id
		 WHERE pa.profile_id = ?
		 ORDER BY ac.category, ac.label`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []AllowlistEntry
	for rows.Next() {
		var e AllowlistEntry
		var items string
		if err := rows.Scan(&e.ID, &e.Key, &e.Label, &e.Category, &e.URL, &e.Kind, &items); err != nil {
			return nil, err
		}
		e.Items = decodeItems(items)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) SetProfileAllowlists(profileID int64, allowlistIDs []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM profile_allowlists WHERE profile_id = ?`, profileID); err != nil {
		return err
	}
	for _, id := range allowlistIDs {
		if _, err := tx.Exec(`INSERT INTO profile_allowlists (profile_id, allowlist_id) VALUES (?, ?)`, profileID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpsertAllowlistCatalogEntry(e *AllowlistEntry) error {
	if e.Kind == "" {
		e.Kind = "hosts"
	}
	res, err := s.db.Exec(
		`INSERT INTO allowlist_catalog (key, label, category, url, kind, items) VALUES (?, ?, ?, ?, ?, ?)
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
