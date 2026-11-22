package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

type profileRequest struct {
	Name                 string   `json:"name"`
	TechnitiumGroup      string   `json:"technitium_group"`
	Description          string   `json:"description"`
	IsUnrestricted       bool     `json:"is_unrestricted"`
	CustomBlockedDomains []string `json:"custom_blocked_domains"`
	CustomAllowedDomains []string `json:"custom_allowed_domains"`
}

func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	profiles, err := s.st.ListProfiles()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, profiles)
}

func (s *Server) createProfile(w http.ResponseWriter, r *http.Request) {
	var req profileRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" || req.TechnitiumGroup == "" {
		writeError(w, http.StatusBadRequest, "name and technitium_group are required")
		return
	}

	p := &store.Profile{
		Name:                 req.Name,
		TechnitiumGroup:      req.TechnitiumGroup,
		Description:          req.Description,
		IsUnrestricted:       req.IsUnrestricted,
		CustomBlockedDomains: req.CustomBlockedDomains,
		CustomAllowedDomains: req.CustomAllowedDomains,
	}
	if err := s.st.CreateProfile(p); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) getProfile(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	p, err := s.st.GetProfile(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "profile not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) updateProfile(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	p, err := s.st.GetProfile(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "profile not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var req profileRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Name != "" {
		p.Name = req.Name
	}
	p.Description = req.Description
	p.IsUnrestricted = req.IsUnrestricted
	p.CustomBlockedDomains = req.CustomBlockedDomains
	p.CustomAllowedDomains = req.CustomAllowedDomains
	// Note: technitium_group is intentionally not changed after creation via this
	// endpoint - changing it would orphan the old Advanced Blocking group entry. Delete
	// and recreate the profile if you truly need to rename the underlying group.

	if err := s.st.UpdateProfile(p); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	if err := s.st.DeleteProfile(id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}

func (s *Server) getProfileStatus(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	p, err := s.st.GetProfile(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "profile not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	enableBlocking, activeOverride, err := s.sched.ComputeProfileState(*p, time.Now())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	ks, err := s.st.GetKillSwitch()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"profile_id":      p.ID,
		"enable_blocking": enableBlocking,
		"active_override": activeOverride,
		"kill_switch":     ks,
	})
}

func (s *Server) setProfileBlocklists(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req struct {
		BlocklistIDs []int64 `json:"blocklist_ids"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := s.st.SetProfileBlocklists(id, req.BlocklistIDs); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
