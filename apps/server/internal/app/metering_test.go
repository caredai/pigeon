package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/metering"
	"github.com/caredai/pigeon/libs/webhooks"
)

// webhookSeen is one message the fake receiver accepted.
type webhookSeen struct {
	id, timestamp, signature string
	body                     []byte
}

// fakeWebhookReceiver points cfg's metering at a receiver that reports
// every message, and serves ingestion: the worker aggregates and sends
// every second.
func fakeWebhookReceiver(t *testing.T, cfg *Config) (<-chan webhookSeen, *webhooks.Signer) {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	secret := webhooks.SecretPrefix + base64.StdEncoding.EncodeToString(key)
	signer, err := webhooks.ParseSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan webhookSeen, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case seen <- webhookSeen{r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp"), r.Header.Get("webhook-signature"), body}:
		default:
		}
	}))
	t.Cleanup(srv.Close)
	cfg.Metering = MeteringConfig{
		Addr: "127.0.0.1:0", WebhookURL: srv.URL, WebhookSecret: secret,
		AggregateInterval: time.Second, SendInterval: time.Second, Retention: time.Hour, MaxAttempts: 3,
	}
	return seen, signer
}

// checkMetering pushes pageserver usage for a project the API created
// and waits for its usage.batch webhook and an operation.status webhook
// of a finished Operation.
func checkMetering(t *testing.T, base string, pool *pgxpool.Pool, seen <-chan webhookSeen, signer *webhooks.Signer) {
	t.Helper()
	ctx := context.Background()
	var projectID, tenant, timeline string
	err := pool.QueryRow(ctx, `SELECT p.id::text, p.tenant_id, b.current_timeline_id
		FROM projects p JOIN branches b ON b.project_id = p.id ORDER BY p.created_at LIMIT 1`).Scan(&projectID, &tenant, &timeline)
	if err != nil {
		t.Fatal(err)
	}
	push, _ := json.Marshal(map[string]any{"events": []map[string]any{{
		"type": "absolute", "time": time.Now().UTC(), "metric": "timeline_logical_size",
		"idempotency_key": "startup-test", "value": 123456, "tenant_id": tenant, "timeline_id": timeline,
	}}})
	res, err := http.Post(base+metering.PathPageserver, "application/json", bytes.NewReader(push))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("pageserver push: %s", res.Status)
	}
	// The project's creation also ran Operations, each of which reports
	// its finish as an operation.status webhook.
	var usage, finished bool
	timeout := time.After(30 * time.Second)
	for !usage || !finished {
		select {
		case m := <-seen:
			if err := signer.Verify(m.id, m.timestamp, m.signature, m.body, time.Now(), time.Minute); err != nil {
				t.Fatalf("webhook %s: %v", m.id, err)
			}
			body := string(m.body)
			if !strings.Contains(body, projectID) {
				continue
			}
			switch {
			case strings.Contains(body, `"type":"usage.batch"`):
				if !strings.Contains(body, "METRIC_ROOT_STORAGE_BYTES") {
					t.Fatalf("webhook body %s", m.body)
				}
				usage = true
			case strings.Contains(body, `"type":"operation.status"`):
				if strings.Contains(body, `"status":"STATUS_FINISHED"`) {
					finished = true
				}
			default:
				t.Fatalf("webhook body %s", m.body)
			}
		case <-timeout:
			t.Fatalf("within 30s: usage.batch %v, finished operation.status %v", usage, finished)
		}
	}
}

// webhookTx records the webhook messages queued in it.
type webhookTx struct {
	core.Tx
	msgs []core.WebhookMessage
}

func (tx *webhookTx) EnqueueWebhookMessages(_ context.Context, msgs []core.WebhookMessage) error {
	tx.msgs = append(tx.msgs, msgs...)
	return nil
}

func TestMeteringTasks(t *testing.T) {
	names := func(rt core.ComputeRuntime, every time.Duration) []string {
		t.Helper()
		cfg := MeteringConfig{
			WebhookURL: "https://hooks.example", WebhookSecret: "whsec_" + strings.Repeat("A", 32),
			AggregateInterval: time.Minute, SendInterval: time.Second, ComputeUsageInterval: every,
		}
		tasks, err := meteringTasks(cfg, controltest.NewStore(), rt, nil, slog.Default())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, task := range tasks {
			out = append(out, task.Name)
		}
		return out
	}
	rt := controltest.NewRuntime()
	if got := names(rt, time.Minute); !slices.Equal(got, []string{"usage_aggregator", "webhook_sender", "compute_usage"}) {
		t.Errorf("Docker runtime: %v", got)
	}
	// NeonVM (no runtime passed) has the autoscaler-agent; 0 turns it off.
	for _, got := range [][]string{names(nil, time.Minute), names(rt, 0)} {
		if slices.Contains(got, "compute_usage") {
			t.Errorf("unexpected compute_usage: %v", got)
		}
	}
	if tasks, _ := meteringTasks(MeteringConfig{ComputeUsageInterval: time.Minute}, controltest.NewStore(), rt, nil, slog.Default()); len(tasks) != 0 {
		t.Errorf("tasks without a receiver: %d", len(tasks))
	}
}

func TestMaintenanceWebhook(t *testing.T) {
	if maintenanceWebhook(MeteringConfig{}) != nil {
		t.Fatal("hook without a receiver")
	}
	hook := maintenanceWebhook(MeteringConfig{WebhookURL: "https://hooks.example"})
	tx := &webhookTx{}
	start := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	err := hook(context.Background(), tx, control.MaintenanceScheduled{
		ProjectID: "p1", Start: start, End: start.Add(time.Hour), EndpointIDs: []string{"ep-a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tx.msgs) != 1 || tx.msgs[0].Type != metering.TypeMaintenanceScheduled ||
		!bytes.Contains(tx.msgs[0].Body, []byte(`"scheduledFor":"2026-12-12T03:00:00Z"`)) {
		t.Fatalf("messages %+v", tx.msgs)
	}
}

func TestMaintenanceCancelWebhook(t *testing.T) {
	if maintenanceCancelWebhook(MeteringConfig{}) != nil {
		t.Fatal("hook without a receiver")
	}
	hook := maintenanceCancelWebhook(MeteringConfig{WebhookURL: "https://hooks.example"})
	tx := &webhookTx{}
	start := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	for _, r := range []control.MaintenanceCancelReason{control.MaintenanceNotNeeded, control.MaintenanceWindowChanged, control.MaintenanceWindowMissed} {
		if err := hook(context.Background(), tx, control.MaintenanceCancelled{ProjectID: "p1", ScheduledFor: start, Reason: r}); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []string{"REASON_NOT_NEEDED", "REASON_WINDOW_CHANGED", "REASON_WINDOW_MISSED"} {
		m := tx.msgs[i]
		if m.Type != metering.TypeMaintenanceCancelled || !bytes.Contains(m.Body, []byte(`"reason":"`+want+`"`)) ||
			!bytes.Contains(m.Body, []byte(`"scheduledFor":"2026-12-12T03:00:00Z"`)) {
			t.Fatalf("message %d: %s", i, m.Body)
		}
	}
}
