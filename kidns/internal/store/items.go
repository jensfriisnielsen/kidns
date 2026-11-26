package store

import "encoding/json"

// encodeItems / decodeItems convert a named list definition (a set of URLs and/or
// literal domains) to and from the JSON blob stored in the `items` columns.
// An empty/nil slice is stored as "" so legacy rows (and simple single-URL lists)
// stay identical to the pre-items schema.
func encodeItems(items []string) string {
	if len(items) == 0 {
		return ""
	}
	b, err := json.Marshal(items)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeItems is lenient: a malformed or empty value yields nil rather than an
// error, so a corrupt row degrades to "fall back to the url column".
func decodeItems(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil
	}
	return out
}
