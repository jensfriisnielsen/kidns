package api

import (
	"net/http"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

type blocklistCatalogRequest struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Category string `json:"category"`
	URL      string `json:"url"`
	Kind     string `json:"kind"` // "hosts" | "adblock"
}

func (s *Server) listBlocklistCatalog(w http.ResponseWriter, r *http.Request) {
	entries, err := s.st.ListBlocklistCatalog()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

// upsertBlocklistCatalogEntry lets you seed/curate the catalog of available blocklists
// (see README.md for suggested starter URLs) - this is admin curation of the catalog
// itself, separate from assigning entries to a profile (PUT /profiles/{id}/blocklists).
func (s *Server) upsertBlocklistCatalogEntry(w http.ResponseWriter, r *http.Request) {
	var req blocklistCatalogRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Key == "" || req.URL == "" || (req.Kind != "hosts" && req.Kind != "adblock") {
		writeError(w, http.StatusBadRequest, `key, url, and kind ("hosts" or "adblock") are required`)
		return
	}

	entry := &store.BlocklistEntry{
		Key:      req.Key,
		Label:    req.Label,
		Category: req.Category,
		URL:      req.URL,
		Kind:     req.Kind,
	}
	if err := s.st.UpsertBlocklistCatalogEntry(entry); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, entry)
}
