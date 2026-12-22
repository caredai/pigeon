package control

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// handleCreateSnapshot runs a create_snapshot Operation: it creates the
// snapshot's timeline in storage as a child of the source branch's
// timeline at the snapshot's LSN (the head when none was given), records
// the LSN storage chose, records the timeline's logical size, then
// archives the timeline. If storage refuses the timeline (for example an
// LSN outside the history window), the timeline is marked deleted, so the
// snapshot reads as failed, and the Operation fails. A refused archive or
// an unknown size is only logged: the snapshot is complete without it.
func (s *StorageOps) handleCreateSnapshot(ctx context.Context, op core.Operation) error {
	var (
		p  core.Project
		sn core.Snapshot
		tl core.Timeline
	)
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if p, err = tx.GetProject(ctx, op.ProjectID); err != nil {
			return err
		}
		if sn, err = tx.GetSnapshotByOperation(ctx, op.ID); err != nil {
			return err
		}
		tl, err = tx.GetTimeline(ctx, sn.TimelineID)
		return err
	})
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.FailOperation(fmt.Errorf("control: create_snapshot %s: %w", op.ID, err))
	case err != nil:
		return err
	case p.IsDeleted() || sn.DeletedAt != nil:
		return skipped("snapshot %s is deleted", sn.ID)
	case tl.DeletedAt != nil:
		return core.FailOperation(fmt.Errorf("control: create_snapshot %s: timeline %s is deleted", op.ID, tl.ID))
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
		tl.AncestorLsn = got.AncestorLsn
	}
	if !tl.Archived {
		if sn.LogicalSize == nil {
			if err := s.recordSnapshotSize(ctx, p, sn, tl.ID); err != nil {
				return err
			}
		}
		if err := s.archiveSnapshotTimeline(ctx, p, tl.ID); err != nil {
			return err
		}
	}
	s.cfg.Log.InfoContext(ctx, "snapshot created", "project_id", p.ID, "snapshot_id", sn.ID,
		"branch_id", sn.SourceBranchID, "timeline_id", tl.ID.String(), "lsn", tl.AncestorLsn.String())
	return nil
}

// snapshotSizeTimeout bounds the logical size read of create_snapshot,
// well inside the job timeout: the pageserver computes it by reading the
// size of every relation.
const snapshotSizeTimeout = 2 * time.Minute

// recordSnapshotSize reads the logical size of a snapshot's timeline and
// records it on the snapshot, for snapshot_storage_bytes. It runs before
// the timeline is archived, since the pageserver soon offloads an archived
// timeline and can no longer compute its size. A failed read leaves the
// size unknown and is only logged: the snapshot is complete without it.
// Only a failure to record the size is returned.
func (s *StorageOps) recordSnapshotSize(ctx context.Context, p core.Project, sn core.Snapshot, id pgident.TimelineID) error {
	rctx, cancel := context.WithTimeout(ctx, snapshotSizeTimeout)
	size, err := s.storage.TimelineLogicalSize(rctx, p.TenantID, id)
	cancel()
	if err == nil && size < 0 {
		err = fmt.Errorf("negative logical size %d", size)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.cfg.Log.WarnContext(ctx, "snapshot size unknown", "project_id", p.ID, "snapshot_id", sn.ID,
			"timeline_id", id.String(), "err", err)
		return nil
	}
	return s.store.InTx(ctx, func(tx core.Tx) error {
		if err := tx.SetSnapshotLogicalSize(ctx, sn.ID, size); err != nil {
			return err
		}
		if sn.Frequency == "" {
			return nil
		}
		// Scheduled snapshots are metered on their incremental growth since
		// the most recent prior scheduled snapshot of the same source branch.
		snaps, err := tx.ListSnapshots(ctx, p.ID)
		if err != nil {
			return err
		}
		var prevSize int64
		var prevAt time.Time
		foundPrev := false
		for _, other := range snaps {
			if other.ID == sn.ID || other.SourceBranchID != sn.SourceBranchID || other.Frequency == "" || other.LogicalSize == nil {
				continue
			}
			if !foundPrev || other.CreatedAt.After(prevAt) {
				prevAt = other.CreatedAt
				prevSize = *other.LogicalSize
				foundPrev = true
			}
		}
		inc := size
		if foundPrev {
			inc = max(size-prevSize, 0)
		}
		return tx.SetSnapshotIncrementalSize(ctx, sn.ID, inc)
	})
}

// archiveSnapshotTimeline archives a snapshot's timeline in storage and
// records it. Storage refuses while a child timeline is unarchived (a
// restore storage could not detach); that is logged and left.
func (s *StorageOps) archiveSnapshotTimeline(ctx context.Context, p core.Project, id pgident.TimelineID) error {
	err := s.storage.SetTimelineArchived(ctx, p.TenantID, id, true)
	switch {
	case errors.Is(err, core.ErrStorageRejected), errors.Is(err, core.ErrNotFound):
		s.cfg.Log.WarnContext(ctx, "snapshot timeline not archived", "project_id", p.ID, "timeline_id", id.String(), "err", err)
		return nil
	case err != nil:
		return fmt.Errorf("control: archive timeline %s: %w", id, err)
	}
	return s.store.InTx(ctx, func(tx core.Tx) error {
		return tx.SetTimelineArchived(ctx, id, true)
	})
}

