package control

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// RoleSecretFunc returns a new random password and its SCRAM-SHA-256
// verifier. Only the verifier is stored; the password is returned to the
// caller once.
type RoleSecretFunc func() (password, verifier string, err error)

// MaxIPAllowRules caps a project's IP allowlist.
const MaxIPAllowRules = 100

// RoleResult is a role and the Operations a change triggered. Password is
// set only by CreateRole and ResetRolePassword. It is never stored, not
// even in the idempotency record: a replayed request returns no password,
// and the caller resets it instead.
type RoleResult struct {
	Role       core.Role
	Password   string `json:"-"`
	Operations []core.Operation
}

// DatabaseResult is a database and the Operations a change triggered.
type DatabaseResult struct {
	Database   core.Database
	Operations []core.Operation
}

// branchForAccess locks the live project and returns it with one of its
// live branches.
func branchForAccess(ctx context.Context, tx core.Tx, projectID, branchID string) (core.Project, core.Branch, error) {
	p, err := lockLiveProject(ctx, tx, projectID)
	if err != nil {
		return core.Project{}, core.Branch{}, err
	}
	b, err := projectBranch(ctx, tx, p.ID, branchID)
	if err != nil {
		return core.Project{}, core.Branch{}, err
	}
	return p, b, nil
}

// scheduleApplyConfig schedules apply_config for the branch's read_write
// endpoint while its compute is starting, active or restarting, so
// compute_ctl applies the branch's roles and databases (architecture
// §4.5). Replicas receive them through WAL, and compute_ctl applies roles
// and databases only on a primary (compute_tools/src/compute.rs,
// reconfigure). In any other state the next compute pulls the current
// spec when it starts; starting one takes the project lock this
// transaction holds, so it cannot slip in between.
func (s *Service) scheduleApplyConfig(ctx context.Context, tx core.Tx, b *core.Branch, at time.Time) ([]core.Operation, error) {
	eps, err := tx.ListEndpoints(ctx, b.ProjectID, b.ID)
	if err != nil {
		return nil, err
	}
	for _, e := range eps {
		if e.Type != core.EndpointReadWrite {
			continue
		}
		switch e.State {
		case core.ComputeStarting, core.ComputeActive, core.ComputeRestarting:
			return s.schedule(ctx, tx, b.ProjectID, newOp(at, b.ProjectID, b.ID, e.ID, core.ActionApplyConfig))
		}
	}
	return []core.Operation{}, nil
}

// newSecret generates a password and its verifier.
func (s *Service) newSecret() (string, string, error) {
	if s.cfg.RoleSecret == nil {
		return "", "", errors.New("control: no RoleSecret configured")
	}
	pw, verifier, err := s.cfg.RoleSecret()
	if err != nil {
		return "", "", fmt.Errorf("control: generate password: %w", err)
	}
	return pw, verifier, nil
}

// CreateRoleInput names a new role of a branch.
type CreateRoleInput struct {
	ProjectID string
	BranchID  string
	Name      string
}

// CreateRole creates a role with a generated password, which the result
// carries once, and schedules apply_config. A branch has at most
// ProjectLimits.MaxRolesPerBranch roles (core.MaxRolesPerBranch when
// unset).
func (s *Service) CreateRole(ctx context.Context, idem Idempotency, in CreateRoleInput) (RoleResult, error) {
	if err := core.ValidateRoleName(in.Name); err != nil {
		return RoleResult{}, err
	}
	pw, verifier, err := s.newSecret()
	if err != nil {
		return RoleResult{}, err
	}
	out, err := mutate(s, ctx, idem, "CreateRole", in, func(tx core.Tx, at time.Time) (RoleResult, error) {
		p, b, err := branchForAccess(ctx, tx, in.ProjectID, in.BranchID)
		if err != nil {
			return RoleResult{}, err
		}
		if _, err := tx.GetRole(ctx, b.ID, in.Name); err == nil {
			return RoleResult{}, fmt.Errorf("%w: role %q of branch %s", core.ErrAlreadyExists, in.Name, b.ID)
		} else if !errors.Is(err, core.ErrNotFound) {
			return RoleResult{}, err
		}
		limit := p.Limits.MaxRolesPerBranch
		if limit <= 0 {
			limit = core.MaxRolesPerBranch
		}
		n, err := tx.CountRoles(ctx, b.ID)
		if err != nil {
			return RoleResult{}, err
		}
		if n >= limit {
			return RoleResult{}, limitf("branch %s already has %d roles", b.ID, n)
		}
		ops, err := s.scheduleApplyConfig(ctx, tx, &b, at)
		if err != nil {
			return RoleResult{}, err
		}
		if err := tx.PutRole(ctx, b.ID, in.Name, verifier, at); err != nil {
			return RoleResult{}, err
		}
		r, err := tx.GetRole(ctx, b.ID, in.Name)
		if err != nil {
			return RoleResult{}, err
		}
		return RoleResult{Role: r, Password: pw, Operations: ops}, nil
	})
	if err == nil {
		// The proxy may have cached the role as unknown.
		s.invalidate(ctx, core.RoleChanged(in.ProjectID, in.Name))
	}
	return out, err
}

