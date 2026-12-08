package control

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// Schema-only branches (architecture §4.1). CreateBranch with SchemaOnly
// creates a root branch whose timeline create_timeline bootstraps empty,
// and a create_schema_only_branch Operation (handleCreateSchemaBranch)
// that fills it:
//
//  1. It pins the source branch's head LSN and starts two temporary
//     computes under runtime keys no endpoint has
//     (core.SchemaCopyRuntimeKey): a read-only one on the source at that
//     LSN, and a primary on the new branch's timeline whose spec adds
//     core.SchemaRestoreRole as a superuser with a password generated for
//     this attempt (only its verifier is stored).
//  2. For each database of the branch, it streams compute_ctl's
//     /database_schema (pg_dump --schema-only as compute_ctl's own
//     superuser) from the source compute into SchemaLoad, which applies
//     it to the target as SchemaRestoreRole.
//  3. It seals the role (NOLOGIN, no password), shuts the target down
//     cleanly, and stops both computes. Every later compute of the branch
//     drops the role (loadConfig).
//
// The branch's endpoints refuse to start until the copy has succeeded and
// both temporary computes are gone (checkSchemaCopy), so there is never a
// second primary on the timeline. A failed copy leaves the branch disabled;
// the user deletes it.

// checkSchemaCopy refuses to start a compute of schema-only branch b until
// its schema copy has succeeded and finished. It runs under the project
// lock in claim.
func checkSchemaCopy(ctx context.Context, tx core.Tx, b *core.Branch) error {
	if b.Kind != core.BranchSchemaOnly {
		return nil
	}
	cp, err := tx.GetSchemaCopy(ctx, b.ID)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return nil
	case err != nil:
		return err
	case cp.FinishedAt != nil && cp.Initialized():
		return nil
	case cp.FinishedAt != nil:
		return fmt.Errorf("%w: schema-only branch %s was not initialized; delete it", ErrEndpointDisabled, b.ID)
	}
	op, err := tx.GetOperation(ctx, cp.ProjectID, cp.OperationID)
	if err != nil {
		return err
	}
	if op.Status.IsTerminal() && !cp.Initialized() {
		return fmt.Errorf("%w: schema-only branch %s was not initialized; delete it", ErrEndpointDisabled, b.ID)
	}
	return fmt.Errorf("%w: schema-only branch %s is being initialized", ErrComputeBusy, b.ID)
}

// settleSchemaCopy finishes the schema copy of schema-only branch b if its
// Operation ended without doing so (cancelled, or failed by the job
// runner): it stops the temporary computes and records the copy as
// finished, so checkSchemaCopy can decide.
func (c *Computes) settleSchemaCopy(ctx context.Context, b *core.Branch) error {
	if b.Kind != core.BranchSchemaOnly {
		return nil
	}
	var (
		cp     core.SchemaCopy
		settle bool
	)
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if cp, err = tx.GetSchemaCopy(ctx, b.ID); err != nil || cp.FinishedAt != nil {
			return err
		}
		op, err := tx.GetOperation(ctx, cp.ProjectID, cp.OperationID)
		if err != nil {
			return err
		}
		settle = op.Status.IsTerminal()
		return nil
	})
	if errors.Is(err, core.ErrNotFound) || err == nil && !settle {
		return nil
	}
	if err != nil {
		return err
	}
	return c.finishSchemaCopy(ctx, cp.BranchID)
}

// finishSchemaCopy stops both temporary computes of a schema copy, then
// records it as finished and forgets the restore role's verifier.
func (c *Computes) finishSchemaCopy(ctx context.Context, branchID string) error {
	for _, target := range []bool{false, true} {
		if err := c.runtime.StopCompute(ctx, core.SchemaCopyRuntimeKey(branchID, target)); err != nil {
			return fmt.Errorf("control: stop schema copy compute of %s: %w", branchID, err)
		}
	}
	return c.store.InTx(ctx, func(tx core.Tx) error {
		cp, err := tx.GetSchemaCopy(ctx, branchID)
		if err != nil || cp.FinishedAt != nil {
			return err
		}
		at := now()
		cp.FinishedAt, cp.RoleVerifier = &at, ""
		return tx.UpdateSchemaCopy(ctx, &cp)
	})
}

