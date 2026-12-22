package control

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// Snapshots (architecture §4.1, "Snapshots"). A snapshot of a root branch
// is a timeline that branches from the branch's current timeline at the
// snapshot's LSN and is archived once storage created it: the pageserver
// keeps the ancestor layers a child's branch point needs, archived
// children included, so the snapshot stays restorable after the point
// leaves the branch's history window. A restore creates a timeline from
// the snapshot's and detaches it, so the restored branch is a root that
// shares nothing with the snapshot.

// SnapshotResult is a snapshot and the Operations a change triggered.
type SnapshotResult struct {
	Snapshot   core.Snapshot
	Operations []core.Operation
}

// CreateSnapshotInput describes a manual snapshot of a root branch.
type CreateSnapshotInput struct {
	ProjectID string
	BranchID  string
	// Name defaults to core.SnapshotName.
	Name string
	// Lsn is the point of the branch; zero means its head, which the
	// create_snapshot job resolves and records.
	Lsn pgident.Lsn
	// Timestamp, if set instead of Lsn, is the point as a time, resolved
	// to the last commit at or before it before anything is scheduled.
	Timestamp time.Time
	// ExpiresIn makes the snapshot expire; zero keeps it until deleted.
	ExpiresIn time.Duration
}

func checkSnapshotExpiry(d time.Duration) error {
	if d != 0 && (d%time.Second != 0 || d < core.MinSnapshotRetention || d > core.MaxSnapshotRetention) {
		return invalidf("expires_in %v must be whole seconds from %v to %v", d, core.MinSnapshotRetention, core.MaxSnapshotRetention)
	}
	return nil
}

func expiryAt(d time.Duration, at time.Time) *time.Time {
	if d == 0 {
		return nil
	}
	t := at.Add(d)
	return &t
}

// CreateSnapshot takes a snapshot of a root branch at its head, an LSN or a
// timestamp. It records the snapshot with its timeline and schedules
// create_snapshot, which creates and archives the timeline in storage.
// ProjectLimits.MaxSnapshots caps the project's snapshots.
func (s *Service) CreateSnapshot(ctx context.Context, idem Idempotency, in CreateSnapshotInput) (SnapshotResult, error) {
	if in.Name != "" {
		if err := validateName("snapshot", in.Name, core.MaxSnapshotNameLen); err != nil {
			return SnapshotResult{}, err
		}
	}
	if err := checkSnapshotExpiry(in.ExpiresIn); err != nil {
		return SnapshotResult{}, err
	}
	if !in.Timestamp.IsZero() {
		if in.Lsn.IsValid() {
			return SnapshotResult{}, invalidf("set at most one of lsn and timestamp")
		}
		in.Timestamp = in.Timestamp.UTC()
	}
	lsn := in.Lsn
	var pinned pgident.TimelineID
	if !in.Timestamp.IsZero() {
		if out, ok, err := replayed[SnapshotResult](s, ctx, idem, "CreateSnapshot", in); err != nil || ok {
			return out, err
		}
		var err error
		lsn, pinned, err = s.lsnAtTime(ctx, in.ProjectID, in.BranchID, in.Timestamp,
			func(_ core.Tx, _ *core.Project, src *core.Branch) error { return src.CanSnapshot() })
		if err != nil {
			return SnapshotResult{}, err
		}
	}
	return mutate(s, ctx, idem, "CreateSnapshot", in, func(tx core.Tx, at time.Time) (SnapshotResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return SnapshotResult{}, err
		}
		if err := p.CheckStorageQuota(); err != nil {
			return SnapshotResult{}, err
		}
		b, err := projectBranch(ctx, tx, p.ID, in.BranchID)
		if err != nil {
			return SnapshotResult{}, err
		}
		if !pinned.IsZero() && b.CurrentTimelineID != pinned {
			return SnapshotResult{}, fmt.Errorf("%w: branch %s changed timeline while its timestamp was resolved; retry", ErrLocked, b.ID)
		}
		sn := core.Snapshot{Name: in.Name, Lsn: lsn, ExpiresAt: expiryAt(in.ExpiresIn, at)}
		if !in.Timestamp.IsZero() {
			sn.SourceTimestamp = &in.Timestamp
		}
		return s.createSnapshot(ctx, tx, &p, &b, sn, at)
	})
}

