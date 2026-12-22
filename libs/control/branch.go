package control

import (
	"context"
	"errors"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// CreateBranchInput describes a child branch.
type CreateBranchInput struct {
	ProjectID string
	// Name defaults to a generated "br-…" name.
	Name string
	// ParentID defaults to the project's default branch.
	ParentID string
	// ParentLsn is the branch point; zero means the parent's head, which
	// the create_timeline job resolves and records.
	ParentLsn pgident.Lsn
	// SchemaOnly creates a schema-only branch instead (Neon's
	// init_source "schema-only"): a root branch on a new, empty timeline
	// that receives the schema of ParentID (the source) as of its head,
	// with the source's roles and databases but no data. ParentLsn must
	// be zero.
	SchemaOnly bool
	// Anonymized creates an anonymized branch instead (anonymize.go): a
	// child of ParentID's head whose data is masked before its endpoint
	// may start. ParentLsn must be zero.
	Anonymized *AnonymizedBranchInput `json:",omitempty"`
	Protected  bool
	// ExpiresIn makes the branch expire; zero means never.
	ExpiresIn time.Duration
	// Endpoint, if set, also creates a read_write endpoint on the branch.
	Endpoint *ComputeSettings
}

// BranchResult is a branch, its endpoints, and the Operations a change
// triggered.
type BranchResult struct {
	Branch     core.Branch
	Endpoints  []core.Endpoint
	Operations []core.Operation
	// RolePasswords holds the new passwords CreateBranch gave the roles
	// a child of a protected branch inherits, by role name. Pigeon does
	// not keep them, so an idempotent replay returns none.
	RolePasswords map[string]string `json:"-"`
}

// CreateBranch creates a copy-on-write child of a branch with the parent's
// roles and databases. It schedules create_timeline and, with an endpoint,
// start_compute. A schema-only branch (in.SchemaOnly) is a root branch
// instead: create_timeline bootstraps its timeline, and
// create_schema_only_branch (handleCreateSchemaBranch) then copies the
// source's schema into it before the endpoint starts. An anonymized
// branch (in.Anonymized) is a child whose data is masked before its
// endpoint may start (anonymize.go). When the parent is protected and the project has
// ProtectedChildPasswords, every role the child inherits gets a new
// password; compute_ctl sets it when the child's compute starts.
func (s *Service) CreateBranch(ctx context.Context, idem Idempotency, in CreateBranchInput) (BranchResult, error) {
	if in.Name != "" {
		if err := validateName("branch", in.Name, core.MaxBranchNameLen); err != nil {
			return BranchResult{}, err
		}
	}
	if in.SchemaOnly && in.ParentLsn != 0 {
		return BranchResult{}, invalidf("a schema-only branch copies the head of its source and takes no parent_lsn")
	}
	if in.Anonymized != nil {
		if in.SchemaOnly || in.ParentLsn != 0 {
			return BranchResult{}, invalidf("an anonymized branch is a child of its parent's head; it takes neither schema_only nor parent_lsn")
		}
		if err := core.ValidateMaskingRules(in.Anonymized.Rules); err != nil {
			return BranchResult{}, err
		}
	}
	return mutate(s, ctx, idem, "CreateBranch", in, func(tx core.Tx, at time.Time) (BranchResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return BranchResult{}, err
		}
		if in.Endpoint != nil && p.Limits.Suspended {
			return BranchResult{}, limitf("project %s is suspended", p.ID)
		}
		if err := p.CheckStorageQuota(); err != nil {
			return BranchResult{}, err
		}
		parent, err := s.parentBranch(ctx, tx, &p, in.ParentID)
		if err != nil {
			return BranchResult{}, err
		}
		if !in.SchemaOnly {
			if err := parent.CanBeParent(); err != nil {
				return BranchResult{}, err
			}
			if err := checkAnonymizedSource(ctx, tx, &parent, in.ParentLsn); err != nil {
				return BranchResult{}, err
			}
		}
		archiveOps, err := s.ensureBranchCapacity(ctx, tx, &p, in.SchemaOnly, at)
		if err != nil {
			return BranchResult{}, err
		}

		name := in.Name
		if name == "" {
			name = newBranchName()
		}
		tl := core.Timeline{
			ID:                 pgident.NewTimelineID(),
			ProjectID:          p.ID,
			AncestorTimelineID: parent.CurrentTimelineID,
			AncestorLsn:        in.ParentLsn,
			CreatedAt:          at,
		}
		b := core.Branch{
			ID:                newID(),
			ProjectID:         p.ID,
			Name:              name,
			Kind:              core.BranchStandard,
			ParentID:          parent.ID,
			CurrentTimelineID: tl.ID,
			Protected:         in.Protected,
			CreatedAt:         at,
			UpdatedAt:         at,
		}
		if in.SchemaOnly {
			// A new root timeline (bootstrapped by create_timeline); the
			// source is only recorded in the schema copy.
			tl.AncestorTimelineID, tl.AncestorLsn = pgident.TimelineID{}, 0
			b.Kind, b.ParentID, b.SourceBranchID = core.BranchSchemaOnly, "", parent.ID
		}
		if in.Anonymized != nil {
			b.Kind = core.BranchAnonymized
		}
		if err := b.SetExpiry(in.ExpiresIn, at, false); err != nil {
			return BranchResult{}, err
		}
		ops := append([]pendingOp{}, archiveOps...)
		first := newOp(at, p.ID, b.ID, "", core.ActionCreateTimeline).withParent(b.ParentID)
		ops = append(ops, first)
		last := first
		if in.SchemaOnly {
			last = newOp(at, p.ID, b.ID, "", core.ActionCreateSchemaBranch).withParent(parent.ID).after(first)
			ops = append(ops, last)
		}
		var anonOps []pendingOp
		startEndpoint := true
		if in.Anonymized != nil {
			var mask *pendingOp
			anonOps, mask = anonymizedOps(at, &b, first, in.Anonymized)
			ops = append(ops, anonOps...)
			if startEndpoint = mask != nil; startEndpoint {
				last = *mask
			}
		}
		var eps []core.Endpoint
		if in.Endpoint != nil {
			ep, err := s.planEndpoint(&p, &b, core.EndpointReadWrite, *in.Endpoint, at)
			if err != nil {
				return BranchResult{}, err
			}
			eps = append(eps, ep)
			start := newOp(at, p.ID, b.ID, ep.ID, core.ActionStartCompute)
			if in.SchemaOnly || in.Anonymized != nil {
				start = start.after(last)
			}
			if startEndpoint {
				ops = append(ops, start)
			}
		}
		if err := tx.CreateTimeline(ctx, &tl); err != nil {
			return BranchResult{}, err
		}
		if err := tx.CreateBranch(ctx, &b); err != nil {
			return BranchResult{}, err
		}
		if err := tx.CopyBranchAccess(ctx, parent.ID, b.ID, at); err != nil {
			return BranchResult{}, err
		}
		var passwords map[string]string
		if parent.Protected && p.ProtectedChildPasswords {
			if passwords, err = s.regeneratePasswords(ctx, tx, b.ID, at); err != nil {
				return BranchResult{}, err
			}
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
		// After schedule: the copy references its Operation.
		if in.SchemaOnly {
			cp := core.SchemaCopy{
				BranchID: b.ID, OperationID: last.op.ID, ProjectID: p.ID, SourceBranchID: parent.ID, CreatedAt: at,
			}
			if err := tx.CreateSchemaCopy(ctx, &cp); err != nil {
				return BranchResult{}, err
			}
		}
		if in.Anonymized != nil {
			if err := createAnonymization(ctx, tx, &b, parent.ID, in.Anonymized, anonOps, at); err != nil {
				return BranchResult{}, err
			}
		}
		return BranchResult{Branch: b, Endpoints: eps, Operations: created, RolePasswords: passwords}, nil
	})
}

// regeneratePasswords gives every live role of a branch a new password and
// returns them by role name.
func (s *Service) regeneratePasswords(ctx context.Context, tx core.Tx, branchID string, at time.Time) (map[string]string, error) {
	roles, err := tx.ListRoles(ctx, branchID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(roles))
	for _, r := range roles {
		pw, verifier, err := s.newSecret()
		if err != nil {
			return nil, err
		}
		if err := tx.PutRole(ctx, branchID, r.Name, verifier, at); err != nil {
			return nil, err
		}
		out[r.Name] = pw
	}
	return out, nil
}

// parentBranch returns the named branch of p, or p's default branch.
func (s *Service) parentBranch(ctx context.Context, tx core.Tx, p *core.Project, id string) (core.Branch, error) {
	if id != "" {
		return projectBranch(ctx, tx, p.ID, id)
	}
	branches, err := tx.ListBranches(ctx, p.ID)
	if err != nil {
		return core.Branch{}, err
	}
	for _, b := range branches {
		if b.Default {
			return b, nil
		}
	}
	return core.Branch{}, notFoundf("project %s has no default branch", p.ID)
}

// checkBranchCounts checks that one more unarchived branch, a root one if
// root is set, fits the project's limits.
func checkBranchCounts(ctx context.Context, tx core.Tx, p *core.Project, root bool) error {
	l := p.Limits
	if l.MaxBranches == 0 && l.MaxUnarchivedBranches == 0 && (!root || l.MaxRootBranches == 0) {
		return nil
	}
	c, err := tx.CountBranches(ctx, p.ID)
	if err != nil {
		return err
	}
	if l.MaxBranches > 0 && c.Total >= l.MaxBranches {
		return limitf("project %s already has %d branches", p.ID, c.Total)
	}
	if l.MaxUnarchivedBranches > 0 && c.Unarchived >= l.MaxUnarchivedBranches {
		return limitf("project %s already has %d unarchived branches", p.ID, c.Unarchived)
	}
	if root && l.MaxRootBranches > 0 && c.Roots >= l.MaxRootBranches {
		return limitf("project %s already has %d root branches", p.ID, c.Roots)
	}
	return nil
}

// ensureBranchCapacity checks that one more unarchived branch (and root
// branch if root is set) fits the project's limits. When max_unarchived_branches
// is reached, it automatically archives the oldest eligible idle branch (not
// default, not protected, childless, no running compute, no conflicting
// Operation) instead of refusing the request.
func (s *Service) ensureBranchCapacity(ctx context.Context, tx core.Tx, p *core.Project, root bool, at time.Time) ([]pendingOp, error) {
	l := p.Limits
	if l.MaxBranches == 0 && l.MaxUnarchivedBranches == 0 && (!root || l.MaxRootBranches == 0) {
		return nil, nil
	}
	c, err := tx.CountBranches(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	if l.MaxBranches > 0 && c.Total >= l.MaxBranches {
		return nil, limitf("project %s already has %d branches", p.ID, c.Total)
	}
	if root && l.MaxRootBranches > 0 && c.Roots >= l.MaxRootBranches {
		return nil, limitf("project %s already has %d root branches", p.ID, c.Roots)
	}
	if l.MaxUnarchivedBranches > 0 && c.Unarchived >= l.MaxUnarchivedBranches {
		cands, err := tx.ListProjectArchivableBranches(ctx, p.ID, 8)
		if err != nil {
			return nil, err
		}
		for _, cand := range cands {
			op := newOp(at, p.ID, cand.ID, "", core.ActionArchiveTimeline)
			if err := checkConflicts(ctx, tx, p.ID, []pendingOp{op}); err != nil {
				if errors.Is(err, ErrLocked) {
					continue
				}
				return nil, err
			}
			if err := tx.SetTimelineArchived(ctx, cand.CurrentTimelineID, true); err != nil {
				return nil, err
			}
			return []pendingOp{op}, nil
		}
		return nil, limitf("project %s already has %d unarchived branches", p.ID, c.Unarchived)
	}
	return nil, nil
}

// projectBranch returns a live branch and checks that it belongs to the
// project.
func projectBranch(ctx context.Context, tx core.Tx, projectID, id string) (core.Branch, error) {
	b, err := tx.GetBranch(ctx, id)
	if err != nil {
		return core.Branch{}, err
	}
	if b.ProjectID != projectID {
		return core.Branch{}, notFoundf("branch %s", id)
	}
	return b, nil
}

// GetBranch returns a branch of a live project with its endpoints.
func (s *Service) GetBranch(ctx context.Context, projectID, id string) (BranchResult, error) {
	return read(s, ctx, func(tx core.Tx) (BranchResult, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return BranchResult{}, err
		}
		b, err := projectBranch(ctx, tx, projectID, id)
		if err != nil {
			return BranchResult{}, err
		}
		if err := populateSchemaSource(ctx, tx, &b); err != nil {
			return BranchResult{}, err
		}
		eps, err := tx.ListEndpoints(ctx, projectID, b.ID)
		if err != nil {
			return BranchResult{}, err
		}
		return BranchResult{Branch: b, Endpoints: eps}, nil
	})
}

// ListBranches returns the branches of a live project.
func (s *Service) ListBranches(ctx context.Context, projectID string) ([]core.Branch, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.Branch, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		bs, err := tx.ListBranches(ctx, projectID)
		if err != nil {
			return nil, err
		}
		for i := range bs {
			if err := populateSchemaSource(ctx, tx, &bs[i]); err != nil {
				return nil, err
			}
		}
		return bs, nil
	})
}

