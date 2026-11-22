package api

import (
	"net/http"
	"time"
)

type killSwitchRequest struct {
	Minutes int    `json:"minutes,omitempty"` // 0/omitted = indefinite, until explicitly resumed
	Reason  string `json:"reason"`
}

func (s *Server) getKillSwitch(w http.ResponseWriter, r *http.Request) {
	ks, err := s.st.GetKillSwitch()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ks)
}

// activateKillSwitch is the global "pause everything" one-tap action.
func (s *Server) activateKillSwitch(w http.ResponseWriter, r *http.Request) {
	var req killSwitchRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	var endsAt *time.Time
	if req.Minutes > 0 {
		t := time.Now().Add(time.Duration(req.Minutes) * time.Minute)
		endsAt = &t
	}

	if err := s.st.SetKillSwitch(true, endsAt, req.Reason); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) deactivateKillSwitch(w http.ResponseWriter, r *http.Request) {
	if err := s.st.SetKillSwitch(false, nil, ""); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
