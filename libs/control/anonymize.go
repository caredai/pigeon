package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// Anonymized branches (architecture §4.1, Neon's data anonymization).
// CreateBranch with Anonymized creates a copy-on-write child of the parent's
// head, with Kind anonymized and a core.Anonymization in state created,
// and schedules create_timeline, then initialize_anonymized_branch, then,
// with Start, anonymize_branch, and only then the endpoint's
// start_compute. Each of the two steps (handleAnonymization) runs on an
// internal compute (internal.go) under core.AnonymizationRuntimeKey:
//
//   - initialize_anonymized_branch creates the anon extension in every
//     database of the branch and loads its fake data: created becomes
//     initialized, or anonymizing when masking was requested with the
//     branch; a failure is initialization_error, which is final.
//   - anonymize_branch stops the branch's own computes, then masks every
//     database (libs/neon/anonymize): anonymizing becomes anonymized or
//     error. StartAnonymization schedules it again from initialized,
//     anonymized or error.
//
// The branch's computes refuse to start unless the state is anonymized
// (checkAnonymization), so nobody reads the branch before masking
// succeeded or while it runs. The parent is never written: masking
// changes only the child's own timeline. Pages of the parent stay
// reachable through the child's history before the masking, so the
// branch has no Time Travel, cannot be reset or restored, and is a
// parent or restore source only at its head while anonymized
// (checkAnonymizedSource).

// AnonymizedBranchInput makes CreateBranch create an anonymized branch.
type AnonymizedBranchInput struct {
	// Rules are the initial masking rules. Without any, the anon labels
	// the branch inherits from its parent (set with SECURITY LABEL) are
	// the rules.
	Rules []core.MaskingRule
	// Start masks the branch right after initialization; otherwise
	// StartAnonymization does.
	Start bool
}

// anonymizedOps returns the Operations of a new anonymized branch after
// create_timeline (first), and the one its endpoint starts after (nil if
// it must not start).
func anonymizedOps(at time.Time, b *core.Branch, first pendingOp, in *AnonymizedBranchInput) (ops []pendingOp, last *pendingOp) {
	init := newOp(at, b.ProjectID, b.ID, "", core.ActionInitAnonymization).after(first)
	ops = append(ops, init)
	if !in.Start {
		return ops, nil
	}
	mask := newOp(at, b.ProjectID, b.ID, "", core.ActionAnonymizeBranch).after(init)
	ops = append(ops, mask)
	return ops, &mask
}

// createAnonymization records the state of a new anonymized branch,
// after its Operations (ops, from anonymizedOps) were created.
func createAnonymization(ctx context.Context, tx core.Tx, b *core.Branch, parentID string, in *AnonymizedBranchInput, ops []pendingOp, at time.Time) error {
	a := core.Anonymization{
		BranchID: b.ID, ProjectID: b.ProjectID, SourceBranchID: parentID, State: core.AnonymizationCreated,
		Rules: slices.Clone(in.Rules), RulesPending: len(in.Rules) > 0, InitOperationID: ops[0].op.ID,
		CreatedAt: at, UpdatedAt: at,
	}
	if a.Rules == nil {
		a.Rules = []core.MaskingRule{}
	}
	if len(ops) > 1 {
		a.OperationID, a.StartedAt = ops[1].op.ID, &at
	}
	return tx.CreateAnonymization(ctx, &a)
}

// checkAnonymizedSource refuses to read an anonymized branch's data at
// lsn (zero: its head) for a child or a restore unless masking has
// succeeded and lsn is not before its end (checkMaskedAt): anything older
// may predate the masking.
func checkAnonymizedSource(ctx context.Context, tx core.Tx, src *core.Branch, lsn pgident.Lsn) error {
	if src.Kind != core.BranchAnonymized {
		return nil
	}
	a, err := tx.GetAnonymization(ctx, src.ID)
	if err != nil {
		return err
	}
	return checkMaskedAt(&a, lsn)
}

