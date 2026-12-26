package control_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

func TestCreateEndpoint(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	pid, bid := res.Project.ID, res.Branch.ID

	if _, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: bid}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Errorf("second primary: %v", err)
	}
	var replicas []core.Endpoint
	for range 2 {
		r, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{
			ProjectID: pid, BranchID: bid, Type: core.EndpointReadOnly,
			ComputeSettings: control.ComputeSettings{SuspendTimeoutSeconds: ptr(int64(-1))},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := pgident.ValidateEndpointID(r.Endpoint.ID); err != nil {
			t.Error(err)
		}
		if r.Endpoint.SuspendTimeoutSeconds != -1 || r.Endpoint.Bounds != res.Project.Defaults.Bounds {
			t.Errorf("replica %+v", r.Endpoint)
		}
		if got := actions(r.Operations); !slices.Equal(got, []core.OperationAction{core.ActionStartCompute}) {
			t.Errorf("operations %v", got)
		}
		replicas = append(replicas, r.Endpoint)
	}
	if _, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: bid, Type: core.EndpointReadOnly}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Errorf("third replica: %v", err)
	}
	cases := []struct {
		name string
		in   control.CreateEndpointInput
		want error
	}{
		{"bad type", control.CreateEndpointInput{Type: "writer"}, core.ErrInvalidArgument},
		{"bad bounds", control.CreateEndpointInput{Type: core.EndpointReadOnly, ComputeSettings: control.ComputeSettings{Bounds: computeplan.Bounds{Min: 0.3, Max: 1}}}, core.ErrInvalidArgument},
		{"unknown branch", control.CreateEndpointInput{BranchID: "0193a2b4-0000-7000-8000-000000000000"}, core.ErrNotFound},
	}
	for _, c := range cases {
		c.in.ProjectID = pid
		if c.in.BranchID == "" {
			c.in.BranchID = bid
		}
		if _, err := e.svc.CreateEndpoint(ctx, noIdem, c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}

	all, err := e.svc.ListEndpoints(ctx, pid, "")
	if err != nil || len(all) != 3 {
		t.Fatalf("list: %d %v", len(all), err)
	}
	got, err := e.svc.GetEndpoint(ctx, pid, replicas[0].ID)
	if err != nil || got.ID != replicas[0].ID {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := e.svc.GetEndpoint(ctx, pid, "not-an-endpoint"); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("malformed ID: %v", err)
	}
	e.checkJobs(t, pid)
}

func TestUpdateEndpoint(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	pid, primary := res.Project.ID, res.Endpoint
	r, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: res.Branch.ID, Type: core.EndpointReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()

	type step struct {
		name    string
		id      string
		in      control.UpdateEndpointInput
		want    []core.OperationAction
		wantErr error
	}
	steps := []step{
		{"no change", primary.ID, control.UpdateEndpointInput{Bounds: &primary.Bounds}, nil, nil},
		{"suspend timeout reloads", primary.ID, control.UpdateEndpointInput{SuspendTimeoutSeconds: ptr(int64(600))}, []core.OperationAction{core.ActionApplyConfig}, nil},
		// A second change of the same endpoint waits for the first.
		{"busy", primary.ID, control.UpdateEndpointInput{SuspendTimeoutSeconds: ptr(int64(900))}, nil, control.ErrLocked},
		{"finish", "", control.UpdateEndpointInput{}, nil, nil},
		// max_connections depends on max_cu: restart the primary and its
		// replica.
		{
			"max_cu restarts", primary.ID,
			control.UpdateEndpointInput{Bounds: &computeplan.Bounds{Min: 0.25, Max: 4}},
			[]core.OperationAction{core.ActionRestartCompute, core.ActionRestartCompute},
			nil,
		},
		{"finish", "", control.UpdateEndpointInput{}, nil, nil},
		// A replica's own size change restarts only itself.
		{
			"replica max_cu", r.Endpoint.ID,
			control.UpdateEndpointInput{Bounds: &computeplan.Bounds{Min: 0.25, Max: 4}},
			[]core.OperationAction{core.ActionRestartCompute},
			nil,
		},
		{"finish", "", control.UpdateEndpointInput{}, nil, nil},
		// Shrinking max_cu without changing max_connections resizes live.
		{
			"max_cu shrink resizes live", primary.ID,
			control.UpdateEndpointInput{Bounds: &computeplan.Bounds{Min: 0.25, Max: 2}},
			[]core.OperationAction{core.ActionApplyConfig},
			nil,
		},
		{"finish", "", control.UpdateEndpointInput{}, nil, nil},
		// Restore primary to max_cu=4 for the final assertion.
		{
			"max_cu grow restarts again", primary.ID,
			control.UpdateEndpointInput{Bounds: &computeplan.Bounds{Min: 0.25, Max: 4}},
			[]core.OperationAction{core.ActionRestartCompute, core.ActionRestartCompute},
			nil,
		},
		{"above limit", primary.ID, control.UpdateEndpointInput{Bounds: &computeplan.Bounds{Min: 4, Max: 12}}, nil, core.ErrLimitExceeded},
		{"bad suspend", primary.ID, control.UpdateEndpointInput{SuspendTimeoutSeconds: ptr(int64(30))}, nil, core.ErrInvalidArgument},
	}
	for _, s := range steps {
		if s.id == "" {
			e.store.FinishOperations()
			continue
		}
		s.in.ProjectID, s.in.EndpointID = pid, s.id
		up, err := e.svc.UpdateEndpoint(ctx, noIdem, s.in)
		if !errors.Is(err, s.wantErr) {
			t.Fatalf("%s: %v, want %v", s.name, err, s.wantErr)
		}
		if err != nil {
			continue
		}
		if got := actions(up.Operations); !slices.Equal(got, s.want) && len(got)+len(s.want) > 0 {
			t.Errorf("%s: operations %v, want %v", s.name, got, s.want)
		}
	}
	got, err := e.svc.GetEndpoint(ctx, pid, primary.ID)
	if err != nil || got.Bounds.Max != 4 || got.SuspendTimeoutSeconds != 600 {
		t.Errorf("primary after updates: %+v %v", got, err)
	}
	e.checkJobs(t, pid)
}

func TestDeleteEndpoint(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID
	del, err := e.svc.DeleteEndpoint(ctx, noIdem, pid, res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(del.Operations); !slices.Equal(got, []core.OperationAction{core.ActionSuspendCompute}) {
		t.Errorf("operations %v", got)
	}
	if _, err := e.svc.DeleteEndpoint(ctx, noIdem, pid, res.Endpoint.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("delete twice: %v", err)
	}
	// The branch may get a new primary while the old one is suspending.
	if _, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: res.Branch.ID}); err != nil {
		t.Errorf("new primary: %v", err)
	}
}
