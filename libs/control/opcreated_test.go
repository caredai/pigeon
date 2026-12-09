package control_test

import (
	"context"
	"errors"
	"testing"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

func TestOnOperationCreated(t *testing.T) {
	ctx := context.Background()
	st, jobs := controltest.NewStore(), &controltest.Jobs{}
	var seen []core.Operation
	svc := control.New(st, jobs, control.Config{
		RegionID: "local", RoleSecret: controltest.RoleSecret(),
		OnOperationCreated: func(_ context.Context, _ core.Tx, op core.Operation) error {
			seen = append(seen, op)
			return nil
		},
	})
	res, err := svc.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "demo", Limits: testLimits})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 || len(seen) != len(res.Operations) {
		t.Fatalf("hook saw %d operations, created %d", len(seen), len(res.Operations))
	}
	for i, op := range seen {
		if op.ID != res.Operations[i].ID || op.Status != core.OperationScheduling || op.ProjectID != res.Project.ID {
			t.Errorf("hook op %d: %+v", i, op)
		}
	}

	boom := errors.New("boom")
	failing := control.New(st, jobs, control.Config{
		RegionID: "local", RoleSecret: controltest.RoleSecret(),
		OnOperationCreated: func(context.Context, core.Tx, core.Operation) error { return boom },
	})
	if _, err := failing.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "other", Limits: testLimits}); !errors.Is(err, boom) {
		t.Fatalf("CreateProject with a failing hook: %v", err)
	}
}
