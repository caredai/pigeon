package control_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/caredai/pigeon/libs/control/controltest"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

func newAccessEnv(t *testing.T, inv core.CacheInvalidator) *computeEnv {
	t.Helper()
	e := newComputeEnv(t, nil)
	cfg := control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()}
	if inv != nil {
		cfg.Invalidator = inv
	}
	e.svc = control.New(e.store, e.jobs, cfg)
	return e
}

func TestRoles(t *testing.T) {
	inv := &recordingInvalidator{}
	e := newAccessEnv(t, inv)
	ctx := context.Background()
	// The project's owner role neondb_owner (pw-1) is the first of three.
	res := e.newProject(t, func(in *control.CreateProjectInput) { in.Limits.MaxRolesPerBranch = 3 })
	pid, bid := res.Project.ID, res.Branch.ID

	for _, name := range []string{"", "pg_monitor", "neon_superuser", strings.Repeat("x", 64)} {
		if _, err := e.svc.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: bid, Name: name}); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("role %q: %v", name, err)
		}
	}

	// The endpoint never ran: nothing to configure.
	r, err := e.svc.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: bid, Name: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Password != "pw-2" || r.Role.Name != "alice" || r.Role.SCRAMVerifier != "SCRAM-SHA-256$4096:c2FsdA==$2:x" || len(r.Operations) != 0 {
		t.Errorf("create: %+v", r)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.RoleChanged(pid, "alice")}) {
		t.Errorf("create invalidations: %v", got)
	}
	if _, err := e.svc.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: bid, Name: "alice"}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Errorf("duplicate: %v", err)
	}
	if got := inv.take(); len(got) != 0 {
		t.Errorf("failed create invalidated: %v", got)
	}
	if _, err := e.svc.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: "01939a2c-0000-7000-8000-000000000000", Name: "bob"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown branch: %v", err)
	}

	// A running primary gets apply_config.
	e.setState(t, res.Endpoint.ID, core.ComputeActive, "compute-1")
	key := control.Idempotency{Principal: "p", Key: "create-bob"}
	r, err = e.svc.CreateRole(ctx, key, control.CreateRoleInput{ProjectID: pid, BranchID: bid, Name: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Password == "" || !slices.Equal(actions(r.Operations), []core.OperationAction{core.ActionApplyConfig}) || r.Operations[0].EndpointID != res.Endpoint.ID {
		t.Errorf("create with a running compute: %+v", r)
	}
	e.checkJobs(t, pid)
	// A replay returns the role without the password, which was never
	// stored.
	again, err := e.svc.CreateRole(ctx, key, control.CreateRoleInput{ProjectID: pid, BranchID: bid, Name: "bob"})
	if err != nil || again.Password != "" || again.Role != r.Role {
		t.Errorf("replay: %+v %v", again, err)
	}
	// A conflicting Operation on the endpoint blocks the next change.
	if _, err := e.svc.ResetRolePassword(ctx, noIdem, pid, bid, "bob"); !errors.Is(err, control.ErrLocked) {
		t.Errorf("reset while apply_config runs: %v", err)
	}
	e.store.FinishOperations()
	inv.take()

	if _, err := e.svc.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: bid, Name: "carol"}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Errorf("role limit: %v", err)
	}

	reset, err := e.svc.ResetRolePassword(ctx, noIdem, pid, bid, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if reset.Password == "" || reset.Password == r.Password || reset.Role.SCRAMVerifier == r.Role.SCRAMVerifier || len(reset.Operations) != 1 {
		t.Errorf("reset: %+v", reset)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.RoleChanged(pid, "bob")}) {
		t.Errorf("reset invalidations: %v", got)
	}
	e.store.FinishOperations()
	if _, err := e.svc.ResetRolePassword(ctx, noIdem, pid, bid, "nobody"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("reset unknown: %v", err)
	}

	roles, err := e.svc.ListRoles(ctx, pid, bid)
	if err != nil || len(roles) != 3 || roles[0].Name != "alice" || roles[1].SCRAMVerifier != reset.Role.SCRAMVerifier || roles[2].Name != "neondb_owner" {
		t.Errorf("list: %+v %v", roles, err)
	}

	// Databases need a live owner; an owner cannot be deleted.
	if _, err := e.svc.CreateDatabase(ctx, noIdem, control.CreateDatabaseInput{ProjectID: pid, BranchID: bid, Name: "app", Owner: "nobody"}); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Errorf("database without owner: %v", err)
	}
	for _, name := range []string{"postgres", "template1", ""} {
		if _, err := e.svc.CreateDatabase(ctx, noIdem, control.CreateDatabaseInput{ProjectID: pid, BranchID: bid, Name: name, Owner: "bob"}); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("database %q: %v", name, err)
		}
	}
	d, err := e.svc.CreateDatabase(ctx, noIdem, control.CreateDatabaseInput{ProjectID: pid, BranchID: bid, Name: "app", Owner: "bob"})
	if err != nil || d.Database.Owner != "bob" || len(d.Operations) != 1 || d.Operations[0].Action != core.ActionApplyConfig {
		t.Fatalf("create database: %+v %v", d, err)
	}
	e.store.FinishOperations()
	if _, err := e.svc.CreateDatabase(ctx, noIdem, control.CreateDatabaseInput{ProjectID: pid, BranchID: bid, Name: "app", Owner: "alice"}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Errorf("duplicate database: %v", err)
	}
	if _, err := e.svc.DeleteRole(ctx, noIdem, pid, bid, "bob"); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Errorf("delete owner: %v", err)
	}
	if dbs, err := e.svc.ListDatabases(ctx, pid, bid); err != nil || len(dbs) != 2 || dbs[0].Name != "app" || dbs[1].Name != "neondb" {
		t.Errorf("list databases: %+v %v", dbs, err)
	}
	if _, err := e.svc.DeleteDatabase(ctx, noIdem, pid, bid, "app"); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if _, err := e.svc.DeleteDatabase(ctx, noIdem, pid, bid, "app"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("delete deleted database: %v", err)
	}
	inv.take()
	del, err := e.svc.DeleteRole(ctx, noIdem, pid, bid, "bob")
	if err != nil || del.Password != "" || len(del.Operations) != 1 {
		t.Fatalf("delete role: %+v %v", del, err)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.RoleChanged(pid, "bob")}) {
		t.Errorf("delete invalidations: %v", got)
	}
	e.store.FinishOperations()

	// The tombstones reach the spec of the next compute.
	cc, err := e.cpu.ComputeConfig(ctx, "compute-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(cc.Roles) != 2 || cc.Roles[0].Name != "alice" || len(cc.Databases) != 1 || cc.Databases[0].Name != "neondb" ||
		!slices.Equal(cc.DeletedRoles, []string{"bob"}) || !slices.Equal(cc.DeletedDatabases, []string{"app"}) {
		t.Errorf("compute config: %+v", cc)
	}

	// Without a password generator nothing is created.
	plain := control.New(e.store, e.jobs, control.Config{RegionID: "local"})
	if _, err := plain.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: bid, Name: "dave"}); err == nil {
		t.Error("CreateRole without RoleSecret succeeded")
	}
}

