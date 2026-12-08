package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/dockertest"
	"github.com/caredai/pigeon/libs/jobs"
	"github.com/caredai/pigeon/libs/neon/cplane"
	"github.com/caredai/pigeon/libs/store"
)

// wakeReplicas is how many api processes share the database and the cache
// bus in TestConcurrentWakeAcrossReplicas.
const wakeReplicas = 3

// computeBoot is how long a fake compute_ctl reports init after its
// compute started.
const computeBoot = 500 * time.Millisecond

// wakeCalls is how many wake_compute calls each burst fires.
const wakeCalls = 60

// TestConcurrentWakeAcrossReplicas fires bursts of concurrent wake_compute
// hook calls for one suspended endpoint at several api replicas, which share
// one database, one cache bus (Valkey when PIGEON_TEST_VALKEY_URL is set,
// PostgreSQL otherwise) and one compute runtime, as replicas share one
// Docker daemon. Each replica merges its own callers; across replicas the
// endpoint's compare-and-set decides. The runtime must create exactly one
// compute per burst, and every caller must get its address. A burst during
// an in-flight suspend_compute must be refused as busy and create nothing.
func TestConcurrentWakeAcrossReplicas(t *testing.T) {
	ctx := context.Background()
	dbURL, riverSchema := testSchema(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := validConfig(t, RoleAPI)
	cfg.DatabaseURL, cfg.RiverSchema = dbURL, riverSchema
	cfg.Cache = CacheConfig{Size: 100, TTL: time.Minute, ValkeyURL: os.Getenv(dockertest.EnvValkeyURL)}
	cfg.WakeTimeout = 30 * time.Second
	t.Logf("cache bus: %s", cfg.Cache.busKind())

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

	bases := make([]string, wakeReplicas)
	for i := range bases {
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
		done := make(chan error, 1)
		go func() { done <- serve(sctx, cfg, log, ln, nil, p) }()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			p.close()
		})
		bases[i] = "http://" + ln.Addr().String()
	}

	// A project through the API; no worker runs its Operations. Its
	// endpoint is then suspended, as suspend_compute leaves it.
	epID := createProjectEndpoint(t, bases[0], cfg.APIToken)
	cs := store.NewCoreStore(pool)
	forceState(t, cs, epID, core.ComputeIdle, "")

	// Burst 1: one compute for everyone.
	first := wakeBurst(t, bases, cfg.ProxyToken, epID, http.StatusOK)
	if rt.Created() != 1 {
		t.Fatalf("burst 1 created %d computes, want 1", rt.Created())
	}
	// Each replica ran its own wake-up: the first claimed the endpoint, the
	// others joined the start under the same compute ID.
	if n := len(rt.Launches()); n < 2 {
		t.Fatalf("burst 1 reached StartCompute from %d replicas; the race was not exercised", n)
	}
	ep := endpointOf(t, cs, epID)
	if ep.State != core.ComputeActive || ep.ComputeID != first {
		t.Fatalf("after burst 1: %+v, callers got %s", ep, first)
	}

	// Burst 2 during an in-flight suspend_compute: compute_ctl holds the
	// /terminate call until the burst is over.
	suspender := control.NewComputes(cs, rt, control.ComputesConfig{
		SpecURL: cfg.SpecURL, Terminate: ComputeCtlTerminator(signer, &http.Client{}), Log: log,
	})
	suspended := make(chan error, 1)
	go func() {
		suspended <- suspender.OperationHandlers()[core.ActionSuspendCompute].HandleOperation(ctx,
			core.Operation{ID: "op-suspend", Action: core.ActionSuspendCompute, ProjectID: ep.ProjectID, EndpointID: epID})
	}()
	select {
	case id := <-rt.terminating:
		if id != first {
			t.Fatalf("terminate reached compute %s, want %s", id, first)
		}
	case err := <-suspended:
		t.Fatalf("suspend returned before terminating: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("suspend never reached compute_ctl")
	}
	if got := endpointOf(t, cs, epID).State; got != core.ComputeSuspending {
		t.Fatalf("state during suspend: %s", got)
	}
	wakeBurst(t, bases, cfg.ProxyToken, epID, http.StatusConflict)
	if rt.Created() != 1 {
		t.Fatalf("a wake-up during suspend created a compute (%d)", rt.Created())
	}
	close(rt.release)
	if err := <-suspended; err != nil {
		t.Fatal(err)
	}
	if got := endpointOf(t, cs, epID); got.State != core.ComputeIdle || got.ComputeID != "" {
		t.Fatalf("after suspend: %+v", got)
	}

	// Burst 3: one fresh compute.
	third := wakeBurst(t, bases, cfg.ProxyToken, epID, http.StatusOK)
	if rt.Created() != 2 || third == first {
		t.Fatalf("burst 3: %d computes, compute %s (first %s)", rt.Created(), third, first)
	}
	if got := rt.unauthorized(); got != 0 {
		t.Errorf("compute_ctl rejected %d calls whose token named another compute", got)
	}
}

