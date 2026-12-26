package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1/accessv1connect"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1/branchv1connect"
	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1/endpointv1connect"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1/operationv1connect"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1/projectv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/snapshot/v1/snapshotv1connect"
)

const testToken = "test-api-token"

type clients struct {
	store     *controltest.Store
	cc        *connect.Client
	projects  projectv1connect.ProjectServiceClient
	branches  branchv1connect.BranchServiceClient
	endpoints endpointv1connect.EndpointServiceClient
	ops       operationv1connect.OperationServiceClient
	access    accessv1connect.AccessServiceClient
	snapshots snapshotv1connect.SnapshotServiceClient
	url       string
	hc        *http.Client
}

// bearer adds an Authorization header to every request.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.next.RoundTrip(r)
}

func newClients(t *testing.T, token string, opts ...connecthttp.Option) *clients {
	t.Helper()
	return newClientsWith(t, token, nil, opts...)
}

// newClientsWith lets mod change the service's and the API's
// configuration.
func newClientsWith(t *testing.T, token string, mod func(*control.Config, *Config), opts ...connecthttp.Option) *clients {
	t.Helper()
	st := controltest.NewStore()
	n := 0
	scfg := control.Config{RegionID: "local", RoleSecret: func() (string, string, error) {
		n++
		return fmt.Sprintf("pw-%d", n), fmt.Sprintf("SCRAM-SHA-256$4096:c2FsdA==$%d:x", n), nil
	}}
	acfg := Config{Token: testToken, ProxyDomain: "db.example.test", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if mod != nil {
		mod(&scfg, &acfg)
	}
	acfg.Service = control.New(st, &controltest.Jobs{}, scfg)
	h, err := New(acfg)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Register(mux)
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Protocols = new(http.Protocols)
	// With HTTP/1 enabled too, the transport would use it for http://
	// URLs; gRPC needs HTTP/2.
	tr.Protocols.SetUnencryptedHTTP2(true)
	hc := &http.Client{Transport: bearer{token, tr}}
	cc := connect.NewClient(connecthttp.NewTransport(hc, srv.URL, opts...))
	return &clients{
		store:     st,
		cc:        cc,
		projects:  projectv1connect.NewProjectServiceClient(cc),
		branches:  branchv1connect.NewBranchServiceClient(cc),
		endpoints: endpointv1connect.NewEndpointServiceClient(cc),
		ops:       operationv1connect.NewOperationServiceClient(cc),
		access:    accessv1connect.NewAccessServiceClient(cc),
		snapshots: snapshotv1connect.NewSnapshotServiceClient(cc),
		url:       srv.URL,
		hc:        hc,
	}
}

func wantCode(t *testing.T, what string, err error, code connect.Code) {
	t.Helper()
	if got := connect.CodeOf(err); err == nil || got != code {
		t.Errorf("%s: got %v (%v), want %v", what, got, err, code)
	}
}

func withKey(key string) context.Context {
	ctx, ci := connect.NewClientContext(context.Background())
	ci.RequestHeader().Set(IdempotencyKeyHeader, key)
	return ctx
}

func testLimits() *projectv1.ProjectLimits {
	l := &projectv1.ProjectLimits{}
	l.SetMinCu(0.25)
	l.SetMaxCu(4)
	l.SetAllowDisableSuspend(true)
	l.SetMaxBranches(10)
	l.SetMaxReadReplicasPerBranch(2)
	l.SetHistoryRetentionMaxSeconds(7 * 86400)
	return l
}

func createProjectRequest(name string) *projectv1.CreateProjectRequest {
	req := &projectv1.CreateProjectRequest{}
	req.SetName(name)
	req.SetHistoryRetentionSeconds(86400)
	req.SetLimits(testLimits())
	return req
}

func bounds(minCU, maxCU float64) *endpointv1.ComputeBounds {
	b := &endpointv1.ComputeBounds{}
	b.SetMinCu(minCU)
	b.SetMaxCu(maxCU)
	return b
}

func TestAuthentication(t *testing.T) {
	ctx := context.Background()
	req := &projectv1.ListProjectsRequest{}
	for _, token := range []string{"", "wrong", testToken + "x"} {
		c := newClients(t, token)
		_, err := c.projects.ListProjects(ctx, req)
		wantCode(t, "token "+token, err, connect.CodeUnauthenticated)
	}
	c := newClients(t, testToken)
	if _, err := c.projects.ListProjects(ctx, req); err != nil {
		t.Fatal(err)
	}
	// The same over gRPC (h2c).
	g := newClients(t, testToken, connecthttp.WithGRPC())
	if _, err := g.projects.ListProjects(ctx, req); err != nil {
		t.Fatalf("grpc: %v", err)
	}
	// And over gRPC-Web, through the same server.
	w := newClients(t, testToken, connecthttp.WithGRPCWeb())
	if _, err := w.projects.ListProjects(ctx, req); err != nil {
		t.Fatalf("grpc-web: %v", err)
	}
	_, err := newClients(t, "", connecthttp.WithGRPC()).projects.ListProjects(ctx, req)
	wantCode(t, "grpc without token", err, connect.CodeUnauthenticated)
}

func TestValidation(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()

	_, err := c.projects.CreateProject(ctx, &projectv1.CreateProjectRequest{})
	wantCode(t, "empty create", err, connect.CodeInvalidArgument)
	bad := createProjectRequest("demo")
	bad.SetPgVersion(16)
	_, err = c.projects.CreateProject(ctx, bad)
	wantCode(t, "pg 16", err, connect.CodeInvalidArgument)

	for name, mod := range map[string]func(*projectv1.ProjectLimits){
		"limits min_cu > max_cu":    func(l *projectv1.ProjectLimits) { l.SetMinCu(8); l.SetMaxCu(4) },
		"limits odd CU":             func(l *projectv1.ProjectLimits) { l.SetMaxCu(1.5) },
		"limits suspend below 60 s": func(l *projectv1.ProjectLimits) { l.SetSuspendTimeoutMinSeconds(30) },
		"limits suspend min > max": func(l *projectv1.ProjectLimits) {
			l.SetSuspendTimeoutMinSeconds(600)
			l.SetSuspendTimeoutMaxSeconds(300)
		},
		"limits unarchived > branches":   func(l *projectv1.ProjectLimits) { l.SetMaxBranches(2); l.SetMaxUnarchivedBranches(3) },
		"limits history above 30 days":   func(l *projectv1.ProjectLimits) { l.SetHistoryRetentionMaxSeconds(2592001) },
		"limits schema-only above quota": func(l *projectv1.ProjectLimits) { l.SetStorageQuotaBytes(1); l.SetMaxSchemaOnlyBranchBytes(2) },
		"limits roles above 500":         func(l *projectv1.ProjectLimits) { l.SetMaxRolesPerBranch(501) },
		"limits no size fits":            func(l *projectv1.ProjectLimits) { l.SetMinCu(20); l.SetMaxCu(0) },
	} {
		req := createProjectRequest("demo")
		lim := testLimits()
		mod(lim)
		req.SetLimits(lim)
		_, err = c.projects.CreateProject(ctx, req)
		wantCode(t, name, err, connect.CodeInvalidArgument)
	}

	get := &projectv1.GetProjectRequest{}
	get.SetProjectId("not-a-uuid")
	_, err = c.projects.GetProject(ctx, get)
	wantCode(t, "bad project id", err, connect.CodeInvalidArgument)

	ep := &endpointv1.CreateEndpointRequest{}
	ep.SetProjectId("0193f0a0-0000-7000-8000-000000000000")
	ep.SetBranchId("0193f0a0-0000-7000-8000-000000000001")
	settings := &endpointv1.ComputeSettings{}
	settings.SetBounds(bounds(2, 1))
	ep.SetSettings(settings)
	_, err = c.endpoints.CreateEndpoint(ctx, ep)
	wantCode(t, "min > max", err, connect.CodeInvalidArgument)

	list := &operationv1.ListOperationsRequest{}
	list.SetProjectId("0193f0a0-0000-7000-8000-000000000000")
	list.SetPageToken("!!")
	_, err = c.ops.ListOperations(ctx, list)
	wantCode(t, "bad page token", err, connect.CodeInvalidArgument)
}

func TestProjectLifecycle(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()

	res, err := c.projects.CreateProject(withKey("create-1"), createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	p := res.GetProject()
	if p.GetName() != "demo" || p.GetRegionId() != "local" || p.GetPgVersion() != core.PgVersionGA ||
		p.GetHistoryRetentionSeconds() != 86400 || p.GetLimits().GetMaxCu() != 4 || p.GetDefaults().GetMaxCu() != 2 {
		t.Errorf("project: %v", p)
	}
	if b := res.GetBranch(); b.GetName() != "main" || !b.GetDefault() || b.GetKind() != branchv1.Kind_KIND_STANDARD || b.HasParentId() {
		t.Errorf("branch: %v", b)
	}
	if e := res.GetEndpoint(); e.GetType() != endpointv1.Type_TYPE_READ_WRITE || e.GetState() != endpointv1.ComputeState_COMPUTE_STATE_INIT {
		t.Errorf("endpoint: %v", e)
	}
	var actions []operationv1.Action
	for _, op := range res.GetOperations() {
		actions = append(actions, op.GetAction())
		if op.GetStatus() != operationv1.Status_STATUS_SCHEDULING || op.GetProjectId() != p.GetId() {
			t.Errorf("operation: %v", op)
		}
	}
	if len(actions) != 2 || actions[0] != operationv1.Action_ACTION_CREATE_TIMELINE || actions[1] != operationv1.Action_ACTION_START_COMPUTE {
		t.Errorf("actions: %v", actions)
	}
	// The default database, its owner, and the password, once.
	b, ep := res.GetBranch().GetId(), res.GetEndpoint().GetId()
	if r := res.GetRole(); r.GetName() != "neondb_owner" || r.GetProjectId() != p.GetId() || r.GetBranchId() != b {
		t.Errorf("role: %v", r)
	}
	if d := res.GetDatabase(); d.GetName() != "neondb" || d.GetOwnerName() != "neondb_owner" || d.GetBranchId() != b {
		t.Errorf("database: %v", d)
	}
	if res.GetPassword() != "pw-1" {
		t.Errorf("password: %q", res.GetPassword())
	}
	uris := res.GetConnectionUris()
	if len(uris) != 2 || uris[0].GetPooled() || !uris[1].GetPooled() ||
		uris[0].GetUri() != "postgresql://neondb_owner:pw-1@"+ep+".db.example.test/neondb?sslmode=require" ||
		uris[1].GetUri() != "postgresql://neondb_owner:pw-1@"+ep+"-pooler.db.example.test/neondb?sslmode=require" {
		t.Errorf("connection URIs: %v", uris)
	}

	// The same key and request replays, without the password; another
	// request with it fails.
	again, err := c.projects.CreateProject(withKey("create-1"), createProjectRequest("demo"))
	if err != nil || again.GetProject().GetId() != p.GetId() || again.GetPassword() != "" ||
		again.GetConnectionUris()[0].GetUri() != "postgresql://neondb_owner@"+ep+".db.example.test/neondb?sslmode=require" {
		t.Errorf("replay: %v %v", again, err)
	}
	_, err = c.projects.CreateProject(withKey("create-1"), createProjectRequest("other"))
	wantCode(t, "key reuse", err, connect.CodeInvalidArgument)

	// Deleting while Operations run conflicts.
	del := &projectv1.DeleteProjectRequest{}
	del.SetProjectId(p.GetId())
	_, err = c.projects.DeleteProject(ctx, del)
	wantCode(t, "delete while running", err, connect.CodeAborted)
	c.store.FinishOperations()

	// Limits above what the platform allows for defaults.
	up := &projectv1.UpdateProjectRequest{}
	up.SetProjectId(p.GetId())
	up.SetHistoryRetentionSeconds(30 * 86400)
	_, err = c.projects.UpdateProject(ctx, up)
	wantCode(t, "retention above limit", err, connect.CodeFailedPrecondition)
	up.ClearHistoryRetentionSeconds()
	up.SetName("renamed")
	lim := testLimits()
	lim.SetSuspended(true)
	up.SetLimits(lim)
	upd, err := c.projects.UpdateProject(ctx, up)
	if err != nil {
		t.Fatal(err)
	}
	if upd.GetProject().GetName() != "renamed" || !upd.GetProject().GetLimits().GetSuspended() ||
		len(upd.GetOperations()) != 1 || upd.GetOperations()[0].GetAction() != operationv1.Action_ACTION_SUSPEND_PROJECT {
		t.Errorf("update: %v", upd)
	}
	c.store.FinishOperations()

	gr := &projectv1.GetProjectRequest{}
	gr.SetProjectId(p.GetId())
	got, err := c.projects.GetProject(ctx, gr)
	if err != nil || got.GetProject().GetName() != "renamed" {
		t.Errorf("get: %v %v", got, err)
	}
	// Logical replication, on a suspended project: no restarts.
	logical := &projectv1.UpdateProjectRequest{}
	logical.SetProjectId(p.GetId())
	logical.SetEnableLogicalReplication(true)
	if upd, err := c.projects.UpdateProject(ctx, logical); err != nil || !upd.GetProject().GetLogicalReplication() || len(upd.GetOperations()) != 0 {
		t.Errorf("logical replication: %v %v", upd, err)
	}
	gr.SetProjectId("0193f0a0-0000-7000-8000-000000000000")
	_, err = c.projects.GetProject(ctx, gr)
	wantCode(t, "unknown project", err, connect.CodeNotFound)

	if _, err := c.projects.DeleteProject(ctx, del); err != nil {
		t.Fatal(err)
	}
	lr := &projectv1.ListProjectsRequest{}
	list, err := c.projects.ListProjects(ctx, lr)
	if err != nil || len(list.GetProjects()) != 0 {
		t.Errorf("list live: %v %v", list, err)
	}
	lr.SetShowDeleted(true)
	list, err = c.projects.ListProjects(ctx, lr)
	if err != nil || len(list.GetProjects()) != 1 || !list.GetProjects()[0].HasDeleteTime() {
		t.Errorf("list deleted: %v %v", list, err)
	}

	// Recovery waits for suspend_project, then brings the project back.
	rr := &projectv1.RecoverProjectRequest{}
	rr.SetProjectId(p.GetId())
	_, err = c.projects.RecoverProject(ctx, rr)
	wantCode(t, "recover while suspending", err, connect.CodeAborted)
	c.store.FinishOperations()
	rec, err := c.projects.RecoverProject(ctx, rr)
	if err != nil || rec.GetProject().HasDeleteTime() || len(rec.GetOperations()) != 0 {
		t.Fatalf("recover: %v %v", rec, err)
	}
	gr.SetProjectId(p.GetId())
	if _, err := c.projects.GetProject(ctx, gr); err != nil {
		t.Errorf("get recovered: %v", err)
	}
	if _, err := c.projects.RecoverProject(ctx, rr); err != nil {
		t.Errorf("recover live project: %v", err)
	}
	rr.SetProjectId("0193f0a0-0000-7000-8000-000000000000")
	_, err = c.projects.RecoverProject(ctx, rr)
	wantCode(t, "recover unknown project", err, connect.CodeNotFound)
}

func maintenanceWindow(start, end string, days ...int32) *projectv1.MaintenanceWindow {
	w := &projectv1.MaintenanceWindow{}
	w.SetWeekdays(days)
	w.SetStartTime(start)
	w.SetEndTime(end)
	return w
}

func TestMaintenanceWindow(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()

	// protovalidate rejects malformed windows; the service, too short ones.
	for name, w := range map[string]*projectv1.MaintenanceWindow{
		"no weekdays":   maintenanceWindow("03:00", "04:00"),
		"weekday 8":     maintenanceWindow("03:00", "04:00", 8),
		"repeated day":  maintenanceWindow("03:00", "04:00", 1, 1),
		"bad time":      maintenanceWindow("3:00", "04:00", 1),
		"under an hour": maintenanceWindow("03:00", "03:30", 1),
		"past midnight": maintenanceWindow("23:30", "00:30", 1),
	} {
		req := createProjectRequest("demo")
		req.SetMaintenanceWindow(w)
		_, err := c.projects.CreateProject(ctx, req)
		wantCode(t, name, err, connect.CodeInvalidArgument)
	}

	req := createProjectRequest("demo")
	req.SetMaintenanceWindow(maintenanceWindow("22:00", "23:30", 7, 6))
	res, err := c.projects.CreateProject(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	w := res.GetProject().GetMaintenanceWindow()
	if got := w.GetWeekdays(); len(got) != 2 || got[0] != 6 || got[1] != 7 || w.GetStartTime() != "22:00" || w.GetEndTime() != "23:30" {
		t.Errorf("window: %v", w)
	}
	if res.GetProject().HasMaintenanceScheduledFor() {
		t.Errorf("scheduled: %v", res.GetProject())
	}
	if e := res.GetEndpoint(); e.GetImageVersion() != "" || e.HasLastStartTime() {
		t.Errorf("endpoint before its first start: %v", e)
	}
	c.store.FinishOperations()

	// Maintenance was scheduled; a new window clears it.
	pid := res.GetProject().GetId()
	at := time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC)
	if err := c.store.InTx(ctx, func(tx core.Tx) error { return tx.SetMaintenanceScheduledFor(ctx, pid, &at) }); err != nil {
		t.Fatal(err)
	}
	gr := &projectv1.GetProjectRequest{}
	gr.SetProjectId(pid)
	got, err := c.projects.GetProject(ctx, gr)
	if err != nil || !got.GetProject().GetMaintenanceScheduledFor().AsTime().Equal(at) {
		t.Fatalf("scheduled for: %v %v", got, err)
	}
	up := &projectv1.UpdateProjectRequest{}
	up.SetProjectId(pid)
	up.SetMaintenanceWindow(maintenanceWindow("01:00", "02:00", 1, 2, 3, 4, 5))
	upd, err := c.projects.UpdateProject(ctx, up)
	if err != nil || len(upd.GetProject().GetMaintenanceWindow().GetWeekdays()) != 5 || upd.GetProject().HasMaintenanceScheduledFor() {
		t.Errorf("update: %v %v", upd, err)
	}
	// Other updates leave the window alone.
	up = &projectv1.UpdateProjectRequest{}
	up.SetProjectId(pid)
	up.SetName("renamed")
	if upd, err := c.projects.UpdateProject(ctx, up); err != nil || upd.GetProject().GetMaintenanceWindow().GetStartTime() != "01:00" {
		t.Errorf("rename: %v %v", upd, err)
	}
	up.SetMaintenanceWindow(maintenanceWindow("01:00", "01:59", 1))
	_, err = c.projects.UpdateProject(ctx, up)
	wantCode(t, "short window", err, connect.CodeInvalidArgument)
}

func TestEndpointImageVersion(t *testing.T) {
	started := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	e := endpointToProto(&core.Endpoint{ID: "ep-x", ImageVersion: "compute:v2", LastStartedAt: started})
	if e.GetImageVersion() != "compute:v2" || !e.GetLastStartTime().AsTime().Equal(started) {
		t.Errorf("endpoint: %v", e)
	}
}

func TestBranchesEndpointsAndOperations(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()
	res, err := c.projects.CreateProject(ctx, createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	c.store.FinishOperations()
	pid, mainID := res.GetProject().GetId(), res.GetBranch().GetId()

	cb := &branchv1.CreateBranchRequest{}
	cb.SetProjectId(pid)
	cb.SetName("dev")
	cb.SetParentLsn("0/169AD58")
	cb.SetExpiresIn(durationpb.New(time.Hour))
	cs := &endpointv1.ComputeSettings{}
	cs.SetBounds(bounds(0.5, 1))
	cb.SetEndpoint(cs)
	br, err := c.branches.CreateBranch(ctx, cb)
	if err != nil {
		t.Fatal(err)
	}
	dev := br.GetBranch()
	if dev.GetParentId() != mainID || !dev.HasExpireTime() || len(br.GetEndpoints()) != 1 ||
		br.GetEndpoints()[0].GetBounds().GetMaxCu() != 1 || len(br.GetOperations()) != 2 {
		t.Errorf("create branch: %v", br)
	}
	c.store.FinishOperations()

	// A second read_write endpoint on the branch already exists.
	ce := &endpointv1.CreateEndpointRequest{}
	ce.SetProjectId(pid)
	ce.SetBranchId(dev.GetId())
	_, err = c.endpoints.CreateEndpoint(ctx, ce)
	wantCode(t, "second read_write", err, connect.CodeAlreadyExists)
	// Above the project's max CU.
	ce.SetType(endpointv1.Type_TYPE_READ_ONLY)
	big := &endpointv1.ComputeSettings{}
	big.SetBounds(bounds(1, 8))
	ce.SetSettings(big)
	_, err = c.endpoints.CreateEndpoint(ctx, ce)
	wantCode(t, "above max_cu", err, connect.CodeFailedPrecondition)
	ce.ClearSettings()
	ro, err := c.endpoints.CreateEndpoint(ctx, ce)
	if err != nil {
		t.Fatal(err)
	}
	if ro.GetEndpoint().GetType() != endpointv1.Type_TYPE_READ_ONLY {
		t.Errorf("replica: %v", ro.GetEndpoint())
	}
	c.store.FinishOperations()

	ue := &endpointv1.UpdateEndpointRequest{}
	ue.SetProjectId(pid)
	ue.SetEndpointId(ro.GetEndpoint().GetId())
	ue.SetSuspendTimeoutSeconds(-1)
	upd, err := c.endpoints.UpdateEndpoint(ctx, ue)
	if err != nil || upd.GetEndpoint().GetSuspendTimeoutSeconds() != -1 {
		t.Fatalf("update endpoint: %v %v", upd, err)
	}
	c.store.FinishOperations()

	le := &endpointv1.ListEndpointsRequest{}
	le.SetProjectId(pid)
	le.SetBranchId(dev.GetId())
	eps, err := c.endpoints.ListEndpoints(ctx, le)
	if err != nil || len(eps.GetEndpoints()) != 2 {
		t.Errorf("list endpoints: %v %v", eps, err)
	}
	re := &endpointv1.RestartEndpointRequest{}
	re.SetProjectId(pid)
	re.SetEndpointId(ro.GetEndpoint().GetId())
	rst, err := c.endpoints.RestartEndpoint(ctx, re)
	if err != nil || len(rst.GetOperations()) != 1 ||
		rst.GetOperations()[0].GetAction() != operationv1.Action_ACTION_RESTART_COMPUTE {
		t.Fatalf("restart endpoint: %v %v", rst, err)
	}
	_, err = c.endpoints.RestartEndpoint(ctx, re)
	wantCode(t, "restart while restarting", err, connect.CodeAborted)
	c.store.FinishOperations()

	ge := &endpointv1.GetEndpointRequest{}
	ge.SetProjectId(pid)
	ge.SetEndpointId("ep-missing")
	_, err = c.endpoints.GetEndpoint(ctx, ge)
	wantCode(t, "unknown endpoint", err, connect.CodeNotFound)

	ub := &branchv1.UpdateBranchRequest{}
	ub.SetProjectId(pid)
	ub.SetBranchId(dev.GetId())
	ub.SetName("dev2")
	ub.SetExpiresIn(durationpb.New(0))
	ubr, err := c.branches.UpdateBranch(ctx, ub)
	if err != nil || ubr.GetBranch().GetName() != "dev2" || ubr.GetBranch().HasExpireTime() {
		t.Fatalf("update branch: %v %v", ubr, err)
	}

	lb := &branchv1.ListBranchesRequest{}
	lb.SetProjectId(pid)
	bl, err := c.branches.ListBranches(ctx, lb)
	if err != nil || len(bl.GetBranches()) != 2 {
		t.Errorf("list branches: %v %v", bl, err)
	}

	// Reset from Parent: restore_branch, a restart per endpoint, and the
	// old timeline's deletion.
	rb := &branchv1.ResetBranchRequest{}
	rb.SetProjectId(pid)
	rb.SetBranchId(dev.GetId())
	rst2, err := c.branches.ResetBranch(ctx, rb)
	if err != nil || len(rst2.GetOperations()) != 4 || len(rst2.GetEndpoints()) != 2 ||
		rst2.GetOperations()[0].GetAction() != operationv1.Action_ACTION_RESTORE_BRANCH ||
		rst2.GetOperations()[3].GetAction() != operationv1.Action_ACTION_DELETE_TIMELINE {
		t.Fatalf("reset branch: %v %v", rst2, err)
	}
	_, err = c.branches.ResetBranch(ctx, rb)
	wantCode(t, "reset while resetting", err, connect.CodeAborted)
	c.store.FinishOperations()
	rb.SetBranchId(mainID)
	_, err = c.branches.ResetBranch(ctx, rb)
	wantCode(t, "reset root", err, connect.CodeInvalidArgument)

	rs := &branchv1.RestoreBranchRequest{}
	rs.SetProjectId(pid)
	rs.SetBranchId(dev.GetId())
	rs.SetSourceBranchId(dev.GetId())
	rs.SetSourceLsn("0/169AD58")
	_, err = c.branches.RestoreBranch(ctx, rs)
	wantCode(t, "own history without a backup", err, connect.CodeInvalidArgument)
	rs.SetSourceLsn("169AD58")
	_, err = c.branches.RestoreBranch(ctx, rs)
	wantCode(t, "malformed LSN", err, connect.CodeInvalidArgument)
	rs.SetSourceLsn("0/169AD58")
	rs.SetPreserveUnderName("dev_old")
	rs.SetSourceTimestamp(timestamppb.New(time.Now().Add(-time.Minute)))
	_, err = c.branches.RestoreBranch(ctx, rs)
	wantCode(t, "LSN and timestamp", err, connect.CodeInvalidArgument)
	rs.ClearSourceLsn()
	_, err = c.branches.RestoreBranch(ctx, rs)
	wantCode(t, "timestamp without storage_controller", err, connect.CodeFailedPrecondition)
	rs.ClearSourceTimestamp()
	rs.SetSourceLsn("0/169AD58")
	rsr, err := c.branches.RestoreBranch(ctx, rs)
	if err != nil || len(rsr.GetOperations()) != 3 {
		t.Fatalf("restore branch: %v %v", rsr, err)
	}
	if ops := rsr.GetOperations(); ops[0].HasDependsOn() || ops[1].GetDependsOn() != ops[0].GetId() || ops[2].GetDependsOn() != ops[0].GetId() {
		t.Fatalf("restore dependencies: %v", ops)
	}
	c.store.FinishOperations()

	de := &endpointv1.DeleteEndpointRequest{}
	de.SetProjectId(pid)
	de.SetEndpointId(ro.GetEndpoint().GetId())
	if _, err := c.endpoints.DeleteEndpoint(ctx, de); err != nil {
		t.Fatal(err)
	}
	c.store.FinishOperations()
	db := &branchv1.DeleteBranchRequest{}
	db.SetProjectId(pid)
	db.SetBranchId(dev.GetId())
	dbr, err := c.branches.DeleteBranch(ctx, db)
	if err != nil || len(dbr.GetOperations()) != 2 {
		t.Fatalf("delete branch: %v %v", dbr, err)
	}
	db.SetBranchId(mainID)
	c.store.FinishOperations()
	_, err = c.branches.DeleteBranch(ctx, db)
	wantCode(t, "delete default branch", err, connect.CodeInvalidArgument)

	// Page through the Operations, newest first.
	lo := &operationv1.ListOperationsRequest{}
	lo.SetProjectId(pid)
	lo.SetPageSize(3)
	var all []*operationv1.Operation
	for {
		page, err := c.ops.ListOperations(ctx, lo)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page.GetOperations()...)
		if !page.HasNextPageToken() {
			break
		}
		lo.SetPageToken(page.GetNextPageToken())
	}
	if len(all) != len(c.store.Operations(pid)) || len(all) < 7 {
		t.Fatalf("paged %d operations, store has %d", len(all), len(c.store.Operations(pid)))
	}
	for i := 1; i < len(all); i++ {
		if all[i].GetId() >= all[i-1].GetId() {
			t.Errorf("operations not newest first at %d", i)
		}
	}
	go1 := &operationv1.GetOperationRequest{}
	go1.SetProjectId(pid)
	go1.SetOperationId(all[0].GetId())
	op, err := c.ops.GetOperation(ctx, go1)
	if err != nil || op.GetOperation().GetStatus() != operationv1.Status_STATUS_FINISHED {
		t.Errorf("get operation: %v %v", op, err)
	}
}

func TestToConnectError(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	for _, tc := range []struct {
		err  error
		code connect.Code
	}{
		{core.ErrInvalidArgument, connect.CodeInvalidArgument},
		{control.ErrIdempotencyMismatch, connect.CodeInvalidArgument},
		{core.ErrNotFound, connect.CodeNotFound},
		{core.ErrAlreadyExists, connect.CodeAlreadyExists},
		{control.ErrLocked, connect.CodeAborted},
		{core.ErrLimitExceeded, connect.CodeFailedPrecondition},
		{core.ErrFailedPrecondition, connect.CodeFailedPrecondition},
		{context.DeadlineExceeded, connect.CodeDeadlineExceeded},
		{connect.NewError(connect.CodeUnavailable, "x"), connect.CodeUnavailable},
	} {
		if got := connect.CodeOf(toConnectError(ctx, log, "/p", tc.err)); got != tc.code {
			t.Errorf("%v: %v, want %v", tc.err, got, tc.code)
		}
	}
	err := toConnectError(ctx, log, "/p", errors.New("pgx: password=secret"))
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeInternal || ce.Message() != "internal error" {
		t.Errorf("internal: %v", err)
	}
}

func TestCreateSchemaOnlyBranch(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()
	res, err := c.projects.CreateProject(ctx, createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	c.store.FinishOperations()

	cb := &branchv1.CreateBranchRequest{}
	cb.SetProjectId(res.GetProject().GetId())
	cb.SetInitSource(branchv1.InitSource_INIT_SOURCE_SCHEMA_ONLY)
	cb.SetParentLsn("0/169AD58")
	_, err = c.branches.CreateBranch(ctx, cb)
	wantCode(t, "schema-only at an LSN", err, connect.CodeInvalidArgument)
	cb.ClearParentLsn()
	cb.SetEndpoint(&endpointv1.ComputeSettings{})
	br, err := c.branches.CreateBranch(ctx, cb)
	if err != nil {
		t.Fatal(err)
	}
	b := br.GetBranch()
	var actions []operationv1.Action
	for _, op := range br.GetOperations() {
		actions = append(actions, op.GetAction())
	}
	if b.GetKind() != branchv1.Kind_KIND_SCHEMA_ONLY || b.GetParentId() != "" || !slices.Equal(actions, []operationv1.Action{
		operationv1.Action_ACTION_CREATE_TIMELINE, operationv1.Action_ACTION_CREATE_SCHEMA_ONLY_BRANCH, operationv1.Action_ACTION_START_COMPUTE,
	}) {
		t.Errorf("schema-only branch: %v", br)
	}
	cb.SetInitSource(branchv1.InitSource(7))
	_, err = c.branches.CreateBranch(ctx, cb)
	wantCode(t, "unknown init source", err, connect.CodeInvalidArgument)
}