// checkMaskedAt refuses to read an anonymized branch unless masking has
// succeeded and lsn, if valid, is not before the end of the last masking
// run (core.Anonymization.MaskedLsn).
func checkMaskedAt(a *core.Anonymization, lsn pgident.Lsn) error {
	if a.State != core.AnonymizationAnonymized {
		return fmt.Errorf("%w: anonymized branch %s is %s; its data can be used once masking has succeeded", core.ErrFailedPrecondition, a.BranchID, a.State)
	}
	if lsn.IsValid() && (!a.MaskedLsn.IsValid() || lsn < a.MaskedLsn) {
		return invalidf("anonymized branch %s holds unmasked data before LSN %s; %s is earlier", a.BranchID, a.MaskedLsn, lsn)
	}
	return nil
}

// settleAnonymizationTx settles a in tx (core.Anonymization.Settle) and
// writes it if it changed.
func settleAnonymizationTx(ctx context.Context, tx core.Tx, a *core.Anonymization) (bool, error) {
	id := a.PendingOperation()
	if id == "" {
		return false, nil
	}
	op, err := tx.GetOperation(ctx, a.ProjectID, id)
	if err != nil {
		return false, err
	}
	if !a.Settle(&op, now()) {
		return false, nil
	}
	return true, tx.UpdateAnonymization(ctx, a)
}

// anonymizedBranch returns the anonymized branch and its state, settled.
func anonymizedBranch(ctx context.Context, tx core.Tx, projectID, branchID string, write bool) (core.Branch, core.Anonymization, error) {
	b, err := projectBranch(ctx, tx, projectID, branchID)
	if err != nil {
		return core.Branch{}, core.Anonymization{}, err
	}
	if b.Kind != core.BranchAnonymized {
		return core.Branch{}, core.Anonymization{}, fmt.Errorf("%w: branch %s is not an anonymized branch", core.ErrFailedPrecondition, b.ID)
	}
	a, err := tx.GetAnonymization(ctx, b.ID)
	if err != nil {
		return core.Branch{}, core.Anonymization{}, err
	}
	if write {
		_, err = settleAnonymizationTx(ctx, tx, &a)
	} else if id := a.PendingOperation(); id != "" {
		// Report what the next write would settle to.
		var op core.Operation
		if op, err = tx.GetOperation(ctx, a.ProjectID, id); err == nil {
			a.Settle(&op, now())
		}
	}
	return b, a, err
}

// GetAnonymization returns the masking state and rules of an anonymized
// branch.
func (s *Service) GetAnonymization(ctx context.Context, projectID, branchID string) (core.Anonymization, error) {
	return read(s, ctx, func(tx core.Tx) (core.Anonymization, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return core.Anonymization{}, err
		}
		_, a, err := anonymizedBranch(ctx, tx, projectID, branchID, false)
		return a, err
	})
}

// UpdateMaskingRules replaces the masking rules of an anonymized branch.
// They take effect at the next masking run, which makes the databases'
// anon labels exactly these rules. It is refused while masking runs.
func (s *Service) UpdateMaskingRules(ctx context.Context, idem Idempotency, projectID, branchID string, rules []core.MaskingRule) (core.Anonymization, error) {
	if err := core.ValidateMaskingRules(rules); err != nil {
		return core.Anonymization{}, err
	}
	in := struct {
		ProjectID, BranchID string
		Rules               []core.MaskingRule
	}{projectID, branchID, rules}
	return mutate(s, ctx, idem, "UpdateMaskingRules", in, func(tx core.Tx, at time.Time) (core.Anonymization, error) {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return core.Anonymization{}, err
		}
		_, a, err := anonymizedBranch(ctx, tx, projectID, branchID, true)
		if err != nil {
			return core.Anonymization{}, err
		}
		switch a.State {
		case core.AnonymizationAnonymizing:
			return core.Anonymization{}, fmt.Errorf("%w: branch %s is being anonymized", core.ErrFailedPrecondition, a.BranchID)
		case core.AnonymizationInitializationError:
			return core.Anonymization{}, fmt.Errorf("%w: branch %s failed to initialize; delete it", core.ErrFailedPrecondition, a.BranchID)
		}
		a.Rules, a.RulesPending, a.UpdatedAt = slices.Clone(rules), true, at
		if a.Rules == nil {
			a.Rules = []core.MaskingRule{}
		}
		if err := tx.UpdateAnonymization(ctx, &a); err != nil {
			return core.Anonymization{}, err
		}
		return a, nil
	})
}

