package api

import (
	"net/http"
	"regexp"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

var hhmmPattern = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

type scheduleWindowRequest struct {
	DayOfWeek int    `json:"day_of_week"`
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
}

type replaceScheduleRequest struct {
	Windows []scheduleWindowRequest `json:"windows"`
}

// validWindow accepts a day 0-6 and two HH:MM times. start_time == end_time is rejected
// (a zero-length window); start_time > end_time is allowed and means the window wraps
// midnight (e.g. 21:00-06:00 belongs to its start day and runs into the next).
func validWindow(w scheduleWindowRequest) bool {
	return w.DayOfWeek >= 0 && w.DayOfWeek <= 6 &&
		hhmmPattern.MatchString(w.StartTime) &&
		hhmmPattern.MatchString(w.EndTime) &&
		w.StartTime != w.EndTime
}

const windowShape = "each window needs day_of_week 0-6 and HH:MM times with start_time != end_time (start after end wraps midnight)"

func (s *Server) getSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	windows, err := s.st.ListScheduleWindows(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, windows)
}

func (s *Server) replaceSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	var req replaceScheduleRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	windows := make([]store.ScheduleWindow, 0, len(req.Windows))
	for _, win := range req.Windows {
		if !validWindow(win) {
			writeError(w, http.StatusBadRequest, windowShape)
			return
		}
		windows = append(windows, store.ScheduleWindow{
			ProfileID: id,
			DayOfWeek: win.DayOfWeek,
			StartTime: win.StartTime,
			EndTime:   win.EndTime,
		})
	}

	if err := s.st.ReplaceScheduleWindows(id, windows); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) addScheduleWindow(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	var req scheduleWindowRequest
	if err := readJSON(r, &req); err != nil || !validWindow(req) {
		writeError(w, http.StatusBadRequest, windowShape)
		return
	}

	win := &store.ScheduleWindow{ProfileID: id, DayOfWeek: req.DayOfWeek, StartTime: req.StartTime, EndTime: req.EndTime}
	if err := s.st.AddScheduleWindow(win); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusCreated, win)
}

func (s *Server) deleteScheduleWindow(w http.ResponseWriter, r *http.Request) {
	windowID, err := idParam(r, "windowId")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid window id")
		return
	}
	if err := s.st.DeleteScheduleWindow(windowID); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.applyNowBestEffort(r)
	writeJSON(w, http.StatusNoContent, nil)
}
