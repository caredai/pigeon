package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/caredai/pigeon/libs/core"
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
		core.ActionCreateTimeline: core.OperationHandlerFunc(s.handleCreateTimeline),
		core.ActionDeleteTimeline: core.OperationHandlerFunc(s.handleDeleteTimeline),
		core.ActionTenantConfig:   core.OperationHandlerFunc(s.handleTenantConfig),
		core.ActionDeleteTenant:   core.OperationHandlerFunc(s.handleDeleteTenant),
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
	got, err := s.storage.CreateTimeline(ctx, p.TenantID, spec)
	if err != nil {
		return permanent(fmt.Errorf("control: create timeline %s: %w", tl.ID, err))
	}
	err = s.store.InTx(ctx, func(tx core.Tx) error {
		return tx.MarkTimelineReady(ctx, tl.ID, got.AncestorLsn)
	})
	if err != nil {
		return err
	}
	s.cfg.Log.Info("timeline created", "project_id", p.ID, "branch_id", b.ID,
		"timeline_id", tl.ID.String(), "ancestor_lsn", got.AncestorLsn.String())
	return nil
}

// handleDeleteTimeline deletes a deleted branch's timeline from storage.
// While the pageserver is still deleting, the storage controller answers
// 409 and the job retries.
func (s *StorageOps) handleDeleteTimeline(ctx context.Context, op core.Operation) error {
	var (
		p       core.Project
		tl      core.Timeline
		deleted bool
	)
	err := s.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if p, err = tx.GetProject(ctx, op.ProjectID); err != nil {
			return err
		}
		var b core.Branch
		if b, deleted, err = tx.GetBranchWithDeleted(ctx, op.BranchID); err != nil {
			return err
		}
		tl, err = tx.GetTimeline(ctx, b.CurrentTimelineID)
		return err
	})
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.FailOperation(fmt.Errorf("control: delete_timeline %s: %w", op.ID, err))
	case err != nil:
		return err
	case !deleted:
		// DeleteBranch soft-deletes the branch in the transaction that
		// enqueues this; a live branch means something else is wrong.
		return core.FailOperation(fmt.Errorf("control: delete_timeline %s: branch %s is not deleted", op.ID, op.BranchID))
	case tl.DeletedAt != nil:
		return nil
	}
	if err := s.storage.DeleteTimeline(ctx, p.TenantID, tl.ID); err != nil {
		return fmt.Errorf("control: delete timeline %s: %w", tl.ID, err)
	}
	return s.store.InTx(ctx, func(tx core.Tx) error {
		return tx.MarkTimelineDeleted(ctx, tl.ID, now())
	})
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

// handleDeleteTenant deletes the project's tenant with every timeline. The
// purge of soft-deleted projects enqueues it.
func (s *StorageOps) handleDeleteTenant(ctx context.Context, op core.Operation) error {
	p, err := s.project(ctx, op)
	if err != nil {
		return err
	}
	if err := s.storage.DeleteTenant(ctx, p.TenantID); err != nil {
		return permanent(fmt.Errorf("control: delete tenant %s: %w", p.TenantID, err))
	}
	return s.store.InTx(ctx, func(tx core.Tx) error {
		return tx.MarkProjectTimelinesDeleted(ctx, p.ID, now())
	})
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
