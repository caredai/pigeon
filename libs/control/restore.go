package control

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// RestoreBranchInput describes a restore (architecture §4.1): the branch
// gets new data from a point of the source branch, keeping its ID, name,
// endpoints and connection strings.
type RestoreBranchInput struct {
	ProjectID string
	BranchID  string
	// SourceBranchID is the branch itself (restore to its own history,
	// which needs SourceLsn and PreserveUnderName), its parent (Reset from
	// Parent) or another branch of the project, which becomes the branch's
	// parent.
	SourceBranchID string
	// SourceLsn is the point of the source branch; zero means its head,
	// which the restore_branch job resolves and records.
	SourceLsn pgident.Lsn
	// SourceTimestamp, if set instead of SourceLsn, is the point of the
	// source branch as a time. The request resolves it to an LSN through
	// Config.History before it schedules anything.
	SourceTimestamp time.Time
	// PreserveUnderName, if set, keeps the old data as a backup branch of
	// that name. It is required for a restore to the branch's own history
	// and for a branch with children, which move to the backup branch.
	PreserveUnderName string
}

// RestoreBranch restores a branch. It records a new timeline from the
// source branch and schedules, in this order, restore_branch, which creates
// the timeline in storage and swaps the branch onto it, restart_compute for
// each endpoint of the branch, so running computes attach to the new
// timeline, and, without a backup branch, delete_timeline, which deletes
// the replaced timeline. The later Operations depend on restore_branch, so
// they are skipped if it fails. The branch in the result is the state
// before the swap.
func (s *Service) RestoreBranch(ctx context.Context, idem Idempotency, in RestoreBranchInput) (BranchResult, error) {
	if in.PreserveUnderName != "" {
		if err := validateName("backup branch", in.PreserveUnderName, core.MaxBranchNameLen); err != nil {
			return BranchResult{}, err
		}
	}
	if in.SourceBranchID == "" {
		return BranchResult{}, invalidf("a source branch is required")
	}
	if !in.SourceTimestamp.IsZero() {
		if in.SourceLsn.IsValid() {
			return BranchResult{}, invalidf("set at most one of source_lsn and source_timestamp")
		}
		// The JSON of a time keeps its zone; hash one form of it.
		in.SourceTimestamp = in.SourceTimestamp.UTC()
	}
	lsn := in.SourceLsn
	var pinned pgident.TimelineID
	if !in.SourceTimestamp.IsZero() {
		if out, ok, err := replayed[BranchResult](s, ctx, idem, "RestoreBranch", in); err != nil || ok {
			return out, err
		}
		var err error
		lsn, pinned, err = s.lsnAtTime(ctx, in.ProjectID, in.SourceBranchID, in.SourceTimestamp,
			func(tx core.Tx, p *core.Project, src *core.Branch) error {
				b, err := projectBranch(ctx, tx, p.ID, in.BranchID)
				if err != nil {
					return err
				}
				// restoreBranch says the same; fail before asking storage.
				if err := checkRestoreSource(&b, src, in.PreserveUnderName); err != nil {
					return err
				}
				return s.checkSnapshotCooldown(&b, src, now())
			})
		if err != nil {
			return BranchResult{}, err
		}
	}
	return mutate(s, ctx, idem, "RestoreBranch", in, func(tx core.Tx, at time.Time) (BranchResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return BranchResult{}, err
		}
		if err := p.CheckStorageQuota(); err != nil {
			return BranchResult{}, err
		}
		b, err := projectBranch(ctx, tx, p.ID, in.BranchID)
		if err != nil {
			return BranchResult{}, err
		}
		if !pinned.IsZero() {
			// The LSN belongs to the timeline it was resolved on.
			src, err := projectBranch(ctx, tx, p.ID, in.SourceBranchID)
			if err != nil {
				return BranchResult{}, err
			}
			if src.CurrentTimelineID != pinned {
				return BranchResult{}, fmt.Errorf("%w: source branch %s changed timeline while its timestamp was resolved; retry", ErrLocked, src.ID)
			}
		}
		return s.restoreBranch(ctx, tx, &p, b, in.SourceBranchID, lsn, in.PreserveUnderName, at)
	})
}

