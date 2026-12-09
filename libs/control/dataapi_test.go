package control_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

const testJWKS = `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo","kid":"k1"}]}`

type dataAPIEnv struct {
	*computeEnv
	drt   *controltest.DataAPIRuntime
	admin *controltest.DataAPIAdmin
	ready *httptest.Server
	// jwks is what the identity provider's URL serves.
	jwks *atomic.Pointer[string]
}

func newDataAPIEnv(t *testing.T) *dataAPIEnv {
	t.Helper()
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ready.Close)
	u, _ := url.Parse(ready.URL)
	drt := controltest.NewDataAPIRuntime("postgrest-1:3000", u.Host)
	jwks := &atomic.Pointer[string]{}
	served := testJWKS
	jwks.Store(&served)
	admin := &controltest.DataAPIAdmin{}
	e := newComputeEnv(t, func(c *control.ComputesConfig) {
		c.DataAPI = control.DataAPIConfig{
			Runtime: drt, Admin: admin, Secrets: fakeBox{}, ProxyAddr: "proxy:5432", PublicURL: "https://api.example/data-api",
			FetchJWKS: func(_ context.Context, u string) ([]byte, error) {
				if u != "https://idp.example/jwks.json" {
					return nil, errors.New("unknown url")
				}
				return []byte(*jwks.Load()), nil
			},
		}
	})
	e.svc = control.New(e.store, e.jobs, control.Config{
		RegionID: "local", RoleSecret: controltest.RoleSecret(), Secrets: fakeBox{}, DataAPIURL: "https://api.example/data-api",
	})
	return &dataAPIEnv{computeEnv: e, drt: drt, admin: admin, ready: ready, jwks: jwks}
}

func (e *dataAPIEnv) apply(t *testing.T, res control.DataAPIResult) error {
	t.Helper()
	h, ok := e.cpu.OperationHandlers()[core.ActionApplyDataAPI]
	if !ok {
		t.Fatal("no apply_data_api handler")
	}
	if len(res.Operations) != 1 || res.Operations[0].Action != core.ActionApplyDataAPI {
		t.Fatalf("operations: %+v", res.Operations)
	}
	defer e.store.FinishOperations()
	return h.HandleOperation(context.Background(), res.Operations[0])
}

