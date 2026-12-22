package api

import (
	"context"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/pgident"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

type projectServer struct{ *Handler }

func (s projectServer) CreateProject(ctx context.Context, req *projectv1.CreateProjectRequest) (*projectv1.CreateProjectResponse, error) {
	window, err := maintenanceWindowFromProto(req.GetMaintenanceWindow())
	if err != nil {
		return nil, err
	}
	owner := ""
	if p := callerPrincipal(ctx); p != "" && p != apiKeyPrincipal {
		owner = p
	}
	res, err := s.svc.CreateProject(ctx, idempotency(ctx), control.CreateProjectInput{
		Name:             req.GetName(),
		PgVersion:        int(req.GetPgVersion()),
		HistoryRetention: duration(req.GetHistoryRetentionSeconds()),
		Limits:           limitsFromProto(req.GetLimits()),
		Defaults:         defaultsFromProto(req.GetDefaults()),
		BranchName:       req.GetBranchName(),
		DatabaseName:     req.GetDatabaseName(),
		RoleName:         req.GetRoleName(),

		MaintenanceWindow: window,
		PreloadLibraries:  req.GetPreloadLibraries(),
		CronDatabaseName:  req.GetCronDatabaseName(),
		OwnerPrincipal:    owner,
	})
	if err != nil {
		return nil, err
	}
	out := &projectv1.CreateProjectResponse{}
	out.SetProject(projectToProto(&res.Project))
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoint(endpointToProto(&res.Endpoint))
	out.SetOperations(operationsToProto(res.Operations))
	out.SetRole(roleToProto(res.Project.ID, res.Branch.ID, &res.Role))
	out.SetDatabase(databaseToProto(res.Project.ID, res.Branch.ID, &res.Database))
	out.SetPassword(res.Password)
	out.SetConnectionUris(s.connectionURIs(&res))
	return out, nil
}

// connectionURIs returns the direct and pooled URIs of a new project's
// database, or none without a proxy domain.
func (s projectServer) connectionURIs(res *control.CreateProjectResult) []*projectv1.ConnectionURI {
	if s.proxyDomain == "" {
		return nil
	}
	uris := make([]*projectv1.ConnectionURI, 0, 2)
	for _, pooled := range []bool{false, true} {
		u := &projectv1.ConnectionURI{}
		u.SetUri(pgident.ConnString(res.Role.Name, res.Password, res.Endpoint.ID, s.proxyDomain, res.Database.Name, pooled))
		u.SetPooled(pooled)
		uris = append(uris, u)
	}
	return uris
}

func (s projectServer) GetProject(ctx context.Context, req *projectv1.GetProjectRequest) (*projectv1.GetProjectResponse, error) {
	p, err := s.svc.GetProject(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	out := &projectv1.GetProjectResponse{}
	out.SetProject(projectToProto(&p))
	return out, nil
}

func (s projectServer) ListProjects(ctx context.Context, req *projectv1.ListProjectsRequest) (*projectv1.ListProjectsResponse, error) {
	after, err := parsePageToken(req.GetPageToken())
	if err != nil {
		return nil, err
	}
	owner := ""
	if s.enforcePrincipalAuth {
		if p := callerPrincipal(ctx); p != "" && p != apiKeyPrincipal {
			owner = p
		}
	}
	ps, err := s.svc.ListProjects(ctx, control.ListProjectsParams{
		AfterID: after, PageSize: int(req.GetPageSize()), ShowDeleted: req.GetShowDeleted(), OwnerPrincipal: owner,
	})
	if err != nil {
		return nil, err
	}
	out := &projectv1.ListProjectsResponse{}
	list := make([]*projectv1.Project, len(ps))
	for i := range ps {
		list[i] = projectToProto(&ps[i])
	}
	out.SetProjects(list)
	if len(ps) > 0 {
		if tok := nextPageToken(len(ps), int(req.GetPageSize()), ps[len(ps)-1].ID); tok != "" {
			out.SetNextPageToken(tok)
		}
	}
	return out, nil
}

func (s projectServer) UpdateProject(ctx context.Context, req *projectv1.UpdateProjectRequest) (*projectv1.UpdateProjectResponse, error) {
	in := control.UpdateProjectInput{ProjectID: req.GetProjectId()}
	if req.HasName() {
		v := req.GetName()
		in.Name = &v
	}
	if req.HasHistoryRetentionSeconds() {
		v := duration(req.GetHistoryRetentionSeconds())
		in.HistoryRetention = &v
	}
	if req.HasDefaults() {
		v := defaultsFromProto(req.GetDefaults())
		in.Defaults = &v
	}
	if req.HasLimits() {
		v := limitsFromProto(req.GetLimits())
		in.Limits = &v
	}
	in.EnableLogicalReplication = req.GetEnableLogicalReplication()
	if req.HasProtectedChildPasswords() {
		v := req.GetProtectedChildPasswords()
		in.ProtectedChildPasswords = &v
	}
	if req.HasMaintenanceWindow() {
		w, err := maintenanceWindowFromProto(req.GetMaintenanceWindow())
		if err != nil {
			return nil, err
		}
		in.MaintenanceWindow = w
	}
	if req.GetSetPreloadLibraries() {
		in.SetPreloadLibraries = true
		in.PreloadLibraries = req.GetPreloadLibraries()
	}
	if req.HasCronDatabaseName() {
		v := req.GetCronDatabaseName()
		in.CronDatabaseName = &v
	}
	res, err := s.svc.UpdateProject(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	out := &projectv1.UpdateProjectResponse{}
	out.SetProject(projectToProto(&res.Project))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s projectServer) DeleteProject(ctx context.Context, req *projectv1.DeleteProjectRequest) (*projectv1.DeleteProjectResponse, error) {
	res, err := s.svc.DeleteProject(ctx, idempotency(ctx), req.GetProjectId())
	if err != nil {
		return nil, err
	}
	out := &projectv1.DeleteProjectResponse{}
	out.SetProject(projectToProto(&res.Project))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s projectServer) RecoverProject(ctx context.Context, req *projectv1.RecoverProjectRequest) (*projectv1.RecoverProjectResponse, error) {
	res, err := s.svc.RecoverProject(ctx, idempotency(ctx), req.GetProjectId())
	if err != nil {
		return nil, err
	}
	out := &projectv1.RecoverProjectResponse{}
	out.SetProject(projectToProto(&res.Project))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}
