package api

import (
	"errors"
	"net/http"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

type deviceRequest struct {
	Name      string `json:"name"`
	IP        string `json:"ip"`
	MAC       string `json:"mac"`
	ProfileID int64  `json:"profile_id"`
}

type profileRefRequest struct {
	ProfileID int64 `json:"profile_id"`
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.st.ListDevices()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, devices)
}

func (s *Server) createDevice(w http.ResponseWriter, r *http.Request) {
	var req deviceRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" || req.IP == "" || req.ProfileID == 0 {
		writeError(w, http.StatusBadRequest, "name, ip, and profile_id are required")
		return
	}

	profile, err := s.st.GetProfile(req.ProfileID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "profile_id does not exist")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	d := &store.Device{Name: req.Name, IP: req.IP, MAC: req.MAC, ProfileID: req.ProfileID}
	if err := s.st.CreateDevice(d); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := s.tc.SetDeviceMapping(r.Context(), d.IP, profile.TechnitiumGroup); err != nil {
		writeError(w, http.StatusBadGateway, "device saved, but failed to update Technitium: "+err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) getDevice(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	d, err := s.st.GetDevice(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "device not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) updateDevice(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	d, err := s.st.GetDevice(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "device not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var req deviceRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	oldIP := d.IP
	if req.Name != "" {
		d.Name = req.Name
	}
	if req.IP != "" {
		d.IP = req.IP
	}
	d.MAC = req.MAC
	if req.ProfileID != 0 {
		d.ProfileID = req.ProfileID
	}

	profile, err := s.st.GetProfile(d.ProfileID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "profile_id does not exist")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := s.st.UpdateDevice(d); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if oldIP != d.IP {
		if err := s.tc.RemoveDeviceMapping(r.Context(), oldIP); err != nil {
			writeError(w, http.StatusBadGateway, "device saved, but failed to clear old Technitium mapping: "+err.Error())
			return
		}
	}
	if err := s.tc.SetDeviceMapping(r.Context(), d.IP, profile.TechnitiumGroup); err != nil {
		writeError(w, http.StatusBadGateway, "device saved, but failed to update Technitium: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, d)
}

func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	d, err := s.st.GetDevice(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "device not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := s.st.DeleteDevice(id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.tc.RemoveDeviceMapping(r.Context(), d.IP); err != nil {
		writeError(w, http.StatusBadGateway, "device deleted, but failed to clear Technitium mapping: "+err.Error())
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}

// switchDeviceProfile is the one-click "change which profile this device uses" action.
func (s *Server) switchDeviceProfile(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	d, err := s.st.GetDevice(id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "device not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var req profileRefRequest
	if err := readJSON(r, &req); err != nil || req.ProfileID == 0 {
		writeError(w, http.StatusBadRequest, "profile_id is required")
		return
	}

	profile, err := s.st.GetProfile(req.ProfileID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "profile_id does not exist")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := s.st.SetDeviceProfile(id, req.ProfileID); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if err := s.tc.SetDeviceMapping(r.Context(), d.IP, profile.TechnitiumGroup); err != nil {
		writeError(w, http.StatusBadGateway, "profile switched, but failed to update Technitium: "+err.Error())
		return
	}

	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "profile": profile})
}
