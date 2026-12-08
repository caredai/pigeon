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

func safekeepers(tenant pgident.TenantID, timeline pgident.TimelineID, gen uint32, nodes ...uint64) core.TimelineSafekeepers {
	ts := core.TimelineSafekeepers{TenantID: tenant, TimelineID: timeline, Generation: gen}
	for _, n := range nodes {
		ts.Safekeepers = append(ts.Safekeepers, core.TimelineSafekeeper{NodeID: n, Addr: "sk-" + string(rune('0'+n)) + ":5454"})
	}
	return ts
}

func TestNotifySafekeepers(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	pid, tenant, timeline := res.Project.ID, res.Project.TenantID, res.Branch.CurrentTimelineID
	replica, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: res.Branch.ID, Type: core.EndpointReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	// A compute on another branch, which has its own timeline, is left
	// alone.
	dev, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "dev", Endpoint: &control.ComputeSettings{}})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	e.setState(t, res.Endpoint.ID, core.ComputeActive, "compute-1")
	e.setState(t, replica.Endpoint.ID, core.ComputeStarting, "compute-2")
	e.setState(t, dev.Endpoints[0].ID, core.ComputeActive, "compute-3")

	stored := func(tl pgident.TimelineID) (core.TimelineSafekeepers, error) {
		return control.NewPlacements(e.store).TimelineSafekeepers(ctx, tl)
	}
	endpoints := func(ops []core.Operation) []string {
		var ids []string
		for _, op := range ops {
			if op.Action != core.ActionApplyConfig || op.ProjectID != pid || op.BranchID != res.Branch.ID {
				t.Errorf("unexpected operation %+v", op)
			}
			ids = append(ids, op.EndpointID)
		}
		slices.Sort(ids)
		return ids
	}
	running := []string{res.Endpoint.ID, replica.Endpoint.ID}
	slices.Sort(running)

	// A timeline of a tenant Pigeon does not know is recorded and
	// otherwise ignored.
	other := safekeepers(pgident.NewTenantID(), pgident.NewTimelineID(), 1, 1)
	r, err := e.svc.NotifySafekeepers(ctx, other)
	if err != nil || !r.Changed || len(r.Operations) != 0 {
		t.Fatalf("unknown tenant: %+v %v", r, err)
	}
	if _, err := stored(other.TimelineID); err != nil {
		t.Fatal(err)
	}

	// The first set reaches every running compute of the timeline.
	r, err = e.svc.NotifySafekeepers(ctx, safekeepers(tenant, timeline, 1, 1, 2, 3))
	if err != nil || !r.Changed || !slices.Equal(endpoints(r.Operations), running) {
		t.Fatalf("first: %+v %v", r, err)
	}
	e.checkJobs(t, pid)
	jobs := len(e.store.Jobs())

	// A repeat, or an older generation that arrives late, changes nothing.
	for _, n := range []core.TimelineSafekeepers{
		safekeepers(tenant, timeline, 1, 1, 2, 3),
		safekeepers(tenant, timeline, 1, 4, 5, 6),
	} {
		r, err = e.svc.NotifySafekeepers(ctx, n)
		if err != nil || r.Changed || len(r.Operations) != 0 || len(e.store.Jobs()) != jobs {
			t.Fatalf("repeat: %+v %v", r, err)
		}
	}

	// A migration: the joint configuration, then the new members.
	r, err = e.svc.NotifySafekeepers(ctx, safekeepers(tenant, timeline, 3, 1, 2, 3, 4))
	if err != nil || !r.Changed || !slices.Equal(endpoints(r.Operations), running) {
		t.Fatalf("joint: %+v %v", r, err)
	}
	r, err = e.svc.NotifySafekeepers(ctx, safekeepers(tenant, timeline, 2, 1, 2, 3))
	if err != nil || r.Changed {
		t.Fatalf("stale generation after a newer one: %+v %v", r, err)
	}
	r, err = e.svc.NotifySafekeepers(ctx, safekeepers(tenant, timeline, 4, 2, 3, 4))
	if err != nil || !r.Changed || len(r.Operations) != 2 {
		t.Fatalf("new members: %+v %v", r, err)
	}
	got, err := stored(timeline)
	if err != nil || got.Generation != 4 || !slices.Equal(got.Addrs(), []string{"sk-2:5454", "sk-3:5454", "sk-4:5454"}) {
		t.Fatalf("stored: %+v %v", got, err)
	}

	// A malformed set is rejected.
	for _, bad := range []core.TimelineSafekeepers{
		safekeepers(tenant, timeline, 0, 1),
		safekeepers(tenant, timeline, 5),
		safekeepers(tenant, timeline, 5, 1, 1),
	} {
		if _, err := e.svc.NotifySafekeepers(ctx, bad); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		}
	}

	// A deleted project's computes get nothing.
	e.store.FinishOperations()
	if _, err := e.svc.DeleteProject(ctx, noIdem, pid); err != nil {
		t.Fatal(err)
	}
	r, err = e.svc.NotifySafekeepers(ctx, safekeepers(tenant, timeline, 5, 1))
	if err != nil || !r.Changed || len(r.Operations) != 0 {
		t.Fatalf("deleted project: %+v %v", r, err)
	}
}