func populateSchemaSource(ctx context.Context, tx core.Tx, b *core.Branch) error {
	if b.Kind != core.BranchSchemaOnly {
		return nil
	}
	cp, err := tx.GetSchemaCopy(ctx, b.ID)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	b.SourceBranchID = cp.SourceBranchID
	return nil
}

// UpdateBranchInput changes a branch. Nil fields stay unchanged.
type UpdateBranchInput struct {
	ProjectID string
	BranchID  string
	Name      *string
	Protected *bool
	// ExpiresIn sets the expiry relative to now; zero clears it.
	ExpiresIn *time.Duration
}

// UpdateBranch renames a branch or changes its protection or expiry. These
// are metadata only and schedule no Operation.
func (s *Service) UpdateBranch(ctx context.Context, idem Idempotency, in UpdateBranchInput) (BranchResult, error) {
	if in.Name != nil {
		if err := validateName("branch", *in.Name, core.MaxBranchNameLen); err != nil {
			return BranchResult{}, err
		}
	}
	out, err := mutate(s, ctx, idem, "UpdateBranch", in, func(tx core.Tx, at time.Time) (BranchResult, error) {
		if _, err := lockLiveProject(ctx, tx, in.ProjectID); err != nil {
			return BranchResult{}, err
		}
		b, err := projectBranch(ctx, tx, in.ProjectID, in.BranchID)
		if err != nil {
			return BranchResult{}, err
		}
		if in.Name != nil {
			b.Name = *in.Name
		}
		if in.Protected != nil {
			b.Protected = *in.Protected
		}
		if in.ExpiresIn != nil {
			hasChildren, err := tx.HasChildBranches(ctx, b.ID)
			if err != nil {
				return BranchResult{}, err
			}
			if err := b.SetExpiry(*in.ExpiresIn, at, hasChildren); err != nil {
				return BranchResult{}, err
			}
		}
		if b.Protected && b.IsExpiring() {
			return BranchResult{}, invalidf("protected branches cannot expire")
		}
		b.UpdatedAt = at
		if err := tx.UpdateBranch(ctx, &b); err != nil {
			return BranchResult{}, err
		}
		eps, err := tx.ListEndpoints(ctx, in.ProjectID, b.ID)
		if err != nil {
			return BranchResult{}, err
		}
		return BranchResult{Branch: b, Endpoints: eps}, nil
	})
	if err == nil && in.Protected != nil {
		s.invalidate(ctx, core.ProjectChanged(in.ProjectID))
	}
	return out, err
}

