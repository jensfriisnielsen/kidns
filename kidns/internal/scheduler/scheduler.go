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
	"strings"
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

		blockURLs, blockDomains, err := s.blockPolicyFor(p.ID)
		if err != nil {
			log.Printf("scheduler: fetching blocklists for profile %q: %v", p.Name, err)
		}
		allowDomains, err := s.allowDomainsFor(p.ID)
		if err != nil {
			log.Printf("scheduler: fetching allowlists for profile %q: %v", p.Name, err)
		}

		state := technitium.GroupState{
			EnableBlocking: enable,
			Blocked:        mergeUnique(p.CustomBlockedDomains, blockDomains),
			Allowed:        mergeUnique(p.CustomAllowedDomains, allowDomains),
			BlockListURLs:  blockURLs,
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
	prev := (dow + 6) % 7     // the day whose overnight window can still be running
	nowHM := now.Format("15:04")

	for _, w := range windows {
		switch {
		case w.StartTime < w.EndTime:
			// A same-day window, e.g. 06:00-21:00.
			if w.DayOfWeek == dow && w.StartTime <= nowHM && nowHM < w.EndTime {
				return true, nil
			}
		default:
			// A window that wraps midnight, e.g. 21:00-06:00: it belongs to its start
			// day and runs into the next one, so it matches either the evening half on
			// its own day or the morning half on the following day.
			if w.DayOfWeek == dow && nowHM >= w.StartTime {
				return true, nil
			}
			if w.DayOfWeek == prev && nowHM < w.EndTime {
				return true, nil
			}
		}
	}
	return false, nil
}

// listItems returns a catalog entry's configured definition, falling back to the
// single legacy url column when no explicit item list is stored.
func listItems(url string, items []string) []string {
	if len(items) > 0 {
		return items
	}
	if url != "" {
		return []string{url}
	}
	return nil
}

func looksLikeURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// blockPolicyFor splits a profile's blocklists into upstream list URLs (which go
// to Technitium's blockListUrls) and literal domains (folded into `blocked`).
func (s *Scheduler) blockPolicyFor(profileID int64) (urls, domains []string, err error) {
	entries, err := s.st.GetProfileBlocklists(profileID)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		for _, it := range listItems(e.URL, e.Items) {
			if looksLikeURL(it) {
				urls = append(urls, it)
			} else {
				domains = append(domains, it)
			}
		}
	}
	return urls, domains, nil
}

// allowDomainsFor returns the literal domains from a profile's allowlists.
//
// NOTE(phase-2): URL-based allowlists are not expanded yet. Technitium's
// Advanced Blocking app has no allow-list-URL field, so a URL allowlist must be
// fetched and materialised into literal domains - that expander lands with the
// enforcement work; until then only a URL-less (domain) allowlist takes effect.
func (s *Scheduler) allowDomainsFor(profileID int64) ([]string, error) {
	entries, err := s.st.GetProfileAllowlists(profileID)
	if err != nil {
		return nil, err
	}
	var domains []string
	for _, e := range entries {
		for _, it := range listItems(e.URL, e.Items) {
			if !looksLikeURL(it) {
				domains = append(domains, it)
			}
		}
	}
	return domains, nil
}

// mergeUnique returns the de-duplicated, sorted union of two domain lists (sort
// keeps the pushed group state - and therefore its change hash - deterministic).
func mergeUnique(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, group := range [][]string{a, b} {
		for _, s := range group {
			if s == "" {
				continue
			}
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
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