// createSnapshot checks and schedules a snapshot of b in the request's
// transaction under the project lock. sn carries Name (defaulted here),
// Lsn, SourceTimestamp, Frequency and ExpiresAt.
func (s *Service) createSnapshot(ctx context.Context, tx core.Tx, p *core.Project, b *core.Branch, sn core.Snapshot, at time.Time) (SnapshotResult, error) {
	if err := b.CanSnapshot(); err != nil {
		return SnapshotResult{}, err
	}
	if limit := p.Limits.MaxSnapshots; limit > 0 {
		n, err := tx.CountSnapshots(ctx, p.ID)
		if err != nil {
			return SnapshotResult{}, err
		}
		if n >= limit {
			return SnapshotResult{}, limitf("project %s already has %d snapshots", p.ID, n)
		}
	}
	src, err := tx.GetTimeline(ctx, b.CurrentTimelineID)
	if err != nil {
		return SnapshotResult{}, err
	}
	if src.DeletedAt != nil {
		return SnapshotResult{}, fmt.Errorf("%w: branch %s has no timeline in storage", core.ErrFailedPrecondition, b.ID)
	}
	if sn.Name == "" {
		sn.Name = core.SnapshotName(b.Name, sn.Frequency, at)
	}
	tl := core.Timeline{
		ID:                 pgident.NewTimelineID(),
		ProjectID:          p.ID,
		AncestorTimelineID: b.CurrentTimelineID,
		AncestorLsn:        sn.Lsn,
		CreatedAt:          at,
	}
	created, err := s.schedule(ctx, tx, p.ID, newOp(at, p.ID, b.ID, "", core.ActionCreateSnapshot))
	if err != nil {
		return SnapshotResult{}, err
	}
	if err := tx.CreateTimeline(ctx, &tl); err != nil {
		return SnapshotResult{}, err
	}
	sn.ID, sn.ProjectID, sn.SourceBranchID, sn.TimelineID = newID(), p.ID, b.ID, tl.ID
	sn.OperationID, sn.CreatedAt, sn.UpdatedAt = created[0].ID, at, at
	if err := tx.CreateSnapshot(ctx, &sn); err != nil {
		return SnapshotResult{}, err
	}
	sn.State = core.SnapshotCreating
	return SnapshotResult{Snapshot: sn, Operations: created}, nil
}

// projectSnapshot returns a live snapshot of a project.
func projectSnapshot(ctx context.Context, tx core.Tx, projectID, id string) (core.Snapshot, error) {
	sn, err := tx.GetSnapshot(ctx, id)
	if err != nil {
		return core.Snapshot{}, err
	}
	if sn.ProjectID != projectID {
		return core.Snapshot{}, notFoundf("snapshot %s", id)
	}
	return sn, nil
}

// GetSnapshot returns a snapshot of a live project.
func (s *Service) GetSnapshot(ctx context.Context, projectID, id string) (core.Snapshot, error) {
	return read(s, ctx, func(tx core.Tx) (core.Snapshot, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return core.Snapshot{}, err
		}
		return projectSnapshot(ctx, tx, projectID, id)
	})
}

// ListSnapshots returns the snapshots of a live project.
func (s *Service) ListSnapshots(ctx context.Context, projectID string) ([]core.Snapshot, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.Snapshot, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		return tx.ListSnapshots(ctx, projectID)
	})
}

// UpdateSnapshotInput changes a snapshot. Nil fields stay unchanged.
type UpdateSnapshotInput struct {
	ProjectID  string
	SnapshotID string
	Name       *string
	// ExpiresIn sets the expiry relative to now; zero clears it.
	ExpiresIn *time.Duration
}