// schemaCopyConfig returns the configuration of one of a running schema
// copy's temporary computes; notFound is returned if computeID is none.
func (c *Computes) schemaCopyConfig(ctx context.Context, tx core.Tx, computeID string, notFound error) (ComputeConfig, error) {
	cp, err := tx.GetSchemaCopyByCompute(ctx, computeID)
	if errors.Is(err, core.ErrNotFound) {
		return ComputeConfig{}, notFound
	}
	if err != nil {
		return ComputeConfig{}, err
	}
	if cp.FinishedAt != nil || cp.LoadedAt != nil {
		return ComputeConfig{}, notFoundf("schema copy compute %s has finished", computeID)
	}
	target := computeID == cp.TargetComputeID
	ep := core.Endpoint{
		ID: core.SchemaCopyRuntimeKey(cp.BranchID, target), ProjectID: cp.ProjectID, BranchID: cp.SourceBranchID,
		ComputeID: computeID, Type: core.EndpointReadOnly, State: core.ComputeActive, Bounds: TimeTravelBounds,
	}
	if target {
		ep.BranchID, ep.Type = cp.BranchID, core.EndpointReadWrite
	}
	out, err := c.loadConfig(ctx, tx, ep)
	if err != nil {
		return ComputeConfig{}, err
	}
	// Internal computes export no tenant telemetry.
	out.LogsExportHost = ""
	// The handler stops them; compute_ctl never suspends itself.
	out.SuspendTimeoutSeconds = int64(computeplan.SuspendDisabled)
	out.InheritedData = false
	if target {
		if cp.RoleVerifier == "" {
			return ComputeConfig{}, notFoundf("schema copy compute %s has no restore role", computeID)
		}
		out.RestoreRole = &core.Role{Name: core.SchemaRestoreRole, SCRAMVerifier: cp.RoleVerifier}
		return out, nil
	}
	if cp.SourceTimelineID.IsZero() {
		return ComputeConfig{}, notFoundf("schema copy compute %s has no source LSN", computeID)
	}
	out.Branch.CurrentTimelineID = cp.SourceTimelineID
	out.StaticLsn = cp.SourceLsn
	return out, nil
}

// applySchemaOnly adds what every compute of a schema-only branch needs:
// once its schema is loaded, the restore role is dropped, and the
// project's max_schema_only_branch_bytes caps the branch's logical size
// (neon.max_cluster_size, in MiB; pgxn/neon/pagestore_smgr.c refuses to
// extend a relation beyond it).
func applySchemaOnly(ctx context.Context, tx core.Tx, cfg *ComputeConfig) error {
	if cfg.Branch.Kind != core.BranchSchemaOnly {
		return nil
	}
	if limit := cfg.Project.Limits.MaxSchemaOnlyBranchBytes; limit > 0 {
		const mib = 1 << 20
		cfg.Settings["neon.max_cluster_size"] = strconv.FormatInt((limit+mib-1)/mib, 10)
	}
	cp, err := tx.GetSchemaCopy(ctx, cfg.Branch.ID)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	if cp.Initialized() && !slices.Contains(cfg.DeletedRoles, core.SchemaRestoreRole) {
		cfg.DeletedRoles = append(cfg.DeletedRoles, core.SchemaRestoreRole)
	}
	return nil
}

// schemaCopyJob is what handleCreateSchemaBranch reads before each step.
type schemaCopyJob struct {
	cp      core.SchemaCopy
	project core.Project
	branch  core.Branch
	deleted bool
	source  core.Branch
	dbs     []core.Database
}

func (c *Computes) readSchemaCopy(ctx context.Context, branchID string) (schemaCopyJob, error) {
	var j schemaCopyJob
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if j.cp, err = tx.GetSchemaCopy(ctx, branchID); err != nil {
			return err
		}
		if j.project, err = tx.GetProject(ctx, j.cp.ProjectID); err != nil {
			return err
		}
		if j.branch, j.deleted, err = tx.GetBranchWithDeleted(ctx, branchID); err != nil {
			return err
		}
		var srcDeleted bool
		if j.source, srcDeleted, err = tx.GetBranchWithDeleted(ctx, j.cp.SourceBranchID); err != nil {
			return err
		}
		if srcDeleted && !j.deleted {
			return fmt.Errorf("%w: source branch %s of schema-only branch %s is deleted", core.ErrNotFound, j.source.ID, branchID)
		}
		if j.deleted {
			return nil
		}
		j.dbs, err = tx.ListDatabases(ctx, branchID)
		return err
	})
	return j, err
}

func (c *Computes) updateSchemaCopy(ctx context.Context, cp *core.SchemaCopy) error {
	return c.store.InTx(ctx, func(tx core.Tx) error { return tx.UpdateSchemaCopy(ctx, cp) })
}