func TestDataAPILifecycle(t *testing.T) {
	e := newDataAPIEnv(t)
	ctx := context.Background()
	p := e.newProject(t)
	pid, bid, epID := p.Project.ID, p.Branch.ID, p.Endpoint.ID

	if _, err := e.svc.GetDataAPI(ctx, pid, bid); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("get before enable: %v", err)
	}
	if _, err := e.svc.EnableDataAPI(ctx, noIdem, control.EnableDataAPIInput{ProjectID: pid, BranchID: bid}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("enable without keys: %v", err)
	}
	in := control.EnableDataAPIInput{
		ProjectID: pid, BranchID: bid, JWKSURLs: []string{"https://idp.example/jwks.json"}, MaxRows: 500, JWTAudience: "app",
	}
	res, err := e.svc.EnableDataAPI(ctx, noIdem, in)
	if err != nil {
		t.Fatal(err)
	}
	d := res.DataAPI
	if d.Database != p.Database.Name || d.Status != core.DataAPIProvisioning || d.AnonRole != core.DataAPIAnonymousRole ||
		len(d.Schemas) != 1 || d.Schemas[0] != "public" || d.AuthenticatorVerifier != "" || d.SealedAdminPassword != nil {
		t.Fatalf("enabled: %+v", d)
	}
	if want := "https://api.example/data-api/" + epID + "/" + p.Database.Name + "/rest/v1"; res.URL != want || res.EndpointID != epID {
		t.Fatalf("url %q, endpoint %q", res.URL, res.EndpointID)
	}

	// The spec gets both roles; the proxy accepts the authenticator.
	cc := e.computeConfig(t, epID)
	if cc.DataAPI == nil || cc.DataAPI.Authenticator == nil || cc.DataAPI.Admin.Name != core.DataAPIAdminRole ||
		cc.DataAPI.JWKSURL != "https://idp.example/jwks.json" {
		t.Fatalf("compute config data api: %+v", cc.DataAPI)
	}
	ac, err := e.cpu.AccessControl(ctx, epID, core.DataAPIAuthenticatorRole)
	if err != nil || ac.RoleSecret == "" || ac.RoleSecret != cc.DataAPI.Authenticator.SCRAMVerifier {
		t.Fatalf("access control: %+v %v", ac, err)
	}

	if err := e.apply(t, res); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.GetDataAPI(ctx, pid, bid)
	if err != nil || got.DataAPI.Status != core.DataAPIReady {
		t.Fatalf("after apply: %+v %v", got.DataAPI, err)
	}
	setups := e.admin.Setups()
	if len(setups) != 1 || setups[0].Target.User != core.DataAPIAdminRole || setups[0].Target.Password == "" ||
		setups[0].Target.Database != p.Database.Name || len(setups[0].Setup.Roles) != 2 {
		t.Fatalf("setups: %+v", setups)
	}
	launches := e.drt.Launches()
	if len(launches) != 1 {
		t.Fatalf("launches: %d", len(launches))
	}
	l := launches[0]
	if l.Config["db-max-rows"] != "500" || l.Config["jwt-aud"] != "app" || l.Config["db-anon-role"] != core.DataAPIAnonymousRole ||
		l.Config["openapi-server-proxy-uri"] != res.URL {
		t.Fatalf("config: %v", l.Config)
	}
	dbURI, err := url.Parse(l.Secrets["db-uri"])
	if err != nil || dbURI.Host != "proxy:5432" || dbURI.User.Username() != core.DataAPIAuthenticatorRole ||
		dbURI.Query().Get("options") != "endpoint="+epID {
		t.Fatalf("db-uri: %s", l.Secrets["db-uri"])
	}
	var jwks struct{ Keys []map[string]any }
	if err := json.Unmarshal([]byte(l.Secrets["jwt-secret"]), &jwks); err != nil || len(jwks.Keys) != 1 || jwks.Keys[0]["kid"] != "k1" {
		t.Fatalf("jwt-secret: %s %v", l.Secrets["jwt-secret"], err)
	}
	if e.drt.Reloads(bid) != 1 {
		t.Fatalf("reloads: %d", e.drt.Reloads(bid))
	}

	addr, err := e.cpu.DataAPITarget(ctx, epID, p.Database.Name)
	if err != nil || addr != "postgrest-1:3000" {
		t.Fatalf("target: %q %v", addr, err)
	}
	if _, err := e.cpu.DataAPITarget(ctx, epID, "other"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("target of another database: %v", err)
	}

	// Reconfiguring keeps the passwords.
	pw := dbURI.User
	in.MaxRows = 0
	res, err = e.svc.EnableDataAPI(ctx, noIdem, in)
	if err != nil || res.DataAPI.Generation != 2 {
		t.Fatalf("reconfigure: %+v %v", res.DataAPI, err)
	}
	if err := e.apply(t, res); err != nil {
		t.Fatal(err)
	}
	l = e.drt.Launches()[1]
	if u, _ := url.Parse(l.Secrets["db-uri"]); u.User.String() != pw.String() {
		t.Fatal("reconfigure changed the authenticator password")
	}
	if _, ok := l.Config["db-max-rows"]; ok {
		t.Fatalf("max rows kept: %v", l.Config)
	}

	res, err = e.svc.RefreshDataAPI(ctx, noIdem, pid, bid)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.apply(t, res); err != nil {
		t.Fatal(err)
	}
	if e.drt.Reloads(bid) != 3 {
		t.Fatalf("reloads after refresh: %d", e.drt.Reloads(bid))
	}

	e.admin.Findings = []core.AdvisorFinding{{Lint: "rls_disabled_in_public", Level: core.AdvisorError, Schema: "public", Object: "t"}}
	findings, err := e.cpu.DataAPIAdvisors(ctx, pid, bid)
	if err != nil || len(findings) != 1 {
		t.Fatalf("advisors: %+v %v", findings, err)
	}
	if _, err := e.cpu.DataAPIAdvisors(ctx, "01939a2c-0000-7000-8000-000000000000", bid); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("advisors of another project: %v", err)
	}

	// Disable stops PostgREST and drops the authenticator.
	res, err = e.svc.DisableDataAPI(ctx, noIdem, pid, bid)
	if err != nil || res.DataAPI.Status != core.DataAPIDisabled || res.URL != "" {
		t.Fatalf("disable: %+v %v", res, err)
	}
	if err := e.apply(t, res); err != nil {
		t.Fatal(err)
	}
	if insts, _ := e.drt.ListDataAPIs(ctx); len(insts) != 0 {
		t.Fatalf("instances after disable: %+v", insts)
	}
	cc = e.computeConfig(t, epID)
	if cc.DataAPI == nil || cc.DataAPI.Authenticator != nil || !containsString(cc.DeletedRoles, core.DataAPIAuthenticatorRole) {
		t.Fatalf("compute config after disable: %+v %v", cc.DataAPI, cc.DeletedRoles)
	}
	if ac, err := e.cpu.AccessControl(ctx, epID, core.DataAPIAuthenticatorRole); err != nil || ac.RoleSecret != "" {
		t.Fatalf("access control after disable: %+v %v", ac, err)
	}
	if _, err := e.cpu.DataAPITarget(ctx, epID, p.Database.Name); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("target after disable: %v", err)
	}
	if _, err := e.svc.DisableDataAPI(ctx, noIdem, pid, bid); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("disable twice: %v", err)
	}
	if _, err := e.svc.RefreshDataAPI(ctx, noIdem, pid, bid); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("refresh disabled: %v", err)
	}

	// Enabling again makes a new authenticator password.
	res, err = e.svc.EnableDataAPI(ctx, noIdem, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.apply(t, res); err != nil {
		t.Fatal(err)
	}
	launches = e.drt.Launches()
	if u, _ := url.Parse(launches[len(launches)-1].Secrets["db-uri"]); u.User.String() == pw.String() {
		t.Fatal("re-enable kept the authenticator password")
	}
}

