package webhooks_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/webhooks"
)

// The Standard Webhooks reference test vector.
func TestSignVector(t *testing.T) {
	s, err := webhooks.ParseSecret("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1614265330, 0)
	body := []byte(`{"test": 2432232314}`)
	const want = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	if got := s.Sign("msg_p5jXN8AQM9LWM0D4loKWxJek", at, body); got != want {
		t.Fatalf("signature %s, want %s", got, want)
	}
	if err := s.Verify("msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", "v1,bm9wZQ== "+want, body, at, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify("msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", want, []byte("{}"), at, time.Minute); err == nil {
		t.Fatal("verified another body")
	}
	if err := s.Verify("msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", want, body, at.Add(time.Hour), time.Minute); err == nil {
		t.Fatal("verified a stale timestamp")
	}
	for _, bad := range []string{"MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "whsec_!!", "whsec_" + base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := webhooks.ParseSecret(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func newSecret(t *testing.T) (string, *webhooks.Signer) {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	secret := webhooks.SecretPrefix + base64.StdEncoding.EncodeToString(key)
	s, err := webhooks.ParseSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	return secret, s
}

func TestSender(t *testing.T) {
	ctx := context.Background()
	store := controltest.NewStore()
	_, signer := newSecret(t)
	clock := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }

	var mu sync.Mutex
	fail := true
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := signer.Verify(r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp"), r.Header.Get("webhook-signature"), body, clock, time.Minute); err != nil {
			t.Errorf("verify: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if fail {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		got = append(got, r.Header.Get("webhook-id")+" "+string(body))
	}))
	defer srv.Close()

	msgs := []core.WebhookMessage{
		{ID: uuid.NewV7().String(), Type: "usage.batch", Body: []byte(`{"n":1}`), CreatedAt: clock},
		{ID: uuid.NewV7().String(), Type: "usage.batch", Body: []byte(`{"n":2}`), CreatedAt: clock.Add(time.Second)},
	}
	if err := store.InTx(ctx, func(tx core.Tx) error { return tx.EnqueueWebhookMessages(ctx, msgs) }); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Second)
	s, err := webhooks.NewSender(webhooks.Config{
		Store: store, URL: srv.URL, Signer: signer, Now: now, MaxAttempts: 3, RetryBase: time.Minute, BatchSize: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Both fail and wait about a minute.
	if n, err := s.Run(ctx); err != nil || n != 0 {
		t.Fatalf("run: %d, %v", n, err)
	}
	for _, m := range store.WebhookMessages() {
		if m.Status != core.WebhookPending || m.Attempts != 1 || m.LastError == "" ||
			m.NextAttemptAt.Before(clock.Add(48*time.Second)) || m.NextAttemptAt.After(clock.Add(72*time.Second)) {
			t.Fatalf("after a failure: %+v", m)
		}
	}
	// Not due yet.
	if n, err := s.Run(ctx); err != nil || n != 0 || len(got) != 0 {
		t.Fatalf("early run: %d, %v, %v", n, err, got)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	clock = clock.Add(2 * time.Minute)
	if n, err := s.Run(ctx); err != nil || n != 2 {
		t.Fatalf("run: %d, %v", n, err)
	}
	if len(got) != 2 || got[0] != msgs[0].ID+` {"n":1}` || got[1] != msgs[1].ID+` {"n":2}` {
		t.Fatalf("received %v", got)
	}
	for _, m := range store.WebhookMessages() {
		if m.Status != core.WebhookDelivered || m.Attempts != 2 || !m.FinishedAt.Equal(clock) {
			t.Fatalf("delivered: %+v", m)
		}
	}

	// A message that keeps failing is abandoned after MaxAttempts.
	mu.Lock()
	fail = true
	mu.Unlock()
	last := core.WebhookMessage{ID: uuid.NewV7().String(), Type: "usage.batch", Body: []byte(`{}`), CreatedAt: clock}
	if err := store.InTx(ctx, func(tx core.Tx) error { return tx.EnqueueWebhookMessages(ctx, []core.WebhookMessage{last}) }); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := s.Run(ctx); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(time.Hour)
	}
	var m core.WebhookMessage
	_ = store.ReadTx(ctx, func(tx core.Tx) error { m, err = tx.GetWebhookMessage(ctx, last.ID); return err })
	if m.Status != core.WebhookAbandoned || m.Attempts != 3 || m.FinishedAt.IsZero() {
		t.Fatalf("abandoned: %+v", m)
	}
}
