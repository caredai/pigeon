package store_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

func TestCoreStoreTelemetryAndPgSettings(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	project := func(name string) core.Project {
		p := core.Project{
			ID: uuid.Must(uuid.NewV7()).String(), Name: name, RegionID: "local", TenantID: pgident.NewTenantID(),
			PgVersion: 19, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.InTx(ctx, func(tx core.Tx) error { return tx.CreateProject(ctx, &p) }); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b, gone := project("a"), project("b"), project("gone")
	in := func(fn func(tx core.Tx) error) {
		t.Helper()
		if err := s.InTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}

	ea := core.TelemetryExport{
		ProjectID: a.ID, OTLPEndpoint: "https://otlp.example.com/otlp", HeaderNames: []string{"Authorization"},
		SealedHeaders: []byte{1, 2, 3}, Metrics: true, Logs: true, CreatedAt: now, UpdatedAt: now,
	}
	in(func(tx core.Tx) error {
		if _, err := tx.GetTelemetryExport(ctx, a.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("missing export: %v", err)
		}
		for _, e := range []core.TelemetryExport{
			ea,
			{ProjectID: b.ID, OTLPEndpoint: "https://b.example.com", Metrics: true, CreatedAt: now, UpdatedAt: now},
			{ProjectID: gone.ID, OTLPEndpoint: "https://g.example.com", Logs: true, CreatedAt: now, UpdatedAt: now},
		} {
			if err := tx.PutTelemetryExport(ctx, &e); err != nil {
				return err
			}
		}
		return tx.SoftDeleteProject(ctx, gone.ID, now)
	})
	// A replace keeps created_at.
	later := now.Add(time.Hour)
	repl := ea
	repl.Logs, repl.CreatedAt, repl.UpdatedAt = false, later, later
	in(func(tx core.Tx) error { return tx.PutTelemetryExport(ctx, &repl) })
	in(func(tx core.Tx) error {
		got, err := tx.GetTelemetryExport(ctx, a.ID)
		if err != nil {
			return err
		}
		want := ea
		want.Logs, want.UpdatedAt = false, later
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v\nwant %+v", got, want)
		}
		list, err := tx.ListTelemetryExports(ctx, "", 10)
		if err != nil {
			return err
		}
		if len(list) != 2 || list[0].ProjectID != a.ID || list[1].ProjectID != b.ID || list[1].HeaderNames != nil {
			t.Errorf("list = %+v", list)
		}
		if page, _ := tx.ListTelemetryExports(ctx, a.ID, 10); len(page) != 1 || page[0].ProjectID != b.ID {
			t.Errorf("page after a = %+v", page)
		}
		if err := tx.DeleteTelemetryExport(ctx, b.ID); err != nil {
			return err
		}
		if err := tx.DeleteTelemetryExport(ctx, b.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("second delete: %v", err)
		}
		return nil
	})
	if err := s.InTx(ctx, func(tx core.Tx) error {
		return tx.PutTelemetryExport(ctx, &core.TelemetryExport{
			ProjectID: uuid.Must(uuid.NewV7()).String(), OTLPEndpoint: "https://x", Metrics: true, CreatedAt: now, UpdatedAt: now,
		})
	}); err == nil {
		t.Error("export of an unknown project stored")
	}

	// Endpoint pg_settings round-trip through create and update.
	tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: a.ID, CreatedAt: now}
	br := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: a.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: tl.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	ep := core.Endpoint{
		ID: "ep-settings", ProjectID: a.ID, BranchID: br.ID, Type: core.EndpointReadWrite,
		Bounds: computeplan.Bounds{Min: 0.25, Max: 2}, State: core.ComputeInit,
		PgSettings: map[string]string{"log_min_duration_statement": "500"}, CreatedAt: now, UpdatedAt: now,
	}
	in(func(tx core.Tx) error {
		if err := tx.CreateTimeline(ctx, &tl); err != nil {
			return err
		}
		if err := tx.CreateBranch(ctx, &br); err != nil {
			return err
		}
		return tx.CreateEndpoint(ctx, &ep)
	})
	in(func(tx core.Tx) error {
		got, err := tx.GetEndpoint(ctx, ep.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got.PgSettings, ep.PgSettings) {
			t.Errorf("created pg_settings = %v", got.PgSettings)
		}
		got.PgSettings = nil
		return tx.UpdateEndpointSettings(ctx, &got)
	})
	in(func(tx core.Tx) error {
		got, err := tx.GetEndpoint(ctx, ep.ID)
		if err == nil && got.PgSettings != nil {
			t.Errorf("cleared pg_settings = %v", got.PgSettings)
		}
		return err
	})
}
