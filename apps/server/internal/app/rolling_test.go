package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/dockertest"
	"github.com/caredai/pigeon/libs/jobs"
	"github.com/caredai/pigeon/libs/store"
)

// Rolling restart timing, shortened from the chart's (preStop sleep 5 s,
// kube-proxy usually catches up in well under a second).
const (
	// rollingPropagation is how long after a pod starts terminating the
	// load balancer stops sending it new connections.
	rollingPropagation = 300 * time.Millisecond
	// rollingPreStop is the preStop sleep before SIGTERM.
	rollingPreStop = time.Second
	// rollingReplicas is the Deployment's replica count.
	rollingReplicas = 2
	// rollingClients is how many proxy-like callers run during the rollout.
	rollingClients = 8
)

// TestRollingRestart replaces every api replica one at a time, as a
// Deployment with maxSurge 1 and maxUnavailable 0 does, while callers like
// the proxy keep calling get_endpoint_access_control and wake_compute
// through an L4 load balancer that keeps established connections on their
// replica (kube-proxy, conntrack). The proxy does not retry these calls,
// so every one of them must succeed: a replica leaves the balancer before
// its preStop sleep ends, then SIGTERM stops it from accepting, finishes
// the requests it has, and closes idle keep-alive connections.
func TestRollingRestart(t *testing.T) {
	ctx := context.Background()
	dbURL, riverSchema := testSchema(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := validConfig(t, RoleAPI)
	cfg.DatabaseURL, cfg.RiverSchema = dbURL, riverSchema
	cfg.Cache = CacheConfig{Size: 100, TTL: time.Minute, ValkeyURL: os.Getenv(dockertest.EnvValkeyURL)}
	cfg.WakeTimeout = 30 * time.Second

	pool, err := openPool(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := store.ApplyMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	recordBaseline(t, pool)
	if err := jobs.Migrate(ctx, pool, riverSchema); err != nil {
		t.Fatal(err)
	}
	signer, err := cfg.signer()
	if err != nil {
		t.Fatal(err)
	}
	rt := newComputeCtlRuntime(t, signer)

	lb := newL4Balancer(t)
	start := func() *rollingReplica {
		t.Helper()
		p, err := assemble(ctx, cfg, log, assembly{runtime: rt})
		if err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			p.close()
			t.Fatal(err)
		}
		sctx, cancel := context.WithCancel(ctx)
		r := &rollingReplica{addr: ln.Addr().String(), stop: cancel, done: make(chan error, 1)}
		go func() {
			r.done <- serve(sctx, cfg, log, ln, nil, p)
			p.close()
		}()
		// The readiness probe: the replica joins the balancer once
		// /readyz answers.
		deadline := time.Now().Add(10 * time.Second)
		for {
			resp, err := http.Get("http://" + r.addr + "/readyz")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("replica %s never became ready: %v", r.addr, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
		lb.add(r.addr)
		return r
	}
	replicas := make([]*rollingReplica, rollingReplicas)
	for i := range replicas {
		replicas[i] = start()
	}
	t.Cleanup(func() {
		for _, r := range replicas {
			r.stop()
			<-r.done
		}
	})

	epID := createProjectEndpoint(t, "http://"+replicas[0].addr, cfg.APIToken)
	cs := store.NewCoreStore(pool)
	forceState(t, cs, epID, core.ComputeIdle, "")

	// The callers: one keep-alive client, like the proxy's.
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: rollingClients}, Timeout: 40 * time.Second}
	defer client.CloseIdleConnections()
	call := func(path string, q url.Values) error {
		req, _ := http.NewRequest(http.MethodGet, "http://"+lb.addr()+hook.ProxyPrefix+path+"?"+q.Encode(), nil)
		req.Header.Set("Authorization", "Bearer "+cfg.ProxyToken)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: %d %s", path, resp.StatusCode, b)
		}
		return nil
	}
	if err := call("/wake_compute", url.Values{"endpointish": {epID}, "session_id": {"first"}, "application_name": {"rolling"}}); err != nil {
		t.Fatal(err)
	}

	var (
		calls    atomic.Int64
		mu       sync.Mutex
		failures []error
		wg       sync.WaitGroup
	)
	stop := make(chan struct{})
	for i := range rollingClients {
		wg.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				q := url.Values{"endpointish": {epID}, "session_id": {fmt.Sprintf("c%d-%d", i, n)}, "application_name": {"rolling"}}
				path := "/wake_compute"
				if n%2 == 0 {
					path = "/get_endpoint_access_control"
					q.Set("role", "neondb_owner")
				}
				err := call(path, q)
				calls.Add(1)
				if err != nil {
					mu.Lock()
					failures = append(failures, err)
					mu.Unlock()
				}
			}
		})
	}

	// The rollout: a new replica first, then the oldest one leaves.
	for i := range replicas {
		time.Sleep(200 * time.Millisecond)
		next := start()
		old := replicas[i]
		replicas[i] = next
		go func() {
			time.Sleep(rollingPropagation)
			lb.remove(old.addr)
		}()
		time.Sleep(rollingPreStop)
		old.stop() // SIGTERM
		if err := <-old.done; err != nil {
			t.Errorf("replica %s: %v", old.addr, err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	close(stop)
	wg.Wait()

	t.Logf("%d calls during the rollout of %d replicas, %d failed, %d balancer connections",
		calls.Load(), rollingReplicas, len(failures), lb.conns.Load())
	for i, err := range failures {
		if i == 10 {
			t.Errorf("... and %d more", len(failures)-10)
			break
		}
		t.Error(err)
	}
	if calls.Load() < 100 {
		t.Errorf("only %d calls during the rollout", calls.Load())
	}
	if got := rt.Created(); got != 1 {
		t.Errorf("the rollout created %d computes, want 1", got)
	}
}

type rollingReplica struct {
	addr string
	stop context.CancelFunc
	done chan error
}

// l4Balancer forwards each TCP connection to one backend, round robin over
// the current set, and keeps it there for its lifetime.
type l4Balancer struct {
	ln    net.Listener
	mu    sync.Mutex
	set   []string
	next  int
	conns atomic.Int64
}

func newL4Balancer(t *testing.T) *l4Balancer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &l4Balancer{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go b.forward(c)
		}
	}()
	return b
}

func (b *l4Balancer) addr() string { return b.ln.Addr().String() }

func (b *l4Balancer) add(addr string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.set = append(b.set, addr)
}

func (b *l4Balancer) remove(addr string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, a := range b.set {
		if a == addr {
			b.set = append(b.set[:i], b.set[i+1:]...)
			return
		}
	}
}

func (b *l4Balancer) pick() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.set) == 0 {
		return ""
	}
	b.next++
	return b.set[b.next%len(b.set)]
}

func (b *l4Balancer) forward(c net.Conn) {
	defer c.Close()
	addr := b.pick()
	if addr == "" {
		return
	}
	up, err := net.Dial("tcp", addr)
	if err != nil {
		return
	}
	defer up.Close()
	b.conns.Add(1)
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, c); _ = up.(*net.TCPConn).CloseWrite(); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, up); _ = c.(*net.TCPConn).CloseWrite(); done <- struct{}{} }()
	<-done
	<-done
}
