package controltest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// snapshot fills a stored snapshot's LSN and state from its timeline, as
// the store's join does.
func (tx *Tx) snapshot(s core.Snapshot) core.Snapshot {
	tl := tx.st.timelines[s.TimelineID.String()]
	s.Lsn = tl.AncestorLsn
	switch {
	case tl.DeletedAt != nil && s.DeletedAt == nil:
		s.State = core.SnapshotFailed
	case tl.State == core.TimelineReady:
		s.State = core.SnapshotReady
	default:
		s.State = core.SnapshotCreating
	}
	return s
}

// ListChildTimelines implements core.Tx.
func (tx *Tx) ListChildTimelines(_ context.Context, id pgident.TimelineID) ([]core.Timeline, error) {
	var out []core.Timeline
	for _, tl := range tx.st.timelines {
		if tl.AncestorTimelineID == id && tl.DeletedAt == nil {
			out = append(out, tl)
		}
	}
	sortTimelines(out, func(t core.Timeline) core.Timeline { return t })
	return out, nil
}

// CreateSnapshot implements core.Tx.
func (tx *Tx) CreateSnapshot(_ context.Context, s *core.Snapshot) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.snapshots[s.ID]; ok {
		return exists("snapshot %s", s.ID)
	}
	if _, ok := tx.st.timelines[s.TimelineID.String()]; !ok {
		return notFound("timeline", s.TimelineID.String())
	}
	if _, ok := tx.st.branches[s.SourceBranchID]; !ok {
		return notFound("branch", s.SourceBranchID)
	}
	if _, ok := tx.st.operations[s.OperationID]; !ok {
		return notFound("operation", s.OperationID)
	}
	for _, o := range tx.st.snapshots {
		if o.TimelineID == s.TimelineID || o.OperationID == s.OperationID {
			return exists("snapshot on timeline %s", s.TimelineID)
		}
	}
	c := *s
	c.Lsn, c.State, c.UpdatedAt, c.DeleteOperationID, c.DeletedAt, c.LogicalSize = 0, "", s.CreatedAt, "", nil, nil
	tx.st.snapshots[s.ID] = c
	return nil
}

// GetSnapshot implements core.Tx.
func (tx *Tx) GetSnapshot(_ context.Context, id string) (core.Snapshot, error) {
	s, ok := tx.st.snapshots[id]
	if !ok || s.DeletedAt != nil {
		return core.Snapshot{}, notFound("snapshot", id)
	}
	return tx.snapshot(s), nil
}

// GetSnapshotByOperation implements core.Tx.
func (tx *Tx) GetSnapshotByOperation(_ context.Context, operationID string) (core.Snapshot, error) {
	for _, s := range tx.st.snapshots {
		if operationID != "" && (s.OperationID == operationID || s.DeleteOperationID == operationID) {
			return tx.snapshot(s), nil
		}
	}
	return core.Snapshot{}, notFound("snapshot of operation", operationID)
}

// GetSnapshotByTimeline implements core.Tx.
func (tx *Tx) GetSnapshotByTimeline(_ context.Context, id pgident.TimelineID) (core.Snapshot, error) {
	for _, s := range tx.st.snapshots {
		if s.TimelineID == id {
			return tx.snapshot(s), nil
		}
	}
	return core.Snapshot{}, notFound("snapshot on timeline", id.String())
}

func (tx *Tx) liveSnapshots(keep func(core.Snapshot) bool) []core.Snapshot {
	out := sortedByID(tx.st.snapshots,
		func(s core.Snapshot) bool { return s.DeletedAt == nil && keep(s) },
		func(s core.Snapshot) string { return s.ID })
	for i, s := range out {
		out[i] = tx.snapshot(s)
	}
	return out
}

// ListSnapshots implements core.Tx.
func (tx *Tx) ListSnapshots(_ context.Context, projectID string) ([]core.Snapshot, error) {
	return tx.liveSnapshots(func(s core.Snapshot) bool { return s.ProjectID == projectID }), nil
}

// CountSnapshots implements core.Tx.
func (tx *Tx) CountSnapshots(ctx context.Context, projectID string) (int, error) {
	ss, err := tx.ListSnapshots(ctx, projectID)
	return len(ss), err
}

// UpdateSnapshot implements core.Tx.
func (tx *Tx) UpdateSnapshot(_ context.Context, s *core.Snapshot) error {
	if err := tx.write(); err != nil {
		return err
	}
	c, ok := tx.st.snapshots[s.ID]
	if !ok || c.DeletedAt != nil {
		return notFound("snapshot", s.ID)
	}
	c.Name, c.ExpiresAt, c.UpdatedAt = s.Name, s.ExpiresAt, s.UpdatedAt
	tx.st.snapshots[s.ID] = c
	return nil
}

// SoftDeleteSnapshot implements core.Tx.
func (tx *Tx) SoftDeleteSnapshot(_ context.Context, id, operationID string, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	c, ok := tx.st.snapshots[id]
	if !ok || c.DeletedAt != nil {
		return notFound("snapshot", id)
	}
	if _, ok := tx.st.operations[operationID]; operationID != "" && !ok {
		return notFound("operation", operationID)
	}
	c.DeletedAt, c.UpdatedAt, c.DeleteOperationID = &at, at, operationID
	tx.st.snapshots[id] = c
	return nil
}

