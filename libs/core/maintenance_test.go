package core

import (
	"errors"
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestParseMaintenanceWindow(t *testing.T) {
	w, err := ParseMaintenanceWindow("1-5,7 03:00-04:30")
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{1, 2, 3, 4, 5, 7}; len(w.Weekdays) != len(want) || w.Weekdays[5] != 7 ||
		w.Start != 3*time.Hour || w.End != 4*time.Hour+30*time.Minute {
		t.Fatalf("parsed %+v", w)
	}
	if got := w.String(); got != "1,2,3,4,5,7 03:00-04:30" {
		t.Errorf("String() = %q", got)
	}
	if back, err := ParseMaintenanceWindow(w.String()); err != nil || back.String() != w.String() {
		t.Errorf("round trip: %+v %v", back, err)
	}
	for _, bad := range []string{
		"", "1-7", "1-7 03:00", "0 03:00-04:00", "8 03:00-04:00", "1,1 03:00-04:00", "5-1 03:00-04:00",
		"x 03:00-04:00", "1 03:00-03:59", "1 23:30-00:30", "1 3:00-04:00", "1 24:00-25:00", "1 03:00-04:0",
	} {
		if _, err := ParseMaintenanceWindow(bad); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestMaintenanceWindowValidate(t *testing.T) {
	ok := MaintenanceWindow{Weekdays: []int{6, 7}, Start: 22 * time.Hour, End: 23*time.Hour + 59*time.Minute}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, w := range []MaintenanceWindow{
		{Start: time.Hour, End: 2 * time.Hour},
		{Weekdays: []int{1}, Start: time.Hour, End: 2*time.Hour + 30*time.Second},
		{Weekdays: []int{1}, Start: -time.Hour, End: 2 * time.Hour},
		{Weekdays: []int{1}, Start: 23 * time.Hour, End: 24 * time.Hour},
	} {
		if err := w.Validate(); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", w, err)
		}
	}
}

func TestMaintenanceWindowNext(t *testing.T) {
	// Saturdays and Sundays 03:00–04:00; 2026-12-07 is a Monday.
	w := MaintenanceWindow{Weekdays: []int{6, 7}, Start: 3 * time.Hour, End: 4 * time.Hour}
	for _, c := range []struct{ from, want string }{
		{"2026-12-07T12:00:00Z", "2026-12-12T03:00:00Z"},
		{"2026-12-12T03:00:00Z", "2026-12-12T03:00:00Z"},
		{"2026-12-12T03:00:01Z", "2026-12-13T03:00:00Z"},
		// Past Sunday's window, the next is the following week's.
		{"2026-12-13T05:00:00Z", "2026-12-19T03:00:00Z"},
		// Other time zones are read in UTC.
		{"2026-12-13T07:00:00+05:00", "2026-12-13T03:00:00Z"},
		{"2026-12-13T10:00:00+05:00", "2026-12-19T03:00:00Z"},
	} {
		if got := w.Next(at(c.from)); !got.Equal(at(c.want)) {
			t.Errorf("Next(%s) = %v, want %s", c.from, got, c.want)
		}
	}
	// A single weekday wraps around a whole week.
	mon := MaintenanceWindow{Weekdays: []int{1}, Start: 3 * time.Hour, End: 4 * time.Hour}
	if got := mon.Next(at("2026-12-07T03:00:01Z")); !got.Equal(at("2026-12-14T03:00:00Z")) {
		t.Errorf("weekly wrap: %v", got)
	}

	end, ok := w.EndOf(at("2026-12-13T03:00:00Z"))
	if !ok || !end.Equal(at("2026-12-13T04:00:00Z")) {
		t.Errorf("EndOf = %v %v", end, ok)
	}
	for _, s := range []string{"2026-12-14T03:00:00Z", "2026-12-13T03:30:00Z"} {
		if _, ok := w.EndOf(at(s)); ok {
			t.Errorf("EndOf(%s) found an occurrence", s)
		}
	}
}

func TestMaintenanceWindowEqual(t *testing.T) {
	a := &MaintenanceWindow{Weekdays: []int{7, 1}, Start: time.Hour, End: 2 * time.Hour}
	b := &MaintenanceWindow{Weekdays: []int{1, 7}, Start: time.Hour, End: 2 * time.Hour}
	if !a.Equal(b) || a.Weekdays[0] != 7 {
		t.Errorf("same window: %v", a.Equal(b))
	}
	c := *b
	c.End = 3 * time.Hour
	var none *MaintenanceWindow
	if a.Equal(&c) || a.Equal(nil) || !none.Equal(nil) {
		t.Error("different windows compare equal")
	}
}