// UpdateSnapshot renames a snapshot or changes its expiry; metadata only.
func (s *Service) UpdateSnapshot(ctx context.Context, idem Idempotency, in UpdateSnapshotInput) (core.Snapshot, error) {
	if in.Name != nil {
		if err := validateName("snapshot", *in.Name, core.MaxSnapshotNameLen); err != nil {
			return core.Snapshot{}, err
		}
	}
	if in.ExpiresIn != nil {
		if err := checkSnapshotExpiry(*in.ExpiresIn); err != nil {
			return core.Snapshot{}, err
		}
	}
	return mutate(s, ctx, idem, "UpdateSnapshot", in, func(tx core.Tx, at time.Time) (core.Snapshot, error) {
		if _, err := lockLiveProject(ctx, tx, in.ProjectID); err != nil {
			return core.Snapshot{}, err
		}
		sn, err := projectSnapshot(ctx, tx, in.ProjectID, in.SnapshotID)
		if err != nil {
			return core.Snapshot{}, err
		}
		if in.Name != nil {
			sn.Name = *in.Name
		}
		if in.ExpiresIn != nil {
			sn.ExpiresAt = expiryAt(*in.ExpiresIn, at)
		}
		sn.UpdatedAt = at
		if err := tx.UpdateSnapshot(ctx, &sn); err != nil {
			return core.Snapshot{}, err
		}
		return sn, nil
	})
}

// DeleteSnapshot soft-deletes a snapshot and schedules delete_snapshot,
// which deletes its timeline in storage. Branches restored from it are
// unaffected: a restore that is still creating its timeline keeps the
// snapshot's timeline until the orphan sweep finds it unused.
func (s *Service) DeleteSnapshot(ctx context.Context, idem Idempotency, projectID, id string) (SnapshotResult, error) {
	in := struct{ ProjectID, SnapshotID string }{projectID, id}
	return mutate(s, ctx, idem, "DeleteSnapshot", in, func(tx core.Tx, at time.Time) (SnapshotResult, error) {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return SnapshotResult{}, err
		}
		sn, err := projectSnapshot(ctx, tx, projectID, id)
		if err != nil {
			return SnapshotResult{}, err
		}
		return s.deleteSnapshot(ctx, tx, sn, at)
	})
}

// deleteSnapshot is DeleteSnapshot inside its transaction, which holds the
// project lock.
func (s *Service) deleteSnapshot(ctx context.Context, tx core.Tx, sn core.Snapshot, at time.Time) (SnapshotResult, error) {
	created, err := s.schedule(ctx, tx, sn.ProjectID, newOp(at, sn.ProjectID, sn.SourceBranchID, "", core.ActionDeleteSnapshot))
	if err != nil {
		return SnapshotResult{}, err
	}
	if err := tx.SoftDeleteSnapshot(ctx, sn.ID, created[0].ID, at); err != nil {
		return SnapshotResult{}, err
	}
	sn.DeletedAt, sn.UpdatedAt, sn.DeleteOperationID = &at, at, created[0].ID
	return SnapshotResult{Snapshot: sn, Operations: created}, nil
}

// RestoreSnapshotInput describes a restore from a snapshot: to a new root
// branch, or onto an existing branch, which keeps its ID, name, endpoints
// and connection strings while its old data is kept as a backup branch.
type RestoreSnapshotInput struct {
	ProjectID  string
	SnapshotID string
	// TargetBranchID is the branch to restore onto; empty creates a new
	// branch.
	TargetBranchID string
	// Name names the new branch (a generated "br-…" name by default);
	// only without TargetBranchID.
	Name string
	// PreserveUnderName names the backup branch of the target;
	// core.BackupBranchName by default. Only with TargetBranchID.
	PreserveUnderName string
	// Endpoint, if set, also creates a read_write endpoint on the new
	// branch. Only without TargetBranchID: the target's endpoints restart
	// on the restored data.
	Endpoint *ComputeSettings
}

