package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store/db"
)

// toSnapshot joins a snapshot row with its own timeline: the LSN is the
// timeline's branch point and the state follows the timeline's.
func toSnapshot(s db.Snapshot, tr db.Timeline) (core.Snapshot, error) {
	tl, err := toTimeline(tr)
	if err != nil {
		return core.Snapshot{}, err
	}
	out := core.Snapshot{
		ID:                s.ID.String(),
		ProjectID:         s.ProjectID.String(),
		Name:              s.Name,
		SourceBranchID:    s.SourceBranchID.String(),
		TimelineID:        tl.ID,
		Lsn:               tl.AncestorLsn,
		SourceTimestamp:   utcPtr(s.SourceTimestamp),
		Frequency:         core.BackupFrequency(derefString(s.Frequency)),
		ExpiresAt:         utcPtr(s.ExpiresAt),
		OperationID:       s.OperationID.String(),
		DeleteOperationID: idString(s.DeleteOperationID),
		CreatedAt:         utc(s.CreatedAt),
		UpdatedAt:         utc(s.UpdatedAt),
		DeletedAt:         utcPtr(s.DeletedAt),
		LogicalSize:       s.LogicalSize,
		IncrementalSize:   s.IncrementalSize,
	}
	switch {
	case tl.DeletedAt != nil && s.DeletedAt == nil:
		out.State = core.SnapshotFailed
	case tl.State == core.TimelineReady:
		out.State = core.SnapshotReady
	default:
		out.State = core.SnapshotCreating
	}
	return out, nil
}

// ListChildTimelines implements core.Tx.
func (t *Tx) ListChildTimelines(ctx context.Context, id pgident.TimelineID) ([]core.Timeline, error) {
	s := id.String()
	rows, err := t.q.ListChildTimelines(ctx, &s)
	if err != nil {
		return nil, mapErr(err, "children of timeline %s", id)
	}
	out := make([]core.Timeline, 0, len(rows))
	for _, r := range rows {
		tl, err := toTimeline(r)
		if err != nil {
			return nil, err
		}
		out = append(out, tl)
	}
	return out, nil
}

// CreateSnapshot implements core.Tx.
func (t *Tx) CreateSnapshot(ctx context.Context, s *core.Snapshot) error {
	id, err := parseID("snapshot", s.ID)
	if err != nil {
		return err
	}
	pid, err := parseID("project", s.ProjectID)
	if err != nil {
		return err
	}
	bid, err := parseID("branch", s.SourceBranchID)
	if err != nil {
		return err
	}
	oid, err := parseID("operation", s.OperationID)
	if err != nil {
		return err
	}
	return mapErr(t.q.CreateSnapshot(ctx, db.CreateSnapshotParams{
		ID: id, ProjectID: pid, Name: s.Name, SourceBranchID: bid, TimelineID: s.TimelineID.String(),
		SourceTimestamp: s.SourceTimestamp, Frequency: optString(string(s.Frequency)), ExpiresAt: s.ExpiresAt,
		OperationID: oid, CreatedAt: s.CreatedAt,
	}), "create snapshot %s", s.ID)
}

// GetSnapshot implements core.Tx.
func (t *Tx) GetSnapshot(ctx context.Context, id string) (core.Snapshot, error) {
	uid, err := parseID("snapshot", id)
	if err != nil {
		return core.Snapshot{}, err
	}
	r, err := t.q.GetSnapshot(ctx, uid)
	if err != nil {
		return core.Snapshot{}, mapErr(err, "snapshot %s", id)
	}
	return toSnapshot(r.Snapshot, r.Timeline)
}

// GetSnapshotByOperation implements core.Tx.
func (t *Tx) GetSnapshotByOperation(ctx context.Context, operationID string) (core.Snapshot, error) {
	uid, err := parseID("operation", operationID)
	if err != nil {
		return core.Snapshot{}, err
	}
	r, err := t.q.GetSnapshotByOperation(ctx, uid)
	if err != nil {
		return core.Snapshot{}, mapErr(err, "snapshot of operation %s", operationID)
	}
	return toSnapshot(r.Snapshot, r.Timeline)
}

