package api

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	connect "connectrpc.com/connect/v2"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	accessv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

// ok sends a REST request that must succeed and decodes the response into
// out.
func (c *clients) ok(t *testing.T, method, path, key, body string, out proto.Message) {
	t.Helper()
	status, b := c.raw(t, method, path, testToken, key, body)
	if status != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, path, status, b)
	}
	if err := protojson.Unmarshal(b, out); err != nil {
		t.Fatalf("%s %s: %s: %v", method, path, b, err)
	}
}

// TestRESTResources calls every RPC of the branch, endpoint, operation and
// access services over REST, with JSON written as a REST client would:
// path parameters in the URL, the rest in the body (POST, PATCH, PUT) or
// the query string (GET).
func TestRESTResources(t *testing.T) {
	c := newClients(t, testToken)
	var created projectv1.CreateProjectResponse
	c.ok(t, http.MethodPost, "/v1/projects", "", `{"name":"demo","historyRetentionSeconds":"86400","limits":{"minCu":0.25,"maxCu":4,"allowDisableSuspend":true,"maxBranches":10,"maxReadReplicasPerBranch":2,"historyRetentionMaxSeconds":"604800"}}`, &created)
	c.store.FinishOperations()
	pid, mainID := created.GetProject().GetId(), created.GetBranch().GetId()
	project := "/v1/projects/" + pid

	// Branches. The body names fields in JSON (lowerCamelCase) or proto
	// (snake_case) form; the path supplies project_id.
	var br branchv1.CreateBranchResponse
	c.ok(t, http.MethodPost, project+"/branches", "branch-1",
		`{"name":"dev","parent_lsn":"0/169AD58","expiresIn":"3600s","endpoint":{"bounds":{"minCu":0.5,"maxCu":1}}}`, &br)
	dev := br.GetBranch()
	if dev.GetProjectId() != pid || dev.GetParentId() != mainID || !dev.HasExpireTime() ||
		len(br.GetEndpoints()) != 1 || br.GetEndpoints()[0].GetBounds().GetMaxCu() != 1 {
		t.Fatalf("create branch: %v", &br)
	}
	var replay branchv1.CreateBranchResponse
	c.ok(t, http.MethodPost, project+"/branches", "branch-1",
		`{"name":"dev","parent_lsn":"0/169AD58","expiresIn":"3600s","endpoint":{"bounds":{"minCu":0.5,"maxCu":1}}}`, &replay)
	if replay.GetBranch().GetId() != dev.GetId() {
		t.Fatalf("replay: %v", &replay)
	}
	c.store.FinishOperations()
	devPath := project + "/branches/" + dev.GetId()
	var gb branchv1.GetBranchResponse
	c.ok(t, http.MethodGet, devPath, "", "", &gb)
	if gb.GetBranch().GetName() != "dev" {
		t.Errorf("get branch: %v", &gb)
	}
	var ub branchv1.UpdateBranchResponse
	c.ok(t, http.MethodPatch, devPath, "", `{"name":"dev2","expiresIn":"0s"}`, &ub)
	if ub.GetBranch().GetName() != "dev2" || ub.GetBranch().HasExpireTime() {
		t.Fatalf("update branch: %v", &ub)
	}
	var lb branchv1.ListBranchesResponse
	c.ok(t, http.MethodGet, project+"/branches", "", "", &lb)
	if len(lb.GetBranches()) != 2 {
		t.Errorf("list branches: %v", &lb)
	}

	// Endpoints: an enum in the body, a query parameter on the list.
	var ce endpointv1.CreateEndpointResponse
	c.ok(t, http.MethodPost, project+"/endpoints", "", fmt.Sprintf(`{"branchId":%q,"type":"TYPE_READ_ONLY"}`, dev.GetId()), &ce)
	ro := ce.GetEndpoint()
	if ro.GetType() != endpointv1.Type_TYPE_READ_ONLY || ro.GetBranchId() != dev.GetId() {
		t.Fatalf("create endpoint: %v", &ce)
	}
	c.store.FinishOperations()
	roPath := project + "/endpoints/" + ro.GetId()
	var ue endpointv1.UpdateEndpointResponse
	c.ok(t, http.MethodPatch, roPath, "", `{"suspendTimeoutSeconds":"-1"}`, &ue)
	if ue.GetEndpoint().GetSuspendTimeoutSeconds() != -1 {
		t.Fatalf("update endpoint: %v", &ue)
	}
	c.store.FinishOperations()
	var ge endpointv1.GetEndpointResponse
	c.ok(t, http.MethodGet, roPath, "", "", &ge)
	if ge.GetEndpoint().GetSuspendTimeoutSeconds() != -1 {
		t.Errorf("get endpoint: %v", &ge)
	}
	var le endpointv1.ListEndpointsResponse
	c.ok(t, http.MethodGet, project+"/endpoints?branch_id="+dev.GetId(), "", "", &le)
	if len(le.GetEndpoints()) != 2 {
		t.Errorf("list endpoints of dev: %v", &le)
	}
	c.ok(t, http.MethodGet, project+"/endpoints?branchId="+mainID, "", "", &le)
	if len(le.GetEndpoints()) != 1 || le.GetEndpoints()[0].GetBranchId() != mainID {
		t.Errorf("list endpoints of main: %v", &le)
	}
	var rst endpointv1.RestartEndpointResponse
	c.ok(t, http.MethodPost, roPath+"/restart", "", `{}`, &rst)
	if len(rst.GetOperations()) != 1 || rst.GetOperations()[0].GetAction() != operationv1.Action_ACTION_RESTART_COMPUTE {
		t.Fatalf("restart: %v", &rst)
	}
	status, body := c.raw(t, http.MethodPost, roPath+"/restart", testToken, "", `{}`)
	wantStatus(t, "restart while restarting", status, body, http.StatusConflict, connect.CodeAborted)
	c.store.FinishOperations()
	status, body = c.raw(t, http.MethodGet, project+"/endpoints/ep-missing", testToken, "", "")
	wantStatus(t, "unknown endpoint", status, body, http.StatusNotFound, connect.CodeNotFound)

	// Branch actions.
	var reset branchv1.ResetBranchResponse
	c.ok(t, http.MethodPost, devPath+"/reset", "", `{}`, &reset)
	if len(reset.GetOperations()) != 4 || reset.GetOperations()[0].GetAction() != operationv1.Action_ACTION_RESTORE_BRANCH {
		t.Fatalf("reset: %v", &reset)
	}
	c.store.FinishOperations()
	var restore branchv1.RestoreBranchResponse
	c.ok(t, http.MethodPost, devPath+"/restore", "",
		fmt.Sprintf(`{"sourceBranchId":%q,"sourceLsn":"0/169AD58","preserveUnderName":"dev_old"}`, dev.GetId()), &restore)
	if len(restore.GetOperations()) != 3 {
		t.Fatalf("restore: %v", &restore)
	}
	c.store.FinishOperations()

	var de endpointv1.DeleteEndpointResponse
	c.ok(t, http.MethodDelete, roPath, "", "", &de)
	if de.GetEndpoint().GetId() != ro.GetId() {
		t.Errorf("delete endpoint: %v", &de)
	}
	c.store.FinishOperations()

	// Access: a role name that needs escaping in the path.
	const roleName = "app user"
	rolePath := project + "/branches/" + mainID + "/roles/" + url.PathEscape(roleName)
	var cr accessv1.CreateRoleResponse
	c.ok(t, http.MethodPost, project+"/branches/"+mainID+"/roles", "role-1", fmt.Sprintf(`{"name":%q}`, roleName), &cr)
	if cr.GetRole().GetName() != roleName || cr.GetPassword() == "" {
		t.Fatalf("create role: %v", &cr)
	}
	var crAgain accessv1.CreateRoleResponse
	c.ok(t, http.MethodPost, project+"/branches/"+mainID+"/roles", "role-1", fmt.Sprintf(`{"name":%q}`, roleName), &crAgain)
	if crAgain.GetRole().GetName() != roleName || crAgain.GetPassword() != "" {
		t.Errorf("replayed role: %v", &crAgain)
	}
	var rp accessv1.ResetRolePasswordResponse
	c.ok(t, http.MethodPost, rolePath+"/reset_password", "", "", &rp)
	if rp.GetRole().GetName() != roleName || rp.GetPassword() == "" || rp.GetPassword() == cr.GetPassword() {
		t.Errorf("reset password: %v", &rp)
	}
	var lr accessv1.ListRolesResponse
	c.ok(t, http.MethodGet, project+"/branches/"+mainID+"/roles", "", "", &lr)
	if len(lr.GetRoles()) != 2 {
		t.Errorf("list roles: %v", &lr)
	}
	var cd accessv1.CreateDatabaseResponse
	c.ok(t, http.MethodPost, project+"/branches/"+mainID+"/databases", "", fmt.Sprintf(`{"name":"app","ownerName":%q}`, roleName), &cd)
	if cd.GetDatabase().GetOwnerName() != roleName {
		t.Fatalf("create database: %v", &cd)
	}
	var ld accessv1.ListDatabasesResponse
	c.ok(t, http.MethodGet, project+"/branches/"+mainID+"/databases", "", "", &ld)
	if len(ld.GetDatabases()) != 2 {
		t.Errorf("list databases: %v", &ld)
	}
	status, body = c.raw(t, http.MethodDelete, rolePath, testToken, "", "")
	wantStatus(t, "delete an owner", status, body, http.StatusBadRequest, connect.CodeFailedPrecondition)
	var dd accessv1.DeleteDatabaseResponse
	c.ok(t, http.MethodDelete, project+"/branches/"+mainID+"/databases/app", "", "", &dd)
	var dr accessv1.DeleteRoleResponse
	c.ok(t, http.MethodDelete, rolePath, "", "", &dr)
	if dr.GetRole().GetName() != roleName {
		t.Errorf("delete role: %v", &dr)
	}
	c.store.FinishOperations()

	// PUT replaces the allowlist; a repeated message field in the body.
	var set accessv1.SetIPAllowlistResponse
	c.ok(t, http.MethodPut, project+"/ip_allowlist", "", `{"rules":[{"pattern":"10.0.0.0/8"},{"pattern":"203.0.113.1-203.0.113.9","protectedBranchesOnly":true}]}`, &set)
	var get accessv1.GetIPAllowlistResponse
	c.ok(t, http.MethodGet, project+"/ip_allowlist", "", "", &get)
	if len(get.GetRules()) != 2 || !get.GetRules()[1].GetProtectedBranchesOnly() {
		t.Errorf("allowlist: %v", &get)
	}
	status, body = c.raw(t, http.MethodPut, project+"/ip_allowlist", testToken, "", `{"rules":[{"pattern":"10.0.0.300"}]}`)
	wantStatus(t, "bad pattern", status, body, http.StatusBadRequest, connect.CodeInvalidArgument)

	var db branchv1.DeleteBranchResponse
	c.ok(t, http.MethodDelete, devPath, "", "", &db)
	if db.GetBranch().GetId() != dev.GetId() || len(db.GetOperations()) == 0 {
		t.Errorf("delete branch: %v", &db)
	}
	c.store.FinishOperations()

	// Operations: page through them with query parameters.
	var all []*operationv1.Operation
	q := url.Values{"page_size": {"3"}}
	for {
		var page operationv1.ListOperationsResponse
		c.ok(t, http.MethodGet, project+"/operations?"+q.Encode(), "", "", &page)
		all = append(all, page.GetOperations()...)
		if page.GetNextPageToken() == "" {
			break
		}
		q.Set("page_token", page.GetNextPageToken())
	}
	if len(all) != len(c.store.Operations(pid)) || len(all) < 7 {
		t.Fatalf("paged %d operations, store has %d", len(all), len(c.store.Operations(pid)))
	}
	var op operationv1.GetOperationResponse
	c.ok(t, http.MethodGet, project+"/operations/"+all[0].GetId(), "", "", &op)
	if op.GetOperation().GetStatus() != operationv1.Status_STATUS_FINISHED {
		t.Errorf("get operation: %v", &op)
	}

	// Routing: no rule for the method; an unknown query parameter is
	// ignored like an unknown JSON field; a malformed value is refused.
	status, _ = c.raw(t, http.MethodPut, devPath, testToken, "", `{}`)
	if status != http.StatusMethodNotAllowed {
		t.Errorf("PUT on a branch: %d", status)
	}
	var page operationv1.ListOperationsResponse
	c.ok(t, http.MethodGet, project+"/operations?page_size=2&no_such_field=1", "", "", &page)
	if len(page.GetOperations()) != 2 {
		t.Errorf("unknown query parameter: %v", &page)
	}
	status, body = c.raw(t, http.MethodGet, project+"/operations?page_size=many", testToken, "", "")
	wantStatus(t, "malformed page_size", status, body, http.StatusBadRequest, connect.CodeInvalidArgument)
}
