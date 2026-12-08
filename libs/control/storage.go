package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// StorageOpsConfig configures StorageOps.
type StorageOpsConfig struct {
	// Log defaults to slog.Default().
	Log *slog.Logger
}

// StorageOps runs the Operations that change storage: tenants and
// timelines, through the core.Storage port. Every handler first reads what
// the metadata store says is done, then repeats the (idempotent) storage
// call and records the result, so a retry after a crash anywhere in between
// converges.
type StorageOps struct {
	store   core.Store
	storage core.Storage
	cfg     StorageOpsConfig
}

// NewStorageOps returns StorageOps over store and storage.
func NewStorageOps(store core.Store, storage core.Storage, cfg StorageOpsConfig) *StorageOps {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &StorageOps{store: store, storage: storage, cfg: cfg}
}

// OperationHandlers returns the storage handlers for the job runner.
// suspend_project is not among them: it belongs to the compute side.
func (s *StorageOps) OperationHandlers() map[core.OperationAction]core.OperationHandler {
	return map[core.OperationAction]core.OperationHandler{
		core.ActionCreateTimeline:  core.OperationHandlerFunc(s.handleCreateTimeline),
		core.ActionDeleteTimeline:  core.OperationHandlerFunc(s.handleDeleteTimeline),
		core.ActionRestoreBranch:   core.OperationHandlerFunc(s.handleRestoreBranch),
		core.ActionTenantConfig:    core.OperationHandlerFunc(s.handleTenantConfig),
		core.ActionDeleteTenant:    core.OperationHandlerFunc(s.handleDeleteTenant),
		core.ActionArchiveTimeline: core.OperationHandlerFunc(s.handleArchiveTimeline),
		core.ActionCreateSnapshot:  core.OperationHandlerFunc(s.handleCreateSnapshot),
		core.ActionDeleteSnapshot:  core.OperationHandlerFunc(s.handleDeleteSnapshot),
		core.ActionDetachAncestor:  core.OperationHandlerFunc(s.handleDetachAncestor),
	}
}

// permanent turns storage errors that retrying cannot fix into an
// Operation failure.
func permanent(err error) error {
	if errors.Is(err, core.ErrStorageRejected) || errors.Is(err, core.ErrNotFound) {
		return core.FailOperation(err)
	}
	return err
}

func skipped(format string, args ...any) error {
	return fmt.Errorf("%w: %s", core.ErrOperationSkipped, fmt.Sprintf(format, args...))
}

// handleCreateTimeline creates the branch's current timeline in storage.
// A root timeline (the project's first branch) also creates the tenant with
// the project's history retention as pitr_interval. A branch-mode timeline
// branches from its ancestor at the recorded LSN, or at the ancestor's head
// when none was given; the LSN storage chose is recorded.
//
// The ancestor exists by the time this runs: create_timeline holds a
// shared lock on the parent branch, so the child's Operation waits for the
// parent's (lock.go).
func (s *StorageOps) handleCreateTimeline(ctx context.Context, op core.Operation) error {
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
		return core.FailOperation(fmt.Errorf("control: create_timeline %s: %w", op.ID, err))
	case err != nil:
		return err
	case p.IsDeleted() || deleted || tl.DeletedAt != nil:
		return skipped("branch %s is deleted", b.ID)
	case tl.State == core.TimelineReady:
		return nil
	}

	spec := core.TimelineSpec{ID: tl.ID, AncestorTimelineID: tl.AncestorTimelineID, AncestorLsn: tl.AncestorLsn}
	if tl.AncestorTimelineID.IsZero() {
		spec.PgVersion = p.PgVersion
		if err := s.storage.CreateTenant(ctx, p.TenantID, core.TenantConfig{HistoryRetention: p.HistoryRetention}); err != nil {
			return permanent(fmt.Errorf("control: create tenant %s: %w", p.TenantID, err))
		}
	}
	if err := s.unarchiveAncestors(ctx, p.TenantID, tl); err != nil {
		return err
	}
	if err := s.leaseBranchPoint(ctx, p.TenantID, tl); err != nil {
		return err
	}
	got, err := s.storage.CreateTimeline(ctx, p.TenantID, spec)
	if err != nil {
		return permanent(fmt.Errorf("control: create timeline %s: %w", tl.ID, err))
	}
	got.ID = tl.ID
	recorded, err := markTimelineReady(ctx, s.store, p.ID, got)
	if err != nil {
		return err
	}
	s.cfg.Log.InfoContext(ctx, "timeline created", "project_id", p.ID, "branch_id", b.ID,
		"timeline_id", tl.ID.String(), "ancestor_lsn", got.AncestorLsn.String(), "safekeepers_recorded", recorded)
	return nil
}