// GetSnapshotByTimeline implements core.Tx.
func (t *Tx) GetSnapshotByTimeline(ctx context.Context, id pgident.TimelineID) (core.Snapshot, error) {
	r, err := t.q.GetSnapshotByTimeline(ctx, id.String())
	if err != nil {
		return core.Snapshot{}, mapErr(err, "snapshot on timeline %s", id)
	}
	return toSnapshot(r.Snapshot, r.Timeline)
}

// ListSnapshots implements core.Tx.
func (t *Tx) ListSnapshots(ctx context.Context, projectID string) ([]core.Snapshot, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListSnapshots(ctx, pid)
	if err != nil {
		return nil, mapErr(err, "snapshots of project %s", projectID)
	}
	out := make([]core.Snapshot, 0, len(rows))
	for _, r := range rows {
		s, err := toSnapshot(r.Snapshot, r.Timeline)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// CountSnapshots implements core.Tx.
func (t *Tx) CountSnapshots(ctx context.Context, projectID string) (int, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return 0, err
	}
	n, err := t.q.CountSnapshots(ctx, pid)
	return int(n), mapErr(err, "count snapshots of project %s", projectID)
}

// UpdateSnapshot implements core.Tx.
func (t *Tx) UpdateSnapshot(ctx context.Context, s *core.Snapshot) error {
	id, err := parseID("snapshot", s.ID)
	if err != nil {
		return err
	}
	n, err := t.q.UpdateSnapshot(ctx, db.UpdateSnapshotParams{
		Name: s.Name, ExpiresAt: s.ExpiresAt, UpdatedAt: s.UpdatedAt, ID: id,
	})
	return affected(n, err, "snapshot %s", s.ID)
}

// SoftDeleteSnapshot implements core.Tx.
func (t *Tx) SoftDeleteSnapshot(ctx context.Context, id, operationID string, at time.Time) error {
	uid, err := parseID("snapshot", id)
	if err != nil {
		return err
	}
	oid, err := optID(operationID)
	if err != nil {
		return err
	}
	n, err := t.q.SoftDeleteSnapshot(ctx, db.SoftDeleteSnapshotParams{DeletedAt: &at, DeleteOperationID: oid, ID: uid})
	return affected(n, err, "snapshot %s", id)
}

// ListExpiredSnapshots implements core.Tx.
func (t *Tx) ListExpiredSnapshots(ctx context.Context, now time.Time, limit int) ([]core.Snapshot, error) {
	rows, err := t.q.ListExpiredSnapshots(ctx, db.ListExpiredSnapshotsParams{Now: &now, Batch: int32(min(limit, 1<<20))})
	if err != nil {
		return nil, mapErr(err, "expired snapshots")
	}
	out := make([]core.Snapshot, 0, len(rows))
	for _, r := range rows {
		s, err := toSnapshot(r.Snapshot, r.Timeline)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// SetSnapshotLogicalSize implements core.Tx.
func (t *Tx) SetSnapshotLogicalSize(ctx context.Context, id string, size int64) error {
	uid, err := parseID("snapshot", id)
	if err != nil {
		return err
	}
	n, err := t.q.SetSnapshotLogicalSize(ctx, db.SetSnapshotLogicalSizeParams{LogicalSize: &size, ID: uid})
	return affected(n, err, "snapshot %s", id)
}

// SetSnapshotIncrementalSize implements core.Tx.
func (t *Tx) SetSnapshotIncrementalSize(ctx context.Context, id string, size int64) error {
	uid, err := parseID("snapshot", id)
	if err != nil {
		return err
	}
	n, err := t.q.SetSnapshotIncrementalSize(ctx, db.SetSnapshotIncrementalSizeParams{IncrementalSize: &size, ID: uid})
	return affected(n, err, "snapshot %s", id)
}

// ListSnapshotSizes implements core.Tx. A project ID that is not a UUID
// matches nothing.
func (t *Tx) ListSnapshotSizes(ctx context.Context, projectIDs []string) ([]core.SnapshotSize, error) {
	ids := make([]uuid.UUID, 0, len(projectIDs))
	for _, p := range projectIDs {
		if id, err := uuid.Parse(p); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := t.q.ListSnapshotSizes(ctx, ids)
	if err != nil {
		return nil, mapErr(err, "snapshot sizes")
	}
	out := make([]core.SnapshotSize, 0, len(rows))
	for _, r := range rows {
		tl, err := pgident.ParseTimelineID(r.TimelineID)
		if err != nil {
			return nil, fmt.Errorf("store: snapshot %s: %w", r.ID, err)
		}
		out = append(out, core.SnapshotSize{
			ProjectID: r.ProjectID.String(), SnapshotID: r.ID.String(), TimelineID: tl, Bytes: r.LogicalSize,
		})
	}
	return out, nil
}

func toBackupSchedule(r db.BackupSchedule) core.BackupSchedule {
	return core.BackupSchedule{
		BranchID:   r.BranchID.String(),
		ProjectID:  r.ProjectID.String(),
		Frequency:  core.BackupFrequency(r.Frequency),
		Hour:       int(r.Hour),
		Weekday:    int(r.Weekday),
		DayOfMonth: int(r.DayOfMonth),
		Retention:  fromSeconds(r.RetentionSeconds),
		NextAt:     utc(r.NextAt),
		CreatedAt:  utc(r.CreatedAt),
		UpdatedAt:  utc(r.UpdatedAt),
	}
}

func toBackupSchedules(rows []db.BackupSchedule) []core.BackupSchedule {
	out := make([]core.BackupSchedule, 0, len(rows))
	for _, r := range rows {
		out = append(out, toBackupSchedule(r))
	}
	core.SortBackupSchedules(out)
	return out
}

// ListBackupSchedules implements core.Tx.
func (t *Tx) ListBackupSchedules(ctx context.Context, branchID string) ([]core.BackupSchedule, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListBackupSchedules(ctx, bid)
	if err != nil {
		return nil, mapErr(err, "backup schedule of branch %s", branchID)
	}
	return toBackupSchedules(rows), nil
}

// ReplaceBackupSchedules implements core.Tx.
func (t *Tx) ReplaceBackupSchedules(ctx context.Context, branchID string, ss []core.BackupSchedule) error {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return err
	}
	if err := t.q.DeleteBackupSchedules(ctx, bid); err != nil {
		return mapErr(err, "clear backup schedule of branch %s", branchID)
	}
	for _, s := range ss {
		if s.BranchID != branchID {
			return fmt.Errorf("store: backup schedule of branch %s for branch %s", s.BranchID, branchID)
		}
		pid, err := parseID("project", s.ProjectID)
		if err != nil {
			return err
		}
		if err := t.q.InsertBackupSchedule(ctx, db.InsertBackupScheduleParams{
			BranchID: bid, ProjectID: pid, Frequency: string(s.Frequency),
			Hour: int16(s.Hour), Weekday: int16(s.Weekday), DayOfMonth: int16(s.DayOfMonth), //nolint:gosec // validated ranges
			RetentionSeconds: seconds(s.Retention), NextAt: s.NextAt, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
		}); err != nil {
			return mapErr(err, "backup schedule %s of branch %s", s.Frequency, branchID)
		}
	}
	return nil
}

// ListDueBackupSchedules implements core.Tx.
func (t *Tx) ListDueBackupSchedules(ctx context.Context, now time.Time, limit int) ([]core.BackupSchedule, error) {
	rows, err := t.q.ListDueBackupSchedules(ctx, db.ListDueBackupSchedulesParams{Now: now, Batch: int32(min(limit, 1<<20))})
	if err != nil {
		return nil, mapErr(err, "due backup schedules")
	}
	out := make([]core.BackupSchedule, 0, len(rows))
	for _, r := range rows {
		out = append(out, toBackupSchedule(r))
	}
	return out, nil
}

// SetBackupScheduleNext implements core.Tx.
func (t *Tx) SetBackupScheduleNext(ctx context.Context, branchID string, f core.BackupFrequency, next, at time.Time) error {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return err
	}
	n, err := t.q.SetBackupScheduleNext(ctx, db.SetBackupScheduleNextParams{
		NextAt: next, UpdatedAt: at, BranchID: bid, Frequency: string(f),
	})
	return affected(n, err, "backup schedule %s of branch %s", f, branchID)
}