// lsnAtTime resolves ts on the current timeline of a project's source
// branch, outside any transaction since it asks storage; check, if set,
// first vets the request in the read transaction, so a request that would
// fail anyway does not ask storage. It returns the LSN and the timeline it
// belongs to. Present and future results are usable: both give the last
// commit at or before the time. A past result (older than the kept
// history) and a time after now are invalid arguments; nodata (no commit
// in the history) is a failed precondition.
func (s *Service) lsnAtTime(ctx context.Context, projectID, sourceID string, ts time.Time,
	check func(tx core.Tx, p *core.Project, src *core.Branch) error,
) (pgident.Lsn, pgident.TimelineID, error) {
	if ts.After(now()) {
		return 0, pgident.TimelineID{}, invalidf("source_timestamp %s is in the future", ts.Format(time.RFC3339Nano))
	}
	if s.cfg.History == nil {
		return 0, pgident.TimelineID{}, fmt.Errorf("%w: resolving a timestamp needs the storage controller", core.ErrFailedPrecondition)
	}
	type source struct {
		tenant pgident.TenantID
		tl     core.Timeline
	}
	src, err := read(s, ctx, func(tx core.Tx) (source, error) {
		p, err := tx.GetProject(ctx, projectID)
		if err != nil {
			return source{}, err
		}
		if p.IsDeleted() {
			return source{}, fmt.Errorf("%w: project %s", core.ErrNotFound, p.ID)
		}
		srcBranch, err := projectBranch(ctx, tx, p.ID, sourceID)
		if err != nil {
			return source{}, err
		}
		if check != nil {
			if err := check(tx, &p, &srcBranch); err != nil {
				return source{}, err
			}
		}
		tl, err := tx.GetTimeline(ctx, srcBranch.CurrentTimelineID)
		return source{p.TenantID, tl}, err
	})
	if err != nil {
		return 0, pgident.TimelineID{}, err
	}
	if src.tl.State != core.TimelineReady {
		return 0, pgident.TimelineID{}, fmt.Errorf("%w: source branch %s is still being created; retry", ErrLocked, sourceID)
	}
	r, err := s.cfg.History.LsnByTimestamp(ctx, src.tenant, src.tl.ID, ts)
	if err != nil {
		return 0, pgident.TimelineID{}, err
	}
	switch r.Kind {
	case core.LsnPresent, core.LsnFuture:
		return r.Lsn, src.tl.ID, nil
	case core.LsnPast:
		return 0, pgident.TimelineID{}, invalidf("source_timestamp %s is before the history branch %s keeps; the earliest restorable point is LSN %s",
			ts.Format(time.RFC3339Nano), sourceID, r.Lsn)
	case core.LsnNoData:
		return 0, pgident.TimelineID{}, fmt.Errorf("%w: the history of branch %s holds no commit to resolve source_timestamp against; restore by source_lsn (earliest LSN %s)",
			core.ErrFailedPrecondition, sourceID, r.Lsn)
	}
	return 0, pgident.TimelineID{}, fmt.Errorf("control: unknown LSN kind %q", r.Kind)
}

// ResetBranch is Reset from Parent: RestoreBranch from the parent's head.
func (s *Service) ResetBranch(ctx context.Context, idem Idempotency, projectID, branchID, preserveUnderName string) (BranchResult, error) {
	if preserveUnderName != "" {
		if err := validateName("backup branch", preserveUnderName, core.MaxBranchNameLen); err != nil {
			return BranchResult{}, err
		}
	}
	in := struct{ ProjectID, BranchID, PreserveUnderName string }{projectID, branchID, preserveUnderName}
	return mutate(s, ctx, idem, "ResetBranch", in, func(tx core.Tx, at time.Time) (BranchResult, error) {
		p, err := lockLiveProject(ctx, tx, projectID)
		if err != nil {
			return BranchResult{}, err
		}
		b, err := projectBranch(ctx, tx, p.ID, branchID)
		if err != nil {
			return BranchResult{}, err
		}
		if err := b.CanResetFromParent(); err != nil {
			return BranchResult{}, err
		}
		return s.restoreBranch(ctx, tx, &p, b, b.ParentID, 0, preserveUnderName, at)
	})
}