// rearchiveSnapshot archives a snapshot's timeline again after a restore
// from it detached its new timeline: the restore unarchived it to branch
// from it. Best effort; the next restore or create unarchives it anyway.
func (s *StorageOps) rearchiveSnapshot(ctx context.Context, p core.Project, id pgident.TimelineID) {
	var live bool
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		sn, err := tx.GetSnapshotByTimeline(ctx, id)
		if err != nil {
			return err
		}
		tl, err := tx.GetTimeline(ctx, id)
		if err != nil {
			return err
		}
		live = sn.DeletedAt == nil && tl.DeletedAt == nil && !tl.Archived
		return nil
	})
	if err == nil && live {
		err = s.archiveSnapshotTimeline(ctx, p, id)
	}
	if err != nil {
		s.cfg.Log.WarnContext(ctx, "snapshot timeline not archived again", "project_id", p.ID, "timeline_id", id.String(), "err", err)
	}
}

// handleDeleteSnapshot runs a delete_snapshot Operation: it deletes the
// deleted snapshot's timeline in storage and records it, then, if the
// source branch is deleted too, the orphans the branch owns, its timeline
// among them once no other snapshot branches from it. A timeline that
// still has a child (a restore storage could not detach) is left: it is an
// orphan of the source branch once the child is deleted, and the orphan
// sweep deletes it.
func (s *StorageOps) handleDeleteSnapshot(ctx context.Context, op core.Operation) error {
	var (
		p           core.Project
		sn          core.Snapshot
		tl          core.Timeline
		kids        []core.Timeline
		srcDeleted  bool
		srcNotFound bool
	)
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if p, err = tx.GetProject(ctx, op.ProjectID); err != nil {
			return err
		}
		if sn, err = tx.GetSnapshotByOperation(ctx, op.ID); err != nil {
			return err
		}
		if tl, err = tx.GetTimeline(ctx, sn.TimelineID); err != nil {
			return err
		}
		if kids, err = tx.ListChildTimelines(ctx, tl.ID); err != nil {
			return err
		}
		_, srcDeleted, err = tx.GetBranchWithDeleted(ctx, sn.SourceBranchID)
		if errors.Is(err, core.ErrNotFound) {
			srcNotFound, err = true, nil
		}
		return err
	})
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.FailOperation(fmt.Errorf("control: delete_snapshot %s: %w", op.ID, err))
	case err != nil:
		return err
	case sn.DeleteOperationID != op.ID:
		return core.FailOperation(fmt.Errorf("control: delete_snapshot %s: snapshot %s is not deleted by it", op.ID, sn.ID))
	case p.IsDeleted():
		return skipped("project %s is deleted", p.ID)
	}
	if tl.DeletedAt == nil {
		if len(kids) > 0 {
			s.cfg.Log.WarnContext(ctx, "snapshot timeline kept while a timeline branches from it", "project_id", p.ID,
				"snapshot_id", sn.ID, "timeline_id", tl.ID.String(), "child_timeline_id", kids[0].ID.String())
			return nil
		}
		if err := s.deleteTimeline(ctx, p, sn.SourceBranchID, tl.ID); err != nil {
			return err
		}
	}
	if srcDeleted && !srcNotFound {
		if _, err := s.deleteOrphans(ctx, p, sn.SourceBranchID); err != nil {
			return err
		}
	}
	return nil
}

// handleDetachAncestor runs the detach_ancestor Operation of a branch
// restored from a snapshot: it makes the branch's timeline a root in
// storage, recording it, and archives the snapshot's timeline again.
// Storage flattens the two levels (snapshot timeline and the source branch
// timeline it branches from) because the new timeline branches from the
// snapshot timeline at that timeline's own branch point
// (pageserver/src/tenant/timeline/detach_ancestor.rs). If storage refuses,
// the branch stays a root in the metadata whose timeline reads through the
// snapshot's, and the Operation is skipped.
func (s *StorageOps) handleDetachAncestor(ctx context.Context, op core.Operation) error {
	var (
		p       core.Project
		b       core.Branch
		tl      core.Timeline
		deleted bool
	)
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if p, err = tx.GetProject(ctx, op.ProjectID); err != nil {
			return err
		}
		if b, deleted, err = tx.GetBranchWithDeleted(ctx, op.BranchID); err != nil {
			return err
		}
		tl, err = tx.GetTimeline(ctx, b.CurrentTimelineID)
		return err
	})
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.FailOperation(fmt.Errorf("control: detach_ancestor %s: %w", op.ID, err))
	case err != nil:
		return err
	case p.IsDeleted() || deleted || tl.DeletedAt != nil:
		return skipped("branch %s is deleted", b.ID)
	case tl.AncestorTimelineID.IsZero():
		return nil
	case tl.State != core.TimelineReady:
		return fmt.Errorf("control: detach_ancestor %s: timeline %s is not created yet", op.ID, tl.ID)
	}
	ancestor := tl.AncestorTimelineID
	err = s.storage.DetachAncestor(ctx, p.TenantID, tl.ID)
	switch {
	case errors.Is(err, core.ErrStorageRejected):
		s.cfg.Log.WarnContext(ctx, "restored branch not detached from its snapshot", "project_id", p.ID,
			"branch_id", b.ID, "timeline_id", tl.ID.String(), "err", err)
		return skipped("storage did not detach timeline %s: %v", tl.ID, err)
	case err != nil:
		return fmt.Errorf("control: detach timeline %s: %w", tl.ID, err)
	}
	if err := s.store.InTx(ctx, func(tx core.Tx) error {
		return tx.DetachTimeline(ctx, tl.ID)
	}); err != nil {
		return err
	}
	s.cfg.Log.InfoContext(ctx, "timeline detached", "project_id", p.ID, "branch_id", b.ID, "timeline_id", tl.ID.String())
	s.rearchiveSnapshot(ctx, p, ancestor)
	return nil
}
