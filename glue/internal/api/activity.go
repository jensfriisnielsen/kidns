package api

import (
	"net/http"
	"strconv"
	"time"
)

// getActivity proxies Technitium's query log, optionally filtered to one client IP.
// Query params: start, end (RFC3339, default to the last 24h), client_ip (optional).
func (s *Server) getActivity(w http.ResponseWriter, r *http.Request) {
	end := time.Now()
	start := end.Add(-24 * time.Hour)

	if v := r.URL.Query().Get("start"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "start must be RFC3339")
			return
		}
		start = t
	}
	if v := r.URL.Query().Get("end"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "end must be RFC3339")
			return
		}
		end = t
	}

	entries, err := s.tc.QueryLogs(r.Context(), start, end)
	if err != nil {
		writeError(w, http.StatusBadGateway, "querying technitium logs: "+err.Error())
		return
	}

	if clientIP := r.URL.Query().Get("client_ip"); clientIP != "" {
		filtered := entries[:0]
		for _, e := range entries {
			if e.ClientIP == clientIP {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	writeJSON(w, http.StatusOK, entries)
}

// getAlertHistory returns the record of alerts actually sent to ntfy (distinct from the
// raw query log: this is only genuinely-new, deduplicated violations).
func (s *Server) getAlertHistory(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}

	events, err := s.st.ListAlertedEvents(limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, events)
}
