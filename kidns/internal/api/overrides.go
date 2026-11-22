package api

import (
	"net/http"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

// createOverrideRequest supports two shapes, matching the product requirement of a quick
// "pause N minutes" button and an "allow until a specific time" button:
//
//	{"kind": "pause", "minutes": 30, "note": "movie night"}
//	{"kind": "allow_until", "until": "2026-11-22T20:00:00Z", "note": "homework done early"}
type createOverrideRequest struct {
	Kind    string `json:"kind"`
	Minutes int    `json:"minutes,omitempty"`
	Until   string `json:"until,omitempty"`
	Note    string `json:"note"`
}

func (s *Server) listOverrides(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	overrides, err := s.st.ListOverrides(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, overrides)
}

func (s *Server) createOverride(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	var req createOverrideRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	now := time.Now()
	var endsAt time.Time
	switch req.Kind {
	case "pause":
		if req.Minutes <= 0 {
			writeError(w, http.StatusBadRequest, "minutes must be > 0 for a pause override")
			return
		}
		endsAt = now.Add(time.Duration(req.Minutes) * time.Minute)
	case "allow_until":
		t, err := time.Parse(time.RFC3339, req.Until)
		if err != nil {
			writeError(w, http.StatusBadRequest, "until must be an RFC3339 timestamp")
			return
		}
		if !t.After(now) {
			writeError(w, http.StatusBadRequest, "until must be in the future")
			return
		}
		endsAt = t
	default:
		writeError(w, http.StatusBadRequest, `kind must be "pause" or "allow_until"`)
		return
	}

	ov := &store.Override{
		ProfileID: id,
		Kind:      req.Kind,
		StartsAt:  now,
		EndsAt:    endsAt,
		Note:      req.Note,
	}
	if err := s.st.CreateOverride(ov); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusCreated, ov)
}

func (s *Server) cancelOverride(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.st.CancelOverride(id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusNoContent, nil)
}
