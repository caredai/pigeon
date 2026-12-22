package core

import (
	"slices"
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

// Snapshots (architecture §4.1, "Snapshots"): a snapshot is a point of a
// root branch kept independently of the project's history window. Its
// storage is a timeline that branches from the source branch's timeline
// at the snapshot's LSN, receives no WAL, and is archived: the pageserver
// keeps every layer of the ancestor that a child's branch point needs,
// archived (offloaded) children included, so the point outlives the
// history window as long as the snapshot exists.

// MaxSnapshotNameLen is the longest snapshot name, in characters.
const MaxSnapshotNameLen = 256

// MinSnapshotRetention and MaxSnapshotRetention bound how long a snapshot
// may be kept when it expires: a manual snapshot's expires_in and a backup
// schedule's retention. A manual snapshot without expiry is kept until it
// is deleted.
const (
	MinSnapshotRetention = time.Hour
	MaxSnapshotRetention = 366 * 24 * time.Hour
)

// SnapshotState is derived from the snapshot's timeline.
type SnapshotState string

const (
	// SnapshotCreating: create_snapshot has not created the timeline yet.
	SnapshotCreating SnapshotState = "creating"
	// SnapshotReady: the timeline exists; the snapshot can be restored.
	SnapshotReady SnapshotState = "ready"
	// SnapshotFailed: storage refused the timeline (for example an LSN
	// outside the history window). The snapshot holds no data; delete it.
	SnapshotFailed SnapshotState = "failed"
)

// BackupFrequency is how often a backup schedule takes a snapshot.
type BackupFrequency string

const (
	BackupDaily   BackupFrequency = "daily"
	BackupWeekly  BackupFrequency = "weekly"
	BackupMonthly BackupFrequency = "monthly"
)

// Valid reports whether f is a known frequency.
func (f BackupFrequency) Valid() bool {
	return f == BackupDaily || f == BackupWeekly || f == BackupMonthly
}

// Snapshot is a point of a branch kept on its own timeline.
type Snapshot struct {
	ID        string
	ProjectID string
	Name      string
	// SourceBranchID is the branch it was taken of. The snapshot outlives
	// the branch: deleting the branch keeps the snapshot (and the
	// branch's timeline in storage, which the snapshot's branches from).
	SourceBranchID string
	// TimelineID is the snapshot's own timeline.
	TimelineID pgident.TimelineID
	// Lsn is the snapshot's point on the source timeline (the timeline's
	// ancestor LSN): zero while a snapshot of the source's head is
	// creating.
	Lsn   pgident.Lsn
	State SnapshotState
	// SourceTimestamp is the time the snapshot was requested at, if it
	// was requested by time; Lsn is the last commit at or before it.
	SourceTimestamp *time.Time
	// Frequency is the backup schedule that took it; empty for a manual
	// snapshot.
	Frequency BackupFrequency
	// ExpiresAt is when the snapshot expiry deletes it; nil keeps it.
	ExpiresAt *time.Time
	// OperationID is its create_snapshot Operation, DeleteOperationID its
	// delete_snapshot Operation once it is deleted.
	OperationID       string
	DeleteOperationID string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	DeletedAt         *time.Time
	// LogicalSize is the logical size of its timeline in bytes, read by
	// create_snapshot before it archives the timeline: the full size of
	// the data the snapshot holds, reported as snapshot storage. Nil while
	// unknown (not read yet, or storage did not answer).
	LogicalSize *int64
	// IncrementalSize is the incremental storage size of a scheduled
	// snapshot relative to the preceding snapshot; when set, metered
	// instead of full LogicalSize.
	IncrementalSize *int64
}

// SnapshotSize is a live snapshot's known logical size, for metering.
type SnapshotSize struct {
	ProjectID  string
	SnapshotID string
	TimelineID pgident.TimelineID
	Bytes      int64
}

// SnapshotName is the name a snapshot gets when none is given: the source
// branch's name, the frequency ("manual" without one) and the time, cut
// so the result stays within MaxSnapshotNameLen.
func SnapshotName(branch string, f BackupFrequency, at time.Time) string {
	kind := string(f)
	if kind == "" {
		kind = "manual"
	}
	suffix := "-" + kind + "-" + at.UTC().Format(time.RFC3339)
	if r := []rune(branch); len(r) > MaxSnapshotNameLen-len(suffix) {
		branch = string(r[:MaxSnapshotNameLen-len(suffix)])
	}
	return branch + suffix
}

// CanSnapshot reports whether snapshots may be taken of b, and backup
// schedules set on it: only root branches, as in Neon.
func (b *Branch) CanSnapshot() error {
	if !b.IsRoot() {
		return invalidf("branch %s is not a root branch; snapshots and backup schedules need one", b.ID)
	}
	return nil
}

// BackupSchedule is one entry of a root branch's backup schedule: at
// Hour (UTC) every day, every week on Weekday, or every month on
// DayOfMonth, a snapshot of the branch's head that expires Retention
// later. A branch has at most one entry per frequency.
type BackupSchedule struct {
	BranchID  string
	ProjectID string
	Frequency BackupFrequency
	// Hour is 0–23, UTC.
	Hour int
	// Weekday is the ISO weekday (Monday = 1 … Sunday = 7) of a weekly
	// schedule; 0 otherwise.
	Weekday int
	// DayOfMonth is 1–28 for a monthly schedule (every month has it); 0
	// otherwise.
	DayOfMonth int
	Retention  time.Duration
	// NextAt is the next slot the schedule takes a snapshot at.
	NextAt    time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Validate checks one entry on its own.
func (s *BackupSchedule) Validate() error {
	if !s.Frequency.Valid() {
		return invalidf("backup schedule: unknown frequency %q", s.Frequency)
	}
	if s.Hour < 0 || s.Hour > 23 {
		return invalidf("backup schedule %s: hour %d must be 0–23", s.Frequency, s.Hour)
	}
	switch {
	case s.Frequency == BackupWeekly && (s.Weekday < 1 || s.Weekday > 7):
		return invalidf("backup schedule weekly: weekday %d must be 1 (Monday) to 7 (Sunday)", s.Weekday)
	case s.Frequency != BackupWeekly && s.Weekday != 0:
		return invalidf("backup schedule %s: weekday is only for weekly schedules", s.Frequency)
	case s.Frequency == BackupMonthly && (s.DayOfMonth < 1 || s.DayOfMonth > 28):
		return invalidf("backup schedule monthly: day_of_month %d must be 1–28", s.DayOfMonth)
	case s.Frequency != BackupMonthly && s.DayOfMonth != 0:
		return invalidf("backup schedule %s: day_of_month is only for monthly schedules", s.Frequency)
	}
	if s.Retention%time.Second != 0 || s.Retention < MinSnapshotRetention || s.Retention > MaxSnapshotRetention {
		return invalidf("backup schedule %s: retention %v must be whole seconds from %v to %v", s.Frequency, s.Retention, MinSnapshotRetention, MaxSnapshotRetention)
	}
	return nil
}

// ValidateBackupSchedules checks a branch's whole schedule: every entry,
// and at most one per frequency.
func ValidateBackupSchedules(ss []BackupSchedule) error {
	seen := map[BackupFrequency]bool{}
	for i := range ss {
		if err := ss[i].Validate(); err != nil {
			return err
		}
		if seen[ss[i].Frequency] {
			return invalidf("backup schedule: frequency %s appears twice", ss[i].Frequency)
		}
		seen[ss[i].Frequency] = true
	}
	return nil
}

// NextAfter returns the schedule's first slot strictly after t.
func (s *BackupSchedule) NextAfter(t time.Time) time.Time {
	t = t.UTC()
	day := time.Date(t.Year(), t.Month(), t.Day(), s.Hour, 0, 0, 0, time.UTC)
	switch s.Frequency {
	case BackupWeekly:
		day = day.AddDate(0, 0, (s.Weekday-isoWeekday(day)+7)%7)
		if !day.After(t) {
			day = day.AddDate(0, 0, 7)
		}
	case BackupMonthly:
		day = time.Date(t.Year(), t.Month(), s.DayOfMonth, s.Hour, 0, 0, 0, time.UTC)
		if !day.After(t) {
			day = day.AddDate(0, 1, 0)
		}
	default:
		if !day.After(t) {
			day = day.AddDate(0, 0, 1)
		}
	}
	return day
}

// SortBackupSchedules orders entries daily, weekly, monthly.
func SortBackupSchedules(ss []BackupSchedule) {
	order := []BackupFrequency{BackupDaily, BackupWeekly, BackupMonthly}
	slices.SortFunc(ss, func(a, b BackupSchedule) int {
		return slices.Index(order, a.Frequency) - slices.Index(order, b.Frequency)
	})
}
