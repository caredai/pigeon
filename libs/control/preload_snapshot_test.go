package control_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/pgident"
)

func TestProjectPreloadAndCronDatabaseName(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStore()
	svc := control.New(st, &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})

	proj, err := svc.CreateProject(ctx, control.Idempotency{}, control.CreateProjectInput{
		Name:             "preload-test",
		PreloadLibraries: []string{"pg_stat_statements", "pg_cron"},
		CronDatabaseName: "appdb",
	})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()

	if len(proj.Project.PreloadLibraries) != 2 || proj.Project.CronDatabaseName != "appdb" {
		t.Fatalf("unexpected project settings: %+v", proj.Project)
	}

	rt := controltest.NewRuntime()
	computes := control.NewComputes(st, rt, control.ComputesConfig{SpecURL: "http://pigeon.test"})
	wake, err := computes.WakeCompute(ctx, proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := computes.ComputeConfig(ctx, wake.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	if cc.Settings["cron.database_name"] != "appdb" {
		t.Errorf("cron.database_name = %q, want appdb", cc.Settings["cron.database_name"])
	}
	if len(cc.Project.PreloadLibraries) != 2 {
		t.Errorf("PreloadLibraries = %v, want 2 libs", cc.Project.PreloadLibraries)
	}

	// Updating cron_database_name schedules a restart for the active compute.
	newCronDB := "analytics"
	upd, err := svc.UpdateProject(ctx, control.Idempotency{}, control.UpdateProjectInput{
		ProjectID:        proj.Project.ID,
		CronDatabaseName: &newCronDB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if upd.Project.CronDatabaseName != "analytics" {
		t.Errorf("updated CronDatabaseName = %q", upd.Project.CronDatabaseName)
	}
	foundRestart := false
	for _, op := range upd.Operations {
		if op.Action == core.ActionRestartCompute && op.EndpointID == proj.Endpoint.ID {
			foundRestart = true
		}
	}
	if !foundRestart {
		t.Errorf("expected restart_compute op on cron_database_name change, got %+v", upd.Operations)
	}
}

func TestScheduledSnapshotIncrementalSize(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	createScheduled := func(id string, logicalSize int64, createdAt time.Time) core.Snapshot {
		t.Helper()
		e.st.LogicalSize = func(pgident.TimelineID) int64 { return logicalSize }
		tlID := pgident.NewTimelineID()
		opID := "op-" + id
		sn := core.Snapshot{
			ID: id, ProjectID: pid, SourceBranchID: main.ID,
			Name: id, Frequency: core.BackupDaily, TimelineID: tlID,
			OperationID: opID, State: core.SnapshotCreating, CreatedAt: createdAt,
		}
		op := core.Operation{
			ID: opID, ProjectID: pid, BranchID: main.ID,
			Action: core.ActionCreateSnapshot, Status: core.OperationScheduling,
			CreatedAt: createdAt, UpdatedAt: createdAt,
		}
		if err := e.store.InTx(ctx, func(tx core.Tx) error {
			if err := tx.CreateOperation(ctx, &op); err != nil {
				return err
			}
			if err := tx.CreateTimeline(ctx, &core.Timeline{
				ID: tlID, ProjectID: pid, AncestorTimelineID: main.CurrentTimelineID,
				CreatedAt: createdAt,
			}); err != nil {
				return err
			}
			return tx.CreateSnapshot(ctx, &sn)
		}); err != nil {
			t.Fatal(err)
		}
		if err := runStorageOp(t, e.ops, op); err != nil {
			t.Fatal(err)
		}
		e.store.FinishOperations()
		got, err := e.svc.GetSnapshot(ctx, pid, id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	got1 := createScheduled("snap-1", 100<<20, now)
	got2 := createScheduled("snap-2", 125<<20, now.Add(24*time.Hour))

	if got1.IncrementalSize == nil || *got1.IncrementalSize != 100<<20 {
		t.Errorf("snap1 incremental = %v, want %d", got1.IncrementalSize, 100<<20)
	}
	if got2.IncrementalSize == nil || *got2.IncrementalSize != 25<<20 {
		t.Errorf("snap2 incremental = %v, want %d", got2.IncrementalSize, 25<<20)
	}
}

func TestDataAPIMultiAudienceAndEndpointJWKS(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStore()
	box, err := crypto.NewEnvelope(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	svc := control.New(st, &controltest.Jobs{}, control.Config{
		RegionID: "local", RoleSecret: controltest.RoleSecret(), Secrets: box, DataAPIURL: "https://data.test",
	})
	proj, err := svc.CreateProject(ctx, control.Idempotency{}, control.CreateProjectInput{Name: "da-aud"})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()

	signer, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	jwksJSON, err := json.Marshal(crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.EnableDataAPI(ctx, control.Idempotency{}, control.EnableDataAPIInput{
		ProjectID:    proj.Project.ID,
		BranchID:     proj.Branch.ID,
		ProviderName: "multi-idp",
		JWKSURLs:     []string{"https://idp1.example/jwks.json", "https://idp2.example/jwks.json"},
		JWKS:         jwksJSON,
		JWTAudiences: []string{"web", "mobile"},
		Schemas:      []string{"public"},
		AnonRole:     core.DataAPIAnonymousRole,
		MaxRows:      500,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.DataAPI.JWTAudience != "web" {
		t.Errorf("primary JWTAudience = %q, want web", res.DataAPI.JWTAudience)
	}
	if got := res.DataAPI.EffectiveAudiences(); len(got) != 2 || got[0] != "web" || got[1] != "mobile" {
		t.Errorf("EffectiveAudiences = %v, want [web mobile]", got)
	}

	computes := control.NewComputes(st, controltest.NewRuntime(), control.ComputesConfig{SpecURL: "http://pigeon.test"})
	gotJWKS, err := computes.EndpointJWKS(ctx, proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotJWKS.JWKSURLs) != 2 || len(gotJWKS.EffectiveAudiences()) != 2 {
		t.Errorf("EndpointJWKS = %+v", gotJWKS)
	}
}

func TestTelemetryExportProtocols(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStore()
	box, err := crypto.NewEnvelope(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	svc := control.New(st, &controltest.Jobs{}, control.Config{
		RegionID: "local", RoleSecret: controltest.RoleSecret(), Secrets: box,
	})
	proj, err := svc.CreateProject(ctx, control.Idempotency{}, control.CreateProjectInput{Name: "tel-proto"})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()

	// Reject unknown protocol.
	if _, err := svc.SetTelemetryExport(ctx, control.Idempotency{}, control.SetTelemetryExportInput{
		ProjectID:    proj.Project.ID,
		OTLPEndpoint: "https://intake.datadoghq.com",
		Protocol:     core.TelemetryProtocol("unknown"),
		Metrics:      true,
	}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("unknown protocol: got %v, want ErrInvalidArgument", err)
	}

	// Datadog protocol persists and round-trips.
	res, err := svc.SetTelemetryExport(ctx, control.Idempotency{}, control.SetTelemetryExportInput{
		ProjectID:    proj.Project.ID,
		OTLPEndpoint: "https://api.datadoghq.com",
		Protocol:     core.TelemetryProtocolDatadog,
		Headers:      map[string]string{"DD-API-KEY": "secret-key"},
		Metrics:      true,
		Logs:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Export.Protocol != core.TelemetryProtocolDatadog {
		t.Errorf("protocol = %q, want datadog", res.Export.Protocol)
	}
	got, err := svc.GetTelemetryExport(ctx, proj.Project.ID)
	if err != nil || got.Protocol != core.TelemetryProtocolDatadog {
		t.Errorf("GetTelemetryExport: %+v %v", got, err)
	}
}
