package control_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

// fakeBox "seals" by prefixing the AAD, so a wrong project fails to open.
type fakeBox struct{}

func (fakeBox) Seal(pt, aad []byte) ([]byte, error) {
	return append(append(append([]byte{}, aad...), 0), pt...), nil
}

func (fakeBox) Open(sealed, aad []byte) ([]byte, error) {
	p := append(append([]byte{}, aad...), 0)
	if !bytes.HasPrefix(sealed, p) {
		return nil, errors.New("fakeBox: wrong aad")
	}
	return sealed[len(p):], nil
}

func newTelemetryEnv(t *testing.T, insecure bool, box core.SecretBox) *computeEnv {
	t.Helper()
	e := newComputeEnv(t, func(c *control.ComputesConfig) { c.LogsExportHost = "pigeon-logs:10514" })
	e.svc = control.New(e.store, e.jobs, control.Config{
		RegionID: "local", RoleSecret: controltest.RoleSecret(), Secrets: box, AllowInsecureTelemetry: insecure,
	})
	return e
}

func TestTelemetryExport(t *testing.T) {
	e := newTelemetryEnv(t, false, fakeBox{})
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID
	w, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.GetTelemetryExport(ctx, pid); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("get before set: %v", err)
	}
	bad := []control.SetTelemetryExportInput{
		{OTLPEndpoint: "http://otel.example.com", Metrics: true},                                           // http refused
		{OTLPEndpoint: "https://otel.example.com"},                                                         // nothing exported
		{OTLPEndpoint: "https://u:p@otel.example.com", Metrics: true},                                      // userinfo
		{OTLPEndpoint: "https://otel.example.com", Metrics: true, Headers: map[string]string{"Host": "x"}}, // reserved
		{OTLPEndpoint: "https://otel.example.com", Metrics: true, KeepHeaders: true},                       // nothing stored
	}
	for i, in := range bad {
		in.ProjectID = pid
		if _, err := e.svc.SetTelemetryExport(ctx, noIdem, in); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("bad input %d: %v", i, err)
		}
	}

	// Metrics only: nothing to apply to the compute.
	set, err := e.svc.SetTelemetryExport(ctx, noIdem, control.SetTelemetryExportInput{
		ProjectID: pid, OTLPEndpoint: "https://otel.example.com", Metrics: true,
		Headers: map[string]string{"authorization": "Bearer secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Operations) != 0 || set.Export.SealedHeaders != nil || !slices.Equal(set.Export.HeaderNames, []string{"Authorization"}) {
		t.Fatalf("set metrics: %+v", set)
	}
	cc, err := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil || cc.LogsExportHost != "" {
		t.Fatalf("logs host with metrics only: %q %v", cc.LogsExportHost, err)
	}

	// Turning logs on reconfigures the running compute; the headers stay.
	set, err = e.svc.SetTelemetryExport(ctx, noIdem, control.SetTelemetryExportInput{
		ProjectID: pid, OTLPEndpoint: "https://otel.example.com", Metrics: true, Logs: true, KeepHeaders: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(set.Operations); !slices.Equal(got, []core.OperationAction{core.ActionApplyConfig}) {
		t.Fatalf("logs on: %v", got)
	}
	e.store.FinishOperations()
	if cc, _ := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID); cc.LogsExportHost != "pigeon-logs:10514" {
		t.Fatalf("logs host: %q", cc.LogsExportHost)
	}
	err = e.store.InTx(ctx, func(tx core.Tx) error {
		te, err := tx.GetTelemetryExport(ctx, pid)
		if err != nil {
			return err
		}
		h, err := control.OpenTelemetryHeaders(fakeBox{}, &te)
		if err != nil || h["Authorization"] != "Bearer secret" {
			t.Errorf("stored headers: %v %v", h, err)
		}
		other := te
		other.ProjectID = "prj-other"
		if _, err := control.OpenTelemetryHeaders(fakeBox{}, &other); err == nil {
			t.Error("headers opened for another project")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.GetTelemetryExport(ctx, pid)
	if err != nil || got.SealedHeaders != nil || !got.Logs || len(got.HeaderNames) != 1 {
		t.Fatalf("get: %+v %v", got, err)
	}

	// Stored credentials never follow a new URL.
	if _, err := e.svc.SetTelemetryExport(ctx, noIdem, control.SetTelemetryExportInput{
		ProjectID: pid, OTLPEndpoint: "https://elsewhere.example.com", Metrics: true, Logs: true, KeepHeaders: true,
	}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("keep headers with a new URL: %v", err)
	}

	del, err := e.svc.DeleteTelemetryExport(ctx, noIdem, pid)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(del.Operations); !slices.Equal(got, []core.OperationAction{core.ActionApplyConfig}) {
		t.Fatalf("delete: %v", got)
	}
	e.store.FinishOperations()
	if cc, _ := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID); cc.LogsExportHost != "" {
		t.Fatalf("logs host after delete: %q", cc.LogsExportHost)
	}
	if _, err := e.svc.DeleteTelemetryExport(ctx, noIdem, pid); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	e.checkJobs(t, pid)
}

func TestTelemetryExportConfig(t *testing.T) {
	ctx := context.Background()
	// Without a secrets key, headers are refused but a header-less export
	// works.
	e := newTelemetryEnv(t, true, nil)
	pid := e.newProject(t).Project.ID
	_, err := e.svc.SetTelemetryExport(ctx, noIdem, control.SetTelemetryExportInput{
		ProjectID: pid, OTLPEndpoint: "http://collector:4318", Metrics: true, Headers: map[string]string{"X-Key": "k"},
	})
	if !errors.Is(err, core.ErrFailedPrecondition) {
		t.Fatalf("headers without secrets: %v", err)
	}
	// AllowInsecureTelemetry takes http URLs.
	if _, err := e.svc.SetTelemetryExport(ctx, noIdem, control.SetTelemetryExportInput{
		ProjectID: pid, OTLPEndpoint: "http://collector:4318", Metrics: true,
	}); err != nil {
		t.Fatalf("insecure http: %v", err)
	}
	if _, err := e.svc.SetTelemetryExport(ctx, noIdem, control.SetTelemetryExportInput{
		ProjectID: "prj-missing", OTLPEndpoint: "http://collector:4318", Metrics: true,
	}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
}

func TestEndpointPgSettings(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID

	r, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{
		ProjectID: pid, BranchID: res.Branch.ID, Type: core.EndpointReadOnly,
		ComputeSettings: control.ComputeSettings{PgSettings: map[string]string{"log_min_duration_statement": "250"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Endpoint.PgSettings["log_min_duration_statement"] != "250" {
		t.Fatalf("create: %+v", r.Endpoint.PgSettings)
	}
	e.store.FinishOperations()
	for _, bad := range []map[string]string{
		{"shared_buffers": "1GB"},
		{"log_min_duration_statement": "-2"},
		{"log_statement": "everything"},
	} {
		_, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{
			ProjectID: pid, BranchID: res.Branch.ID, Type: core.EndpointReadOnly,
			ComputeSettings: control.ComputeSettings{PgSettings: bad},
		})
		if !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("create with %v: %v", bad, err)
		}
		_, err = e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{ProjectID: pid, EndpointID: res.Endpoint.ID, PgSettings: &bad})
		if !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("update with %v: %v", bad, err)
		}
	}

	w, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]string{"log_min_duration_statement": "1000", "log_lock_waits": "on"}
	up, err := e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{ProjectID: pid, EndpointID: res.Endpoint.ID, PgSettings: &set})
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(up.Operations); !slices.Equal(got, []core.OperationAction{core.ActionApplyConfig}) {
		t.Fatalf("update: %v", got)
	}
	e.store.FinishOperations()
	cc, err := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil || cc.Settings["log_min_duration_statement"] != "1000" || cc.Settings["log_lock_waits"] != "on" || cc.Settings["max_connections"] == "" {
		t.Fatalf("compute settings: %v %v", cc.Settings, err)
	}
	if slices.Contains(cc.PreloadLibraries, "auto_explain") {
		t.Fatalf("auto_explain preloaded without its settings: %v", cc.PreloadLibraries)
	}
	// auto_explain settings preload the library: adding it restarts.
	explain := map[string]string{"auto_explain.log_min_duration": "500", "auto_explain.log_format": "json"}
	up, err = e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{ProjectID: pid, EndpointID: res.Endpoint.ID, PgSettings: &explain})
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(up.Operations); !slices.Equal(got, []core.OperationAction{core.ActionRestartCompute}) {
		t.Fatalf("add auto_explain: %v", got)
	}
	e.store.FinishOperations()
	cc, err = e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil || !slices.Contains(cc.PreloadLibraries, "auto_explain") || cc.Settings["auto_explain.log_min_duration"] != "500" {
		t.Fatalf("auto_explain config: %v %v %v", cc.PreloadLibraries, cc.Settings, err)
	}
	// Changing its parameters only reloads.
	explain["auto_explain.log_analyze"] = "on"
	up, err = e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{ProjectID: pid, EndpointID: res.Endpoint.ID, PgSettings: &explain})
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(up.Operations); !slices.Equal(got, []core.OperationAction{core.ActionApplyConfig}) {
		t.Fatalf("change auto_explain: %v", got)
	}
	e.store.FinishOperations()
	// Removing them restarts without the library.
	up, err = e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{ProjectID: pid, EndpointID: res.Endpoint.ID, PgSettings: &set})
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(up.Operations); !slices.Equal(got, []core.OperationAction{core.ActionRestartCompute}) {
		t.Fatalf("remove auto_explain: %v", got)
	}
	e.store.FinishOperations()
	// The same settings again change nothing.
	if up, err := e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{ProjectID: pid, EndpointID: res.Endpoint.ID, PgSettings: &set}); err != nil || len(up.Operations) != 0 {
		t.Fatalf("no change: %v %v", up.Operations, err)
	}
	// An empty map clears them.
	empty := map[string]string{}
	if _, err := e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{ProjectID: pid, EndpointID: res.Endpoint.ID, PgSettings: &empty}); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if ep := e.endpoint(t, res.Endpoint.ID); ep.PgSettings != nil {
		t.Fatalf("cleared: %v", ep.PgSettings)
	}
	if cc, _ := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID); strings.Contains(cc.Settings["log_lock_waits"], "on") {
		t.Fatalf("settings after clear: %v", cc.Settings)
	}
}

