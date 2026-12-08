package cache

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// memBus is an in-memory Bus shared by several Invalidators.
type memBus struct {
	mu        sync.Mutex
	subs      map[chan string]struct{}
	published []string
	failNext  error
	listens   int
}

func newMemBus() *memBus { return &memBus{subs: map[chan string]struct{}{}} }

func (b *memBus) Publish(_ context.Context, payload string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.failNext; err != nil {
		b.failNext = nil
		return err
	}
	b.published = append(b.published, payload)
	for ch := range b.subs {
		ch <- payload
	}
	return nil
}

// Listen ends with an error when break_ is closed, to test resubscribing.
func (b *memBus) Listen(ctx context.Context, ready func(), onMessage func(string)) error {
	ch := make(chan string, 16)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}()
	ready()
	b.mu.Lock()
	b.listens++ // after ready, so a test waiting on it sees the flush
	b.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case p := <-ch:
			if p == "break" {
				return errors.New("connection reset")
			}
			onMessage(p)
		}
	}
}

func (b *memBus) ReachesProxy() bool { return true }

func (b *memBus) listeners() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestInvalidatorAcrossReplicas(t *testing.T) {
	bus := newMemBus()
	a := NewAccessCache[string](10, time.Hour, nil)
	b := NewAccessCache[string](10, time.Hour, nil)
	ia := NewInvalidator(InvalidatorConfig{Bus: bus, Targets: []Target{a}, Log: quiet})
	ib := NewInvalidator(InvalidatorConfig{Bus: bus, Targets: []Target{b}, Log: quiet})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, i := range []*Invalidator{ia, ib} {
		wg.Go(func() { i.Run(ctx) })
	}
	waitUntil(t, func() bool { return bus.listeners() == 2 })

	k := AccessKey{"ep-a", "app"}
	a.Put(k, "p1", "x", a.Epoch())
	b.Put(k, "p1", "x", b.Epoch())
	// A cancelled request context does not stop the publish.
	rctx, rcancel := context.WithCancel(context.Background())
	rcancel()
	ia.Invalidate(rctx, core.ProjectChanged("p1"))
	if _, ok := a.Get(k); ok {
		t.Fatal("local cache kept the entry")
	}
	waitUntil(t, func() bool { _, ok := b.Get(k); return !ok })
	bus.mu.Lock()
	published := bus.published
	bus.mu.Unlock()
	if len(published) != 1 || published[0] != `{"topic":"/project_settings_update","data":"{\"project_id\":\"p1\"}"}` {
		t.Fatalf("published %q", published)
	}

	// A broken subscription (both replicas see the "break") flushes the
	// cache once it is back, since messages may have been missed.
	b.Put(k, "p1", "x", b.Epoch())
	if err := bus.Publish(ctx, "break"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { bus.mu.Lock(); defer bus.mu.Unlock(); return bus.listens >= 4 })
	if _, ok := b.Get(k); ok {
		t.Fatal("not flushed after resubscribing")
	}

	// A failed publish is logged; the local cache is still invalidated.
	a.Put(k, "p1", "x", a.Epoch())
	bus.failNext = errors.New("down")
	ia.Invalidate(ctx, core.EndpointChanged("ep-a"))
	if _, ok := a.Get(k); ok {
		t.Fatal("local cache kept the entry")
	}
	cancel()
	wg.Wait()
}

func TestInvalidatorWithoutBus(t *testing.T) {
	c := NewAccessCache[string](10, time.Hour, nil)
	i := NewInvalidator(InvalidatorConfig{Targets: []Target{c}})
	c.Put(AccessKey{"ep-a", "app"}, "p1", "x", c.Epoch())
	i.Invalidate(context.Background(), core.RoleChanged("p1", "app"))
	if c.Len() != 0 {
		t.Fatal("not invalidated")
	}
	i.Run(context.Background()) // returns at once
}