// AnonymizationResult is the masking state and the Operations a change
// triggered.
type AnonymizationResult struct {
	Anonymization core.Anonymization
	Operations    []core.Operation
}

// StartAnonymization masks an anonymized branch (again): from initialized,
// anonymized or error it schedules anonymize_branch, which stops the
// branch's computes first. They refuse to start until it has succeeded.
func (s *Service) StartAnonymization(ctx context.Context, idem Idempotency, projectID, branchID string) (AnonymizationResult, error) {
	in := struct{ ProjectID, BranchID string }{projectID, branchID}
	out, err := mutate(s, ctx, idem, "StartAnonymization", in, func(tx core.Tx, at time.Time) (AnonymizationResult, error) {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return AnonymizationResult{}, err
		}
		b, a, err := anonymizedBranch(ctx, tx, projectID, branchID, true)
		if err != nil {
			return AnonymizationResult{}, err
		}
		if !a.State.CanStart() {
			return AnonymizationResult{}, fmt.Errorf("%w: branch %s is %s; masking starts from initialized, anonymized or error", core.ErrFailedPrecondition, b.ID, a.State)
		}
		created, err := s.schedule(ctx, tx, projectID, newOp(at, projectID, b.ID, "", core.ActionAnonymizeBranch))
		if err != nil {
			return AnonymizationResult{}, err
		}
		a.State, a.OperationID, a.StartedAt, a.UpdatedAt = core.AnonymizationAnonymizing, created[0].ID, &at, at
		a.StatusMessage, a.FailedAt = "", nil
		if err := tx.UpdateAnonymization(ctx, &a); err != nil {
			return AnonymizationResult{}, err
		}
		return AnonymizationResult{Anonymization: a, Operations: created}, nil
	})
	if err == nil {
		s.invalidate(ctx, core.ProjectChanged(projectID))
	}
	return out, err
}

// checkAnonymization refuses to start a compute of anonymized branch b
// unless masking has succeeded. It runs under the project lock in claim,
// after settleAnonymization.
func checkAnonymization(ctx context.Context, tx core.Tx, b *core.Branch) error {
	if b.Kind != core.BranchAnonymized {
		return nil
	}
	a, err := tx.GetAnonymization(ctx, b.ID)
	if err != nil {
		return err
	}
	switch a.State {
	case core.AnonymizationAnonymized:
		return nil
	case core.AnonymizationCreated, core.AnonymizationAnonymizing:
		return fmt.Errorf("%w: anonymized branch %s is %s", ErrComputeBusy, b.ID, a.State)
	case core.AnonymizationInitialized:
		return fmt.Errorf("%w: anonymized branch %s has not been masked yet; start anonymization", ErrEndpointDisabled, b.ID)
	}
	return fmt.Errorf("%w: anonymized branch %s is %s: %s", ErrEndpointDisabled, b.ID, a.State, a.StatusMessage)
}