// RestoreSnapshot restores a snapshot. To a new branch, it creates a root
// branch on a new timeline from the snapshot's and schedules
// create_timeline, detach_ancestor (which makes the timeline a root in
// storage) and, with an endpoint, start_compute. Onto a branch, it
// schedules restore_branch, which keeps the branch's old data as a backup
// branch, and restart_compute for each of its endpoints; the branch becomes
// a root.
func (s *Service) RestoreSnapshot(ctx context.Context, idem Idempotency, in RestoreSnapshotInput) (BranchResult, error) {
	if in.TargetBranchID == "" {
		if in.PreserveUnderName != "" {
			return BranchResult{}, invalidf("preserve_under_name needs target_branch_id")
		}
		if in.Name != "" {
			if err := validateName("branch", in.Name, core.MaxBranchNameLen); err != nil {
				return BranchResult{}, err
			}
		}
	} else {
		if in.Name != "" || in.Endpoint != nil {
			return BranchResult{}, invalidf("name and endpoint are for a restore to a new branch; omit target_branch_id")
		}
		if in.PreserveUnderName != "" {
			if err := validateName("backup branch", in.PreserveUnderName, core.MaxBranchNameLen); err != nil {
				return BranchResult{}, err
			}
		}
	}
	out, err := mutate(s, ctx, idem, "RestoreSnapshot", in, func(tx core.Tx, at time.Time) (BranchResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return BranchResult{}, err
		}
		sn, err := projectSnapshot(ctx, tx, p.ID, in.SnapshotID)
		if err != nil {
			return BranchResult{}, err
		}
		if sn.State != core.SnapshotReady {
			return BranchResult{}, fmt.Errorf("%w: snapshot %s is %s", core.ErrFailedPrecondition, sn.ID, sn.State)
		}
		if in.TargetBranchID != "" {
			b, err := projectBranch(ctx, tx, p.ID, in.TargetBranchID)
			if err != nil {
				return BranchResult{}, err
			}
			return s.restoreSnapshotOnto(ctx, tx, &p, b, &sn, in.PreserveUnderName, at)
		}
		return s.restoreSnapshotToNew(ctx, tx, &p, &sn, in, at)
	})
	if err == nil && in.TargetBranchID != "" {
		s.invalidate(ctx, core.ProjectChanged(in.ProjectID))
	}
	return out, err
}

func (s *Service) restoreSnapshotToNew(ctx context.Context, tx core.Tx, p *core.Project, sn *core.Snapshot, in RestoreSnapshotInput, at time.Time) (BranchResult, error) {
	if in.Endpoint != nil && p.Limits.Suspended {
		return BranchResult{}, limitf("project %s is suspended", p.ID)
	}
	if err := checkBranchCounts(ctx, tx, p, true); err != nil {
		return BranchResult{}, err
	}
	name := in.Name
	if name == "" {
		name = newBranchName()
	}
	tl := core.Timeline{
		ID:                 pgident.NewTimelineID(),
		ProjectID:          p.ID,
		AncestorTimelineID: sn.TimelineID,
		SourceSnapshotID:   sn.ID,
		CreatedAt:          at,
	}
	b := core.Branch{
		ID:                newID(),
		ProjectID:         p.ID,
		Name:              name,
		Kind:              core.BranchStandard,
		CurrentTimelineID: tl.ID,
		CreatedAt:         at,
		UpdatedAt:         at,
		// Its children cannot be reset from it during the cooldown.
		SnapshotRestoredAt: &at,
	}
	first := newOp(at, p.ID, b.ID, "", core.ActionCreateTimeline)
	detach := newOp(at, p.ID, b.ID, "", core.ActionDetachAncestor).after(first)
	ops := []pendingOp{first, detach}
	var eps []core.Endpoint
	if in.Endpoint != nil {
		ep, err := s.planEndpoint(p, &b, core.EndpointReadWrite, *in.Endpoint, at)
		if err != nil {
			return BranchResult{}, err
		}
		eps = append(eps, ep)
		ops = append(ops, newOp(at, p.ID, b.ID, ep.ID, core.ActionStartCompute).after(detach))
	}
	if err := tx.CreateTimeline(ctx, &tl); err != nil {
		return BranchResult{}, err
	}
	if err := tx.CreateBranch(ctx, &b); err != nil {
		return BranchResult{}, err
	}
	// The roles and databases the snapshot's source branch has now; the
	// snapshot holds the catalog of its own point.
	if err := tx.CopyBranchAccess(ctx, sn.SourceBranchID, b.ID, at); err != nil {
		return BranchResult{}, err
	}
	for i := range eps {
		if err := tx.CreateEndpoint(ctx, &eps[i]); err != nil {
			return BranchResult{}, err
		}
	}
	created, err := s.schedule(ctx, tx, p.ID, ops...)
	if err != nil {
		return BranchResult{}, err
	}
	return BranchResult{Branch: b, Endpoints: eps, Operations: created}, nil
}