// failSchemaCopy stops the temporary computes, records the copy as
// finished, and fails the Operation with err.
func (c *Computes) failSchemaCopy(ctx context.Context, branchID string, err error) error {
	if ferr := c.finishSchemaCopy(ctx, branchID); ferr != nil {
		// Retry the cleanup; the next attempt finds LoadStartedAt and
		// fails the Operation once it has cleaned up.
		return fmt.Errorf("%w (cleanup: %w)", err, ferr)
	}
	return core.FailOperation(err)
}

// handleCreateSchemaBranch copies the source branch's schema into a new
// schema-only branch (see the comment at the top of this file). It is
// safe to retry until the first statement reaches the target; an attempt
// interrupted after that fails the Operation, since the branch then holds
// part of the schema.
func (c *Computes) handleCreateSchemaBranch(ctx context.Context, op core.Operation) error {
	if c.cfg.SchemaDump == nil || c.cfg.SchemaLoad == nil || c.cfg.RoleSecret == nil || c.cfg.History == nil {
		return core.FailOperation(fmt.Errorf("control: create_schema_only_branch %s: schema-only branches are not configured", op.ID))
	}
	j, err := c.readSchemaCopy(ctx, op.BranchID)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.FailOperation(fmt.Errorf("control: create_schema_only_branch %s: %w", op.ID, err))
	case err != nil:
		return err
	case j.cp.OperationID != op.ID:
		return core.FailOperation(fmt.Errorf("control: create_schema_only_branch %s: branch %s belongs to operation %s", op.ID, op.BranchID, j.cp.OperationID))
	case j.cp.FinishedAt != nil && j.cp.Initialized():
		return nil
	case j.cp.FinishedAt != nil:
		return core.FailOperation(fmt.Errorf("control: schema copy of branch %s failed earlier", op.BranchID))
	case j.project.IsDeleted() || j.deleted:
		if err := c.finishSchemaCopy(ctx, op.BranchID); err != nil {
			return err
		}
		return skipped("branch %s is deleted", op.BranchID)
	case j.cp.Initialized():
		return c.finishSchemaCopy(ctx, op.BranchID)
	case j.cp.LoadStartedAt != nil:
		return c.failSchemaCopy(ctx, op.BranchID, fmt.Errorf(
			"control: schema copy of branch %s was interrupted while loading; the branch holds part of the schema, delete it", op.BranchID))
	}
	log := c.cfg.Log.With("operation_id", op.ID, "project_id", op.ProjectID, "branch_id", op.BranchID, "source_branch_id", j.source.ID)
	cp := j.cp

	// Pin the source's head once, so every attempt copies the same schema.
	if cp.SourceTimelineID.IsZero() {
		if j.source.Archived {
			if err := c.unarchiveBranch(ctx, &j.project, &j.source); err != nil {
				return err
			}
		}
		_, last, err := c.cfg.History.ReadableLsns(ctx, j.project.TenantID, j.source.CurrentTimelineID)
		if errors.Is(err, core.ErrNotFound) {
			return core.FailOperation(fmt.Errorf("control: source branch %s: %w", j.source.ID, err))
		}
		if err != nil {
			return err
		}
		cp.SourceTimelineID, cp.SourceLsn = j.source.CurrentTimelineID, last
	}

	// Fresh computes and a fresh password for every attempt.
	pw, verifier, err := c.cfg.RoleSecret()
	if err != nil {
		return fmt.Errorf("control: generate restore password: %w", err)
	}
	cp.SourceComputeID, cp.TargetComputeID, cp.RoleVerifier = newComputeID(), newComputeID(), verifier
	if err := c.updateSchemaCopy(ctx, &cp); err != nil {
		return err
	}
	src, dst, err := c.startSchemaComputes(ctx, &cp)
	if err != nil {
		for _, target := range []bool{false, true} {
			_ = c.runtime.StopCompute(ctx, core.SchemaCopyRuntimeKey(cp.BranchID, target))
		}
		if errors.Is(err, core.ErrComputeUnavailable) {
			return c.failSchemaCopy(ctx, cp.BranchID, err)
		}
		return err
	}

	at := now()
	cp.LoadStartedAt = &at
	if err := c.updateSchemaCopy(ctx, &cp); err != nil {
		return err
	}
	dbs := slices.Clone(j.dbs)
	slices.SortFunc(dbs, func(a, b core.Database) int { return strings.Compare(a.Name, b.Name) })
	var total core.SchemaLoadStats
	loaded := 0
	for _, db := range dbs {
		stats, err := c.copyDatabaseSchema(ctx, src, dst, db, pw)
		if errors.Is(err, core.ErrNotFound) {
			log.WarnContext(ctx, "schema copy: database missing on source", "database", db.Name)
			continue
		}
		if err != nil {
			return c.failSchemaCopy(ctx, cp.BranchID, fmt.Errorf("control: schema copy of branch %s, database %s: %w", cp.BranchID, db.Name, err))
		}
		total.Applied += stats.Applied
		total.Skipped += stats.Skipped
		total.Tolerated += stats.Tolerated
		loaded++
	}
	seal := core.SchemaLoadTarget{Addr: dst.PostgresAddr, Database: "postgres", User: core.SchemaRestoreRole, Password: pw}
	if err := c.cfg.SchemaLoad.SealRole(ctx, seal); err != nil {
		// Later computes drop the role anyway.
		log.WarnContext(ctx, "schema copy: seal restore role", "err", err)
	}
	at = now()
	cp.LoadedAt = &at
	if err := c.updateSchemaCopy(ctx, &cp); err != nil {
		return err
	}
	if c.cfg.Terminate != nil {
		// A clean shutdown, so the next start of the branch need not
		// recover.
		if err := c.cfg.Terminate(ctx, dst); err != nil {
			log.WarnContext(ctx, "schema copy: terminate target compute", "err", err)
		}
	}
	if err := c.finishSchemaCopy(ctx, cp.BranchID); err != nil {
		return err
	}
	log.InfoContext(ctx, "schema copied", "source_lsn", cp.SourceLsn.String(), "databases", loaded,
		"applied", total.Applied, "skipped", total.Skipped, "tolerated", total.Tolerated)
	return nil
}

