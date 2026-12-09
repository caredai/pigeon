package store_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

func TestCoreStoreAnonymizations(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "anon", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	mainTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	anonTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: mainTL.ID, CreatedAt: now}
	main := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: mainTL.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	an := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "anon", Kind: core.BranchAnonymized,
		ParentID: main.ID, CurrentTimelineID: anonTL.ID, CreatedAt: now, UpdatedAt: now,
	}
	newOp := func(action core.OperationAction) core.Operation {
		return core.Operation{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, BranchID: an.ID, Action: action,
			Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
		}
	}
	initOp, anonOp := newOp(core.ActionInitAnonymization), newOp(core.ActionAnonymizeBranch)
	rules := []core.MaskingRule{
		{DatabaseName: "app", SchemaName: "public", TableName: "users", ColumnName: "email", Function: "anon.dummy_free_email()"},
		{DatabaseName: "app", SchemaName: "public", TableName: "users", ColumnName: "note", Value: "'REDACTED'"},
	}
	a := core.Anonymization{
		BranchID: an.ID, ProjectID: p.ID, SourceBranchID: main.ID, State: core.AnonymizationCreated,
		Rules: rules, RulesPending: true, InitOperationID: initOp.ID, OperationID: anonOp.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	in := func(fn func(tx core.Tx) error) error { return s.InTx(ctx, fn) }
	err := in(func(tx core.Tx) error {
		for _, f := range []func() error{
			func() error { return tx.CreateProject(ctx, &p) },
			func() error { return tx.CreateTimeline(ctx, &mainTL) },
			func() error { return tx.CreateTimeline(ctx, &anonTL) },
			func() error { return tx.CreateBranch(ctx, &main) },
			func() error { return tx.CreateBranch(ctx, &an) },
			func() error { return tx.CreateOperation(ctx, &initOp) },
			func() error { return tx.CreateOperation(ctx, &anonOp) },
			func() error { return tx.CreateAnonymization(ctx, &a) },
		} {
			if err := f(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := in(func(tx core.Tx) error { return tx.CreateAnonymization(ctx, &a) }); !errors.Is(err, core.ErrAlreadyExists) {
		t.Errorf("duplicate: %v", err)
	}
	get := func(want core.Anonymization) {
		t.Helper()
		err := s.ReadTx(ctx, func(tx core.Tx) error {
			got, err := tx.GetAnonymization(ctx, an.ID)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("get:\n got %+v %v\nwant %+v", got, err, want)
			}
			if want.ComputeID != "" {
				got, err := tx.GetAnonymizationByCompute(ctx, want.ComputeID)
				if err != nil || got.BranchID != an.ID {
					t.Errorf("by compute: %+v %v", got, err)
				}
			}
			if _, err := tx.GetAnonymizationByCompute(ctx, "compute-x"); !errors.Is(err, core.ErrNotFound) {
				t.Errorf("by unknown compute: %v", err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	get(a)

	started := now.Add(time.Minute)
	a.State, a.ComputeID, a.RoleVerifier, a.StartedAt, a.UpdatedAt = core.AnonymizationAnonymizing, "compute-anon", "SCRAM-SHA-256$x", &started, started
	a.MaskedLsn = 0x2000028
	if err := in(func(tx core.Tx) error { return tx.UpdateAnonymization(ctx, &a) }); err != nil {
		t.Fatal(err)
	}
	get(a)

	// A failure needs failed_at (the CHECK constraint).
	bad := a
	bad.State = core.AnonymizationError
	if err := in(func(tx core.Tx) error { return tx.UpdateAnonymization(ctx, &bad) }); err == nil {
		t.Error("error state without failed_at was accepted")
	}
	a.Fail(core.AnonymizationError, "duplicate key", now.Add(2*time.Minute))
	a.Rules, a.RulesPending = nil, false
	if err := in(func(tx core.Tx) error { return tx.UpdateAnonymization(ctx, &a) }); err != nil {
		t.Fatal(err)
	}
	a.Rules = []core.MaskingRule{}
	get(a)

	missing := a
	missing.BranchID = main.ID
	if err := in(func(tx core.Tx) error { return tx.UpdateAnonymization(ctx, &missing) }); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("update a missing anonymization: %v", err)
	}
}
