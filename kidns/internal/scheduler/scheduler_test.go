package scheduler

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

func mustStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kidns.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// at returns the given time on the next date with the wanted weekday. 2026-11-30 is a
// Monday, so the arithmetic is easy to follow.
func at(wd time.Weekday, hm string) time.Time {
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	clock, _ := time.Parse("15:04", hm)
	days := (int(wd) - int(base.Weekday()) + 7) % 7
	return time.Date(base.Year(), base.Month(), base.Day()+days, clock.Hour(), clock.Minute(), 0, 0, time.Local)
}

// blockedOn reports whether a profile built from windows blocks at the given moment.
func blockedOn(t *testing.T, windows []store.ScheduleWindow, when time.Time) bool {
	t.Helper()
	st := mustStore(t)
	p := &store.Profile{Name: "kids", TechnitiumGroup: "kids"}
	if err := st.CreateProfile(p); err != nil {
		t.Fatalf("create profile: %v", err)
	}
	if err := st.ReplaceScheduleWindows(p.ID, windows); err != nil {
		t.Fatalf("seed windows: %v", err)
	}

	s := New(st, nil, time.Minute) // computeEnableBlocking never talks to Technitium
	blocking, _, err := s.computeEnableBlocking(*p, when)
	if err != nil {
		t.Fatalf("compute state: %v", err)
	}
	return blocking
}

func TestSameDayWindowBlocksOutsideIt(t *testing.T) {
	windows := []store.ScheduleWindow{{DayOfWeek: int(time.Monday), StartTime: "06:00", EndTime: "21:00"}}
	for _, tc := range []struct {
		when time.Time
		want bool
	}{
		{at(time.Monday, "05:59"), true},  // before the allow window
		{at(time.Monday, "06:00"), false}, // window opens
		{at(time.Monday, "20:59"), false},
		{at(time.Monday, "21:00"), true}, // window closes
		{at(time.Sunday, "12:00"), true}, // another day entirely
	} {
		if got := blockedOn(t, windows, tc.when); got != tc.want {
			t.Fatalf("blocked at %s = %v, want %v", tc.when.Format("Mon 15:04"), got, tc.want)
		}
	}
}

// A window whose start is after its end wraps midnight: it belongs to its start day and
// runs into the next morning.
func TestOvernightWindowSpansMidnight(t *testing.T) {
	windows := []store.ScheduleWindow{{DayOfWeek: int(time.Monday), StartTime: "21:00", EndTime: "06:00"}}
	for _, tc := range []struct {
		when time.Time
		want bool
	}{
		{at(time.Monday, "20:59"), true},  // still blocked, window not open yet
		{at(time.Monday, "21:00"), false}, // evening half opens
		{at(time.Monday, "23:59"), false},
		{at(time.Tuesday, "00:00"), false}, // carries into Tuesday
		{at(time.Tuesday, "05:59"), false},
		{at(time.Tuesday, "06:00"), true}, // window closes
		{at(time.Wednesday, "03:00"), true},
	} {
		if got := blockedOn(t, windows, tc.when); got != tc.want {
			t.Fatalf("blocked at %s = %v, want %v", tc.when.Format("Mon 15:04"), got, tc.want)
		}
	}
}

// The wrap must follow the calendar: Saturday's overnight window still covers Sunday's
// small hours, when the weekday number goes back to 0.
func TestOvernightWindowWrapsAcrossSunday(t *testing.T) {
	windows := []store.ScheduleWindow{{DayOfWeek: int(time.Saturday), StartTime: "21:00", EndTime: "06:00"}}
	if blockedOn(t, windows, at(time.Sunday, "03:00")) {
		t.Fatal("Sunday 03:00 should still be inside Saturday's overnight window")
	}
	if !blockedOn(t, windows, at(time.Sunday, "07:00")) {
		t.Fatal("Sunday 07:00 should be blocked again")
	}
}

func TestNoWindowsMeansAlwaysBlocked(t *testing.T) {
	if !blockedOn(t, nil, at(time.Monday, "12:00")) {
		t.Fatal("a profile with no windows should be blocked")
	}
}

func TestUnrestrictedProfileIsNeverBlocked(t *testing.T) {
	st := mustStore(t)
	p := &store.Profile{Name: "grownups", TechnitiumGroup: "grownups", IsUnrestricted: true}
	if err := st.CreateProfile(p); err != nil {
		t.Fatalf("create profile: %v", err)
	}
	s := New(st, nil, time.Minute)
	if blocking, _, err := s.computeEnableBlocking(*p, at(time.Monday, "12:00")); err != nil || blocking {
		t.Fatalf("unrestricted profile blocked=%v err=%v, want false", blocking, err)
	}
}
