package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// Branch archiving (roadmap Phase 2, Neon's branch-archiving guide): a
// branch older than ArchiveAge that nothing has used for ArchiveIdle is
// archived in storage, which offloads it to object storage. Using it again
// unarchives it and its archived ancestors first: starting a compute on it
// (wake-up, start_compute), branching from it, or restoring from it.

// ArchiveBranches schedules archive_timeline for every branch that may be
// archived (core.Tx.ListArchivableBranches): created more than ArchiveAge
// ago, with neither the branch nor any of its endpoints changed for
// ArchiveIdle. A branch with a conflicting unfinished Operation is left for
// the next sweep. It returns how many it scheduled.
func (s *Sweeper) ArchiveBranches(ctx context.Context) (int, error) {
	at := s.cfg.Now()
	f := core.ArchivableFilter{
		CreatedBefore: at.Add(-s.cfg.ArchiveAge),
		IdleSince:     at.Add(-s.cfg.ArchiveIdle),
		Limit:         s.cfg.BatchSize,
	}
	var bs []core.Branch
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		bs, err = tx.ListArchivableBranches(ctx, f)
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, b := range bs {
		f.BranchID = b.ID
		ok, err := s.svc.scheduleArchive(ctx, b.ProjectID, f, at)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			n++
			s.cfg.Log.Info("archiving branch", "project_id", b.ProjectID, "branch_id", b.ID)
		}
	}
	return n, errors.Join(errs...)
}

// scheduleArchive schedules archive_timeline for the branch f selects if,
// under the project lock, it may still be archived. It reports false,
// without error, when it may not or a conflicting Operation is unfinished.
func (s *Service) scheduleArchive(ctx context.Context, projectID string, f core.ArchivableFilter, at time.Time) (bool, error) {
	ok := false
	err := s.store.InTx(ctx, func(tx core.Tx) error {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return err
		}
		bs, err := tx.ListArchivableBranches(ctx, f)
		if err != nil || len(bs) == 0 {
			return err
		}
		if _, err := s.schedule(ctx, tx, projectID, newOp(at, projectID, f.BranchID, "", core.ActionArchiveTimeline)); err != nil {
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

// handleArchiveTimeline archives the branch's current timeline in storage
// and records it. It holds the project lock across the storage call, so a
// wake-up, which claims the endpoint under the same lock, either sees the
// branch archived (and unarchives it before it starts the compute) or has
// claimed the endpoint first (and this skips). A branch used since the
// Operation was scheduled, or that storage refuses to archive (a child
// timeline is unarchived there), skips it.
func (s *StorageOps) handleArchiveTimeline(ctx context.Context, op core.Operation) error {
	return s.store.InTx(ctx, func(tx core.Tx) error {
		p, err := tx.LockProject(ctx, op.ProjectID)
		switch {
		case errors.Is(err, core.ErrNotFound):
			return skipped("project %s is gone", op.ProjectID)
		case err != nil:
			return err
		case p.IsDeleted():
			return skipped("project %s is deleted", p.ID)
		}
		bs, err := tx.ListArchivableBranches(ctx, core.ArchivableFilter{
			CreatedBefore: op.CreatedAt, IdleSince: op.CreatedAt, BranchID: op.BranchID, Limit: 1,
		})
		if err != nil {
			return err
		}
		if len(bs) == 0 {
			return skipped("branch %s can no longer be archived", op.BranchID)
		}
		tl := bs[0].CurrentTimelineID
		err = s.storage.SetTimelineArchived(ctx, p.TenantID, tl, true)
		switch {
		case errors.Is(err, core.ErrStorageRejected), errors.Is(err, core.ErrNotFound):
			return skipped("storage did not archive timeline %s: %v", tl, err)
		case err != nil:
			return err
		}
		if err := tx.SetTimelineArchived(ctx, tl, true); err != nil {
			return err
		}
		s.cfg.Log.InfoContext(ctx, "branch archived", "project_id", p.ID, "branch_id", op.BranchID, "timeline_id", tl.String())
		return nil
	})
}

// unarchiveAncestors unarchives the archived timelines tl branches from
// before storage creates it: storage refuses to branch from an archived
// timeline.
func (s *StorageOps) unarchiveAncestors(ctx context.Context, tenant pgident.TenantID, tl core.Timeline) error {
	if tl.AncestorTimelineID.IsZero() {
		return nil
	}
	return unarchiveTimeline(ctx, s.store, s.storage, tenant, tl.AncestorTimelineID)
}

// unarchiveBranch unarchives the branch's timeline and its archived
// ancestors before a compute starts on it.
func (c *Computes) unarchiveBranch(ctx context.Context, p *core.Project, b *core.Branch) error {
	if c.cfg.Archiver == nil {
		return fmt.Errorf("%w: branch %s is archived and nothing can unarchive it", ErrComputeNotReady, b.ID)
	}
	if err := unarchiveTimeline(ctx, c.store, c.cfg.Archiver, p.TenantID, b.CurrentTimelineID); err != nil {
		return fmt.Errorf("%w: unarchive branch %s: %w", ErrComputeNotReady, b.ID, err)
	}
	b.Archived = false
	return nil
}

// unarchiveTimeline unarchives id and every archived ancestor in storage,
// root first (storage refuses to unarchive a timeline whose ancestor is
// archived), then records it. Both steps are idempotent, so a caller that
// failed in between converges on retry.
func unarchiveTimeline(ctx context.Context, store core.Store, archiver core.TimelineArchiver, tenant pgident.TenantID, id pgident.TimelineID) error {
	var chain []pgident.TimelineID
	err := store.ReadTx(ctx, func(tx core.Tx) error {
		for cur := id; !cur.IsZero(); {
			t, err := tx.GetTimeline(ctx, cur)
			if err != nil {
				return err
			}
			if t.Archived {
				chain = append(chain, cur)
			}
			cur = t.AncestorTimelineID
		}
		return nil
	})
	if err != nil || len(chain) == 0 {
		return err
	}
	slices.Reverse(chain)
	for _, t := range chain {
		if err := archiver.SetTimelineArchived(ctx, tenant, t, false); err != nil {
			return fmt.Errorf("control: unarchive timeline %s: %w", t, err)
		}
	}
	return store.InTx(ctx, func(tx core.Tx) error {
		for _, t := range chain {
			if err := tx.SetTimelineArchived(ctx, t, false); err != nil {
				return err
			}
		}
		return nil
	})
}
