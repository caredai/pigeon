package api

import (
	"context"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
)

type anonymizationServer struct{ *Handler }

func maskingRulesFromProto(rs []*branchv1.MaskingRule) []core.MaskingRule {
	out := make([]core.MaskingRule, len(rs))
	for i, r := range rs {
		out[i] = core.MaskingRule{
			DatabaseName: r.GetDatabaseName(), SchemaName: r.GetSchemaName(), TableName: r.GetTableName(),
			ColumnName: r.GetColumnName(), Function: r.GetMaskingFunction(), Value: r.GetMaskingValue(),
		}
	}
	return out
}

func maskingRulesToProto(rs []core.MaskingRule) []*branchv1.MaskingRule {
	out := make([]*branchv1.MaskingRule, len(rs))
	for i, r := range rs {
		p := &branchv1.MaskingRule{}
		p.SetDatabaseName(r.DatabaseName)
		p.SetSchemaName(r.SchemaName)
		p.SetTableName(r.TableName)
		p.SetColumnName(r.ColumnName)
		if r.Function != "" {
			p.SetMaskingFunction(r.Function)
		} else {
			p.SetMaskingValue(r.Value)
		}
		out[i] = p
	}
	return out
}

func anonymizationToProto(a *core.Anonymization) *branchv1.AnonymizationStatus {
	out := &branchv1.AnonymizationStatus{}
	out.SetBranchId(a.BranchID)
	out.SetProjectId(a.ProjectID)
	out.SetSourceBranchId(a.SourceBranchID)
	out.SetState(enumValue[branchv1.AnonymizationStatus_State](branchv1.AnonymizationStatus_State_value, "STATE_", string(a.State)))
	if a.StatusMessage != "" {
		out.SetStatusMessage(a.StatusMessage)
	}
	if a.FailedAt != nil {
		out.SetFailedTime(timestamp(*a.FailedAt))
	}
	if a.StartedAt != nil {
		out.SetStartTime(timestamp(*a.StartedAt))
	}
	if a.AnonymizedAt != nil {
		out.SetAnonymizedTime(timestamp(*a.AnonymizedAt))
	}
	out.SetRulesPending(a.RulesPending)
	if a.MaskedLsn.IsValid() {
		out.SetMaskedLsn(a.MaskedLsn.String())
	}
	out.SetCreateTime(timestamp(a.CreatedAt))
	out.SetUpdateTime(timestamp(a.UpdatedAt))
	return out
}

func (s anonymizationServer) CreateAnonymizedBranch(ctx context.Context, req *branchv1.CreateAnonymizedBranchRequest) (*branchv1.CreateAnonymizedBranchResponse, error) {
	in := control.CreateBranchInput{
		ProjectID: req.GetProjectId(),
		Name:      req.GetName(),
		ParentID:  req.GetParentId(),
		Protected: req.GetProtected(),
		Anonymized: &control.AnonymizedBranchInput{
			Rules: maskingRulesFromProto(req.GetMaskingRules()),
			Start: req.GetStartAnonymization(),
		},
	}
	if req.HasEndpoint() {
		cs := settingsFromProto(req.GetEndpoint())
		in.Endpoint = &cs
	}
	res, err := s.svc.CreateBranch(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	a, err := s.svc.GetAnonymization(ctx, res.Branch.ProjectID, res.Branch.ID)
	if err != nil {
		return nil, err
	}
	out := &branchv1.CreateAnonymizedBranchResponse{}
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoints(endpointsToProto(res.Endpoints))
	out.SetOperations(operationsToProto(res.Operations))
	out.SetStatus(anonymizationToProto(&a))
	out.SetRolePasswords(rolePasswordsToProto(res.RolePasswords))
	return out, nil
}

func (s anonymizationServer) GetAnonymizationStatus(ctx context.Context, req *branchv1.GetAnonymizationStatusRequest) (*branchv1.GetAnonymizationStatusResponse, error) {
	a, err := s.svc.GetAnonymization(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.GetAnonymizationStatusResponse{}
	out.SetStatus(anonymizationToProto(&a))
	return out, nil
}

func (s anonymizationServer) GetMaskingRules(ctx context.Context, req *branchv1.GetMaskingRulesRequest) (*branchv1.GetMaskingRulesResponse, error) {
	a, err := s.svc.GetAnonymization(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.GetMaskingRulesResponse{}
	out.SetMaskingRules(maskingRulesToProto(a.Rules))
	out.SetRulesPending(a.RulesPending)
	return out, nil
}

func (s anonymizationServer) UpdateMaskingRules(ctx context.Context, req *branchv1.UpdateMaskingRulesRequest) (*branchv1.UpdateMaskingRulesResponse, error) {
	a, err := s.svc.UpdateMaskingRules(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId(), maskingRulesFromProto(req.GetMaskingRules()))
	if err != nil {
		return nil, err
	}
	out := &branchv1.UpdateMaskingRulesResponse{}
	out.SetMaskingRules(maskingRulesToProto(a.Rules))
	out.SetStatus(anonymizationToProto(&a))
	return out, nil
}

func (s anonymizationServer) StartAnonymization(ctx context.Context, req *branchv1.StartAnonymizationRequest) (*branchv1.StartAnonymizationResponse, error) {
	res, err := s.svc.StartAnonymization(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.StartAnonymizationResponse{}
	out.SetStatus(anonymizationToProto(&res.Anonymization))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}
