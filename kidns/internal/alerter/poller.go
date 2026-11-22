// Package alerter polls Technitium's query log for newly-blocked queries from
// non-unrestricted devices and pushes a deduplicated real-time alert to ntfy.
package alerter

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

const cursorKey = "log_poll_cursor"

type Alerter struct {
	st       *store.Store
	tc       *technitium.Client
	interval time.Duration

	ntfyURL       string
	ntfyTopic     string
	ntfyAuthToken string
	httpClient    *http.Client
}

func New(st *store.Store, tc *technitium.Client, ntfyURL, ntfyTopic, ntfyAuthToken string, interval time.Duration) *Alerter {
	return &Alerter{
		st:            st,
		tc:            tc,
		interval:      interval,
		ntfyURL:       strings.TrimRight(ntfyURL, "/"),
		ntfyTopic:     ntfyTopic,
		ntfyAuthToken: ntfyAuthToken,
		httpClient:    &http.Client{Timeout: 10 * time.Second},
	}
}

func (a *Alerter) Run(ctx context.Context) {
	t := time.NewTicker(a.interval)
	defer t.Stop()

	lastPrune := time.Time{}

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := a.pollOnce(ctx); err != nil {
				log.Printf("alerter: poll failed: %v", err)
			}
			if time.Since(lastPrune) > 24*time.Hour {
				if err := a.st.PruneAlertedEvents(time.Now().AddDate(0, 0, -7)); err != nil {
					log.Printf("alerter: pruning alerted_events failed: %v", err)
				}
				lastPrune = time.Now()
			}
		}
	}
}

func (a *Alerter) pollOnce(ctx context.Context) error {
	now := time.Now()

	cursor := now.Add(-10 * time.Minute) // first-ever run: look back a bounded window, not all history
	if cursorStr, ok, err := a.st.GetKV(cursorKey); err != nil {
		return fmt.Errorf("reading log poll cursor: %w", err)
	} else if ok {
		if t, err := time.Parse(time.RFC3339Nano, cursorStr); err == nil {
			cursor = t
		}
	}

	// Overlap the window by 2x the poll interval to tolerate log-flush delay/clock skew;
	// InsertAlertedIfNew's uniqueness constraint is what actually prevents double-alerting
	// on entries we see again inside the overlap.
	windowStart := cursor.Add(-2 * a.interval)

	entries, err := a.tc.QueryLogs(ctx, windowStart, now)
	if err != nil {
		return fmt.Errorf("querying technitium logs: %w", err)
	}

	devices, err := a.st.ListDevices()
	if err != nil {
		return fmt.Errorf("listing devices: %w", err)
	}
	deviceByIP := make(map[string]store.Device, len(devices))
	for _, d := range devices {
		deviceByIP[d.IP] = d
	}

	profiles, err := a.st.ListProfiles()
	if err != nil {
		return fmt.Errorf("listing profiles: %w", err)
	}
	profileByID := make(map[int64]store.Profile, len(profiles))
	for _, p := range profiles {
		profileByID[p.ID] = p
	}

	var maxTS time.Time
	for _, e := range entries {
		if e.Timestamp.After(maxTS) {
			maxTS = e.Timestamp
		}
		if !e.Blocked {
			continue
		}

		dev, hasDevice := deviceByIP[e.ClientIP]
		profileName := "unknown device"
		isUnrestricted := false
		if hasDevice {
			if p, ok := profileByID[dev.ProfileID]; ok {
				profileName = p.Name
				isUnrestricted = p.IsUnrestricted
			}
		}
		if isUnrestricted {
			continue
		}

		isNew, err := a.st.InsertAlertedIfNew(e.ClientIP, e.QName, e.QType, e.Timestamp)
		if err != nil {
			log.Printf("alerter: recording alerted event: %v", err)
			continue
		}
		if !isNew {
			continue
		}

		if err := a.notify(ctx, profileName, dev, hasDevice, e); err != nil {
			log.Printf("alerter: ntfy push failed: %v", err)
		}
	}

	if !maxTS.IsZero() {
		if err := a.st.SetKV(cursorKey, maxTS.Format(time.RFC3339Nano)); err != nil {
			return fmt.Errorf("saving log poll cursor: %w", err)
		}
	}
	return nil
}

func (a *Alerter) notify(ctx context.Context, profileName string, dev store.Device, hasDevice bool, e technitium.LogEntry) error {
	deviceLabel := e.ClientIP
	if hasDevice && dev.Name != "" {
		deviceLabel = dev.Name
	}

	title := fmt.Sprintf("%s: blocked query", profileName)
	body := fmt.Sprintf("%s queried %s (%s), blocked by policy", deviceLabel, e.QName, e.QType)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.ntfyURL+"/"+a.ntfyTopic, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Title", title)
	if a.ntfyAuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+a.ntfyAuthToken)
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy returned HTTP %d", resp.StatusCode)
	}
	return nil
}