// restoreBranch checks a restore of b from sourceID and schedules it, in
// the request's transaction under the project lock.
func (s *Service) restoreBranch(ctx context.Context, tx core.Tx, p *core.Project, b core.Branch, sourceID string, lsn pgident.Lsn, preserve string, at time.Time) (BranchResult, error) {
	own := sourceID == b.ID
	if own && !lsn.IsValid() {
		return BranchResult{}, invalidf("a restore to the branch's own history needs a source LSN")
	}
	source := b
	if !own {
		var err error
		if source, err = projectBranch(ctx, tx, p.ID, sourceID); err != nil {
			return BranchResult{}, err
		}
	}
	if err := checkRestoreSource(&b, &source, preserve); err != nil {
		return BranchResult{}, err
	}
	if err := s.checkSnapshotCooldown(&b, &source, at); err != nil {
		return BranchResult{}, err
	}
	if err := checkAnonymizedSource(ctx, tx, &source, lsn); err != nil {
		return BranchResult{}, err
	}
	hasChildren, err := tx.HasChildBranches(ctx, b.ID)
	if err != nil {
		return BranchResult{}, err
	}
	if preserve == "" && core.RestoreNeedsPreserveName(&b, sourceID, hasChildren) {
		if own {
			return BranchResult{}, invalidf("a restore to the branch's own history needs preserve_under_name")
		}
		return BranchResult{}, invalidf("branch %s has children, preserve_under_name is required", b.ID)
	}
	restore := core.BranchRestore{
		ProjectID: p.ID, BranchID: b.ID, SourceBranchID: source.ID,
		OldTimelineID: b.CurrentTimelineID, NewTimelineID: pgident.NewTimelineID(), CreatedAt: at,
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
		if err := checkBranchCounts(ctx, tx, p, false); err != nil {
			return BranchResult{}, err
		}
		restore.BackupBranchID, restore.BackupBranchName = newID(), preserve
	}
	eps, err := tx.ListEndpoints(ctx, p.ID, b.ID)
	if err != nil {
		return BranchResult{}, err
	}

	tl := core.Timeline{
		ID:                 restore.NewTimelineID,
		ProjectID:          p.ID,
		AncestorTimelineID: source.CurrentTimelineID,
		AncestorLsn:        lsn,
		CreatedAt:          at,
	}
	if err := tx.CreateTimeline(ctx, &tl); err != nil {
		return BranchResult{}, err
	}
	// The follow-ups depend on restore_branch: if it fails, the branch
	// never moved, and the job runner skips them.
	first := newOp(at, p.ID, b.ID, "", core.ActionRestoreBranch).withParent(source.ID)
	ops := []pendingOp{first}
	for _, ep := range eps {
		ops = append(ops, newOp(at, p.ID, b.ID, ep.ID, core.ActionRestartCompute).after(first))
	}
	if restore.BackupBranchID == "" {
		ops = append(ops, newOp(at, p.ID, b.ID, "", core.ActionDeleteTimeline).after(first))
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

// checkRestoreSource checks what restoring b from source allows, before
// anything is read from storage. A source other than b and its parent
// becomes b's parent, so it must be able to have children: expiring
// branches cannot. A protected branch is never reset from its parent and
// is restored from another branch only when a backup keeps its data.
func checkRestoreSource(b, source *core.Branch, preserve string) error {
	switch {
	case b.Kind == core.BranchSchemaOnly:
		return invalidf("schema-only branch %s cannot be restored", b.ID)
	case b.Kind == core.BranchAnonymized:
		return invalidf("anonymized branch %s cannot be restored; create a new anonymized branch", b.ID)
	case source.ID == b.ID:
		return nil
	case source.ID == b.ParentID && b.Protected:
		return invalidf("protected branch %s cannot be reset from its parent", b.ID)
	case source.ID == b.ParentID:
		return nil
	case b.Protected && preserve == "":
		return invalidf("restoring protected branch %s from another branch needs preserve_under_name", b.ID)
	case source.IsExpiring():
		return invalidf("branch %s expires and cannot become the parent of branch %s", source.ID, b.ID)
	}
	return nil
}

// checkSnapshotCooldown refuses Reset from Parent (a restore of b from its
// parent, at the head, an LSN or a timestamp) while the parent is within
// the snapshot restore cooldown of its last restore from a snapshot
// (architecture §4.1; Neon: "up to 24 hours").
func (s *Service) checkSnapshotCooldown(b, source *core.Branch, at time.Time) error {
	if source.ID == b.ID || source.ID != b.ParentID {
		return nil
	}
	return source.ResetFromSnapshotCooldown(at, s.cfg.SnapshotRestoreCooldown)
}

// handleRestoreBranch runs a restore_branch Operation: it creates the
// restore's timeline in storage, then, in one transaction under the
// project lock, creates the backup branch on the old timeline (moving the
// branch's children to it), and swaps the branch onto the new timeline with
// its expiry renewed from its TTL. A restore to the branch's own history
// makes the backup branch the branch's parent, except for a root branch,
// whose new timeline storage detaches from the old one so both stay roots;
// a restore from another branch makes that branch the parent, and a
// restore from a snapshot makes the branch a root, detached from the
// snapshot's timeline, which is archived again. A retry after any step
// converges: a branch already on the new timeline is done. If storage
// rejects the timeline (for example an LSN outside the history window),
// the branch stays on its old timeline and the Operation fails.
func (s *StorageOps) handleRestoreBranch(ctx context.Context, op core.Operation) error {
	var (
		p       core.Project
		b       core.Branch
		r       core.BranchRestore
		tl, old core.Timeline
		deleted bool
	)
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if p, err = tx.GetProject(ctx, op.ProjectID); err != nil {
			return err
		}
		if r, err = tx.GetBranchRestore(ctx, op.ID); err != nil {
			return err
		}
		if b, deleted, err = tx.GetBranchWithDeleted(ctx, r.BranchID); err != nil {
			return err
		}
		if tl, err = tx.GetTimeline(ctx, r.NewTimelineID); err != nil {
			return err
		}
		old, err = tx.GetTimeline(ctx, r.OldTimelineID)
		return err
	})
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.FailOperation(fmt.Errorf("control: restore_branch %s: %w", op.ID, err))
	case err != nil:
		return err
	case b.CurrentTimelineID == r.NewTimelineID:
		return nil
	case p.IsDeleted() || deleted:
		return skipped("branch %s is deleted", b.ID)
	case b.CurrentTimelineID != r.OldTimelineID:
		return core.FailOperation(fmt.Errorf("control: restore_branch %s: branch %s moved to timeline %s", op.ID, b.ID, b.CurrentTimelineID))
	case tl.DeletedAt != nil:
		return core.FailOperation(fmt.Errorf("control: restore_branch %s: timeline %s is deleted", op.ID, tl.ID))
	}

	if tl.State != core.TimelineReady {
		if err := s.unarchiveAncestors(ctx, p.TenantID, tl); err != nil {
			return err
		}
		if err := s.leaseBranchPoint(ctx, p.TenantID, tl); err != nil {
			return err
		}
		got, err := s.storage.CreateTimeline(ctx, p.TenantID, core.TimelineSpec{
			ID: tl.ID, AncestorTimelineID: tl.AncestorTimelineID, AncestorLsn: tl.AncestorLsn,
		})
		if err != nil {
			err = permanent(fmt.Errorf("control: create timeline %s: %w", tl.ID, err))
			if core.IsOperationFailure(err) {
				// It never existed in storage; nothing will use it.
				if derr := s.store.InTx(ctx, func(tx core.Tx) error {
					return tx.MarkTimelineDeleted(ctx, tl.ID, now())
				}); derr != nil {
					return derr
				}
			}
			return err
		}
		got.ID = tl.ID
		if _, err := markTimelineReady(ctx, s.store, p.ID, got); err != nil {
			return err
		}
	}

	// A root branch restored to its own history stays a root: its new
	// timeline is detached from the old one, which the backup keeps as
	// another root. storage refuses only what it cannot flatten; then the
	// backup stays the branch's parent. A branch restored from a snapshot
	// becomes a root: its new timeline branches from the snapshot's at
	// that timeline's own branch point, which detach_ancestor flattens
	// (snapshotRestoreDetach); if storage refuses, the branch is a root in
	// the metadata whose timeline still reads through the snapshot's.
	fromSnapshot := r.SourceSnapshotID != ""
	detach := !tl.AncestorTimelineID.IsZero() &&
		(fromSnapshot || r.SourceBranchID == b.ID && b.ParentID == "" && old.AncestorTimelineID.IsZero())
	if detach {
		if err := s.storage.DetachAncestor(ctx, p.TenantID, tl.ID); errors.Is(err, core.ErrStorageRejected) {
			s.cfg.Log.WarnContext(ctx, "restored branch not detached from its source timeline",
				"branch_id", b.ID, "timeline_id", tl.ID.String(), "snapshot_id", r.SourceSnapshotID, "err", err)
			detach = false
		} else if err != nil {
			return err
		}
	}
	backup := ""
	err = s.store.InTx(ctx, func(tx core.Tx) error {
		if _, err := tx.LockProject(ctx, p.ID); err != nil {
			return err
		}
		cur, err := tx.GetBranch(ctx, b.ID)
		if err != nil {
			return err
		}
		if cur.CurrentTimelineID == r.NewTimelineID {
			return nil
		}
		at := now()
		parentID := cur.ParentID
		if r.BackupBranchID != "" {
			bk := core.Branch{
				ID:                r.BackupBranchID,
				ProjectID:         p.ID,
				Name:              r.BackupBranchName,
				Kind:              core.BranchBackup,
				ParentID:          cur.ParentID,
				CurrentTimelineID: r.OldTimelineID,
				CreatedAt:         at,
				UpdatedAt:         at,
			}
			if err := tx.CreateBranch(ctx, &bk); errors.Is(err, core.ErrAlreadyExists) {
				// The name was taken after the request: fall back to
				// Neon's default backup name.
				bk.Name = core.BackupBranchName(cur.Name, at)
				err = tx.CreateBranch(ctx, &bk)
				if err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			if err := tx.CopyBranchAccess(ctx, cur.ID, bk.ID, at); err != nil {
				return err
			}
			if err := tx.MoveChildBranches(ctx, cur.ID, bk.ID, at); err != nil {
				return err
			}
			if r.SourceBranchID == cur.ID && !detach {
				parentID = bk.ID
			}
			backup = bk.Name
		}
		if r.SourceBranchID != cur.ID {
			// The new timeline branches from the source's; a branch
			// restored from a snapshot has no parent.
			parentID = r.SourceBranchID
		}
		if detach {
			if err := tx.DetachTimeline(ctx, tl.ID); err != nil {
				return err
			}
		}
		cur.CurrentTimelineID, cur.ParentID, cur.UpdatedAt = r.NewTimelineID, parentID, at
		if fromSnapshot {
			// Its children cannot be reset from it during the
			// cooldown (its old children moved to the backup).
			cur.SnapshotRestoredAt = &at
		}
		cur.RenewExpiry(at)
		if err := tx.SwapBranchTimeline(ctx, &cur, r.OldTimelineID); err != nil {
			return err
		}
		// Restored branches must drop inherited logical replication slots
		// when their primary compute next starts (architecture §4.1).
		return tx.SetTimelineDropSlotsPending(ctx, r.NewTimelineID, true)
	})
	if err != nil {
		return err
	}
	s.cfg.Log.InfoContext(ctx, "branch restored", "project_id", p.ID, "branch_id", b.ID,
		"timeline_id", r.NewTimelineID.String(), "replaced_timeline_id", r.OldTimelineID.String(), "backup_branch", backup,
		"snapshot_id", r.SourceSnapshotID)
	if fromSnapshot && detach {
		s.rearchiveSnapshot(ctx, p, tl.AncestorTimelineID)
	}
	return nil
}