// ListRoles returns the roles of a branch of a live project.
func (s *Service) ListRoles(ctx context.Context, projectID, branchID string) ([]core.Role, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.Role, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		if _, err := projectBranch(ctx, tx, projectID, branchID); err != nil {
			return nil, err
		}
		return tx.ListRoles(ctx, branchID)
	})
}

// ResetRolePassword replaces a role's password with a generated one, which
// the result carries once, and schedules apply_config.
func (s *Service) ResetRolePassword(ctx context.Context, idem Idempotency, projectID, branchID, name string) (RoleResult, error) {
	pw, verifier, err := s.newSecret()
	if err != nil {
		return RoleResult{}, err
	}
	in := struct{ ProjectID, BranchID, Name string }{projectID, branchID, name}
	out, err := mutate(s, ctx, idem, "ResetRolePassword", in, func(tx core.Tx, at time.Time) (RoleResult, error) {
		_, b, err := branchForAccess(ctx, tx, projectID, branchID)
		if err != nil {
			return RoleResult{}, err
		}
		if _, err := tx.GetRole(ctx, b.ID, name); err != nil {
			return RoleResult{}, err
		}
		ops, err := s.scheduleApplyConfig(ctx, tx, &b, at)
		if err != nil {
			return RoleResult{}, err
		}
		if err := tx.PutRole(ctx, b.ID, name, verifier, at); err != nil {
			return RoleResult{}, err
		}
		r, err := tx.GetRole(ctx, b.ID, name)
		if err != nil {
			return RoleResult{}, err
		}
		return RoleResult{Role: r, Password: pw, Operations: ops}, nil
	})
	if err == nil {
		s.invalidate(ctx, core.RoleChanged(projectID, name))
	}
	return out, err
}

// DeleteRole deletes a role and schedules apply_config, which drops it
// with a delete_role delta operation; compute_ctl first reassigns the
// role's objects to each database's owner. A role that owns a database
// cannot be deleted.
func (s *Service) DeleteRole(ctx context.Context, idem Idempotency, projectID, branchID, name string) (RoleResult, error) {
	in := struct{ ProjectID, BranchID, Name string }{projectID, branchID, name}
	out, err := mutate(s, ctx, idem, "DeleteRole", in, func(tx core.Tx, at time.Time) (RoleResult, error) {
		_, b, err := branchForAccess(ctx, tx, projectID, branchID)
		if err != nil {
			return RoleResult{}, err
		}
		r, err := tx.GetRole(ctx, b.ID, name)
		if err != nil {
			return RoleResult{}, err
		}
		dbs, err := tx.ListDatabases(ctx, b.ID)
		if err != nil {
			return RoleResult{}, err
		}
		for _, d := range dbs {
			if d.Owner == name {
				return RoleResult{}, fmt.Errorf("%w: role %q owns database %q", core.ErrFailedPrecondition, name, d.Name)
			}
		}
		ops, err := s.scheduleApplyConfig(ctx, tx, &b, at)
		if err != nil {
			return RoleResult{}, err
		}
		if err := tx.DeleteRole(ctx, b.ID, name, at); err != nil {
			return RoleResult{}, err
		}
		return RoleResult{Role: r, Operations: ops}, nil
	})
	if err == nil {
		s.invalidate(ctx, core.RoleChanged(projectID, name))
	}
	return out, err
}

// CreateDatabaseInput names a new database of a branch and its owner.
type CreateDatabaseInput struct {
	ProjectID string
	BranchID  string
	Name      string
	Owner     string
}

