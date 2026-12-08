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
	// which needs SourceLsn and PreserveUnderName) or its parent (Reset
	// from Parent). Other sources are not supported yet.
	SourceBranchID string
	// SourceLsn is the point of the source branch; zero means its head,
	// which the restore_branch job resolves and records.
	SourceLsn pgident.Lsn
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
// the replaced timeline. The branch in the result is the state before the
// swap.
func (s *Service) RestoreBranch(ctx context.Context, idem Idempotency, in RestoreBranchInput) (BranchResult, error) {
	if in.PreserveUnderName != "" {
		if err := validateName("backup branch", in.PreserveUnderName, core.MaxBranchNameLen); err != nil {
			return BranchResult{}, err
		}
	}
	return mutate(s, ctx, idem, "RestoreBranch", in, func(tx core.Tx, at time.Time) (BranchResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return BranchResult{}, err
		}
		b, err := projectBranch(ctx, tx, p.ID, in.BranchID)
		if err != nil {
			return BranchResult{}, err
		}
		if in.SourceBranchID == "" {
			return BranchResult{}, invalidf("a source branch is required")
		}
		return s.restoreBranch(ctx, tx, &p, b, in.SourceBranchID, in.SourceLsn, in.PreserveUnderName, at)
	})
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
	switch {
	case b.Kind == core.BranchSchemaOnly:
		return BranchResult{}, invalidf("schema-only branch %s cannot be restored", b.ID)
	case own && !lsn.IsValid():
		return BranchResult{}, invalidf("a restore to the branch's own history needs a source LSN")
	case !own && sourceID != b.ParentID:
		if _, err := projectBranch(ctx, tx, p.ID, sourceID); err != nil {
			return BranchResult{}, err
		}
		return BranchResult{}, invalidf("branch %s can be restored only from itself or its parent", b.ID)
	case !own && b.Protected:
		return BranchResult{}, invalidf("protected branch %s cannot be reset from its parent", b.ID)
	}
	source := b
	if !own {
		var err error
		if source, err = projectBranch(ctx, tx, p.ID, sourceID); err != nil {
			return BranchResult{}, err
		}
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
		if err := checkBranchCounts(ctx, tx, p); err != nil {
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
	ops := []pendingOp{newOp(at, p.ID, b.ID, "", core.ActionRestoreBranch).withParent(source.ID)}
	for _, ep := range eps {
		ops = append(ops, newOp(at, p.ID, b.ID, ep.ID, core.ActionRestartCompute))
	}
	if restore.BackupBranchID == "" {
		ops = append(ops, newOp(at, p.ID, b.ID, "", core.ActionDeleteTimeline))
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

// handleRestoreBranch runs a restore_branch Operation: it creates the
// restore's timeline in storage, then, in one transaction under the
// project lock, creates the backup branch on the old timeline (moving the
// branch's children to it), and swaps the branch onto the new timeline with
// its expiry renewed from its TTL. A restore to the branch's own history
// makes the backup branch the branch's parent. A retry after any step
// converges: a branch already on the new timeline is done. If storage
// rejects the timeline (for example an LSN outside the history window),
// the branch stays on its old timeline and the Operation fails.
func (s *StorageOps) handleRestoreBranch(ctx context.Context, op core.Operation) error {
	var (
		p       core.Project
		b       core.Branch
		r       core.BranchRestore
		tl      core.Timeline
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
		tl, err = tx.GetTimeline(ctx, r.NewTimelineID)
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
		if err := s.store.InTx(ctx, func(tx core.Tx) error {
			return tx.MarkTimelineReady(ctx, tl.ID, got.AncestorLsn)
		}); err != nil {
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
			if r.SourceBranchID == cur.ID {
				parentID = bk.ID
			}
			backup = bk.Name
		}
		cur.CurrentTimelineID, cur.ParentID, cur.UpdatedAt = r.NewTimelineID, parentID, at
		cur.RenewExpiry(at)
		return tx.SwapBranchTimeline(ctx, &cur, r.OldTimelineID)
	})
	if err != nil {
		return err
	}
	s.cfg.Log.Info("branch restored", "project_id", p.ID, "branch_id", b.ID,
		"timeline_id", r.NewTimelineID.String(), "replaced_timeline_id", r.OldTimelineID.String(), "backup_branch", backup)
	return nil
}