// restoreSnapshotOnto schedules a restore of b from a snapshot. The backup
// branch is not optional: it is what keeps b's old data, and a protected
// branch may be restored because of it.
func (s *Service) restoreSnapshotOnto(ctx context.Context, tx core.Tx, p *core.Project, b core.Branch, sn *core.Snapshot, preserve string, at time.Time) (BranchResult, error) {
	if b.Kind == core.BranchSchemaOnly || b.Kind == core.BranchAnonymized {
		return BranchResult{}, invalidf("%s branch %s cannot be restored", b.Kind, b.ID)
	}
	restore := core.BranchRestore{
		ProjectID: p.ID, BranchID: b.ID, SourceSnapshotID: sn.ID,
		OldTimelineID: b.CurrentTimelineID, NewTimelineID: pgident.NewTimelineID(), CreatedAt: at,
		BackupBranchID: newID(), BackupBranchName: preserve,
	}
	if preserve != "" {
		branches, err := tx.ListBranches(ctx, p.ID)
		if err != nil {
			return BranchResult{}, err
		}
		for _, o := range branches {
			if o.Name == preserve {
				return BranchResult{}, fmt.Errorf("%w: branch name %q is taken", core.ErrAlreadyExists, preserve)
			}
		}
	} else {
		restore.BackupBranchName = core.BackupBranchName(b.Name, at)
	}
	// The backup is one more branch, a root if b is one; b becomes a root.
	if err := checkBranchCounts(ctx, tx, p, true); err != nil {
		return BranchResult{}, err
	}
	eps, err := tx.ListEndpoints(ctx, p.ID, b.ID)
	if err != nil {
		return BranchResult{}, err
	}
	tl := core.Timeline{
		ID:                 restore.NewTimelineID,
		ProjectID:          p.ID,
		AncestorTimelineID: sn.TimelineID,
		SourceSnapshotID:   sn.ID,
		CreatedAt:          at,
	}
	if err := tx.CreateTimeline(ctx, &tl); err != nil {
		return BranchResult{}, err
	}
	first := newOp(at, p.ID, b.ID, "", core.ActionRestoreBranch)
	ops := []pendingOp{first}
	for _, ep := range eps {
		ops = append(ops, newOp(at, p.ID, b.ID, ep.ID, core.ActionRestartCompute).after(first))
	}
	created, err := s.schedule(ctx, tx, p.ID, ops...)
	if err != nil {
		return BranchResult{}, err
	}
	restore.OperationID = created[0].ID
	if err := tx.CreateBranchRestore(ctx, &restore); err != nil {
		return BranchResult{}, err
	}
	return BranchResult{Branch: b, Endpoints: eps, Operations: created}, nil
}