// DeleteBranch soft-deletes a branch and its endpoints. It schedules
// suspend_compute for every endpoint (skipped by the job if the compute is
// not running) and then delete_timeline.
func (s *Service) DeleteBranch(ctx context.Context, idem Idempotency, projectID, branchID string) (BranchResult, error) {
	in := struct{ ProjectID, BranchID string }{projectID, branchID}
	out, err := mutate(s, ctx, idem, "DeleteBranch", in, func(tx core.Tx, at time.Time) (BranchResult, error) {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return BranchResult{}, err
		}
		b, err := projectBranch(ctx, tx, projectID, branchID)
		if err != nil {
			return BranchResult{}, err
		}
		return s.deleteBranch(ctx, tx, b, at)
	})
	if err == nil {
		s.invalidate(ctx, core.ProjectChanged(projectID))
	}
	return out, err
}

// deleteBranch is DeleteBranch inside its transaction, which holds the
// project lock: it checks that b may be deleted, schedules the Operations
// and soft-deletes the endpoints and the branch.
func (s *Service) deleteBranch(ctx context.Context, tx core.Tx, b core.Branch, at time.Time) (BranchResult, error) {
	hasChildren, err := tx.HasChildBranches(ctx, b.ID)
	if err != nil {
		return BranchResult{}, err
	}
	if err := b.CanDelete(hasChildren); err != nil {
		return BranchResult{}, err
	}
	eps, err := tx.ListEndpoints(ctx, b.ProjectID, b.ID)
	if err != nil {
		return BranchResult{}, err
	}
	var ops []pendingOp
	for _, ep := range eps {
		ops = append(ops, newOp(at, b.ProjectID, b.ID, ep.ID, core.ActionSuspendCompute))
	}
	ops = append(ops, newOp(at, b.ProjectID, b.ID, "", core.ActionDeleteTimeline))
	// apply_data_api finds the Data API gone and stops its PostgREST.
	if _, err := tx.GetDataAPI(ctx, b.ID); err == nil {
		ops = append(ops, newOp(at, b.ProjectID, b.ID, "", core.ActionApplyDataAPI))
	} else if !isNotFound(err) {
		return BranchResult{}, err
	}
	created, err := s.schedule(ctx, tx, b.ProjectID, ops...)
	if err != nil {
		return BranchResult{}, err
	}
	for _, ep := range eps {
		if err := tx.SoftDeleteEndpoint(ctx, ep.ID, at); err != nil {
			return BranchResult{}, err
		}
	}
	if err := tx.SoftDeleteBranch(ctx, b.ID, at); err != nil {
		return BranchResult{}, err
	}
	// Its snapshots stay; its backup schedule goes.
	if err := tx.ReplaceBackupSchedules(ctx, b.ID, nil); err != nil {
		return BranchResult{}, err
	}
	// So does its Data API.
	if err := tx.DeleteDataAPI(ctx, b.ID); err != nil {
		return BranchResult{}, err
	}
	b.UpdatedAt = at
	return BranchResult{Branch: b, Endpoints: eps, Operations: created}, nil
}