func TestTelemetryTargets(t *testing.T) {
	e := newTelemetryEnv(t, false, fakeBox{})
	ctx := context.Background()
	a, b := e.newProject(t), e.newProject(t)
	if _, err := e.cpu.WakeCompute(ctx, a.Endpoint.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{a.Project.ID, b.Project.ID} {
		if _, err := e.svc.SetTelemetryExport(ctx, noIdem, control.SetTelemetryExportInput{
			ProjectID: p, OTLPEndpoint: "https://otel.example.com", Metrics: true, Headers: map[string]string{"X-Key": p},
		}); err != nil {
			t.Fatal(err)
		}
	}
	ts, err := e.svc.TelemetryTargets(ctx)
	if err != nil || len(ts) != 2 {
		t.Fatalf("targets: %v %v", ts, err)
	}
	for _, tt := range ts {
		if tt.Err != nil || tt.Headers["X-Key"] != tt.Export.ProjectID || tt.Export.SealedHeaders != nil {
			t.Errorf("target %s: %+v", tt.Export.ProjectID, tt)
		}
		want := 0
		if tt.Export.ProjectID == a.Project.ID {
			want = 1
		}
		if len(tt.Endpoints) != want {
			t.Errorf("target %s: endpoints %v", tt.Export.ProjectID, tt.Endpoints)
		}
	}
	// A server without the key cannot open the headers.
	nokey := control.New(e.store, e.jobs, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})
	if ts, err := nokey.TelemetryTargets(ctx); err != nil || len(ts) != 2 || ts[0].Err == nil {
		t.Fatalf("without key: %v %v", ts, err)
	}
}