// BackupScheduleEntry is one entry of an UpdateBackupSchedule request.
type BackupScheduleEntry struct {
	Frequency  core.BackupFrequency
	Hour       int
	Weekday    int
	DayOfMonth int
	Retention  time.Duration
}

// GetBackupSchedule returns a branch's backup schedule.
func (s *Service) GetBackupSchedule(ctx context.Context, projectID, branchID string) ([]core.BackupSchedule, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.BackupSchedule, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		if _, err := projectBranch(ctx, tx, projectID, branchID); err != nil {
			return nil, err
		}
		return tx.ListBackupSchedules(ctx, branchID)
	})
}

// UpdateBackupSchedule replaces a root branch's backup schedule; an empty
// one turns scheduled backups off. Each entry's next snapshot is its first
// slot after now. Snapshots the schedule took keep their expiry.
func (s *Service) UpdateBackupSchedule(ctx context.Context, idem Idempotency, projectID, branchID string, entries []BackupScheduleEntry) ([]core.BackupSchedule, error) {
	in := struct {
		ProjectID, BranchID string
		Entries             []BackupScheduleEntry
	}{projectID, branchID, entries}
	return mutate(s, ctx, idem, "UpdateBackupSchedule", in, func(tx core.Tx, at time.Time) ([]core.BackupSchedule, error) {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		b, err := projectBranch(ctx, tx, projectID, branchID)
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 {
			if err := b.CanSnapshot(); err != nil {
				return nil, err
			}
		}
		old, err := tx.ListBackupSchedules(ctx, branchID)
		if err != nil {
			return nil, err
		}
		created := map[core.BackupFrequency]time.Time{}
		for _, o := range old {
			created[o.Frequency] = o.CreatedAt
		}
		ss := make([]core.BackupSchedule, 0, len(entries))
		for _, e := range entries {
			sc := core.BackupSchedule{
				BranchID: b.ID, ProjectID: projectID, Frequency: e.Frequency, Hour: e.Hour,
				Weekday: e.Weekday, DayOfMonth: e.DayOfMonth, Retention: e.Retention,
				CreatedAt: at, UpdatedAt: at,
			}
			if c, ok := created[e.Frequency]; ok {
				sc.CreatedAt = c
			}
			sc.NextAt = sc.NextAfter(at)
			ss = append(ss, sc)
		}
		if err := core.ValidateBackupSchedules(ss); err != nil {
			return nil, err
		}
		core.SortBackupSchedules(ss)
		if err := tx.ReplaceBackupSchedules(ctx, b.ID, ss); err != nil {
			return nil, err
		}
		return ss, nil
	})
}

// takeScheduledSnapshot takes the snapshot a due backup schedule entry
// asks for, if under the project lock it is still due, and moves the entry
// to its next slot (missed slots are skipped, as a backup of a past slot
// cannot be taken). An entry whose branch can no longer be snapshotted, or
// whose project has MaxSnapshots snapshots, only moves on; skip says why.
// It reports false, without error, when it took none; a conflicting
// Operation leaves the entry due for the next run.
func (s *Service) takeScheduledSnapshot(ctx context.Context, e core.BackupSchedule, nowAt time.Time) (ok bool, skip, err error) {
	err = s.store.InTx(ctx, func(tx core.Tx) error {
		ok, skip = false, nil
		p, err := lockLiveProject(ctx, tx, e.ProjectID)
		if err != nil {
			return err
		}
		b, err := projectBranch(ctx, tx, p.ID, e.BranchID)
		if err != nil {
			return err
		}
		ss, err := tx.ListBackupSchedules(ctx, b.ID)
		if err != nil {
			return err
		}
		var cur *core.BackupSchedule
		for i := range ss {
			if ss[i].Frequency == e.Frequency {
				cur = &ss[i]
			}
		}
		if cur == nil || cur.NextAt.After(nowAt) {
			return nil
		}
		at := now()
		next := cur.NextAfter(nowAt)
		_, err = s.createSnapshot(ctx, tx, &p, &b, core.Snapshot{
			Frequency: cur.Frequency, ExpiresAt: expiryAt(cur.Retention, at),
		}, at)
		switch {
		case errors.Is(err, ErrLocked):
			return err
		case errors.Is(err, core.ErrLimitExceeded), errors.Is(err, core.ErrInvalidArgument), errors.Is(err, core.ErrFailedPrecondition):
			skip = err
		case err != nil:
			return err
		default:
			ok = true
		}
		return tx.SetBackupScheduleNext(ctx, b.ID, cur.Frequency, next, at)
	})
	switch {
	case errors.Is(err, ErrLocked), errors.Is(err, core.ErrNotFound):
		return false, nil, nil
	case err != nil:
		return false, nil, err
	}
	return ok, skip, nil
}