// settleAnonymization settles the state of anonymized branch b if its
// Operation ended without doing so (cancelled, skipped, or failed by the
// job runner), and stops the internal compute it may have left.
func (c *Computes) settleAnonymization(ctx context.Context, b *core.Branch) error {
	if b.Kind != core.BranchAnonymized {
		return nil
	}
	var settled bool
	err := c.store.InTx(ctx, func(tx core.Tx) error {
		a, err := tx.GetAnonymization(ctx, b.ID)
		if errors.Is(err, core.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		settled, err = settleAnonymizationTx(ctx, tx, &a)
		return err
	})
	if err != nil || !settled {
		return err
	}
	return c.runtime.StopCompute(ctx, core.AnonymizationRuntimeKey(b.ID))
}

// applyAnonymized adds what every compute of an anonymized branch needs:
// anon preloaded (its SECURITY LABEL provider, for rules set in SQL), and
// the internal role dropped. The internal compute keeps the role
// (anonymizationConfig).
func applyAnonymized(_ context.Context, _ core.Tx, cfg *ComputeConfig) error {
	if cfg.Branch.Kind != core.BranchAnonymized {
		return nil
	}
	if !slices.Contains(cfg.PreloadLibraries, "anon") {
		cfg.PreloadLibraries = append(cfg.PreloadLibraries, "anon")
	}
	dropInternalRole(cfg)
	return nil
}

// anonymizationConfig returns the configuration of the internal compute
// of a running anonymization step; notFound is returned if computeID is
// none.
func (c *Computes) anonymizationConfig(ctx context.Context, tx core.Tx, computeID string, notFound error) (ComputeConfig, error) {
	a, err := tx.GetAnonymizationByCompute(ctx, computeID)
	if errors.Is(err, core.ErrNotFound) {
		return ComputeConfig{}, notFound
	}
	if err != nil {
		return ComputeConfig{}, err
	}
	if a.PendingOperation() == "" || a.RoleVerifier == "" {
		return ComputeConfig{}, notFoundf("anonymization compute %s has finished", computeID)
	}
	ep := core.Endpoint{
		ID: core.AnonymizationRuntimeKey(a.BranchID), ProjectID: a.ProjectID, BranchID: a.BranchID,
		ComputeID: computeID, Type: core.EndpointReadWrite, State: core.ComputeActive, Bounds: c.maskingBounds(),
	}
	out, err := c.loadConfig(ctx, tx, ep)
	if err != nil {
		return ComputeConfig{}, err
	}
	internalConfig(&out, a.RoleVerifier)
	return out, nil
}

// maskingBounds is the size of the masking compute.
func (c *Computes) maskingBounds() computeplan.Bounds {
	if c.cfg.MaskingBounds == (computeplan.Bounds{}) {
		return TimeTravelBounds
	}
	return c.cfg.MaskingBounds
}

// anonymizationActive reports whether computeID is the internal compute
// of an anonymization step that has not ended, so the orphan sweep keeps
// it.
func anonymizationActive(ctx context.Context, tx core.Tx, computeID string) (bool, error) {
	a, err := tx.GetAnonymizationByCompute(ctx, computeID)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	id := a.PendingOperation()
	if id == "" {
		return false, nil
	}
	op, err := tx.GetOperation(ctx, a.ProjectID, id)
	if err != nil {
		return false, err
	}
	return !op.Status.IsTerminal(), nil
}

// anonymizationJob is what handleAnonymization reads.
type anonymizationJob struct {
	a       core.Anonymization
	project core.Project
	branch  core.Branch
	deleted bool
	dbs     []core.Database
	eps     []core.Endpoint
}

func (c *Computes) readAnonymization(ctx context.Context, branchID string) (anonymizationJob, error) {
	var j anonymizationJob
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if j.a, err = tx.GetAnonymization(ctx, branchID); err != nil {
			return err
		}
		if j.project, err = tx.GetProject(ctx, j.a.ProjectID); err != nil {
			return err
		}
		if j.branch, j.deleted, err = tx.GetBranchWithDeleted(ctx, branchID); err != nil || j.deleted {
			return err
		}
		if j.dbs, err = tx.ListDatabases(ctx, branchID); err != nil {
			return err
		}
		j.eps, err = tx.ListEndpoints(ctx, j.a.ProjectID, branchID)
		return err
	})
	return j, err
}

// updateAnonymization re-reads the state of branchID, applies fn and
// writes it.
func (c *Computes) updateAnonymization(ctx context.Context, branchID string, fn func(a *core.Anonymization)) error {
	return c.store.InTx(ctx, func(tx core.Tx) error {
		a, err := tx.GetAnonymization(ctx, branchID)
		if err != nil {
			return err
		}
		fn(&a)
		a.UpdatedAt = now()
		return tx.UpdateAnonymization(ctx, &a)
	})
}

