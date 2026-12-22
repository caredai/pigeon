package api

import (
	"context"
	"fmt"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
)

// DataAPIAdvisors runs the Data API's advisor lints; *control.Computes
// implements it.
type DataAPIAdvisors interface {
	DataAPIAdvisors(ctx context.Context, projectID, branchID string) ([]core.AdvisorFinding, error)
}

type dataAPIServer struct{ *Handler }

func (s dataAPIServer) EnableDataAPI(ctx context.Context, req *branchv1.EnableDataAPIRequest) (*branchv1.EnableDataAPIResponse, error) {
	res, err := s.svc.EnableDataAPI(ctx, idempotency(ctx), control.EnableDataAPIInput{
		ProjectID:        req.GetProjectId(),
		BranchID:         req.GetBranchId(),
		Database:         req.GetDatabase(),
		ProviderName:     req.GetProviderName(),
		JWKSURLs:         req.GetJwksUrls(),
		JWKS:             req.GetJwks(),
		JWTAudience:      req.GetJwtAudience(),
		JWTAudiences:     req.GetJwtAudiences(),
		Schemas:          req.GetSchemas(),
		AnonRole:         req.GetAnonRole(),
		MaxRows:          req.GetMaxRows(),
		SchemaAutoReload: req.GetSchemaAutoReload(),
	})
	if err != nil {
		return nil, err
	}
	out := &branchv1.EnableDataAPIResponse{}
	out.SetDataApi(dataAPIToProto(&res))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s dataAPIServer) GetDataAPI(ctx context.Context, req *branchv1.GetDataAPIRequest) (*branchv1.GetDataAPIResponse, error) {
	res, err := s.svc.GetDataAPI(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.GetDataAPIResponse{}
	out.SetDataApi(dataAPIToProto(&res))
	return out, nil
}

func (s dataAPIServer) DisableDataAPI(ctx context.Context, req *branchv1.DisableDataAPIRequest) (*branchv1.DisableDataAPIResponse, error) {
	res, err := s.svc.DisableDataAPI(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.DisableDataAPIResponse{}
	out.SetDataApi(dataAPIToProto(&res))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s dataAPIServer) RefreshDataAPI(ctx context.Context, req *branchv1.RefreshDataAPIRequest) (*branchv1.RefreshDataAPIResponse, error) {
	res, err := s.svc.RefreshDataAPI(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.RefreshDataAPIResponse{}
	out.SetDataApi(dataAPIToProto(&res))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s dataAPIServer) GetDataAPIAdvisors(ctx context.Context, req *branchv1.GetDataAPIAdvisorsRequest) (*branchv1.GetDataAPIAdvisorsResponse, error) {
	if s.advisors == nil {
		return nil, fmt.Errorf("%w: the Data API is not configured on this server", core.ErrFailedPrecondition)
	}
	findings, err := s.advisors.DataAPIAdvisors(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.GetDataAPIAdvisorsResponse{}
	pb := make([]*branchv1.AdvisorFinding, 0, len(findings))
	for _, f := range findings {
		p := &branchv1.AdvisorFinding{}
		p.SetLint(f.Lint)
		p.SetLevel(enumValue[branchv1.AdvisorFinding_Level](branchv1.AdvisorFinding_Level_value, "LEVEL_", string(f.Level)))
		p.SetSchema(f.Schema)
		p.SetObject(f.Object)
		p.SetDetail(f.Detail)
		p.SetRemediation(f.Remediation)
		pb = append(pb, p)
	}
	out.SetFindings(pb)
	return out, nil
}

// dataAPIToProto converts a Data API; its passwords never leave the
// service.
func dataAPIToProto(r *control.DataAPIResult) *branchv1.DataAPI {
	d := &r.DataAPI
	out := &branchv1.DataAPI{}
	out.SetProjectId(d.ProjectID)
	out.SetBranchId(d.BranchID)
	out.SetDatabase(d.Database)
	out.SetEndpointId(r.EndpointID)
	out.SetUrl(r.URL)
	out.SetProviderName(d.ProviderName)
	out.SetJwksUrls(d.JWKSURLs)
	out.SetJwks(d.JWKS)
	out.SetJwtAudience(d.JWTAudience)
	out.SetJwtAudiences(d.EffectiveAudiences())
	out.SetSchemas(d.Schemas)
	out.SetAnonRole(d.AnonRole)
	out.SetMaxRows(d.MaxRows)
	out.SetSchemaAutoReload(d.SchemaAutoReload)
	out.SetStatus(enumValue[branchv1.DataAPI_Status](branchv1.DataAPI_Status_value, "STATUS_", string(d.Status)))
	out.SetError(d.Error)
	out.SetCreateTime(timestamp(d.CreatedAt))
	out.SetUpdateTime(timestamp(d.UpdatedAt))
	return out
}
