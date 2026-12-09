package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store/db"
)

// CreateAnonymization implements core.Tx.
func (t *Tx) CreateAnonymization(ctx context.Context, a *core.Anonymization) error {
	bid, err := parseID("branch", a.BranchID)
	if err != nil {
		return err
	}
	pid, err := parseID("project", a.ProjectID)
	if err != nil {
		return err
	}
	sid, err := parseID("branch", a.SourceBranchID)
	if err != nil {
		return err
	}
	iid, err := parseID("operation", a.InitOperationID)
	if err != nil {
		return err
	}
	oid, err := optID(a.OperationID)
	if err != nil {
		return err
	}
	rules, err := rulesJSON(a.Rules)
	if err != nil {
		return err
	}
	return mapErr(t.q.CreateAnonymization(ctx, db.CreateAnonymizationParams{
		BranchID: bid, ProjectID: pid, SourceBranchID: sid, State: string(a.State), StatusMessage: a.StatusMessage,
		Rules: rules, RulesPending: a.RulesPending, InitOperationID: iid, OperationID: oid,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
	}), "create anonymization of branch %s", a.BranchID)
}

// GetAnonymization implements core.Tx.
func (t *Tx) GetAnonymization(ctx context.Context, branchID string) (core.Anonymization, error) {
	id, err := parseID("branch", branchID)
	if err != nil {
		return core.Anonymization{}, err
	}
	r, err := t.q.GetAnonymization(ctx, id)
	if err != nil {
		return core.Anonymization{}, mapErr(err, "anonymization of branch %s", branchID)
	}
	return toAnonymization(r)
}

// GetAnonymizationByCompute implements core.Tx.
func (t *Tx) GetAnonymizationByCompute(ctx context.Context, computeID string) (core.Anonymization, error) {
	r, err := t.q.GetAnonymizationByCompute(ctx, computeID)
	if err != nil {
		return core.Anonymization{}, mapErr(err, "anonymization of compute %s", computeID)
	}
	return toAnonymization(r)
}

// UpdateAnonymization implements core.Tx.
func (t *Tx) UpdateAnonymization(ctx context.Context, a *core.Anonymization) error {
	id, err := parseID("branch", a.BranchID)
	if err != nil {
		return err
	}
	oid, err := optID(a.OperationID)
	if err != nil {
		return err
	}
	rules, err := rulesJSON(a.Rules)
	if err != nil {
		return err
	}
	n, err := t.q.UpdateAnonymization(ctx, db.UpdateAnonymizationParams{
		State: string(a.State), StatusMessage: a.StatusMessage, FailedAt: utcPtr(a.FailedAt),
		Rules: rules, RulesPending: a.RulesPending, OperationID: oid,
		ComputeID: optString(a.ComputeID), RoleVerifier: optString(a.RoleVerifier),
		StartedAt: utcPtr(a.StartedAt), AnonymizedAt: utcPtr(a.AnonymizedAt), MaskedLsn: optLsn(a.MaskedLsn),
		UpdatedAt: a.UpdatedAt, BranchID: id,
	})
	return affected(n, err, "update anonymization of branch %s", a.BranchID)
}

func optLsn(l pgident.Lsn) *int64 {
	if !l.IsValid() {
		return nil
	}
	v := int64(l)
	return &v
}

func rulesJSON(rules []core.MaskingRule) ([]byte, error) {
	if rules == nil {
		rules = []core.MaskingRule{}
	}
	b, err := json.Marshal(rules)
	if err != nil {
		return nil, fmt.Errorf("store: masking rules: %w", err)
	}
	return b, nil
}

func toAnonymization(r db.BranchAnonymization) (core.Anonymization, error) {
	out := core.Anonymization{
		BranchID: r.BranchID.String(), ProjectID: r.ProjectID.String(), SourceBranchID: r.SourceBranchID.String(),
		State: core.AnonymizationState(r.State), StatusMessage: r.StatusMessage, FailedAt: utcPtr(r.FailedAt),
		RulesPending: r.RulesPending, InitOperationID: r.InitOperationID.String(), OperationID: idString(r.OperationID),
		ComputeID: derefString(r.ComputeID), RoleVerifier: derefString(r.RoleVerifier),
		StartedAt: utcPtr(r.StartedAt), AnonymizedAt: utcPtr(r.AnonymizedAt),
		CreatedAt: utc(r.CreatedAt), UpdatedAt: utc(r.UpdatedAt),
	}
	if r.MaskedLsn != nil {
		out.MaskedLsn = pgident.Lsn(*r.MaskedLsn)
	}
	if err := json.Unmarshal(r.Rules, &out.Rules); err != nil {
		return core.Anonymization{}, fmt.Errorf("store: masking rules of branch %s: %w", out.BranchID, err)
	}
	return out, nil
}