// startSchemaComputes starts the source and target computes of cp and
// waits until both are ready.
func (c *Computes) startSchemaComputes(ctx context.Context, cp *core.SchemaCopy) (src, dst core.ComputeInstance, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.WakeTimeout)
	defer cancel()
	ids := [2]string{cp.SourceComputeID, cp.TargetComputeID}
	branches := [2]string{cp.SourceBranchID, cp.BranchID}
	var insts [2]core.ComputeInstance
	for i, target := range []bool{false, true} {
		launch := core.ComputeLaunch{
			EndpointID: core.SchemaCopyRuntimeKey(cp.BranchID, target), ProjectID: cp.ProjectID, BranchID: branches[i],
			ComputeID: ids[i], Bounds: TimeTravelBounds, SpecURL: c.cfg.SpecURL, Image: c.cfg.Image,
		}
		if c.cfg.SpecToken != nil {
			if launch.SpecToken, err = c.cfg.SpecToken(ids[i]); err != nil {
				return src, dst, fmt.Errorf("control: spec token for %s: %w", ids[i], err)
			}
		}
		if insts[i], err = c.runtime.StartCompute(ctx, launch); err != nil {
			return src, dst, fmt.Errorf("control: start %s: %w", launch.EndpointID, err)
		}
	}
	for i, target := range []bool{false, true} {
		if insts[i], _, err = c.pollReady(ctx, core.SchemaCopyRuntimeKey(cp.BranchID, target), ids[i], insts[i]); err != nil {
			return src, dst, err
		}
	}
	return insts[0], insts[1], nil
}

// copyDatabaseSchema streams one database's schema from src into dst. A
// database the source does not have returns core.ErrNotFound.
func (c *Computes) copyDatabaseSchema(ctx context.Context, src, dst core.ComputeInstance, db core.Database, pw string) (core.SchemaLoadStats, error) {
	dump, err := c.cfg.SchemaDump(ctx, src, db.Name)
	if err != nil {
		return core.SchemaLoadStats{}, err
	}
	defer func() { _ = dump.Close() }()
	return c.cfg.SchemaLoad.LoadSchema(ctx, core.SchemaLoadTarget{
		Addr: dst.PostgresAddr, Database: db.Name, User: core.SchemaRestoreRole, Password: pw, DatabaseOwner: db.Owner,
	}, dump)
}

// SchemaDumpFunc streams the plain-format schema-only dump of database on
// a running compute (compute_ctl's GET /database_schema). A database the
// compute does not have wraps core.ErrNotFound.
type SchemaDumpFunc func(ctx context.Context, c core.ComputeInstance, database string) (io.ReadCloser, error)

// schemaCopyActive reports whether computeID is a temporary compute of a
// schema copy that has not finished, so the orphan sweep keeps it.
func schemaCopyActive(ctx context.Context, tx core.Tx, computeID string) (bool, error) {
	cp, err := tx.GetSchemaCopyByCompute(ctx, computeID)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	case cp.FinishedAt != nil:
		return false, nil
	}
	op, err := tx.GetOperation(ctx, cp.ProjectID, cp.OperationID)
	if err != nil {
		return false, err
	}
	return !op.Status.IsTerminal(), nil
}