func (e *dataAPIEnv) computeConfig(t *testing.T, endpointID string) control.ComputeConfig {
	t.Helper()
	w, err := e.cpu.WakeCompute(context.Background(), endpointID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := e.cpu.ComputeConfig(context.Background(), w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	return cc
}

func containsString(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestDataAPIExcludesIPAllow(t *testing.T) {
	e := newDataAPIEnv(t)
	ctx := context.Background()
	p := e.newProject(t)
	pid, bid := p.Project.ID, p.Branch.ID
	in := control.EnableDataAPIInput{ProjectID: pid, BranchID: bid, JWKS: []byte(testJWKS)}

	if _, err := e.svc.SetIPAllowlist(ctx, noIdem, pid, []core.IPAllowRule{{Pattern: "10.0.0.0/8"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.EnableDataAPI(ctx, noIdem, in); !errors.Is(err, core.ErrFailedPrecondition) || !strings.Contains(err.Error(), "IP Allow") {
		t.Fatalf("enable with an allowlist: %v", err)
	}
	if _, err := e.svc.SetIPAllowlist(ctx, noIdem, pid, nil); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.EnableDataAPI(ctx, noIdem, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetIPAllowlist(ctx, noIdem, pid, []core.IPAllowRule{{Pattern: "10.0.0.0/8"}}); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Fatalf("allowlist with a data api: %v", err)
	}
	// Clearing the list stays possible, and a disabled Data API no longer
	// blocks one.
	if _, err := e.svc.SetIPAllowlist(ctx, noIdem, pid, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.apply(t, res); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DisableDataAPI(ctx, noIdem, pid, bid); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetIPAllowlist(ctx, noIdem, pid, []core.IPAllowRule{{Pattern: "10.0.0.0/8"}}); err != nil {
		t.Fatalf("allowlist after disable: %v", err)
	}
}

func TestDataAPIUnavailable(t *testing.T) {
	e := newComputeEnv(t, nil)
	p := e.newProject(t)
	_, err := e.svc.EnableDataAPI(context.Background(), noIdem, control.EnableDataAPIInput{
		ProjectID: p.Project.ID, BranchID: p.Branch.ID, JWKS: []byte(testJWKS),
	})
	if !errors.Is(err, core.ErrFailedPrecondition) {
		t.Fatalf("enable without configuration: %v", err)
	}
	h := e.cpu.OperationHandlers()[core.ActionApplyDataAPI]
	err = h.HandleOperation(context.Background(), core.Operation{ID: "op", Action: core.ActionApplyDataAPI, BranchID: p.Branch.ID})
	if !core.IsOperationFailure(err) {
		t.Fatalf("apply without a runtime: %v", err)
	}
}

func TestDataAPIApplyFailureAndReap(t *testing.T) {
	e := newDataAPIEnv(t)
	ctx := context.Background()
	p := e.newProject(t)
	pid, bid := p.Project.ID, p.Branch.ID
	res, err := e.svc.EnableDataAPI(ctx, noIdem, control.EnableDataAPIInput{
		ProjectID: pid, BranchID: bid, JWKSURLs: []string{"https://idp.example/missing.json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.apply(t, res); err == nil {
		t.Fatal("apply with an unreachable JWKS URL succeeded")
	}
	got, _ := e.svc.GetDataAPI(ctx, pid, bid)
	if got.DataAPI.Status != core.DataAPIFailed || !strings.Contains(got.DataAPI.Error, "missing.json") {
		t.Fatalf("after failure: %+v", got.DataAPI)
	}

	// An instance whose branch has no Data API, and one whose Data API is
	// enabled, are both listed; only the first is reaped.
	e.drt.Put(core.DataAPIInstance{ProjectID: pid, BranchID: "01939a2c-0000-7000-8000-00000000dead", Phase: core.ComputePhaseRunning})
	e.drt.Put(core.DataAPIInstance{ProjectID: pid, BranchID: bid, Phase: core.ComputePhaseRunning})
	n, err := e.cpu.ReapDataAPIs(ctx)
	if err != nil || n != 1 {
		t.Fatalf("reap: %d %v", n, err)
	}
	if insts, _ := e.drt.ListDataAPIs(ctx); len(insts) != 1 || insts[0].BranchID != bid {
		t.Fatalf("after reap: %+v", insts)
	}
}

// TestDataAPIStopsWithItsBranchAndProject checks that deleting a branch or
// a project schedules apply_data_api, which stops the PostgREST, and that
// recovering the project starts it again.
func TestDataAPIStopsWithItsBranchAndProject(t *testing.T) {
	e := newDataAPIEnv(t)
	ctx := context.Background()
	p := e.newProject(t)
	pid := p.Project.ID
	enable := func(branchID string) {
		t.Helper()
		res, err := e.svc.EnableDataAPI(ctx, noIdem, control.EnableDataAPIInput{
			ProjectID: pid, BranchID: branchID, JWKSURLs: []string{"https://idp.example/jwks.json"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.apply(t, res); err != nil {
			t.Fatal(err)
		}
	}
	h := e.cpu.OperationHandlers()[core.ActionApplyDataAPI]
	runDataAPIOps := func(ops []core.Operation) int {
		t.Helper()
		defer e.store.FinishOperations()
		n := 0
		for _, op := range ops {
			if op.Action != core.ActionApplyDataAPI {
				continue
			}
			n++
			if err := h.HandleOperation(ctx, op); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	running := func(branchID string) bool {
		_, err := e.drt.InspectDataAPI(ctx, branchID)
		return err == nil
	}

	child, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, ParentID: p.Branch.ID, Name: "dev", Endpoint: &control.ComputeSettings{}})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	enable(child.Branch.ID)
	del, err := e.svc.DeleteBranch(ctx, noIdem, pid, child.Branch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n := runDataAPIOps(del.Operations); n != 1 || running(child.Branch.ID) {
		t.Fatalf("branch delete: %d apply_data_api, running %v", n, running(child.Branch.ID))
	}

	enable(p.Branch.ID)
	pd, err := e.svc.DeleteProject(ctx, noIdem, pid)
	if err != nil {
		t.Fatal(err)
	}
	if n := runDataAPIOps(pd.Operations); n != 1 || running(p.Branch.ID) {
		t.Fatalf("project delete: %d apply_data_api, running %v", n, running(p.Branch.ID))
	}
	pr, err := e.svc.RecoverProject(ctx, noIdem, pid)
	if err != nil {
		t.Fatal(err)
	}
	if n := runDataAPIOps(pr.Operations); n != 1 || !running(p.Branch.ID) {
		t.Fatalf("project recover: %d apply_data_api, running %v", n, running(p.Branch.ID))
	}
}

func TestDataAPIKeyRotation(t *testing.T) {
	e := newDataAPIEnv(t)
	ctx := context.Background()
	p := e.newProject(t)
	pid, bid := p.Project.ID, p.Branch.ID
	res, err := e.svc.EnableDataAPI(ctx, noIdem, control.EnableDataAPIInput{
		ProjectID: pid, BranchID: bid, JWKSURLs: []string{"https://idp.example/jwks.json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Before the apply finishes nothing is checked.
	if n, err := e.cpu.RefreshDataAPIKeys(ctx, e.svc); err != nil || n != 0 {
		t.Fatalf("while provisioning: %d %v", n, err)
	}
	if err := e.apply(t, res); err != nil {
		t.Fatal(err)
	}
	// Same keys: nothing to do.
	if n, err := e.cpu.RefreshDataAPIKeys(ctx, e.svc); err != nil || n != 0 {
		t.Fatalf("unchanged keys: %d %v", n, err)
	}
	// The provider rotates: one apply_data_api, which runs the new keys.
	rotated := `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo","kid":"k1"},` +
		`{"kty":"OKP","crv":"Ed25519","x":"GgVPLbTJ7-bpPgdEOyfsJCkC0tbMdnI9OyAzCX6xWy8","kid":"k2"}]}`
	e.jwks.Store(&rotated)
	if n, err := e.cpu.RefreshDataAPIKeys(ctx, e.svc); err != nil || n != 1 {
		t.Fatalf("rotated keys: %d %v", n, err)
	}
	pending := lastOps(t, e, pid, core.ActionApplyDataAPI)
	// While that Operation holds the branch, the next run waits.
	if n, err := e.cpu.RefreshDataAPIKeys(ctx, e.svc); err != nil || n != 0 {
		t.Fatalf("while locked: %d %v", n, err)
	}
	if err := e.apply(t, control.DataAPIResult{Operations: pending}); err != nil {
		t.Fatal(err)
	}
	launches := e.drt.Launches()
	if last := launches[len(launches)-1]; !strings.Contains(last.Secrets["jwt-secret"], `"k2"`) {
		t.Fatalf("jwt-secret %s", last.Secrets["jwt-secret"])
	}
	if n, err := e.cpu.RefreshDataAPIKeys(ctx, e.svc); err != nil || n != 0 {
		t.Fatalf("after the refresh: %d %v", n, err)
	}
	// A failing provider keeps the running keys.
	bad := `not json`
	e.jwks.Store(&bad)
	if n, err := e.cpu.RefreshDataAPIKeys(ctx, e.svc); err != nil || n != 0 {
		t.Fatalf("failing provider: %d %v", n, err)
	}
}

// lastOps returns the one unfinished Operation of action in the project.
func lastOps(t *testing.T, e *dataAPIEnv, projectID string, action core.OperationAction) []core.Operation {
	t.Helper()
	ops, err := e.svc.ListOperations(context.Background(), control.ListOperationsParams{ProjectID: projectID})
	if err != nil {
		t.Fatal(err)
	}
	var out []core.Operation
	for _, op := range ops {
		if op.Action == action && !op.Status.IsTerminal() {
			out = append(out, op)
		}
	}
	if len(out) != 1 {
		t.Fatalf("unfinished %s: %+v", action, out)
	}
	return out
}
