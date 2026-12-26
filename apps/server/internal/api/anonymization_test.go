package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	connect "connectrpc.com/connect/v2"

	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1/branchv1connect"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
)

func TestAnonymization(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()
	anon := branchv1connect.NewAnonymizationServiceClient(c.cc)
	res, err := c.projects.CreateProject(ctx, createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	c.store.FinishOperations()
	pid := res.GetProject().GetId()

	rule := &branchv1.MaskingRule{}
	rule.SetDatabaseName("neondb")
	rule.SetSchemaName("public")
	rule.SetTableName("users")
	rule.SetColumnName("email")
	rule.SetMaskingFunction("anon.fake_email()")
	rule.SetMaskingValue("NULL")
	req := &branchv1.CreateAnonymizedBranchRequest{}
	req.SetProjectId(pid)
	req.SetName("masked")
	req.SetMaskingRules([]*branchv1.MaskingRule{rule})
	req.SetStartAnonymization(true)
	_, err = anon.CreateAnonymizedBranch(ctx, req)
	wantCode(t, "function and value", err, connect.CodeInvalidArgument)

	rule.ClearMaskingValue()
	created, err := anon.CreateAnonymizedBranch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	b, st := created.GetBranch(), created.GetStatus()
	var actions []operationv1.Action
	for _, op := range created.GetOperations() {
		actions = append(actions, op.GetAction())
	}
	if b.GetKind() != branchv1.Kind_KIND_ANONYMIZED || b.GetParentId() != res.GetBranch().GetId() ||
		st.GetState() != branchv1.AnonymizationStatus_STATE_CREATED || !st.GetRulesPending() || !st.HasStartTime() ||
		len(actions) != 3 || actions[1] != operationv1.Action_ACTION_INITIALIZE_ANONYMIZED_BRANCH || actions[2] != operationv1.Action_ACTION_ANONYMIZE_BRANCH {
		t.Fatalf("create: %v", created)
	}

	gs := &branchv1.GetAnonymizationStatusRequest{}
	gs.SetProjectId(pid)
	gs.SetBranchId(b.GetId())
	got, err := anon.GetAnonymizationStatus(ctx, gs)
	if err != nil || got.GetStatus().GetSourceBranchId() != res.GetBranch().GetId() {
		t.Fatalf("status: %v %v", got, err)
	}
	// Not an anonymized branch.
	gs.SetBranchId(res.GetBranch().GetId())
	_, err = anon.GetAnonymizationStatus(ctx, gs)
	wantCode(t, "status of main", err, connect.CodeFailedPrecondition)

	// Rules over REST: replace, then read back.
	path := "/v1/projects/" + pid + "/branches/" + b.GetId() + "/masking_rules"
	status, body := c.raw(t, http.MethodPut, path, testToken, "",
		`{"masking_rules":[{"database_name":"neondb","schema_name":"public","table_name":"users","column_name":"name","masking_value":"'x'"}]}`)
	if status != http.StatusOK || !strings.Contains(string(body), `"rulesPending":true`) {
		t.Fatalf("PUT masking_rules: %d %s", status, body)
	}
	status, body = c.raw(t, http.MethodGet, path, testToken, "", "")
	if status != http.StatusOK || !strings.Contains(string(body), `"maskingValue":"'x'"`) || strings.Contains(string(body), "email") {
		t.Fatalf("GET masking_rules: %d %s", status, body)
	}
	// Masking already runs after initialization.
	c.store.FinishOperations()
	sr := &branchv1.StartAnonymizationRequest{}
	sr.SetProjectId(pid)
	sr.SetBranchId(b.GetId())
	_, err = anon.StartAnonymization(ctx, sr)
	wantCode(t, "start while created", err, connect.CodeFailedPrecondition)
}