// failAnonymization stops the internal compute, moves the state to its
// failure state with err, and fails the Operation.
func (c *Computes) failAnonymization(ctx context.Context, branchID string, init bool, err error) error {
	if serr := c.runtime.StopCompute(ctx, core.AnonymizationRuntimeKey(branchID)); serr != nil {
		return fmt.Errorf("%w (cleanup: %w)", err, serr)
	}
	state := core.AnonymizationError
	if init {
		state = core.AnonymizationInitializationError
	}
	if uerr := c.updateAnonymization(ctx, branchID, func(a *core.Anonymization) { a.Fail(state, err.Error(), now()) }); uerr != nil {
		return fmt.Errorf("%w (record failure: %w)", err, uerr)
	}
	return core.FailOperation(err)
}

// handleAnonymization runs initialize_anonymized_branch and
// anonymize_branch (see the comment at the top of this file). A retry
// starts over on a fresh internal compute with a fresh password: each
// database is initialized and masked in its own transaction, and both
// steps may run again on a database that finished.
func (c *Computes) handleAnonymization(ctx context.Context, op core.Operation) error {
	init := op.Action == core.ActionInitAnonymization
	if c.cfg.Anonymizer == nil || c.cfg.RoleSecret == nil {
		return core.FailOperation(fmt.Errorf("control: %s %s: anonymized branches are not configured", op.Action, op.ID))
	}
	j, err := c.readAnonymization(ctx, op.BranchID)
	want, mine := core.AnonymizationAnonymizing, j.a.OperationID == op.ID
	if init {
		want, mine = core.AnonymizationCreated, j.a.InitOperationID == op.ID
	}
	switch {
	case errors.Is(err, core.ErrNotFound):
		return core.FailOperation(fmt.Errorf("control: %s %s: %w", op.Action, op.ID, err))
	case err != nil:
		return err
	case !mine:
		return core.FailOperation(fmt.Errorf("control: %s %s: branch %s belongs to another operation", op.Action, op.ID, op.BranchID))
	case j.project.IsDeleted() || j.deleted:
		if err := c.runtime.StopCompute(ctx, core.AnonymizationRuntimeKey(op.BranchID)); err != nil {
			return err
		}
		return skipped("branch %s is deleted", op.BranchID)
	case j.a.State == core.AnonymizationInitializationError || j.a.State == core.AnonymizationError:
		return core.FailOperation(fmt.Errorf("control: anonymization of branch %s failed: %s", op.BranchID, j.a.StatusMessage))
	case j.a.State != want:
		return nil // a retry after the step finished
	}
	log := c.cfg.Log.With("operation_id", op.ID, "project_id", op.ProjectID, "branch_id", op.BranchID, "action", string(op.Action))
	fail := func(err error) error { return c.failAnonymization(ctx, op.BranchID, init, err) }
	// A transient failure of the anonymizer is retried with the Operation,
	// on a fresh compute; the Operation's last attempt settles the state.
	failStep := func(err error) error {
		if !errors.Is(err, core.ErrTransient) {
			return fail(err)
		}
		log.WarnContext(ctx, "anonymization: transient failure; the operation is retried", "err", err)
		if serr := c.runtime.StopCompute(ctx, core.AnonymizationRuntimeKey(op.BranchID)); serr != nil {
			return fmt.Errorf("%w (cleanup: %w)", err, serr)
		}
		return err
	}

	dbs := slices.Clone(j.dbs)
	slices.SortFunc(dbs, func(a, b core.Database) int { return strings.Compare(a.Name, b.Name) })
	replace := !init && j.a.RulesPending
	if replace {
		for _, r := range j.a.Rules {
			if !slices.ContainsFunc(dbs, func(d core.Database) bool { return d.Name == r.DatabaseName }) {
				return fail(fmt.Errorf("masking rule for %s.%s.%s: branch %s has no database %q",
					r.SchemaName, r.TableName, r.ColumnName, op.BranchID, r.DatabaseName))
			}
		}
	}

	// Nothing may read or write the branch while it is masked.
	for _, ep := range j.eps {
		if err := c.suspend(ctx, ep); err != nil && !errors.Is(err, core.ErrOperationSkipped) {
			return fmt.Errorf("control: stop endpoint %s before masking: %w", ep.ID, err)
		}
	}

	key := core.AnonymizationRuntimeKey(op.BranchID)
	if err := c.runtime.StopCompute(ctx, key); err != nil { // an earlier attempt's
		return err
	}
	pw, verifier, err := c.cfg.RoleSecret()
	if err != nil {
		return fmt.Errorf("control: generate internal role password: %w", err)
	}
	computeID := newComputeID()
	if err := c.updateAnonymization(ctx, op.BranchID, func(a *core.Anonymization) {
		a.ComputeID, a.RoleVerifier = computeID, verifier
	}); err != nil {
		return err
	}
	insts, err := c.startInternal(ctx, internalLaunch{key: key, projectID: op.ProjectID, branchID: op.BranchID, computeID: computeID, bounds: c.maskingBounds()})
	if err != nil {
		_ = c.runtime.StopCompute(ctx, key)
		if errors.Is(err, core.ErrComputeUnavailable) {
			return fail(err)
		}
		return err
	}
	dst := insts[0]

	var (
		total core.AnonymizeStats
		rules = []core.MaskingRule{}
	)
	for _, db := range dbs {
		t := core.SchemaLoadTarget{Addr: dst.PostgresAddr, Database: db.Name, User: core.SchemaRestoreRole, Password: pw, DatabaseOwner: db.Owner}
		// Masking initializes too: a database created since the branch
		// was initialized has no anon yet.
		if err := c.cfg.Anonymizer.Initialize(ctx, t); err != nil {
			return failStep(err)
		}
		if init {
			continue
		}
		got, st, err := c.cfg.Anonymizer.Anonymize(ctx, t, j.a.Rules, replace)
		if err != nil {
			return failStep(err)
		}
		rules = append(rules, got...)
		total.Tables += st.Tables
		total.Columns += st.Columns
		total.ForeignKeys += st.ForeignKeys
		total.Rows += st.Rows
	}
	seal := core.SchemaLoadTarget{Addr: dst.PostgresAddr, Database: "postgres", User: core.SchemaRestoreRole, Password: pw}
	// Every masking transaction has committed, so all history from the
	// flush LSN on is masked.
	var maskedLsn pgident.Lsn
	if !init {
		if maskedLsn, err = c.cfg.Anonymizer.FlushLsn(ctx, seal); err != nil {
			return failStep(err)
		}
	}
	if err := c.cfg.Anonymizer.SealRole(ctx, seal); err != nil {
		// Later computes drop the role anyway.
		log.WarnContext(ctx, "anonymization: seal internal role", "err", err)
	}
	if c.cfg.Terminate != nil {
		// A clean shutdown, so the branch's next compute need not recover.
		if err := c.cfg.Terminate(ctx, dst); err != nil {
			log.WarnContext(ctx, "anonymization: terminate internal compute", "err", err)
		}
	}
	if err := c.runtime.StopCompute(ctx, key); err != nil {
		return err
	}
	err = c.updateAnonymization(ctx, op.BranchID, func(a *core.Anonymization) {
		a.ComputeID, a.RoleVerifier, a.FailedAt = "", "", nil
		at := now()
		if init {
			a.State = core.AnonymizationInitialized
			if a.OperationID != "" {
				a.State = core.AnonymizationAnonymizing
			}
			a.StatusMessage = fmt.Sprintf("anon initialized in %d databases", len(dbs))
			return
		}
		a.State, a.Rules, a.RulesPending, a.AnonymizedAt = core.AnonymizationAnonymized, rules, false, &at
		a.MaskedLsn = maskedLsn
		a.StatusMessage = fmt.Sprintf("masked %d columns of %d tables (%d rows) in %d databases; %d foreign keys cascaded during the run",
			total.Columns, total.Tables, total.Rows, len(dbs), total.ForeignKeys)
	})
	if err != nil {
		return err
	}
	log.InfoContext(ctx, "anonymization step done", "databases", len(dbs), "columns", total.Columns,
		"tables", total.Tables, "rows", total.Rows, "foreign_keys", total.ForeignKeys)
	return nil
}
