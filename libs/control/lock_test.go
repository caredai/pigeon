package control

import (
	"slices"
	"testing"

	"github.com/caredai/pigeon/libs/core"
)

func TestLockConflicts(t *testing.T) {
	proj := func(m LockMode) Lock { return Lock{Mode: m} }
	br := func(b string, m LockMode) Lock { return Lock{BranchID: b, Mode: m} }
	ep := func(b, e string, m LockMode) Lock { return Lock{BranchID: b, EndpointID: e, Mode: m} }
	cases := []struct {
		name string
		a, b Lock
		want bool
	}{
		{"project X vs project S", proj(Exclusive), proj(Shared), true},
		{"project S vs project S", proj(Shared), proj(Shared), false},
		{"project X vs endpoint X", proj(Exclusive), ep("b", "e", Exclusive), true},
		{"project S vs branch X", proj(Shared), br("b", Exclusive), false},
		{"branch X vs same branch S", br("b", Exclusive), br("b", Shared), true},
		{"branch S vs same branch S", br("b", Shared), br("b", Shared), false},
		{"branch X vs other branch X", br("b", Exclusive), br("c", Exclusive), false},
		{"branch X vs its endpoint X", br("b", Exclusive), ep("b", "e", Exclusive), true},
		{"branch S vs its endpoint X", br("b", Shared), ep("b", "e", Exclusive), false},
		{"endpoint X vs same endpoint X", ep("b", "e", Exclusive), ep("b", "e", Exclusive), true},
		{"endpoint X vs sibling endpoint X", ep("b", "e", Exclusive), ep("b", "f", Exclusive), false},
	}
	for _, c := range cases {
		if got := c.a.Conflicts(c.b); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
		if got := c.b.Conflicts(c.a); got != c.want {
			t.Errorf("%s (reversed): got %v", c.name, got)
		}
	}
}

// TestConflictMatrix checks pairs of Operations: a running one and a new
// one in the same project.
func TestConflictMatrix(t *testing.T) {
	type opSpec struct {
		action           core.OperationAction
		branch, endpoint string
		parent           string
	}
	op := func(a core.OperationAction, b, e string) opSpec { return opSpec{action: a, branch: b, endpoint: e} }
	child := func(b, parent string) opSpec {
		return opSpec{action: core.ActionCreateTimeline, branch: b, parent: parent}
	}
	reset := func(b, source string) opSpec {
		return opSpec{action: core.ActionRestoreBranch, branch: b, parent: source}
	}
	cases := []struct {
		name             string
		running, request opSpec
		want             bool
	}{
		{"branch from a branch being created", child("c", "main"), child("d", "c"), true},
		{"two children of one parent", child("c", "main"), child("d", "main"), false},
		{"start compute of a parent during branching", child("c", "main"), op(core.ActionStartCompute, "main", "ep-a"), false},
		{"start compute on a branch being created", child("c", "main"), op(core.ActionStartCompute, "c", "ep-c"), true},
		{"delete a parent being branched", child("c", "main"), op(core.ActionDeleteTimeline, "main", ""), true},
		{"restore a parent being branched", child("c", "main"), op(core.ActionRestoreBranch, "main", ""), true},
		{"reset while the parent restores", reset("c", "main"), reset("main", "main"), true},
		{"two resets from one parent", reset("c", "main"), reset("d", "main"), false},
		{"restart during a reset", reset("c", "main"), op(core.ActionRestartCompute, "c", "ep-c"), true},
		{"parent compute during a reset", reset("c", "main"), op(core.ActionStartCompute, "main", "ep-a"), false},
		{"two configs of one endpoint", op(core.ActionApplyConfig, "b", "ep-a"), op(core.ActionRestartCompute, "b", "ep-a"), true},
		{"primary and replica", op(core.ActionRestartCompute, "b", "ep-a"), op(core.ActionStartCompute, "b", "ep-r"), false},
		{"compute on another branch", op(core.ActionStartCompute, "b", "ep-a"), op(core.ActionArchiveTimeline, "c", ""), false},
		{"archive while a compute starts", op(core.ActionStartCompute, "b", "ep-a"), op(core.ActionArchiveTimeline, "b", ""), true},
		{"tenant config during branch work", op(core.ActionCreateTimeline, "b", ""), op(core.ActionTenantConfig, "", ""), false},
		{"two tenant configs", op(core.ActionTenantConfig, "", ""), op(core.ActionTenantConfig, "", ""), false},
		{"suspend project during tenant config", op(core.ActionTenantConfig, "", ""), op(core.ActionSuspendProject, "", ""), true},
		{"delete tenant during compute start", op(core.ActionStartCompute, "b", "ep-a"), op(core.ActionDeleteTenant, "", ""), true},
		{"unknown action locks the project", op("future_action", "b", ""), op(core.ActionStartCompute, "c", "ep-c"), true},
	}
	for _, c := range cases {
		run := core.Operation{Action: c.running.action, BranchID: c.running.branch, EndpointID: c.running.endpoint}
		req := core.Operation{Action: c.request.action, BranchID: c.request.branch, EndpointID: c.request.endpoint}
		got := anyConflict(LocksFor(run, c.running.parent), LocksFor(req, c.request.parent))
		if got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSchemaOnlyLocks(t *testing.T) {
	op := core.Operation{Action: core.ActionCreateSchemaBranch, BranchID: "b"}
	got := LocksFor(op, "src")
	want := []Lock{{BranchID: "b", Mode: Exclusive}, {BranchID: "src", Mode: Shared}}
	if !slices.Equal(got, want) {
		t.Fatalf("locks %+v", got)
	}
	if got := LocksFor(op, ""); len(got) != 1 {
		t.Fatalf("without source: %+v", got)
	}
}
