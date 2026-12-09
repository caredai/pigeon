package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

// sinkMessage is one webhook as the compose stack's webhook-sink lists it.
type sinkMessage struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Body struct {
		Type string `json:"type"`
		Data struct {
			// ProjectID is in usage.batch, Operation and maintenance data.
			ProjectID string `json:"projectId"`
			Events    []struct {
				Metric string `json:"metric"`
			} `json:"events"`
		} `json:"data"`
	} `json:"body"`
}

// TestWebhooks checks that Pigeon's outbound webhooks reach the stack's
// webhook-sink with valid signatures (the sink refuses others): the
// operation.status messages of a new project, and a usage.batch with the
// compute usage of its running compute.
func TestWebhooks(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	sink := strings.TrimSuffix(env("PIGEON_E2E_WEBHOOK_SINK_URL", "http://127.0.0.1:"+env("WEBHOOK_SINK_PORT", "8090")), "/")
	usageWait := duration(t, "PIGEON_E2E_USAGE_WAIT", 3*time.Minute)

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:      proto.String(fmt.Sprintf("e2e-webhooks-%d", time.Now().Unix())),
		PgVersion: proto.Int32(int32(integer(t, "PIGEON_E2E_PG_VERSION", 19))),
		Limits:    projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2)}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID := created.GetProject().GetId()
	t.Cleanup(func() {
		_, err := s.projects.DeleteProject(context.Background(), projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build())
		if err != nil {
			t.Errorf("delete project %s: %v", projectID, err)
		}
	})
	octx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	err = s.wait(octx, projectID, created.GetOperations(), 200*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("project operations: %v", err)
	}
	// A connection keeps the compute running while usage is reported.
	var uri string
	for _, u := range created.GetConnectionUris() {
		if !u.GetPooled() {
			uri = u.GetUri()
		}
	}
	c, _ := s.conn(ctx, t, uri)
	defer func() { _ = c.Close(ctx) }()

	hc := &http.Client{Timeout: 10 * time.Second}
	list := func(typ string) []sinkMessage {
		res, err := hc.Get(sink + "/messages?type=" + url.QueryEscape(typ))
		if err != nil {
			t.Fatalf("webhook sink: %v", err)
		}
		defer res.Body.Close()
		var out []sinkMessage
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("webhook sink: %v", err)
		}
		return out
	}
	ofProject := func(msgs []sinkMessage) []sinkMessage {
		var out []sinkMessage
		for _, m := range msgs {
			if m.Body.Data.ProjectID == projectID {
				out = append(out, m)
			}
		}
		return out
	}

	deadline := time.Now().Add(usageWait)
	var ops, usage []sinkMessage
	for {
		ops = ofProject(list("operation.status"))
		usage = ofProject(list("usage.batch"))
		if len(ops) > 0 && hasMetric(usage, "METRIC_COMPUTE_CU_SECONDS") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %v: %d operation.status and %d usage.batch webhooks of project %s, want both, the latter with METRIC_COMPUTE_CU_SECONDS",
				usageWait, len(ops), len(usage), projectID)
		}
		time.Sleep(3 * time.Second)
	}
	t.Logf("project %s: %d operation.status and %d usage.batch webhooks", projectID, len(ops), len(usage))
}

func hasMetric(msgs []sinkMessage, metric string) bool {
	for _, m := range msgs {
		for _, e := range m.Body.Data.Events {
			if e.Metric == metric {
				return true
			}
		}
	}
	return false
}

// otlpPush is one OTLP/HTTP push as the webhook-sink lists it.
type otlpPush struct {
	Path string `json:"path"`
	Body []byte `json:"body"`
}

// TestTelemetryExport sets a project's metrics export to the webhook-sink's
// OTLP receiver and checks that the worker pushes the compute's
// compute_ctl metrics there with the project's headers.
func TestTelemetryExport(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	sink := strings.TrimSuffix(env("PIGEON_E2E_WEBHOOK_SINK_URL", "http://127.0.0.1:"+env("WEBHOOK_SINK_PORT", "8090")), "/")
	// As Pigeon reaches the sink on the compose network.
	receiver := env("PIGEON_E2E_OTLP_RECEIVER", "http://webhook-sink:8090/otlp")
	wait := duration(t, "PIGEON_E2E_USAGE_WAIT", 3*time.Minute)

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:      proto.String(fmt.Sprintf("e2e-telemetry-%d", time.Now().Unix())),
		PgVersion: proto.Int32(int32(integer(t, "PIGEON_E2E_PG_VERSION", 19))),
		Limits:    projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2)}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID := created.GetProject().GetId()
	t.Cleanup(func() {
		_, err := s.projects.DeleteProject(context.Background(), projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build())
		if err != nil {
			t.Errorf("delete project %s: %v", projectID, err)
		}
	})
	octx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := s.wait(octx, projectID, created.GetOperations(), 200*time.Millisecond); err != nil {
		t.Fatalf("project operations: %v", err)
	}
	set, err := s.telemetry.SetTelemetryExport(ctx, projectv1.SetTelemetryExportRequest_builder{
		ProjectId:    proto.String(projectID),
		OtlpEndpoint: proto.String(receiver),
		Headers:      map[string]string{"x-pigeon-e2e": projectID},
		Metrics:      proto.Bool(true),
	}.Build())
	if err != nil {
		t.Fatalf("set telemetry export: %v", err)
	}
	if err := s.wait(octx, projectID, set.GetOperations(), 200*time.Millisecond); err != nil {
		t.Fatalf("telemetry export operations: %v", err)
	}
	var uri string
	for _, u := range created.GetConnectionUris() {
		if !u.GetPooled() {
			uri = u.GetUri()
		}
	}
	c, _ := s.conn(ctx, t, uri)
	defer func() { _ = c.Close(ctx) }()

	hc := &http.Client{Timeout: 10 * time.Second}
	deadline := time.Now().Add(wait)
	for {
		res, err := hc.Get(sink + "/otlp/pushes?tag=" + url.QueryEscape(projectID))
		if err != nil {
			t.Fatalf("webhook sink: %v", err)
		}
		var pushes []otlpPush
		err = json.NewDecoder(res.Body).Decode(&pushes)
		res.Body.Close()
		if err != nil {
			t.Fatalf("webhook sink: %v", err)
		}
		for _, p := range pushes {
			if p.Path == "/otlp/v1/metrics" && bytes.Contains(p.Body, []byte("compute_ctl_up")) {
				t.Logf("project %s: %d OTLP pushes", projectID, len(pushes))
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %v: %d OTLP pushes for project %s, none with compute_ctl_up", wait, len(pushes), projectID)
		}
		time.Sleep(3 * time.Second)
	}
}