// expireSnapshot deletes a snapshot of a live project if, under the
// project lock, it still expires no later than cutoff. It reports false,
// without error, when there is nothing to do.
func (s *Service) expireSnapshot(ctx context.Context, projectID, id string, cutoff time.Time) (bool, error) {
	ok := false
	err := s.store.InTx(ctx, func(tx core.Tx) error {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return err
		}
		sn, err := projectSnapshot(ctx, tx, projectID, id)
		if err != nil {
			return err
		}
		if sn.ExpiresAt == nil || sn.ExpiresAt.After(cutoff) {
			return nil
		}
		if _, err := s.deleteSnapshot(ctx, tx, sn, now()); err != nil {
			return err
		}
		ok = true
		return nil
	})
	switch {
	case errors.Is(err, ErrLocked), errors.Is(err, core.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return ok, nil
}

// ExpireSnapshots is the snapshot expiry: it deletes every snapshot whose
// expiry passed (manual ones with expires_in, and the ones backup
// schedules took). It returns how many it deleted.
func (s *Sweeper) ExpireSnapshots(ctx context.Context) (int, error) {
	var sns []core.Snapshot
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		sns, err = tx.ListExpiredSnapshots(ctx, s.cfg.Now(), s.cfg.BatchSize)
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, sn := range sns {
		ok, err := s.svc.expireSnapshot(ctx, sn.ProjectID, sn.ID, s.cfg.Now())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			n++
			s.cfg.Log.Info("deleted expired snapshot", "project_id", sn.ProjectID, "snapshot_id", sn.ID, "expires_at", sn.ExpiresAt)
		}
	}
	return n, errors.Join(errs...)
}

// TakeScheduledSnapshots is the backup scheduler: it takes a snapshot for
// every backup schedule entry that is due and moves the entry to its next
// slot. It returns how many snapshots it took.
func (s *Sweeper) TakeScheduledSnapshots(ctx context.Context) (int, error) {
	nowAt := s.cfg.Now()
	var due []core.BackupSchedule
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		due, err = tx.ListDueBackupSchedules(ctx, nowAt, s.cfg.BatchSize)
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, e := range due {
		ok, skip, err := s.svc.takeScheduledSnapshot(ctx, e, nowAt)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if skip != nil {
			s.cfg.Log.Warn("scheduled snapshot skipped", "project_id", e.ProjectID, "branch_id", e.BranchID,
				"frequency", e.Frequency, "slot", e.NextAt, "err", skip)
		}
		if ok {
			n++
			s.cfg.Log.Info("took scheduled snapshot", "project_id", e.ProjectID, "branch_id", e.BranchID,
				"frequency", e.Frequency, "slot", e.NextAt)
		}
	}
	return n, errors.Join(errs...)
}

// Snapshots runs the snapshot expiry, then the backup scheduler: the
// periodic snapshot task. It returns how many snapshots it deleted and
// took.
func (s *Sweeper) Snapshots(ctx context.Context) (int, error) {
	expired, err1 := s.ExpireSnapshots(ctx)
	taken, err2 := s.TakeScheduledSnapshots(ctx)
	return expired + taken, errors.Join(err1, err2)
}
