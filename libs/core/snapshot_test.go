package core

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBackupScheduleNextAfter(t *testing.T) {
	// 2026-12-08 is a Tuesday.
	at := time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		s    BackupSchedule
		want time.Time
	}{
		{BackupSchedule{Frequency: BackupDaily, Hour: 23}, time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC)},
		{BackupSchedule{Frequency: BackupDaily, Hour: 10}, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)},
		{BackupSchedule{Frequency: BackupWeekly, Hour: 11, Weekday: 2}, time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)},
		{BackupSchedule{Frequency: BackupWeekly, Hour: 9, Weekday: 2}, time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)},
		{BackupSchedule{Frequency: BackupWeekly, Hour: 0, Weekday: 7}, time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)},
		{BackupSchedule{Frequency: BackupWeekly, Hour: 0, Weekday: 1}, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)},
		{BackupSchedule{Frequency: BackupMonthly, Hour: 3, DayOfMonth: 8}, time.Date(2027, 1, 8, 3, 0, 0, 0, time.UTC)},
		{BackupSchedule{Frequency: BackupMonthly, Hour: 3, DayOfMonth: 28}, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)},
	} {
		if got := c.s.NextAfter(at); !got.Equal(c.want) {
			t.Errorf("%+v: NextAfter = %v, want %v", c.s, got, c.want)
		}
		// A slot is never repeated: the next one after a slot is later.
		if got := c.s.NextAfter(c.want); !got.After(c.want) {
			t.Errorf("%+v: NextAfter(slot) = %v", c.s, got)
		}
	}
	// Monthly across the year end, from a slot.
	s := BackupSchedule{Frequency: BackupMonthly, Hour: 0, DayOfMonth: 1}
	if got := s.NextAfter(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("monthly next = %v", got)
	}
}

func TestValidateBackupSchedules(t *testing.T) {
	day := 24 * time.Hour
	ok := []BackupSchedule{
		{Frequency: BackupDaily, Hour: 23, Retention: 7 * day},
		{Frequency: BackupWeekly, Hour: 0, Weekday: 7, Retention: 30 * day},
		{Frequency: BackupMonthly, Hour: 1, DayOfMonth: 28, Retention: MaxSnapshotRetention},
	}
	if err := ValidateBackupSchedules(ok); err != nil {
		t.Fatal(err)
	}
	for name, ss := range map[string][]BackupSchedule{
		"unknown":     {{Frequency: "hourly", Retention: day}},
		"hour":        {{Frequency: BackupDaily, Hour: 24, Retention: day}},
		"weekday":     {{Frequency: BackupWeekly, Weekday: 0, Retention: day}},
		"daily wday":  {{Frequency: BackupDaily, Weekday: 1, Retention: day}},
		"month day":   {{Frequency: BackupMonthly, DayOfMonth: 29, Retention: day}},
		"weekly mday": {{Frequency: BackupWeekly, Weekday: 1, DayOfMonth: 1, Retention: day}},
		"short":       {{Frequency: BackupDaily, Retention: time.Minute}},
		"long":        {{Frequency: BackupDaily, Retention: MaxSnapshotRetention + time.Second}},
		"fraction":    {{Frequency: BackupDaily, Retention: day + time.Millisecond}},
		"twice":       {{Frequency: BackupDaily, Retention: day}, {Frequency: BackupDaily, Hour: 1, Retention: day}},
	} {
		if err := ValidateBackupSchedules(ss); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestSnapshotName(t *testing.T) {
	at := time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC)
	if got := SnapshotName("main", "", at); got != "main-manual-2026-12-08T23:00:00Z" {
		t.Errorf("got %q", got)
	}
	if got := SnapshotName("main", BackupDaily, at); got != "main-daily-2026-12-08T23:00:00Z" {
		t.Errorf("got %q", got)
	}
	long := SnapshotName(strings.Repeat("é", MaxSnapshotNameLen), BackupMonthly, at)
	if n := len([]rune(long)); n != MaxSnapshotNameLen {
		t.Errorf("len = %d", n)
	}
}

func TestSortBackupSchedules(t *testing.T) {
	ss := []BackupSchedule{{Frequency: BackupMonthly}, {Frequency: BackupDaily}, {Frequency: BackupWeekly}}
	SortBackupSchedules(ss)
	if ss[0].Frequency != BackupDaily || ss[1].Frequency != BackupWeekly || ss[2].Frequency != BackupMonthly {
		t.Errorf("order %v", ss)
	}
}

func TestBranchCanSnapshot(t *testing.T) {
	if err := (&Branch{ID: "b"}).CanSnapshot(); err != nil {
		t.Error(err)
	}
	if err := (&Branch{ID: "b", ParentID: "p"}).CanSnapshot(); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("child: %v", err)
	}
}

func TestResetFromSnapshotCooldown(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	b := Branch{ID: "b"}
	if err := b.ResetFromSnapshotCooldown(at, DefaultSnapshotRestoreCooldown); err != nil {
		t.Fatalf("never restored from a snapshot: %v", err)
	}
	b.SnapshotRestoredAt = &at
	for _, tc := range []struct {
		now      time.Time
		cooldown time.Duration
		refused  bool
	}{
		{at, DefaultSnapshotRestoreCooldown, true},
		{at.Add(23 * time.Hour), DefaultSnapshotRestoreCooldown, true},
		{at.Add(24 * time.Hour), DefaultSnapshotRestoreCooldown, false},
		{at.Add(time.Hour), time.Hour, false},
		{at, 0, false},
		{at, -1, false},
	} {
		err := b.ResetFromSnapshotCooldown(tc.now, tc.cooldown)
		if refused := errors.Is(err, ErrFailedPrecondition); refused != tc.refused || (err != nil && !refused) {
			t.Errorf("now %v, cooldown %v: %v, want refused %v", tc.now, tc.cooldown, err, tc.refused)
		}
		if tc.refused && !strings.Contains(err.Error(), "until 2026-12-09T12:00:00Z") {
			t.Errorf("message %q does not say when the cooldown ends", err)
		}
	}
}
