package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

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
// and waits for its usage.batch webhook.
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
	timeout := time.After(30 * time.Second)
	for {
		select {
		case m := <-seen:
			if err := signer.Verify(m.id, m.timestamp, m.signature, m.body, time.Now(), time.Minute); err != nil {
				t.Fatalf("webhook %s: %v", m.id, err)
			}
			if !strings.Contains(string(m.body), projectID) {
				continue
			}
			if !strings.Contains(string(m.body), `"type":"usage.batch"`) || !strings.Contains(string(m.body), "METRIC_ROOT_STORAGE_BYTES") {
				t.Fatalf("webhook body %s", m.body)
			}
			return
		case <-timeout:
			t.Fatal("no usage.batch webhook within 30s")
		}
	}
}
