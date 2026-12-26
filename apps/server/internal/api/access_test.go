package api

import (
	"context"
	"testing"

	connect "connectrpc.com/connect/v2"

	accessv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1"
)

func TestAccessService(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()
	res, err := c.projects.CreateProject(ctx, createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	c.store.FinishOperations()
	pid, bid := res.GetProject().GetId(), res.GetBranch().GetId()

	cr := &accessv1.CreateRoleRequest{}
	cr.SetProjectId(pid)
	cr.SetBranchId(bid)
	cr.SetName("alice")
	role, err := c.access.CreateRole(withKey("role-1"), cr)
	if err != nil {
		t.Fatal(err)
	}
	if role.GetPassword() != "pw-2" || role.GetRole().GetName() != "alice" || role.GetRole().GetBranchId() != bid || !role.GetRole().HasCreateTime() {
		t.Errorf("create role: %v", role)
	}
	// pw-1 went to the project's owner role. A replay does not return the
	// password again.
	again, err := c.access.CreateRole(withKey("role-1"), cr)
	if err != nil || again.GetPassword() != "" || again.GetRole().GetName() != "alice" {
		t.Errorf("replay: %v %v", again, err)
	}
	_, err = c.access.CreateRole(ctx, cr)
	wantCode(t, "duplicate role", err, connect.CodeAlreadyExists)
	bad := &accessv1.CreateRoleRequest{}
	bad.SetProjectId(pid)
	bad.SetBranchId(bid)
	bad.SetName("pg_admin")
	_, err = c.access.CreateRole(ctx, bad)
	wantCode(t, "reserved role", err, connect.CodeInvalidArgument)
	bad.SetBranchId("not-a-uuid")
	_, err = c.access.CreateRole(ctx, bad)
	wantCode(t, "bad branch id", err, connect.CodeInvalidArgument)

	rr := &accessv1.ResetRolePasswordRequest{}
	rr.SetProjectId(pid)
	rr.SetBranchId(bid)
	rr.SetRoleName("alice")
	reset, err := c.access.ResetRolePassword(ctx, rr)
	if err != nil || reset.GetPassword() == "" || reset.GetPassword() == role.GetPassword() {
		t.Errorf("reset: %v %v", reset, err)
	}

	cd := &accessv1.CreateDatabaseRequest{}
	cd.SetProjectId(pid)
	cd.SetBranchId(bid)
	cd.SetName("app")
	cd.SetOwnerName("nobody")
	_, err = c.access.CreateDatabase(ctx, cd)
	wantCode(t, "database without owner", err, connect.CodeFailedPrecondition)
	cd.SetOwnerName("alice")
	db, err := c.access.CreateDatabase(ctx, cd)
	if err != nil || db.GetDatabase().GetOwnerName() != "alice" {
		t.Fatalf("create database: %v %v", db, err)
	}

	dr := &accessv1.DeleteRoleRequest{}
	dr.SetProjectId(pid)
	dr.SetBranchId(bid)
	dr.SetRoleName("alice")
	_, err = c.access.DeleteRole(ctx, dr)
	wantCode(t, "delete owner", err, connect.CodeFailedPrecondition)

	ld := &accessv1.ListDatabasesRequest{}
	ld.SetProjectId(pid)
	ld.SetBranchId(bid)
	if dbs, err := c.access.ListDatabases(ctx, ld); err != nil || len(dbs.GetDatabases()) != 2 {
		t.Errorf("list databases: %v %v", dbs, err)
	}
	dd := &accessv1.DeleteDatabaseRequest{}
	dd.SetProjectId(pid)
	dd.SetBranchId(bid)
	dd.SetDatabaseName("app")
	if _, err := c.access.DeleteDatabase(ctx, dd); err != nil {
		t.Fatal(err)
	}
	if _, err := c.access.DeleteRole(ctx, dr); err != nil {
		t.Fatal(err)
	}
	lr := &accessv1.ListRolesRequest{}
	lr.SetProjectId(pid)
	lr.SetBranchId(bid)
	if roles, err := c.access.ListRoles(ctx, lr); err != nil || len(roles.GetRoles()) != 1 || roles.GetRoles()[0].GetName() != "neondb_owner" {
		t.Errorf("list roles: %v %v", roles, err)
	}

	rule := func(p string, protected bool) *accessv1.IPAllowRule {
		r := &accessv1.IPAllowRule{}
		r.SetPattern(p)
		r.SetProtectedBranchesOnly(protected)
		return r
	}
	set := &accessv1.SetIPAllowlistRequest{}
	set.SetProjectId(pid)
	set.SetRules([]*accessv1.IPAllowRule{rule("10.0.0.0/8", false), rule("203.0.113.1-203.0.113.9", true)})
	if got, err := c.access.SetIPAllowlist(ctx, set); err != nil || len(got.GetRules()) != 2 {
		t.Fatalf("set allowlist: %v %v", got, err)
	}
	get := &accessv1.GetIPAllowlistRequest{}
	get.SetProjectId(pid)
	got, err := c.access.GetIPAllowlist(ctx, get)
	if err != nil || len(got.GetRules()) != 2 || got.GetRules()[1].GetPattern() != "203.0.113.1-203.0.113.9" || !got.GetRules()[1].GetProtectedBranchesOnly() {
		t.Errorf("get allowlist: %v %v", got, err)
	}
	set.SetRules([]*accessv1.IPAllowRule{rule("10.0.0.300", false)})
	_, err = c.access.SetIPAllowlist(ctx, set)
	wantCode(t, "bad pattern", err, connect.CodeInvalidArgument)
	set.SetRules([]*accessv1.IPAllowRule{rule("", false)})
	_, err = c.access.SetIPAllowlist(ctx, set)
	wantCode(t, "empty pattern", err, connect.CodeInvalidArgument)
}