// ListExpiredSnapshots implements core.Tx.
func (tx *Tx) ListExpiredSnapshots(_ context.Context, now time.Time, limit int) ([]core.Snapshot, error) {
	out := tx.liveSnapshots(func(s core.Snapshot) bool {
		p, ok := tx.st.projects[s.ProjectID]
		return s.ExpiresAt != nil && !s.ExpiresAt.After(now) && ok && p.DeletedAt == nil
	})
	slices.SortStableFunc(out, func(a, b core.Snapshot) int { return a.ExpiresAt.Compare(*b.ExpiresAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SetSnapshotLogicalSize implements core.Tx.
func (tx *Tx) SetSnapshotLogicalSize(_ context.Context, id string, size int64) error {
	if err := tx.write(); err != nil {
		return err
	}
	c, ok := tx.st.snapshots[id]
	if !ok {
		return notFound("snapshot", id)
	}
	if size < 0 { // the store's CHECK
		return fmt.Errorf("controltest: snapshot %s: negative size %d", id, size)
	}
	c.LogicalSize = &size
	tx.st.snapshots[id] = c
	return nil
}

// SetSnapshotIncrementalSize implements core.Tx.
func (tx *Tx) SetSnapshotIncrementalSize(_ context.Context, id string, size int64) error {
	if err := tx.write(); err != nil {
		return err
	}
	c, ok := tx.st.snapshots[id]
	if !ok {
		return notFound("snapshot", id)
	}
	if size < 0 {
		return fmt.Errorf("controltest: snapshot %s: negative incremental size %d", id, size)
	}
	c.IncrementalSize = &size
	tx.st.snapshots[id] = c
	return nil
}

// ListSnapshotSizes implements core.Tx.
func (tx *Tx) ListSnapshotSizes(_ context.Context, projectIDs []string) ([]core.SnapshotSize, error) {
	ss := tx.liveSnapshots(func(s core.Snapshot) bool {
		p, ok := tx.st.projects[s.ProjectID]
		tl := tx.st.timelines[s.TimelineID.String()]
		return (s.IncrementalSize != nil || s.LogicalSize != nil) && ok && p.DeletedAt == nil && tl.DeletedAt == nil && slices.Contains(projectIDs, s.ProjectID)
	})
	slices.SortStableFunc(ss, func(a, b core.Snapshot) int { return cmp.Compare(a.ProjectID, b.ProjectID) })
	var out []core.SnapshotSize
	for _, s := range ss {
		bytes := int64(0)
		if s.IncrementalSize != nil {
			bytes = *s.IncrementalSize
		} else if s.LogicalSize != nil {
			bytes = *s.LogicalSize
		}
		out = append(out, core.SnapshotSize{ProjectID: s.ProjectID, SnapshotID: s.ID, TimelineID: s.TimelineID, Bytes: bytes})
	}
	return out, nil
}

// ListBackupSchedules implements core.Tx.
func (tx *Tx) ListBackupSchedules(_ context.Context, branchID string) ([]core.BackupSchedule, error) {
	out := slices.Clone(tx.st.schedules[branchID])
	core.SortBackupSchedules(out)
	return out, nil
}

// ReplaceBackupSchedules implements core.Tx.
func (tx *Tx) ReplaceBackupSchedules(_ context.Context, branchID string, ss []core.BackupSchedule) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.branches[branchID]; !ok {
		return notFound("branch", branchID)
	}
	for _, s := range ss {
		if s.BranchID != branchID {
			return fmt.Errorf("controltest: backup schedule of branch %s for branch %s", s.BranchID, branchID)
		}
	}
	if err := core.ValidateBackupSchedules(ss); err != nil { // the store's CHECKs
		return err
	}
	if len(ss) == 0 {
		delete(tx.st.schedules, branchID)
		return nil
	}
	tx.st.schedules[branchID] = slices.Clone(ss)
	return nil
}

// ListDueBackupSchedules implements core.Tx.
func (tx *Tx) ListDueBackupSchedules(_ context.Context, now time.Time, limit int) ([]core.BackupSchedule, error) {
	var out []core.BackupSchedule
	for bid, ss := range tx.st.schedules {
		if tx.st.branchDel[bid] {
			continue
		}
		for _, s := range ss {
			p, ok := tx.st.projects[s.ProjectID]
			if ok && p.DeletedAt == nil && !s.NextAt.After(now) {
				out = append(out, s)
			}
		}
	}
	slices.SortFunc(out, func(a, b core.BackupSchedule) int {
		return cmp.Or(a.NextAt.Compare(b.NextAt), cmp.Compare(a.BranchID, b.BranchID), cmp.Compare(a.Frequency, b.Frequency))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SetBackupScheduleNext implements core.Tx.
func (tx *Tx) SetBackupScheduleNext(_ context.Context, branchID string, f core.BackupFrequency, next, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	ss := slices.Clone(tx.st.schedules[branchID])
	for i, s := range ss {
		if s.Frequency == f {
			ss[i].NextAt, ss[i].UpdatedAt = next, at
			tx.st.schedules[branchID] = ss
			return nil
		}
	}
	return notFound("backup schedule", branchID+"/"+string(f))
}
