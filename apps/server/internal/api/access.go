package api

import (
	"context"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	accessv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1"
)

type accessServer struct{ *Handler }

func roleToProto(projectID, branchID string, r *core.Role) *accessv1.Role {
	out := &accessv1.Role{}
	out.SetProjectId(projectID)
	out.SetBranchId(branchID)
	out.SetName(r.Name)
	out.SetCreateTime(timestamp(r.CreatedAt))
	out.SetUpdateTime(timestamp(r.UpdatedAt))
	return out
}

func databaseToProto(projectID, branchID string, d *core.Database) *accessv1.Database {
	out := &accessv1.Database{}
	out.SetProjectId(projectID)
	out.SetBranchId(branchID)
	out.SetName(d.Name)
	out.SetOwnerName(d.Owner)
	out.SetCreateTime(timestamp(d.CreatedAt))
	return out
}

func rulesToProto(rules []core.IPAllowRule) []*accessv1.IPAllowRule {
	out := make([]*accessv1.IPAllowRule, 0, len(rules))
	for _, r := range rules {
		p := &accessv1.IPAllowRule{}
		p.SetPattern(r.Pattern)
		p.SetProtectedBranchesOnly(r.ProtectedBranchesOnly)
		out = append(out, p)
	}
	return out
}

func (s accessServer) CreateRole(ctx context.Context, req *accessv1.CreateRoleRequest) (*accessv1.CreateRoleResponse, error) {
	res, err := s.svc.CreateRole(ctx, idempotency(ctx), control.CreateRoleInput{
		ProjectID: req.GetProjectId(), BranchID: req.GetBranchId(), Name: req.GetName(),
	})
	if err != nil {
		return nil, err
	}
	out := &accessv1.CreateRoleResponse{}
	out.SetRole(roleToProto(req.GetProjectId(), req.GetBranchId(), &res.Role))
	out.SetPassword(res.Password)
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s accessServer) ListRoles(ctx context.Context, req *accessv1.ListRolesRequest) (*accessv1.ListRolesResponse, error) {
	roles, err := s.svc.ListRoles(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	pb := make([]*accessv1.Role, 0, len(roles))
	for i := range roles {
		pb = append(pb, roleToProto(req.GetProjectId(), req.GetBranchId(), &roles[i]))
	}
	out := &accessv1.ListRolesResponse{}
	out.SetRoles(pb)
	return out, nil
}

func (s accessServer) DeleteRole(ctx context.Context, req *accessv1.DeleteRoleRequest) (*accessv1.DeleteRoleResponse, error) {
	res, err := s.svc.DeleteRole(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId(), req.GetRoleName())
	if err != nil {
		return nil, err
	}
	out := &accessv1.DeleteRoleResponse{}
	out.SetRole(roleToProto(req.GetProjectId(), req.GetBranchId(), &res.Role))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s accessServer) ResetRolePassword(ctx context.Context, req *accessv1.ResetRolePasswordRequest) (*accessv1.ResetRolePasswordResponse, error) {
	res, err := s.svc.ResetRolePassword(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId(), req.GetRoleName())
	if err != nil {
		return nil, err
	}
	out := &accessv1.ResetRolePasswordResponse{}
	out.SetRole(roleToProto(req.GetProjectId(), req.GetBranchId(), &res.Role))
	out.SetPassword(res.Password)
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s accessServer) CreateDatabase(ctx context.Context, req *accessv1.CreateDatabaseRequest) (*accessv1.CreateDatabaseResponse, error) {
	res, err := s.svc.CreateDatabase(ctx, idempotency(ctx), control.CreateDatabaseInput{
		ProjectID: req.GetProjectId(), BranchID: req.GetBranchId(), Name: req.GetName(), Owner: req.GetOwnerName(),
	})
	if err != nil {
		return nil, err
	}
	out := &accessv1.CreateDatabaseResponse{}
	out.SetDatabase(databaseToProto(req.GetProjectId(), req.GetBranchId(), &res.Database))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s accessServer) ListDatabases(ctx context.Context, req *accessv1.ListDatabasesRequest) (*accessv1.ListDatabasesResponse, error) {
	dbs, err := s.svc.ListDatabases(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	pb := make([]*accessv1.Database, 0, len(dbs))
	for i := range dbs {
		pb = append(pb, databaseToProto(req.GetProjectId(), req.GetBranchId(), &dbs[i]))
	}
	out := &accessv1.ListDatabasesResponse{}
	out.SetDatabases(pb)
	return out, nil
}

func (s accessServer) DeleteDatabase(ctx context.Context, req *accessv1.DeleteDatabaseRequest) (*accessv1.DeleteDatabaseResponse, error) {
	res, err := s.svc.DeleteDatabase(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId(), req.GetDatabaseName())
	if err != nil {
		return nil, err
	}
	out := &accessv1.DeleteDatabaseResponse{}
	out.SetDatabase(databaseToProto(req.GetProjectId(), req.GetBranchId(), &res.Database))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s accessServer) GetIPAllowlist(ctx context.Context, req *accessv1.GetIPAllowlistRequest) (*accessv1.GetIPAllowlistResponse, error) {
	rules, err := s.svc.GetIPAllowlist(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	out := &accessv1.GetIPAllowlistResponse{}
	out.SetRules(rulesToProto(rules))
	return out, nil
}

func (s accessServer) SetIPAllowlist(ctx context.Context, req *accessv1.SetIPAllowlistRequest) (*accessv1.SetIPAllowlistResponse, error) {
	in := make([]core.IPAllowRule, 0, len(req.GetRules()))
	for _, r := range req.GetRules() {
		in = append(in, core.IPAllowRule{Pattern: r.GetPattern(), ProtectedBranchesOnly: r.GetProtectedBranchesOnly()})
	}
	rules, err := s.svc.SetIPAllowlist(ctx, idempotency(ctx), req.GetProjectId(), in)
	if err != nil {
		return nil, err
	}
	out := &accessv1.SetIPAllowlistResponse{}
	out.SetRules(rulesToProto(rules))
	return out, nil
}