// leaseBranchPoint leases the LSN a timeline branches from on its ancestor,
// on every shard, right before the timeline is created (Storage.LeaseLsn).
// The lease a point-in-time lookup takes covers shard zero for a minute
// only (Storage.LsnByTimestamp), while the Operation may wait in the queue
// longer: this one is taken when it is needed, extends a lease that still
// exists, and lasts the ten minutes the create needs. A branch from the
// ancestor's head needs no lease.
//
// A refusal (the LSN is below the GC cutoff, or the ancestor is gone) is
// left to the create to judge: the timeline may already exist from an
// earlier attempt that crashed before recording it, which the idempotent
// create returns, and otherwise storage refuses the branch point itself
// (tenant.rs branch_timeline_impl, "invalid branch start lsn"). Any other
// error is retried.
func (s *StorageOps) leaseBranchPoint(ctx context.Context, tenant pgident.TenantID, tl core.Timeline) error {
	if tl.AncestorTimelineID.IsZero() || !tl.AncestorLsn.IsValid() {
		return nil
	}
	err := s.storage.LeaseLsn(ctx, tenant, tl.AncestorTimelineID, tl.AncestorLsn)
	if errors.Is(err, core.ErrStorageRejected) || errors.Is(err, core.ErrNotFound) {
		s.cfg.Log.WarnContext(ctx, "branch point not leased", "timeline_id", tl.ID.String(),
			"ancestor_timeline_id", tl.AncestorTimelineID.String(), "ancestor_lsn", tl.AncestorLsn.String(), "err", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("control: lease %s on timeline %s: %w", tl.AncestorLsn, tl.AncestorTimelineID, err)
	}
	return nil
}

// handleDeleteTimeline deletes the timelines of a branch nothing uses any
// more. It runs after the branch was deleted, after a restore of the branch
// (behind its restart_compute Operations, so no compute of the branch still
// reads the replaced timeline), and from the orphan sweep
// (Sweeper.ReapTimelines). It deletes, in storage and then in the metadata
// store, every orphaned timeline the branch owns (core.OrphanedTimeline),
// children before their ancestors, and then a deleted branch's current
// timeline. While the pageserver is still deleting, or a child timeline
// still exists, storage refuses and the job retries. A live branch that
// owns no orphan skips the Operation, for example after a failed restore
// whose timeline was never created.
func (s *StorageOps) handleDeleteTimeline(ctx context.Context, op core.Operation) error {
	var (
		p       core.Project
		b       core.Branch
		deleted bool
	)
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if p, err = tx.GetProject(ctx, op.ProjectID); err != nil {
			return err
		}
		b, deleted, err = tx.GetBranchWithDeleted(ctx, op.BranchID)
		return err
	})
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.FailOperation(fmt.Errorf("control: delete_timeline %s: %w", op.ID, err))
	case err != nil:
		return err
	}
	n, err := s.deleteOrphans(ctx, p, b.ID)
	if err != nil {
		return err
	}
	if !deleted {
		if n == 0 {
			return skipped("branch %s is live and owns no orphaned timeline", b.ID)
		}
		return nil
	}
	// The current timeline of a deleted branch is among the orphans unless
	// a child timeline still exists or the project is deleted; delete it
	// anyway, so storage reports the child. A snapshot's timeline as the
	// child keeps it on purpose (snapshots outlive their branch): it is
	// left, and deleting the last such snapshot deletes it
	// (handleDeleteSnapshot) or leaves it to the orphan sweep.
	var (
		tl       core.Timeline
		snapshot string
	)
	if err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		if tl, err = tx.GetTimeline(ctx, b.CurrentTimelineID); err != nil {
			return err
		}
		kids, err := tx.ListChildTimelines(ctx, tl.ID)
		if err != nil {
			return err
		}
		for _, k := range kids {
			sn, err := tx.GetSnapshotByTimeline(ctx, k.ID)
			switch {
			case err == nil:
				snapshot = sn.ID
				return nil
			case !errors.Is(err, core.ErrNotFound):
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if tl.DeletedAt != nil {
		return nil
	}
	if snapshot != "" {
		s.cfg.Log.InfoContext(ctx, "timeline of deleted branch kept for a snapshot", "project_id", p.ID,
			"branch_id", b.ID, "timeline_id", tl.ID.String(), "snapshot_id", snapshot)
		return nil
	}
	return s.deleteTimeline(ctx, p, b.ID, tl.ID)
}

// deleteOrphans deletes the orphaned timelines a branch owns, round by
// round: deleting a timeline can make its ancestor an orphan. It returns
// how many it deleted.
func (s *StorageOps) deleteOrphans(ctx context.Context, p core.Project, branchID string) (int, error) {
	n := 0
	for {
		var tls []core.Timeline
		err := s.store.ReadTx(ctx, func(tx core.Tx) error {
			var err error
			tls, err = tx.ListBranchOrphanedTimelines(ctx, branchID)
			return err
		})
		if err != nil || len(tls) == 0 {
			return n, err
		}
		for _, tl := range tls {
			if err := s.deleteTimeline(ctx, p, branchID, tl.ID); err != nil {
				return n, err
			}
			n++
		}
	}
}

func (s *StorageOps) deleteTimeline(ctx context.Context, p core.Project, branchID string, id pgident.TimelineID) error {
	if err := s.storage.DeleteTimeline(ctx, p.TenantID, id); err != nil {
		return fmt.Errorf("control: delete timeline %s: %w", id, err)
	}
	if err := s.store.InTx(ctx, func(tx core.Tx) error {
		return tx.MarkTimelineDeleted(ctx, id, now())
	}); err != nil {
		return err
	}
	s.cfg.Log.InfoContext(ctx, "timeline deleted", "project_id", p.ID, "branch_id", branchID, "timeline_id", id.String())
	return nil
}

// handleTenantConfig pushes the project's current history retention as
// pitr_interval. It reads the value when it runs, so an older Operation
// that runs late cannot push a stale value.
func (s *StorageOps) handleTenantConfig(ctx context.Context, op core.Operation) error {
	p, err := s.project(ctx, op)
	if err != nil {
		return err
	}
	if p.IsDeleted() {
		return skipped("project %s is deleted", p.ID)
	}
	err = s.storage.SetTenantConfig(ctx, p.TenantID, core.TenantConfig{HistoryRetention: p.HistoryRetention})
	if errors.Is(err, core.ErrNotFound) {
		// The root timeline's create_timeline failed, or a purge ran: no
		// tenant to configure. A later create pushes the retention itself.
		return fmt.Errorf("%w: tenant %s does not exist: %w", core.ErrOperationSkipped, p.TenantID, err)
	}
	return permanent(err)
}

// handleDeleteTenant deletes the tenant of a soft-deleted project with
// every timeline, then purges the project's metadata (Tx.PurgeProject). The
// purge sweep (Sweeper.Purge) schedules it after core.SoftDeleteRetention,
// behind a suspend_project that stops the computes; the job runner runs
// them in that order. It refuses a live project, and waits while an
// endpoint of the project still has a compute. Storage answers 404 for a
// tenant a previous attempt deleted, which counts as done
// (storage_controller/src/http.rs handle_tenant_delete).
func (s *StorageOps) handleDeleteTenant(ctx context.Context, op core.Operation) error {
	p, err := s.project(ctx, op)
	if err != nil {
		return err
	}
	switch {
	case !p.IsDeleted():
		return core.FailOperation(fmt.Errorf("control: delete_tenant %s: project %s is not deleted", op.ID, p.ID))
	case p.IsPurged():
		return skipped("project %s was purged at %s", p.ID, p.PurgedAt.Format(time.RFC3339))
	}
	var eps []core.Endpoint
	err = s.store.ReadTx(ctx, func(tx core.Tx) error {
		eps, err = tx.ListEndpoints(ctx, p.ID, "")
		return err
	})
	if err != nil {
		return err
	}
	for _, ep := range eps {
		if ep.State != core.ComputeIdle && ep.State != core.ComputeInit {
			return fmt.Errorf("control: delete_tenant %s: endpoint %s is %s; waiting for suspend_project", op.ID, ep.ID, ep.State)
		}
	}
	if err := s.storage.DeleteTenant(ctx, p.TenantID); err != nil && !errors.Is(err, core.ErrNotFound) {
		return permanent(fmt.Errorf("control: delete tenant %s: %w", p.TenantID, err))
	}
	err = s.store.InTx(ctx, func(tx core.Tx) error {
		return tx.PurgeProject(ctx, p.ID, now())
	})
	if err == nil {
		s.cfg.Log.InfoContext(ctx, "project purged", "project_id", p.ID, "tenant_id", p.TenantID.String())
	}
	return err
}

func (s *StorageOps) project(ctx context.Context, op core.Operation) (core.Project, error) {
	var p core.Project
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		p, err = tx.GetProject(ctx, op.ProjectID)
		return err
	})
	if errors.Is(err, core.ErrNotFound) {
		return p, core.FailOperation(fmt.Errorf("control: %s %s: %w", op.Action, op.ID, err))
	}
	return p, err
}
