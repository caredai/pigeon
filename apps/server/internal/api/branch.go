package api

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
)

type branchServer struct{ *Handler }

func (s branchServer) CreateBranch(ctx context.Context, req *branchv1.CreateBranchRequest) (*branchv1.CreateBranchResponse, error) {
	in := control.CreateBranchInput{
		ProjectID:  req.GetProjectId(),
		Name:       req.GetName(),
		ParentID:   req.GetParentId(),
		Protected:  req.GetProtected(),
		ExpiresIn:  req.GetExpiresIn().AsDuration(),
		SchemaOnly: req.GetInitSource() == branchv1.InitSource_INIT_SOURCE_SCHEMA_ONLY,
	}
	if req.HasParentLsn() {
		lsn, err := pgident.ParseLsn(req.GetParentLsn())
		if err != nil {
			return nil, fmt.Errorf("%w: parent_lsn: %w", core.ErrInvalidArgument, err)
		}
		in.ParentLsn = lsn
	}
	if req.HasEndpoint() {
		cs := settingsFromProto(req.GetEndpoint())
		in.Endpoint = &cs
	}
	res, err := s.svc.CreateBranch(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	out := &branchv1.CreateBranchResponse{}
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoints(endpointsToProto(res.Endpoints))
	out.SetOperations(operationsToProto(res.Operations))
	out.SetRolePasswords(rolePasswordsToProto(res.RolePasswords))
	return out, nil
}

func rolePasswordsToProto(m map[string]string) []*branchv1.RolePassword {
	names := slices.Sorted(maps.Keys(m))
	pws := make([]*branchv1.RolePassword, 0, len(names))
	for _, n := range names {
		pw := &branchv1.RolePassword{}
		pw.SetRoleName(n)
		pw.SetPassword(m[n])
		pws = append(pws, pw)
	}
	return pws
}

func (s branchServer) GetBranch(ctx context.Context, req *branchv1.GetBranchRequest) (*branchv1.GetBranchResponse, error) {
	res, err := s.svc.GetBranch(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.GetBranchResponse{}
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoints(endpointsToProto(res.Endpoints))
	return out, nil
}

func (s branchServer) ListBranches(ctx context.Context, req *branchv1.ListBranchesRequest) (*branchv1.ListBranchesResponse, error) {
	bs, err := s.svc.ListBranches(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.ListBranchesResponse{}
	out.SetBranches(branchesToProto(bs))
	return out, nil
}

func (s branchServer) UpdateBranch(ctx context.Context, req *branchv1.UpdateBranchRequest) (*branchv1.UpdateBranchResponse, error) {
	in := control.UpdateBranchInput{ProjectID: req.GetProjectId(), BranchID: req.GetBranchId()}
	if req.HasName() {
		v := req.GetName()
		in.Name = &v
	}
	if req.HasProtected() {
		v := req.GetProtected()
		in.Protected = &v
	}
	if req.HasExpiresIn() {
		v := req.GetExpiresIn().AsDuration()
		in.ExpiresIn = &v
	}
	res, err := s.svc.UpdateBranch(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	out := &branchv1.UpdateBranchResponse{}
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoints(endpointsToProto(res.Endpoints))
	return out, nil
}

func (s branchServer) DeleteBranch(ctx context.Context, req *branchv1.DeleteBranchRequest) (*branchv1.DeleteBranchResponse, error) {
	res, err := s.svc.DeleteBranch(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &branchv1.DeleteBranchResponse{}
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoints(endpointsToProto(res.Endpoints))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s branchServer) RestoreBranch(ctx context.Context, req *branchv1.RestoreBranchRequest) (*branchv1.RestoreBranchResponse, error) {
	in := control.RestoreBranchInput{
		ProjectID:         req.GetProjectId(),
		BranchID:          req.GetBranchId(),
		SourceBranchID:    req.GetSourceBranchId(),
		PreserveUnderName: req.GetPreserveUnderName(),
	}
	if req.HasSourceLsn() {
		lsn, err := pgident.ParseLsn(req.GetSourceLsn())
		if err != nil {
			return nil, fmt.Errorf("%w: source_lsn: %w", core.ErrInvalidArgument, err)
		}
		in.SourceLsn = lsn
	}
	if req.HasSourceTimestamp() {
		ts := req.GetSourceTimestamp()
		if err := ts.CheckValid(); err != nil {
			return nil, fmt.Errorf("%w: source_timestamp: %w", core.ErrInvalidArgument, err)
		}
		in.SourceTimestamp = ts.AsTime()
	}
	res, err := s.svc.RestoreBranch(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	out := &branchv1.RestoreBranchResponse{}
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoints(endpointsToProto(res.Endpoints))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s branchServer) ResetBranch(ctx context.Context, req *branchv1.ResetBranchRequest) (*branchv1.ResetBranchResponse, error) {
	res, err := s.svc.ResetBranch(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId(), req.GetPreserveUnderName())
	if err != nil {
		return nil, err
	}
	out := &branchv1.ResetBranchResponse{}
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoints(endpointsToProto(res.Endpoints))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}
