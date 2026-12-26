package control

import (
	"context"
	"fmt"
	"slices"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// Internal computes are the temporary computes the control plane starts
// for its own SQL on a branch: a schema copy's source and target
// (schemabranch.go) and an anonymized branch's masking compute
// (anonymize.go). They run under runtime keys no endpoint has, so the
// proxy never routes to them; their primary gets core.SchemaRestoreRole
// as a superuser with a password generated for one attempt, sealed when
// the work is done and dropped by every later compute of the branch.

// internalLaunch is one internal compute to start.
type internalLaunch struct {
	key, projectID, branchID, computeID string
	// bounds default to TimeTravelBounds.
	bounds computeplan.Bounds
}

// startInternal starts the computes and waits until all are ready, under
// WakeTimeout. On error the caller stops them.
func (c *Computes) startInternal(ctx context.Context, launches ...internalLaunch) ([]core.ComputeInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.WakeTimeout)
	defer cancel()
	insts := make([]core.ComputeInstance, len(launches))
	for i, l := range launches {
		if l.bounds == (computeplan.Bounds{}) {
			l.bounds = TimeTravelBounds
		}
		launch := core.ComputeLaunch{
			EndpointID: l.key, ProjectID: l.projectID, BranchID: l.branchID,
			ComputeID: l.computeID, Bounds: l.bounds, SpecURL: c.cfg.SpecURL, Image: c.cfg.Image,
		}
		if c.cfg.SpecToken != nil {
			var err error
			if launch.SpecToken, err = c.cfg.SpecToken(l.computeID); err != nil {
				return nil, fmt.Errorf("control: spec token for %s: %w", l.computeID, err)
			}
		}
		var err error
		if insts[i], err = c.runtime.StartCompute(ctx, launch); err != nil {
			return nil, fmt.Errorf("control: start %s: %w", l.key, err)
		}
		if insts[i].WarmClaimed && c.cfg.Configure != nil {
			cc, err := c.ComputeConfig(ctx, l.computeID)
			if err != nil {
				return nil, fmt.Errorf("control: warm config %s: %w", l.key, err)
			}
			if err := c.cfg.Configure(ctx, insts[i], cc); err != nil {
				return nil, fmt.Errorf("control: configure warm %s: %w", l.key, err)
			}
		}
	}
	for i, l := range launches {
		var err error
		if insts[i], _, err = c.pollReady(ctx, l.key, l.computeID, insts[i]); err != nil {
			return nil, err
		}
	}
	return insts, nil
}

// internalConfig adjusts the configuration loadConfig built for an
// internal compute: it exports no tenant telemetry, and the handler that
// started it stops it, so compute_ctl never suspends it. verifier, if
// set, makes it the primary that gets core.SchemaRestoreRole.
func internalConfig(out *ComputeConfig, verifier string) {
	out.LogsExportHost = ""
	out.SuspendTimeoutSeconds = int64(computeplan.SuspendDisabled)
	if verifier != "" {
		out.DeletedRoles = slices.DeleteFunc(out.DeletedRoles, func(r string) bool { return r == core.SchemaRestoreRole })
		out.RestoreRole = &core.Role{Name: core.SchemaRestoreRole, SCRAMVerifier: verifier}
	}
}

// dropInternalRole makes a compute drop core.SchemaRestoreRole, once the
// internal work on its branch is done.
func dropInternalRole(cfg *ComputeConfig) {
	if !slices.Contains(cfg.DeletedRoles, core.SchemaRestoreRole) {
		cfg.DeletedRoles = append(cfg.DeletedRoles, core.SchemaRestoreRole)
	}
}