// CreateDatabase creates a database owned by an existing role of the
// branch and schedules apply_config.
//
// A database deleted while no compute ran is dropped when the next compute
// starts. Creating the same name again before that reuses the existing
// database with its data, because the new database cancels the pending
// drop.
func (s *Service) CreateDatabase(ctx context.Context, idem Idempotency, in CreateDatabaseInput) (DatabaseResult, error) {
	if err := core.ValidateDatabaseName(in.Name); err != nil {
		return DatabaseResult{}, err
	}
	if in.Owner == "" {
		return DatabaseResult{}, invalidf("database owner is required")
	}
	return mutate(s, ctx, idem, "CreateDatabase", in, func(tx core.Tx, at time.Time) (DatabaseResult, error) {
		_, b, err := branchForAccess(ctx, tx, in.ProjectID, in.BranchID)
		if err != nil {
			return DatabaseResult{}, err
		}
		if _, err := tx.GetRole(ctx, b.ID, in.Owner); errors.Is(err, core.ErrNotFound) {
			return DatabaseResult{}, fmt.Errorf("%w: owner role %q does not exist on branch %s", core.ErrFailedPrecondition, in.Owner, b.ID)
		} else if err != nil {
			return DatabaseResult{}, err
		}
		ops, err := s.scheduleApplyConfig(ctx, tx, &b, at)
		if err != nil {
			return DatabaseResult{}, err
		}
		d := core.Database{Name: in.Name, Owner: in.Owner, CreatedAt: at}
		if err := tx.CreateDatabase(ctx, b.ID, &d); err != nil {
			return DatabaseResult{}, err
		}
		return DatabaseResult{Database: d, Operations: ops}, nil
	})
}

// ListDatabases returns the databases of a branch of a live project.
func (s *Service) ListDatabases(ctx context.Context, projectID, branchID string) ([]core.Database, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.Database, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		if _, err := projectBranch(ctx, tx, projectID, branchID); err != nil {
			return nil, err
		}
		return tx.ListDatabases(ctx, branchID)
	})
}

// DeleteDatabase deletes a database and schedules apply_config, which
// drops it with a delete_db delta operation (DROP DATABASE … WITH
// (FORCE)).
func (s *Service) DeleteDatabase(ctx context.Context, idem Idempotency, projectID, branchID, name string) (DatabaseResult, error) {
	in := struct{ ProjectID, BranchID, Name string }{projectID, branchID, name}
	return mutate(s, ctx, idem, "DeleteDatabase", in, func(tx core.Tx, at time.Time) (DatabaseResult, error) {
		_, b, err := branchForAccess(ctx, tx, projectID, branchID)
		if err != nil {
			return DatabaseResult{}, err
		}
		d, err := tx.GetDatabase(ctx, b.ID, name)
		if err != nil {
			return DatabaseResult{}, err
		}
		ops, err := s.scheduleApplyConfig(ctx, tx, &b, at)
		if err != nil {
			return DatabaseResult{}, err
		}
		if err := tx.DeleteDatabase(ctx, b.ID, name, at); err != nil {
			return DatabaseResult{}, err
		}
		return DatabaseResult{Database: d, Operations: ops}, nil
	})
}

// GetIPAllowlist returns a live project's IP allowlist.
func (s *Service) GetIPAllowlist(ctx context.Context, projectID string) ([]core.IPAllowRule, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.IPAllowRule, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		return tx.ListIPAllowRules(ctx, projectID)
	})
}

// validateIPAllowRules checks each pattern the way the proxy parses it
// (pgident.ParseIPPattern); the proxy would turn a pattern it cannot parse
// into one that matches nothing.
func validateIPAllowRules(rules []core.IPAllowRule) error {
	if len(rules) > MaxIPAllowRules {
		return invalidf("at most %d IP allow rules", MaxIPAllowRules)
	}
	seen := map[string]bool{}
	for _, r := range rules {
		if len(r.Pattern) > 100 {
			return invalidf("IP pattern %.20q… is longer than 100 bytes", r.Pattern)
		}
		if _, err := pgident.ParseIPPattern(r.Pattern); err != nil {
			return invalidf("IP pattern %q: %v", r.Pattern, err)
		}
		if seen[r.Pattern] {
			return invalidf("duplicate IP pattern %q", r.Pattern)
		}
		seen[r.Pattern] = true
	}
	return nil
}

// SetIPAllowlist replaces a project's IP allowlist. An empty list allows
// every address. The proxy enforces it from get_endpoint_access_control
// (allowed_ips); after commit the project's cached answers are
// invalidated.
func (s *Service) SetIPAllowlist(ctx context.Context, idem Idempotency, projectID string, rules []core.IPAllowRule) ([]core.IPAllowRule, error) {
	if err := validateIPAllowRules(rules); err != nil {
		return nil, err
	}
	in := struct {
		ProjectID string
		Rules     []core.IPAllowRule
	}{projectID, rules}
	out, err := mutate(s, ctx, idem, "SetIPAllowlist", in, func(tx core.Tx, at time.Time) ([]core.IPAllowRule, error) {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		if len(rules) > 0 {
			if err := checkNoDataAPI(ctx, tx, projectID); err != nil {
				return nil, err
			}
		}
		if err := tx.ReplaceIPAllowRules(ctx, projectID, rules, at); err != nil {
			return nil, err
		}
		return tx.ListIPAllowRules(ctx, projectID)
	})
	if err == nil {
		s.invalidate(ctx, core.ProjectChanged(projectID))
	}
	return out, err
}
