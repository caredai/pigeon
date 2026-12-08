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

func TestCoreStoreDataAPI(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	in := func(fn func(tx core.Tx) error) {
		t.Helper()
		if err := s.InTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "p", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	br := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: tl.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	in(func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &p); err != nil {
			return err
		}
		if err := tx.CreateTimeline(ctx, &tl); err != nil {
			return err
		}
		return tx.CreateBranch(ctx, &br)
	})

	d := core.DataAPI{
		BranchID: br.ID, ProjectID: p.ID, Database: "neondb", ProviderName: "Test",
		JWKSURLs: []string{"https://idp.example.com/.well-known/jwks.json"}, JWKS: []byte(`{"keys":[]}`),
		JWTAudience: "app", Schemas: []string{"public", "api"}, AnonRole: core.DataAPIAnonymousRole, MaxRows: 100,
		Status: core.DataAPIProvisioning, Generation: 1,
		AuthenticatorVerifier: "SCRAM-SHA-256$a", SealedAuthenticatorPassword: []byte{1},
		AdminVerifier: "SCRAM-SHA-256$b", SealedAdminPassword: []byte{2}, CreatedAt: now, UpdatedAt: now,
	}
	in(func(tx core.Tx) error {
		if _, err := tx.GetDataAPI(ctx, br.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("missing data api: %v", err)
		}
		return tx.PutDataAPI(ctx, &d)
	})
	later := now.Add(time.Hour)
	repl := d
	repl.JWKSURLs, repl.Generation, repl.SchemaAutoReload, repl.CreatedAt, repl.UpdatedAt = nil, 2, true, later, later
	in(func(tx core.Tx) error { return tx.PutDataAPI(ctx, &repl) })
	in(func(tx core.Tx) error {
		got, err := tx.GetDataAPI(ctx, br.ID)
		if err != nil {
			return err
		}
		want := repl
		want.CreatedAt = now
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v\nwant %+v", got, want)
		}
		// A stale generation does not overwrite the status.
		if ok, err := tx.SetDataAPIStatus(ctx, br.ID, 1, core.DataAPIReady, "", later); err != nil || ok {
			t.Errorf("stale status: %v %v", ok, err)
		}
		if ok, err := tx.SetDataAPIStatus(ctx, br.ID, 2, core.DataAPIFailed, "boom", later); err != nil || !ok {
			t.Errorf("status: %v %v", ok, err)
		}
		list, err := tx.ListDataAPIs(ctx, p.ID)
		if err != nil {
			return err
		}
		if len(list) != 1 || list[0].Status != core.DataAPIFailed || list[0].Error != "boom" {
			t.Errorf("list = %+v", list)
		}
		if err := tx.DeleteDataAPI(ctx, br.ID); err != nil {
			return err
		}
		if err := tx.DeleteDataAPI(ctx, br.ID); err != nil {
			t.Errorf("second delete: %v", err)
		}
		_, err = tx.GetDataAPI(ctx, br.ID)
		if !errors.Is(err, core.ErrNotFound) {
			t.Errorf("deleted data api: %v", err)
		}
		return nil
	})
	// Neither key source violates the table's check.
	bad := d
	bad.JWKSURLs, bad.JWKS = nil, nil
	if err := s.InTx(ctx, func(tx core.Tx) error { return tx.PutDataAPI(ctx, &bad) }); err == nil {
		t.Error("data api without keys stored")
	}
}
