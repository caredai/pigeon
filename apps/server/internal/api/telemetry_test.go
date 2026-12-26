package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	connect "connectrpc.com/connect/v2"

	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1/projectv1connect"
)

func TestTelemetryExportAPI(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()
	tc := projectv1connect.NewTelemetryServiceClient(c.cc)
	res, err := c.projects.CreateProject(ctx, createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	pid := res.GetProject().GetId()
	c.store.FinishOperations()

	set := func(mod func(*projectv1.SetTelemetryExportRequest)) *projectv1.SetTelemetryExportRequest {
		req := &projectv1.SetTelemetryExportRequest{}
		req.SetProjectId(pid)
		req.SetOtlpEndpoint("https://otel.example.com")
		req.SetMetrics(true)
		if mod != nil {
			mod(req)
		}
		return req
	}
	for name, mod := range map[string]func(*projectv1.SetTelemetryExportRequest){
		"no signal":       func(r *projectv1.SetTelemetryExportRequest) { r.SetMetrics(false) },
		"not a uri":       func(r *projectv1.SetTelemetryExportRequest) { r.SetOtlpEndpoint("otel") },
		"http":            func(r *projectv1.SetTelemetryExportRequest) { r.SetOtlpEndpoint("http://otel.example.com") },
		"bad header name": func(r *projectv1.SetTelemetryExportRequest) { r.SetHeaders(map[string]string{"a b": "x"}) },
		"keep with headers": func(r *projectv1.SetTelemetryExportRequest) {
			r.SetKeepHeaders(true)
			r.SetHeaders(map[string]string{"X-Key": "x"})
		},
	} {
		_, err := tc.SetTelemetryExport(ctx, set(mod))
		wantCode(t, name, err, connect.CodeInvalidArgument)
	}
	// The test server has no secrets key: headers cannot be stored.
	_, err = tc.SetTelemetryExport(ctx, set(func(r *projectv1.SetTelemetryExportRequest) {
		r.SetHeaders(map[string]string{"Authorization": "Bearer x"})
	}))
	wantCode(t, "headers without secrets", err, connect.CodeFailedPrecondition)

	get := &projectv1.GetTelemetryExportRequest{}
	get.SetProjectId(pid)
	_, err = tc.GetTelemetryExport(ctx, get)
	wantCode(t, "get before set", err, connect.CodeNotFound)

	out, err := tc.SetTelemetryExport(ctx, set(func(r *projectv1.SetTelemetryExportRequest) { r.SetLogs(true) }))
	if err != nil {
		t.Fatal(err)
	}
	if e := out.GetExport(); e.GetProjectId() != pid || !e.GetLogs() || !e.GetMetrics() || e.GetOtlpEndpoint() != "https://otel.example.com" {
		t.Errorf("set: %v", e)
	}
	// REST.
	code, body := c.raw(t, http.MethodGet, "/v1/projects/"+pid+"/telemetry_export", testToken, "", "")
	if code != http.StatusOK || !strings.Contains(string(body), `"otlpEndpoint":"https://otel.example.com"`) {
		t.Errorf("REST get: %d %s", code, body)
	}

	del := &projectv1.DeleteTelemetryExportRequest{}
	del.SetProjectId(pid)
	if _, err := tc.DeleteTelemetryExport(ctx, del); err != nil {
		t.Fatal(err)
	}
	_, err = tc.DeleteTelemetryExport(ctx, del)
	wantCode(t, "delete twice", err, connect.CodeNotFound)
}

func TestEndpointPgSettingsAPI(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()
	res, err := c.projects.CreateProject(ctx, createProjectRequest("demo"))
	if err != nil {
		t.Fatal(err)
	}
	pid, eid := res.GetProject().GetId(), res.GetEndpoint().GetId()
	c.store.FinishOperations()

	update := func(values map[string]string) (*endpointv1.UpdateEndpointResponse, error) {
		req := &endpointv1.UpdateEndpointRequest{}
		req.SetProjectId(pid)
		req.SetEndpointId(eid)
		pg := &endpointv1.PgSettings{}
		pg.SetValues(values)
		req.SetPgSettings(pg)
		return c.endpoints.UpdateEndpoint(ctx, req)
	}
	_, err = update(map[string]string{"shared_buffers": "1GB"})
	wantCode(t, "platform setting", err, connect.CodeInvalidArgument)
	_, err = update(map[string]string{"Log-Statement": "all"})
	wantCode(t, "bad name", err, connect.CodeInvalidArgument)

	up, err := update(map[string]string{"log_min_duration_statement": "500"})
	if err != nil {
		t.Fatal(err)
	}
	if up.GetEndpoint().GetPgSettings()["log_min_duration_statement"] != "500" || len(up.GetOperations()) != 1 ||
		up.GetOperations()[0].GetAction().String() != "ACTION_APPLY_CONFIG" {
		t.Errorf("update: %v", up)
	}
	c.store.FinishOperations()
	// An empty message clears them.
	if up, err = update(nil); err != nil || len(up.GetEndpoint().GetPgSettings()) != 0 {
		t.Errorf("clear: %v %v", up, err)
	}
}
