// Package scheduler periodically reconciles each profile's desired blocking state (kill
// switch > unrestricted > active override > weekly schedule window > default-blocked)
// against Technitium's Advanced Blocking config.
package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

type Scheduler struct {
	st   *store.Store
	tc   *technitium.Client
	tick time.Duration

	mu          sync.Mutex
	lastApplied map[string]string // technitium_group -> hash of last-applied state
}

func New(st *store.Store, tc *technitium.Client, tick time.Duration) *Scheduler {
	return &Scheduler{
		st:          st,
		tc:          tc,
		tick:        tick,
		lastApplied: map[string]string{},
	}
}

// Run applies state immediately, then on every tick, until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	if err := s.ApplyNow(ctx); err != nil {
		log.Printf("scheduler: initial apply failed: %v", err)
	}

	t := time.NewTicker(s.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.ApplyNow(ctx); err != nil {
				log.Printf("scheduler: apply failed: %v", err)
			}
		}
	}
}

// ApplyNow re-evaluates every profile's desired state and pushes any changes to
// Technitium. Safe to call directly (e.g. from an API handler right after a profile,
// schedule, override, or kill-switch change) to apply it immediately rather than waiting
// for the next tick.
func (s *Scheduler) ApplyNow(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()

	profiles, err := s.st.ListProfiles()
	if err != nil {
		return fmt.Errorf("listing profiles: %w", err)
	}

	var firstErr error
	for _, p := range profiles {
		enable, _, err := s.computeEnableBlocking(p, now)
		if err != nil {
			log.Printf("scheduler: computing state for profile %q: %v", p.Name, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}

		blocklistURLs, err := s.blocklistURLsFor(p.ID)
		if err != nil {
			log.Printf("scheduler: fetching blocklists for profile %q: %v", p.Name, err)
		}

		state := technitium.GroupState{
			EnableBlocking: enable,
			Blocked:        p.CustomBlockedDomains,
			Allowed:        p.CustomAllowedDomains,
			BlockListURLs:  blocklistURLs,
		}

		key := stateHash(state)
		if s.lastApplied[p.TechnitiumGroup] == key {
			continue
		}

		if err := s.tc.ApplyGroupState(ctx, p.TechnitiumGroup, state); err != nil {
			log.Printf("scheduler: applying state for group %q: %v", p.TechnitiumGroup, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		s.lastApplied[p.TechnitiumGroup] = key
	}
	return firstErr
}

// ComputeProfileState is the read-only version of the precedence logic, exposed so the
// API's profile-status endpoint can report "is this profile currently blocking" without
// duplicating the rules here.
func (s *Scheduler) ComputeProfileState(p store.Profile, now time.Time) (enableBlocking bool, activeOverride *store.Override, err error) {
	return s.computeEnableBlocking(p, now)
}

func (s *Scheduler) computeEnableBlocking(p store.Profile, now time.Time) (bool, *store.Override, error) {
	ks, err := s.st.GetKillSwitch()
	if err != nil {
		return false, nil, fmt.Errorf("reading kill switch: %w", err)
	}
	if ks.Active && (ks.EndsAt == nil || now.Before(*ks.EndsAt)) {
		return false, nil, nil
	}

	if p.IsUnrestricted {
		return false, nil, nil
	}

	ov, err := s.st.GetActiveOverride(p.ID, now)
	if err != nil {
		return false, nil, fmt.Errorf("reading active override: %w", err)
	}
	if ov != nil {
		switch ov.Kind {
		case "pause", "allow_until":
			return false, ov, nil
		}
	}

	inWindow, err := s.inScheduleWindow(p.ID, now)
	if err != nil {
		return false, nil, fmt.Errorf("evaluating schedule: %w", err)
	}
	if inWindow {
		return false, nil, nil
	}

	// Default: outside every allow-window, no override, not unrestricted, no kill switch -> blocked.
	return true, nil, nil
}

func (s *Scheduler) inScheduleWindow(profileID int64, now time.Time) (bool, error) {
	windows, err := s.st.ListScheduleWindows(profileID)
	if err != nil {
		return false, err
	}
	dow := int(now.Weekday()) // time.Weekday: Sunday = 0, matching our schema
	nowHM := now.Format("15:04")

	for _, w := range windows {
		if w.DayOfWeek != dow {
			continue
		}
		if w.StartTime <= nowHM && nowHM < w.EndTime {
			return true, nil
		}
	}
	return false, nil
}

func (s *Scheduler) blocklistURLsFor(profileID int64) ([]string, error) {
	entries, err := s.st.GetProfileBlocklists(profileID)
	if err != nil {
		return nil, err
	}
	urls := make([]string, 0, len(entries))
	for _, e := range entries {
		urls = append(urls, e.URL)
	}
	return urls, nil
}

// stateHash lets ApplyNow skip a no-op push to Technitium when nothing has changed since
// the last tick.
func stateHash(state technitium.GroupState) string {
	sortedCopy := func(in []string) []string {
		out := append([]string(nil), in...)
		sort.Strings(out)
		return out
	}
	payload, _ := json.Marshal(struct {
		EnableBlocking bool
		Blocked        []string
		Allowed        []string
		BlockListURLs  []string
	}{
		EnableBlocking: state.EnableBlocking,
		Blocked:        sortedCopy(state.Blocked),
		Allowed:        sortedCopy(state.Allowed),
		BlockListURLs:  sortedCopy(state.BlockListURLs),
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
