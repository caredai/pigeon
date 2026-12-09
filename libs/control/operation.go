package control

import (
	"context"
	"errors"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// newOp returns a pending Operation in the scheduling state.
func newOp(at time.Time, projectID, branchID, endpointID string, action core.OperationAction) pendingOp {
	return pendingOp{op: core.Operation{
		ID:         newID(),
		ProjectID:  projectID,
		BranchID:   branchID,
		EndpointID: endpointID,
		Action:     action,
		Status:     core.OperationScheduling,
		CreatedAt:  at,
		UpdatedAt:  at,
	}}
}

// withParent records the parent branch of a create_timeline Operation, or
// the source branch of a restore_branch or create_schema_only_branch
// Operation.
func (p pendingOp) withParent(parentID string) pendingOp {
	p.parentID = parentID
	return p
}

// after makes p depend on dep, an earlier Operation of the same request:
// the job runner skips p if dep fails or is cancelled.
func (p pendingOp) after(dep pendingOp) pendingOp {
	p.op.DependsOn = dep.op.ID
	return p
}

// checkConflicts returns a *LockedError if any of ops conflicts with an
// unfinished Operation of the project. The caller must hold the project
// lock (Tx.LockProject) so no other request can add Operations meanwhile.
// Operations of the same request never conflict with each other: the job
// runner executes them in order.
func checkConflicts(ctx context.Context, tx core.Tx, projectID string, ops []pendingOp) error {
	if len(ops) == 0 {
		return nil
	}
	running, err := tx.ListUnfinishedOperations(ctx, projectID)
	if err != nil {
		return err
	}
	var want []Lock
	for _, p := range ops {
		want = append(want, LocksFor(p.op, p.parentID)...)
	}
	var blocking []core.Operation
	for _, r := range running {
		parentID := ""
		switch r.Action {
		case core.ActionCreateTimeline:
			b, err := tx.GetBranch(ctx, r.BranchID)
			switch {
			case err == nil:
				parentID = b.ParentID
			case !errors.Is(err, core.ErrNotFound):
				return err
			}
		case core.ActionRestoreBranch:
			rs, err := tx.GetBranchRestore(ctx, r.ID)
			switch {
			case err == nil:
				parentID = rs.SourceBranchID
			case !errors.Is(err, core.ErrNotFound):
				return err
			}
		case core.ActionCreateSchemaBranch:
			cp, err := tx.GetSchemaCopy(ctx, r.BranchID)
			switch {
			case err == nil:
				parentID = cp.SourceBranchID
			case !errors.Is(err, core.ErrNotFound):
				return err
			}
		}
		if anyConflict(want, LocksFor(r, parentID)) {
			blocking = append(blocking, r)
		}
	}
	if len(blocking) > 0 {
		return &LockedError{Blocking: blocking}
	}
	return nil
}

func anyConflict(a, b []Lock) bool {
	for _, x := range a {
		for _, y := range b {
			if x.Conflicts(y) {
				return true
			}
		}
	}
	return false
}

// schedule checks ops for conflicts, then creates them and enqueues one job
// each, all in tx. It returns the created Operations.
func (s *Service) schedule(ctx context.Context, tx core.Tx, projectID string, ops ...pendingOp) ([]core.Operation, error) {
	if err := checkConflicts(ctx, tx, projectID, ops); err != nil {
		return nil, err
	}
	return s.create(ctx, tx, ops...)
}

// create writes ops and enqueues their jobs without a conflict check; only
// for the Operations of a new project.
func (s *Service) create(ctx context.Context, tx core.Tx, ops ...pendingOp) ([]core.Operation, error) {
	out := make([]core.Operation, 0, len(ops))
	jobs := make([]core.OperationJob, 0, len(ops))
	for _, p := range ops {
		if err := tx.CreateOperation(ctx, &p.op); err != nil {
			return nil, err
		}
		if h := s.cfg.OnOperationCreated; h != nil {
			if err := h(ctx, tx, p.op); err != nil {
				return nil, err
			}
		}
		out = append(out, p.op)
		jobs = append(jobs, core.OperationJob{OperationID: p.op.ID, ProjectID: p.op.ProjectID, Action: p.op.Action})
	}
	if len(jobs) > 0 {
		if err := s.jobs.Enqueue(ctx, tx, jobs...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// GetOperation returns one Operation of a project.
func (s *Service) GetOperation(ctx context.Context, projectID, id string) (core.Operation, error) {
	return read(s, ctx, func(tx core.Tx) (core.Operation, error) {
		return tx.GetOperation(ctx, projectID, id)
	})
}

// ListOperationsParams selects a page of a project's Operations.
type ListOperationsParams struct {
	ProjectID string
	// BeforeID is the last ID of the previous page; empty for the first.
	BeforeID string
	PageSize int
}

// ListOperations returns a project's Operations, newest first. Operations
// of soft-deleted projects stay readable: they are the audit log.
func (s *Service) ListOperations(ctx context.Context, p ListOperationsParams) ([]core.Operation, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.Operation, error) {
		if _, err := tx.GetProject(ctx, p.ProjectID); err != nil {
			return nil, err
		}
		return tx.ListOperations(ctx, p.ProjectID, p.BeforeID, pageSize(p.PageSize))
	})
}
