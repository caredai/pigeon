package core

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
)

// Compute maintenance (architecture §4.4, Neon's "Updates" guide): a new
// compute image reaches an endpoint only when its compute restarts. A
// compute that has run long enough on an older image is restarted inside
// its project's maintenance window, with notice ahead of time.

// MaintenanceMaxCU is the largest compute that maintenance restarts;
// larger computes are left to their users, as in Neon.
const MaintenanceMaxCU computeplan.CU = 16

// MinMaintenanceWindow is the shortest maintenance window.
const MinMaintenanceWindow = time.Hour

const minutesPerDay = 24 * 60

// MaintenanceWindow is when maintenance may restart a project's computes:
// on Weekdays (ISO numbering, Monday = 1 … Sunday = 7), from Start to End
// after midnight UTC, within one day.
type MaintenanceWindow struct {
	Weekdays []int
	// Start and End are offsets from midnight UTC, in whole minutes.
	Start time.Duration
	End   time.Duration
}

// Validate checks that the window has at least one weekday, no weekday
// twice, and lasts at least MinMaintenanceWindow within one day.
func (w MaintenanceWindow) Validate() error {
	if len(w.Weekdays) == 0 {
		return invalidf("maintenance window: no weekdays")
	}
	seen := map[int]bool{}
	for _, d := range w.Weekdays {
		if d < 1 || d > 7 {
			return invalidf("maintenance window: weekday %d is not 1–7", d)
		}
		if seen[d] {
			return invalidf("maintenance window: weekday %d appears twice", d)
		}
		seen[d] = true
	}
	for _, t := range []time.Duration{w.Start, w.End} {
		if t < 0 || t >= 24*time.Hour || t%time.Minute != 0 {
			return invalidf("maintenance window: %v is not a time of day in whole minutes", t)
		}
	}
	if w.End-w.Start < MinMaintenanceWindow {
		return invalidf("maintenance window: %s–%s is shorter than %v or crosses midnight",
			FormatTimeOfDay(w.Start), FormatTimeOfDay(w.End), MinMaintenanceWindow)
	}
	return nil
}

// Normalize returns w with its weekdays sorted.
func (w MaintenanceWindow) Normalize() MaintenanceWindow {
	w.Weekdays = slices.Sorted(slices.Values(w.Weekdays))
	return w
}

// Equal reports whether w and o are the same window.
func (w *MaintenanceWindow) Equal(o *MaintenanceWindow) bool {
	if w == nil || o == nil {
		return w == o
	}
	return w.Start == o.Start && w.End == o.End &&
		slices.Equal(w.Normalize().Weekdays, o.Normalize().Weekdays)
}

// isoWeekday numbers t's weekday from Monday = 1 to Sunday = 7.
func isoWeekday(t time.Time) int {
	return (int(t.Weekday())+6)%7 + 1
}

// Next returns the start of the first occurrence of the window that
// starts at or after t, in UTC. The window must be valid.
func (w MaintenanceWindow) Next(t time.Time) time.Time {
	t = t.UTC()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	for i := range 8 {
		d := day.AddDate(0, 0, i)
		if s := d.Add(w.Start); !s.Before(t) && slices.Contains(w.Weekdays, isoWeekday(d)) {
			return s
		}
	}
	return time.Time{} // unreachable for a valid window
}

// EndOf returns the end of the occurrence that starts at start, and false
// if no occurrence of the window starts there.
func (w MaintenanceWindow) EndOf(start time.Time) (time.Time, bool) {
	start = start.UTC()
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	if !day.Add(w.Start).Equal(start) || !slices.Contains(w.Weekdays, isoWeekday(day)) {
		return time.Time{}, false
	}
	return day.Add(w.End), true
}

// String formats the window as ParseMaintenanceWindow reads it, for
// example "1,2,3,4,5 03:00-04:00".
func (w MaintenanceWindow) String() string {
	days := make([]string, len(w.Weekdays))
	for i, d := range w.Weekdays {
		days[i] = strconv.Itoa(d)
	}
	return strings.Join(days, ",") + " " + FormatTimeOfDay(w.Start) + "-" + FormatTimeOfDay(w.End)
}

// ParseMaintenanceWindow reads "<weekdays> <HH:MM>-<HH:MM>": weekdays is a
// comma-separated list of days (1 = Monday … 7 = Sunday) or ranges such
// as "1-5", for example "1-7 03:00-04:00" or "6,7 01:30-03:00". The window
// is validated.
func ParseMaintenanceWindow(s string) (MaintenanceWindow, error) {
	days, span, ok := strings.Cut(strings.TrimSpace(s), " ")
	if !ok {
		return MaintenanceWindow{}, invalidf("maintenance window %q: want \"<weekdays> <HH:MM>-<HH:MM>\"", s)
	}
	var w MaintenanceWindow
	for part := range strings.SplitSeq(days, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		from, err := strconv.Atoi(lo)
		if err != nil {
			return MaintenanceWindow{}, invalidf("maintenance window %q: weekday %q", s, part)
		}
		to := from
		if isRange {
			if to, err = strconv.Atoi(hi); err != nil || to < from {
				return MaintenanceWindow{}, invalidf("maintenance window %q: weekday range %q", s, part)
			}
		}
		for d := from; d <= to; d++ {
			w.Weekdays = append(w.Weekdays, d)
		}
	}
	start, end, ok := strings.Cut(strings.TrimSpace(span), "-")
	if !ok {
		return MaintenanceWindow{}, invalidf("maintenance window %q: want <HH:MM>-<HH:MM>", s)
	}
	var err error
	if w.Start, err = ParseTimeOfDay(start); err != nil {
		return MaintenanceWindow{}, err
	}
	if w.End, err = ParseTimeOfDay(end); err != nil {
		return MaintenanceWindow{}, err
	}
	return w, w.Validate()
}

// ParseTimeOfDay reads "HH:MM" (00:00–23:59) as an offset from midnight.
func ParseTimeOfDay(s string) (time.Duration, error) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != 5 {
		return 0, invalidf("time of day %q is not HH:MM", s)
	}
	return time.Duration(t.Hour()*60+t.Minute()) * time.Minute, nil
}

// FormatTimeOfDay formats an offset from midnight as "HH:MM".
func FormatTimeOfDay(d time.Duration) string {
	m := int(d/time.Minute) % minutesPerDay
	return fmt.Sprintf("%02d:%02d", m/60, m%60)
}
