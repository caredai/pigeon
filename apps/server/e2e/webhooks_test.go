package e2e

import (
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
