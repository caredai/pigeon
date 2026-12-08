package cache

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valkey-io/valkey-go"

	"github.com/caredai/pigeon/libs/core"
)

// replicas checks that an invalidation published through an Invalidator on
// a reaches a cache fed by a listener on b (the same channel).
func replicas(t *testing.T, a, b Bus) {
	t.Helper()
	ca := NewAccessCache[string](10, time.Hour, nil)
	cb := NewAccessCache[string](10, time.Hour, nil)
	ia := NewInvalidator(InvalidatorConfig{Bus: a, Targets: []Target{ca}, Log: quiet})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	ready := make(chan struct{})
	wg.Go(func() {
		_ = b.Listen(ctx, func() { close(ready) }, func(p string) {
			invs, _ := DecodeMessage(p)
			for _, inv := range invs {
				cb.Invalidate(inv)
			}
		})
	})
	wg.Go(func() { ia.Run(ctx) })
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("not subscribed")
	}
	k := AccessKey{"ep-a", "app"}
	cb.Put(k, "p1", "x", cb.Epoch())
	ia.Invalidate(ctx, core.RoleChanged("p1", "app"))
	waitUntil(t, func() bool { _, ok := cb.Get(k); return !ok })
}

func TestIntegrationValkey(t *testing.T) {
	url := os.Getenv("PIGEON_TEST_VALKEY_URL")
	if url == "" {
		t.Skip("PIGEON_TEST_VALKEY_URL not set")
	}
	a, err := NewValkeyBus(url)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := NewValkeyBus(url)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	replicas(t, a, b)

	// What a proxy subscribed to the channel receives.
	opt, err := valkey.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	opt.DisableCache = true
	proxy, err := valkey.NewClient(opt)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got := make(chan valkey.PubSubMessage, 1)
	done := make(chan error, 1)
	go func() {
		done <- proxy.Receive(ctx, proxy.B().Subscribe().Channel("neondb-proxy-ws-updates").Build(), func(m valkey.PubSubMessage) {
			select {
			case got <- m:
			default:
			}
		})
	}()
	// Publish until the subscriber is in place.
	want := `{"topic":"/endpoint_settings_update","data":"{\"endpoint_id\":\"ep-a\"}"}`
	inv := NewInvalidator(InvalidatorConfig{Bus: a, Log: quiet})
	for {
		inv.Invalidate(ctx, core.EndpointChanged("ep-a"))
		select {
		case m := <-got:
			if m.Message != want {
				t.Fatalf("proxy got %s", m.Message)
			}
			return
		case err := <-done:
			t.Fatal(err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestIntegrationPostgres(t *testing.T) {
	url := os.Getenv("PIGEON_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PIGEON_TEST_DATABASE_URL not set")
	}
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	bus := NewPostgresBus(pool)
	if bus.ReachesProxy() {
		t.Fatal("NOTIFY does not reach the proxy")
	}
	replicas(t, bus, bus)
}
