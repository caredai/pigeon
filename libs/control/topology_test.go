package control_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

func shards(tenant pgident.TenantID, count uint8, stripe uint32, nodes ...uint64) core.TenantShards {
	ts := core.TenantShards{TenantID: tenant, Count: count, StripeSize: stripe}
	for i, n := range nodes {
		ts.Shards = append(ts.Shards, core.TenantShard{
			Number: uint8(i), NodeID: n, PageserverURL: "postgres://no_user@ps-" + string(rune('0'+n)) + ":6400",
		})
	}
	return ts
}

func TestNotifyAttach(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	pid, tenant := res.Project.ID, res.Project.TenantID
	replica, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: res.Branch.ID, Type: core.EndpointReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	// A third endpoint stays idle: its next compute pulls the placement.
	_, err = e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: res.Branch.ID, Type: core.EndpointReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	e.setState(t, res.Endpoint.ID, core.ComputeActive, "compute-1")
	e.setState(t, replica.Endpoint.ID, core.ComputeStarting, "compute-2")

	stored := func(tenant pgident.TenantID) (core.TenantShards, error) {
		return control.NewPlacements(e.store).TenantShards(ctx, tenant)
	}
	endpoints := func(ops []core.Operation) []string {
		var ids []string
		for _, op := range ops {
			if op.Action != core.ActionApplyConfig || op.ProjectID != pid {
				t.Errorf("unexpected operation %+v", op)
			}
			ids = append(ids, op.EndpointID)
		}
		slices.Sort(ids)
		return ids
	}
	running := []string{res.Endpoint.ID, replica.Endpoint.ID}
	slices.Sort(running)

	// A tenant Pigeon does not know is recorded and otherwise ignored.
	other := pgident.NewTenantID()
	r, err := e.svc.NotifyAttach(ctx, shards(other, 0, 0, 1))
	if err != nil || !r.Moved || len(r.Operations) != 0 {
		t.Fatalf("unknown tenant: %+v %v", r, err)
	}
	if _, err := stored(other); err != nil {
		t.Fatal(err)
	}

	// The first placement reaches every running compute, replicas too,
	// even behind an unfinished apply_config of the primary.
	if _, err := e.svc.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: res.Branch.ID, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	r, err = e.svc.NotifyAttach(ctx, shards(tenant, 0, 0, 1))
	if err != nil || !r.Moved || !slices.Equal(endpoints(r.Operations), running) {
		t.Fatalf("first: %+v %v", r, err)
	}
	e.checkJobs(t, pid)
	jobs := len(e.store.Jobs())

	// storage_controller retries: a repeat schedules nothing.
	r, err = e.svc.NotifyAttach(ctx, shards(tenant, 0, 0, 1))
	if err != nil || r.Moved || len(r.Operations) != 0 || len(e.store.Jobs()) != jobs {
		t.Fatalf("repeat: %+v %v", r, err)
	}
	// So does a new preferred AZ alone, which is still recorded.
	az := shards(tenant, 0, 0, 1)
	az.PreferredAZ = "az-2"
	r, err = e.svc.NotifyAttach(ctx, az)
	if got, gerr := stored(tenant); err != nil || r.Moved || len(r.Operations) != 0 || gerr != nil || got.PreferredAZ != "az-2" {
		t.Fatalf("preferred AZ: %+v %v; stored %+v %v", r, err, got, gerr)
	}

	// A split moves the tenant.
	split := shards(tenant, 2, 2048, 2, 1)
	r, err = e.svc.NotifyAttach(ctx, split)
	if err != nil || !r.Moved || !slices.Equal(endpoints(r.Operations), running) {
		t.Fatalf("split: %+v %v", r, err)
	}
	got, err := stored(tenant)
	if err != nil || got.Count != 2 || got.StripeSize != 2048 || got.Shards[1].NodeID != 1 {
		t.Fatalf("stored split: %+v %v", got, err)
	}

	// An incomplete or malformed placement is rejected.
	for _, bad := range []core.TenantShards{
		shards(tenant, 2, 2048, 1),
		shards(tenant, 0, 2048, 1),
		shards(tenant, 1, 0, 1),
		{TenantID: tenant, Shards: []core.TenantShard{{NodeID: 1, PageserverURL: "ps-1:6400"}}},
	} {
		if _, err := e.svc.NotifyAttach(ctx, bad); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		}
	}

	// A deleted project's computes get nothing, even before
	// suspend_project stopped them.
	e.store.FinishOperations()
	if _, err := e.svc.DeleteProject(ctx, noIdem, pid); err != nil {
		t.Fatal(err)
	}
	r, err = e.svc.NotifyAttach(ctx, shards(tenant, 0, 0, 3))
	if err != nil || !r.Moved || len(r.Operations) != 0 {
		t.Fatalf("deleted project: %+v %v", r, err)
	}
}