func TestIPAllowlist(t *testing.T) {
	inv := &recordingInvalidator{}
	e := newAccessEnv(t, inv)
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID

	many := make([]core.IPAllowRule, control.MaxIPAllowRules+1)
	for i := range many {
		many[i] = core.IPAllowRule{Pattern: fmt.Sprintf("10.0.%d.%d", i/256, i%256)}
	}
	for name, rules := range map[string][]core.IPAllowRule{
		"garbage":       {{Pattern: "not-an-ip"}},
		"space":         {{Pattern: " 10.0.0.1"}},
		"bad cidr":      {{Pattern: "10.0.0.0/33"}},
		"reverse range": {{Pattern: "10.0.0.9-10.0.0.1"}},
		"mixed range":   {{Pattern: "10.0.0.1-::1"}},
		"zone":          {{Pattern: "fe80::1%eth0"}},
		"duplicate":     {{Pattern: "10.0.0.1"}, {Pattern: "10.0.0.1", ProtectedBranchesOnly: true}},
		"too many":      many,
	} {
		if _, err := e.svc.SetIPAllowlist(ctx, noIdem, pid, rules); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := inv.take(); len(got) != 0 {
		t.Errorf("rejected changes invalidated: %v", got)
	}

	rules := []core.IPAllowRule{{Pattern: "203.0.113.0/24"}, {Pattern: "198.51.100.1-198.51.100.9"}, {Pattern: "2001:db8::1", ProtectedBranchesOnly: true}}
	got, err := e.svc.SetIPAllowlist(ctx, noIdem, pid, rules)
	if err != nil || len(got) != 3 {
		t.Fatalf("set: %+v %v", got, err)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.ProjectChanged(pid)}) {
		t.Errorf("set invalidations: %v", got)
	}
	if list, err := e.svc.GetIPAllowlist(ctx, pid); err != nil || !slices.Equal(list, got) {
		t.Errorf("get: %+v %v", list, err)
	}
	// The proxy gets the rules for the endpoint's (unprotected) branch.
	ac, err := e.cpu.AccessControl(ctx, res.Endpoint.ID, "anyone")
	if err != nil || !slices.Equal(ac.AllowedIPs, []string{"198.51.100.1-198.51.100.9", "203.0.113.0/24"}) {
		t.Errorf("access control: %+v %v", ac, err)
	}

	if _, err := e.svc.SetIPAllowlist(ctx, noIdem, pid, nil); err != nil {
		t.Fatal(err)
	}
	if ac, err := e.cpu.AccessControl(ctx, res.Endpoint.ID, "anyone"); err != nil || len(ac.AllowedIPs) != 0 {
		t.Errorf("cleared: %+v %v", ac, err)
	}
	if _, err := e.svc.GetIPAllowlist(ctx, "01939a2c-0000-7000-8000-000000000000"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
}

// Child branches inherit roles, databases and tombstones.
func TestBranchInheritsAccess(t *testing.T) {
	e := newAccessEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	pid, bid := res.Project.ID, res.Branch.ID
	for _, n := range []string{"keep", "drop"} {
		if _, err := e.svc.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: bid, Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.svc.DeleteRole(ctx, noIdem, pid, bid, "drop"); err != nil {
		t.Fatal(err)
	}
	child, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, ParentID: bid, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	roles, _ := e.store.BranchAccess(child.Branch.ID)
	if !slices.Equal(roles, []string{"neondb_owner", "keep"}) {
		t.Errorf("child roles: %v", roles)
	}
	err = e.store.ReadTx(ctx, func(tx core.Tx) error {
		gone, err := tx.ListDeletedRoles(ctx, child.Branch.ID)
		if err != nil || !slices.Equal(gone, []string{"drop"}) {
			t.Errorf("child tombstones: %v %v", gone, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProjectOwnerRole(t *testing.T) {
	e := newAccessEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	if res.Role.Name != "neondb_owner" || res.Password != "pw-1" || res.Role.SCRAMVerifier != "SCRAM-SHA-256$4096:c2FsdA==$1:x" ||
		res.Database.Name != "neondb" || res.Database.Owner != "neondb_owner" {
		t.Errorf("defaults: %+v %+v %q", res.Role, res.Database, res.Password)
	}
	// The first compute pulls them with its spec.
	if !slices.Equal(actions(res.Operations), []core.OperationAction{core.ActionCreateTimeline, core.ActionStartCompute}) {
		t.Errorf("operations: %v", actions(res.Operations))
	}
	roles, dbs := e.store.BranchAccess(res.Branch.ID)
	if !slices.Equal(roles, []string{"neondb_owner"}) || !slices.Equal(dbs, []string{"neondb"}) {
		t.Errorf("branch access: %v %v", roles, dbs)
	}

	// A database name implies its owner's name unless one is given.
	in := control.CreateProjectInput{Name: "app", Limits: testLimits, DatabaseName: "shop"}
	got, err := e.svc.CreateProject(ctx, noIdem, in)
	if err != nil || got.Role.Name != "shop_owner" || got.Database.Owner != "shop_owner" {
		t.Errorf("database name: %+v %v", got.Role, err)
	}
	in.RoleName = "admin"
	if got, err = e.svc.CreateProject(ctx, noIdem, in); err != nil || got.Role.Name != "admin" || got.Database.Owner != "admin" {
		t.Errorf("role name: %+v %v", got.Role, err)
	}

	for _, mod := range []func(*control.CreateProjectInput){
		func(in *control.CreateProjectInput) { in.DatabaseName = "postgres" },
		func(in *control.CreateProjectInput) { in.RoleName = "pg_admin" },
		func(in *control.CreateProjectInput) { in.DatabaseName = strings.Repeat("d", 60) }, // its owner's name is too long
	} {
		in := control.CreateProjectInput{Name: "bad", Limits: testLimits}
		mod(&in)
		if _, err := e.svc.CreateProject(ctx, noIdem, in); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%+v: %v", in, err)
		}
	}

	plain := control.New(e.store, e.jobs, control.Config{RegionID: "local"})
	if _, err := plain.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "x", Limits: testLimits}); err == nil {
		t.Error("CreateProject without RoleSecret succeeded")
	}
}
