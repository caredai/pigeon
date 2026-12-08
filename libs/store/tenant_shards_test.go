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

func TestCoreStoreTenantShards(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	tenant := pgident.NewTenantID()

	get := func() (core.TenantShards, error) {
		var ts core.TenantShards
		err := s.ReadTx(ctx, func(tx core.Tx) error {
			var err error
			ts, err = tx.GetTenantShards(ctx, tenant)
			return err
		})
		return ts, err
	}
	put := func(ts *core.TenantShards) error {
		return s.InTx(ctx, func(tx core.Tx) error { return tx.PutTenantShards(ctx, ts) })
	}
	if _, err := get(); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("before any notification: %v", err)
	}

	unsharded := core.TenantShards{
		TenantID: tenant, PreferredAZ: "az-1", UpdatedAt: now,
		Shards: []core.TenantShard{{NodeID: 1, PageserverURL: "postgres://no_user@ps-1:6400"}},
	}
	if err := put(&unsharded); err != nil {
		t.Fatal(err)
	}
	if got, err := get(); err != nil || !reflect.DeepEqual(got, unsharded) {
		t.Fatalf("unsharded: %+v %v", got, err)
	}

	// A split replaces every row; shards arrive in any order.
	split := core.TenantShards{
		TenantID: tenant, Count: 4, StripeSize: 2048, UpdatedAt: now.Add(time.Minute),
		Shards: []core.TenantShard{
			{Number: 2, NodeID: 1, PageserverURL: "postgres://no_user@ps-1:6400"},
			{Number: 0, NodeID: 2, PageserverURL: "postgres://no_user@ps-2:6400"},
			{Number: 3, NodeID: 2, PageserverURL: "postgres://no_user@ps-2:6400"},
			{Number: 1, NodeID: 1, PageserverURL: "postgres://no_user@ps-1:6400"},
		},
	}
	if err := put(&split); err != nil {
		t.Fatal(err)
	}
	got, err := get()
	if err != nil || !reflect.DeepEqual(got, split) || got.Shards[0].Number != 0 || got.Shards[3].Number != 3 {
		t.Fatalf("split: %+v %v", got, err)
	}
	if !got.SamePlacement(&split) || got.SamePlacement(&unsharded) {
		t.Fatal("SamePlacement")
	}

	// An incomplete set is rejected and leaves the stored one alone.
	bad := split
	bad.Shards = bad.Shards[:3]
	if err := put(&bad); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("incomplete: %v", err)
	}
	if got, err := get(); err != nil || len(got.Shards) != 4 {
		t.Fatalf("after the rejected write: %+v %v", got, err)
	}

	// The project of a tenant.
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "p", RegionID: "local", TenantID: tenant,
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	err = s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &p); err != nil {
			return err
		}
		got, err := tx.GetProjectByTenant(ctx, tenant)
		if err != nil || got.ID != p.ID {
			t.Errorf("project by tenant: %+v %v", got, err)
		}
		if _, err := tx.GetProjectByTenant(ctx, pgident.NewTenantID()); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("unknown tenant: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
