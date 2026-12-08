package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1/branchv1connect"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
)

type fakeAdvisors []core.AdvisorFinding

func (f fakeAdvisors) DataAPIAdvisors(context.Context, string, string) ([]core.AdvisorFinding, error) {
	return f, nil
}

func TestDataAPIAPI(t *testing.T) {
	box, err := crypto.NewEnvelope(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	c := newClientsWith(t, testToken, func(s *control.Config, a *Config) {
		s.Secrets, s.DataAPIURL = box, "https://api.example.test/data-api"
		a.DataAPIAdvisors = fakeAdvisors{{Lint: "rls_disabled_in_public", Level: core.AdvisorError, Schema: "public", Object: "todos"}}
	})
	ctx := context.Background()
	dc := branchv1connect.NewDataAPIServiceClient(c.hc, c.url)
	res, err := c.projects.CreateProject(ctx, createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	pid, bid := res.GetProject().GetId(), res.GetBranch().GetId()
	c.store.FinishOperations()

	enable := func(mod func(*branchv1.EnableDataAPIRequest)) *branchv1.EnableDataAPIRequest {
		req := &branchv1.EnableDataAPIRequest{}
		req.SetProjectId(pid)
		req.SetBranchId(bid)
		req.SetJwksUrls([]string{"https://idp.example.test/.well-known/jwks.json"})
		if mod != nil {
			mod(req)
		}
		return req
	}
	for name, mod := range map[string]func(*branchv1.EnableDataAPIRequest){
		"no keys":  func(r *branchv1.EnableDataAPIRequest) { r.SetJwksUrls(nil) },
		"bad url":  func(r *branchv1.EnableDataAPIRequest) { r.SetJwksUrls([]string{"jwks"}) },
		"http url": func(r *branchv1.EnableDataAPIRequest) { r.SetJwksUrls([]string{"http://idp.example.test/jwks"}) },
		"private jwk": func(r *branchv1.EnableDataAPIRequest) {
			r.SetJwks([]byte(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":"a","d":"b"}]}`))
		},
		"auth schema":   func(r *branchv1.EnableDataAPIRequest) { r.SetSchemas([]string{"auth"}) },
		"negative rows": func(r *branchv1.EnableDataAPIRequest) { r.SetMaxRows(-1) },
	} {
		_, err := dc.EnableDataAPI(ctx, enable(mod))
		wantCode(t, name, err, connect.CodeInvalidArgument)
	}

	get := &branchv1.GetDataAPIRequest{}
	get.SetProjectId(pid)
	get.SetBranchId(bid)
	_, err = dc.GetDataAPI(ctx, get)
	wantCode(t, "get before enable", err, connect.CodeNotFound)

	out, err := dc.EnableDataAPI(ctx, enable(func(r *branchv1.EnableDataAPIRequest) { r.SetMaxRows(100) }))
	if err != nil {
		t.Fatal(err)
	}
	d := out.GetDataApi()
	if d.GetStatus() != branchv1.DataAPI_STATUS_PROVISIONING || d.GetMaxRows() != 100 || d.GetAnonRole() != "anonymous" ||
		!strings.HasPrefix(d.GetUrl(), "https://api.example.test/data-api/"+d.GetEndpointId()+"/") || len(out.GetOperations()) != 1 ||
		out.GetOperations()[0].GetAction() != operationv1.Action_ACTION_APPLY_DATA_API {
		t.Fatalf("enable: %v %v", d, out.GetOperations())
	}
	c.store.FinishOperations()

	// REST.
	code, body := c.raw(t, http.MethodGet, "/v1/projects/"+pid+"/branches/"+bid+"/data_api", testToken, "", "")
	if code != http.StatusOK || !strings.Contains(string(body), `"status":"STATUS_PROVISIONING"`) || strings.Contains(string(body), "assword") {
		t.Errorf("REST get: %d %s", code, body)
	}
	code, body = c.raw(t, http.MethodGet, "/v1/projects/"+pid+"/branches/"+bid+"/data_api/advisors", testToken, "", "")
	if code != http.StatusOK || !strings.Contains(string(body), `"lint":"rls_disabled_in_public"`) || !strings.Contains(string(body), "LEVEL_ERROR") {
		t.Errorf("REST advisors: %d %s", code, body)
	}
	code, body = c.raw(t, http.MethodPost, "/v1/projects/"+pid+"/branches/"+bid+"/data_api/refresh", testToken, "", "{}")
	if code != http.StatusOK {
		t.Errorf("REST refresh: %d %s", code, body)
	}
	c.store.FinishOperations()

	dis := &branchv1.DisableDataAPIRequest{}
	dis.SetProjectId(pid)
	dis.SetBranchId(bid)
	dout, err := dc.DisableDataAPI(ctx, dis)
	if err != nil || dout.GetDataApi().GetStatus() != branchv1.DataAPI_STATUS_DISABLED || dout.GetDataApi().GetUrl() != "" {
		t.Fatalf("disable: %v %v", dout, err)
	}
	c.store.FinishOperations()
	_, err = dc.DisableDataAPI(ctx, dis)
	wantCode(t, "disable twice", err, connect.CodeNotFound)
}

func TestDataAPIUnconfigured(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()
	dc := branchv1connect.NewDataAPIServiceClient(c.hc, c.url)
	res, err := c.projects.CreateProject(ctx, createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	req := &branchv1.EnableDataAPIRequest{}
	req.SetProjectId(res.GetProject().GetId())
	req.SetBranchId(res.GetBranch().GetId())
	req.SetJwksUrls([]string{"https://idp.example.test/jwks"})
	_, err = dc.EnableDataAPI(ctx, req)
	wantCode(t, "enable", err, connect.CodeFailedPrecondition)
	adv := &branchv1.GetDataAPIAdvisorsRequest{}
	adv.SetProjectId(res.GetProject().GetId())
	adv.SetBranchId(res.GetBranch().GetId())
	_, err = dc.GetDataAPIAdvisors(ctx, adv)
	wantCode(t, "advisors", err, connect.CodeFailedPrecondition)
}
