package store_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

func TestCoreStoreTimelineSafekeepers(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	tenant, timeline := pgident.NewTenantID(), pgident.NewTimelineID()

	get := func(tl pgident.TimelineID) (core.TimelineSafekeepers, error) {
		var ts core.TimelineSafekeepers
		err := s.ReadTx(ctx, func(tx core.Tx) error {
			var err error
			ts, err = tx.GetTimelineSafekeepers(ctx, tl)
			return err
		})
		return ts, err
	}
	put := func(ts *core.TimelineSafekeepers) error {
		return s.InTx(ctx, func(tx core.Tx) error { return tx.PutTimelineSafekeepers(ctx, ts) })
	}
	if _, err := get(timeline); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("before any notification: %v", err)
	}

	// Safekeepers arrive in any order and come back by node ID.
	first := core.TimelineSafekeepers{
		TenantID: tenant, TimelineID: timeline, Generation: 1, UpdatedAt: now,
		Safekeepers: []core.TimelineSafekeeper{{NodeID: 3, Addr: "sk-3:5454"}, {NodeID: 1, Addr: "sk-1:5454"}, {NodeID: 2, Addr: "sk-2:5454"}},
	}
	if err := put(&first); err != nil {
		t.Fatal(err)
	}
	got, err := get(timeline)
	if err != nil || !reflect.DeepEqual(got, first) || got.Safekeepers[0].NodeID != 1 {
		t.Fatalf("first: %+v %v", got, err)
	}

	// A migration replaces every row.
	moved := core.TimelineSafekeepers{
		TenantID: tenant, TimelineID: timeline, Generation: 4, UpdatedAt: now.Add(time.Minute),
		Safekeepers: []core.TimelineSafekeeper{{NodeID: 1, Addr: "sk-1:5454"}, {NodeID: 4, Addr: "sk-4:5454"}},
	}
	if err := put(&moved); err != nil {
		t.Fatal(err)
	}
	if got, err := get(timeline); err != nil || !reflect.DeepEqual(got, moved) {
		t.Fatalf("moved: %+v %v", got, err)
	}

	// An invalid set is rejected and leaves the stored one alone.
	for _, bad := range []core.TimelineSafekeepers{
		{TenantID: tenant, TimelineID: timeline, Generation: 0, Safekeepers: moved.Safekeepers},
		{TenantID: tenant, TimelineID: timeline, Generation: 5},
		{TenantID: tenant, TimelineID: timeline, Generation: 5, Safekeepers: []core.TimelineSafekeeper{{NodeID: 1, Addr: "a:1"}, {NodeID: 1, Addr: "b:1"}}},
		{TenantID: tenant, TimelineID: timeline, Generation: 5, Safekeepers: []core.TimelineSafekeeper{{NodeID: 1}}},
	} {
		if err := put(&bad); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if got, err := get(timeline); err != nil || got.Generation != 4 {
		t.Fatalf("after the rejected writes: %+v %v", got, err)
	}
	// Other timelines are separate.
	if _, err := get(pgident.NewTimelineID()); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("other timeline: %v", err)
	}
}