// wakeBurst fires wakeCalls concurrent wake_compute calls, spread over
// bases, and checks every status is want. For 200 it checks that every
// caller got the same address and compute, and returns the compute ID.
func wakeBurst(t *testing.T, bases []string, token, endpointID string, want int) string {
	t.Helper()
	type answer struct {
		code int
		body cplane.WakeCompute
		raw  string
		err  error
	}
	answers := make([]answer, wakeCalls)
	var wg sync.WaitGroup
	for i := range wakeCalls {
		wg.Go(func() {
			q := url.Values{"endpointish": {endpointID}, "session_id": {fmt.Sprintf("s-%d", i)}, "application_name": {"burst"}}
			req, _ := http.NewRequest(http.MethodGet, bases[i%len(bases)]+hook.ProxyPrefix+"/wake_compute?"+q.Encode(), nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				answers[i].err = err
				return
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			answers[i].code, answers[i].raw = resp.StatusCode, string(b)
			if resp.StatusCode == http.StatusOK {
				answers[i].err = json.Unmarshal(b, &answers[i].body)
			}
		})
	}
	wg.Wait()
	computeID, addr := "", ""
	for i, a := range answers {
		if a.err != nil || a.code != want {
			t.Fatalf("call %d: %d %s %v, want %d", i, a.code, a.raw, a.err, want)
		}
		if want != http.StatusOK {
			if !strings.Contains(a.raw, string(cplane.ReasonRunningOperations)) {
				t.Fatalf("call %d: %s", i, a.raw)
			}
			continue
		}
		if i == 0 {
			computeID, addr = a.body.Aux.ComputeID, a.body.Address
		}
		if a.body.Aux.ComputeID != computeID || a.body.Address != addr || addr == "" {
			t.Fatalf("call %d got %s at %s; call 0 got %s at %s", i, a.body.Aux.ComputeID, a.body.Address, computeID, addr)
		}
	}
	return computeID
}

func createProjectEndpoint(t *testing.T, base, token string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/pigeon.project.v1.ProjectService/CreateProject",
		strings.NewReader(`{"name":"wake","historyRetentionSeconds":"86400","limits":{"maxCu":4}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Endpoint struct {
			ID string `json:"id"`
		} `json:"endpoint"`
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create project: %d %s", resp.StatusCode, b)
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Endpoint.ID == "" {
		t.Fatalf("create project: %v %s", err, b)
	}
	return out.Endpoint.ID
}

func endpointOf(t *testing.T, cs core.Store, id string) core.Endpoint {
	t.Helper()
	var ep core.Endpoint
	err := cs.ReadTx(context.Background(), func(tx core.Tx) error {
		var err error
		ep, err = tx.GetEndpoint(context.Background(), id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ep
}

// forceState moves an endpoint to state, as an Operation would.
func forceState(t *testing.T, cs core.Store, id string, state core.ComputeState, computeID string) {
	t.Helper()
	err := cs.InTx(context.Background(), func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(context.Background(), id)
		if err != nil {
			return err
		}
		from := ep.Generation
		ep.State, ep.ComputeID, ep.Generation, ep.UpdatedAt = state, computeID, from+1, time.Now().UTC()
		ok, err := tx.TransitionEndpoint(context.Background(), &ep, from)
		if err == nil && !ok {
			err = fmt.Errorf("endpoint %s changed", id)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// computeCtlRuntime is a controltest.Runtime whose computes answer on a
// fake compute_ctl: /status reports running, and /terminate reports the
// compute it reached on terminating, then waits for release. It checks
// that each token names the compute the runtime runs, as compute_ctl does
// with the compute_id claim.
type computeCtlRuntime struct {
	*controltest.Runtime
	httpAddr    string
	terminating chan string
	release     chan struct{}

	mu       sync.Mutex
	rejected int
}

func newComputeCtlRuntime(t *testing.T, signer *crypto.Signer) *computeCtlRuntime {
	t.Helper()
	r := &computeCtlRuntime{
		Runtime:     controltest.NewRuntime(),
		terminating: make(chan string, 1),
		release:     make(chan struct{}),
	}
	jwks := crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// One endpoint runs here; its compute is the one being called.
		insts, _ := r.ListComputes(req.Context())
		if len(insts) != 1 {
			http.Error(w, `{"error":"no compute"}`, http.StatusServiceUnavailable)
			return
		}
		inst := insts[0]
		tok, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		if err := crypto.VerifyComputeToken(tok, jwks, crypto.ComputeAudience, inst.ComputeID, time.Now()); err != nil {
			r.mu.Lock()
			r.rejected++
			r.mu.Unlock()
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/status":
			if time.Since(inst.StartedAt) < computeBoot {
				// Still booting: every replica's callers arrive while the
				// endpoint is starting.
				_, _ = fmt.Fprintf(w, `{"status":"init","start_time":%q}`, inst.StartedAt.Format(time.RFC3339Nano))
				return
			}
			_, _ = fmt.Fprintf(w, `{"status":"running","start_time":%q}`, inst.StartedAt.Format(time.RFC3339Nano))
		case "/terminate":
			r.terminating <- inst.ComputeID
			select {
			case <-r.release:
			case <-req.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `{"lsn":null}`)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	r.httpAddr = strings.TrimPrefix(srv.URL, "http://")
	return r
}

func (r *computeCtlRuntime) unauthorized() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rejected
}

func (r *computeCtlRuntime) withHTTP(inst core.ComputeInstance) core.ComputeInstance {
	if inst.HTTPAddr != "" {
		inst.HTTPAddr = r.httpAddr
	}
	return inst
}

func (r *computeCtlRuntime) StartCompute(ctx context.Context, c core.ComputeLaunch) (core.ComputeInstance, error) {
	inst, err := r.Runtime.StartCompute(ctx, c)
	return r.withHTTP(inst), err
}

func (r *computeCtlRuntime) InspectCompute(ctx context.Context, endpointID string) (core.ComputeInstance, error) {
	inst, err := r.Runtime.InspectCompute(ctx, endpointID)
	return r.withHTTP(inst), err
}
