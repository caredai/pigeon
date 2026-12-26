package e2e

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"k8s.io/client-go/dynamic"

	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/dockertest"
	"github.com/caredai/pigeon/libs/neon/storcon"
	"github.com/caredai/pigeon/libs/pgident"
	accessv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1/accessv1connect"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1/branchv1connect"
	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1/endpointv1connect"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1/operationv1connect"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1/projectv1connect"
	snapshotv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/snapshot/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/snapshot/v1/snapshotv1connect"
	"github.com/caredai/pigeon/libs/runtime/neonvm"
)

// EnvE2E opts in to the end-to-end test.
const EnvE2E = "PIGEON_TEST_E2E"

// suspendTimeout is the shortest suspend timeout Pigeon accepts
// (computeplan.MinSuspendSeconds).
const suspendTimeout = 60 * time.Second

// defaultMaxColdWake bounds the slowest of the concurrent connections that
// wake a suspended compute (PIGEON_E2E_MAX_COLD_WAKE overrides it). It is
// the proxy's connect timeout: compose wakes in about 0.35 s (2026-12-12),
// and a stale wake_compute cache entry costs that timeout on top. A NeonVM
// compute boots a VM first and needs a larger bound.
const defaultMaxColdWake = 2 * time.Second

// Compute runtimes of the stack (PIGEON_E2E_RUNTIME): deploy/compose runs
// Docker computes, deploy/k3d NeonVM ones.
const (
	runtimeDocker = "docker"
	runtimeNeonVM = "neonvm"
)

// maxStaleFree is the most a connection to a running compute may take: a
// proxy that dials a stopped compute's cached address waits its 2 s
// connect timeout first.
const maxStaleFree = time.Second

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// images returns the locally built images the stack needs, resolved like
// deploy/compose/compose.yaml resolves them.
func images() []string {
	neon := env("NEON_IMAGE", "neon:local")
	out := []string{env("COMPUTE_IMAGE", "pigeon/compute-node-v19:"+env("COMPUTE_TAG", "local"))}
	for _, k := range []string{"STORAGE_BROKER_IMAGE", "STORAGE_CONTROLLER_IMAGE", "PAGESERVER_IMAGE", "SAFEKEEPER_IMAGE", "PROXY_IMAGE"} {
		if img := env(k, neon); !slices.Contains(out, img) {
			out = append(out, img)
		}
	}
	return out
}

func duration(t *testing.T, key string, def time.Duration) time.Duration {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return d
}

func integer(t *testing.T, key string, def int) int {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		t.Fatalf("%s=%q: want a positive integer", key, v)
	}
	return n
}

// Topologies of the stack (PIGEON_E2E_TOPOLOGY): compose.yaml runs the
// storage controller's, compose.static.yaml the static one.
const (
	topologyStorcon = "storcon"
	topologyStatic  = "static"
)

// stack is the API of a running deploy/compose or deploy/k3d stack.
type stack struct {
	api       string
	proxyPort string
	proxyHost string
	// runtime is runtimeDocker or runtimeNeonVM.
	runtime string
	// kube and kubeNamespace reach the NeonVM computes and the Data API's
	// PostgREST Deployments (runtimeNeonVM only).
	kube          dynamic.Interface
	kubeNamespace string
	// maxColdWake bounds a cold wake-up through the proxy.
	maxColdWake time.Duration
	// storcon reaches the storage controller with the storcon topology;
	// nil with the static one.
	storcon   *storcon.Client
	projects  projectv1connect.ProjectServiceClient
	access    accessv1connect.AccessServiceClient
	branches  branchv1connect.BranchServiceClient
	endpoints endpointv1connect.EndpointServiceClient
	ops       operationv1connect.OperationServiceClient
	snapshots snapshotv1connect.SnapshotServiceClient
	// anonymization manages anonymized branches.
	anonymization branchv1connect.AnonymizationServiceClient
	telemetry     projectv1connect.TelemetryServiceClient
}

// storconTokens mints a short-lived token per storage controller call,
// as Pigeon does (app.StorconTokens).
type storconTokens struct{ signer *crypto.Signer }

func (s storconTokens) Token(_ context.Context, scope storcon.Scope) (string, error) {
	return s.signer.StorageToken(string(scope), time.Now(), 5*time.Minute)
}

func newStack(t *testing.T) *stack {
	t.Helper()
	if os.Getenv(EnvE2E) != "1" {
		t.Skipf("set %s=1 to run against deploy/compose (see the package comment)", EnvE2E)
	}
	ctx := context.Background()
	s := &stack{
		api:       strings.TrimSuffix(env("PIGEON_E2E_API_URL", "http://127.0.0.1:"+env("PIGEON_PORT", "8080")), "/"),
		proxyPort: env("PROXY_PORT", "5432"),
		proxyHost: env("PIGEON_E2E_PROXY_HOST", "127.0.0.1"),
		runtime:   env("PIGEON_E2E_RUNTIME", runtimeDocker),
	}
	s.maxColdWake = duration(t, "PIGEON_E2E_MAX_COLD_WAKE", defaultMaxColdWake)
	switch s.runtime {
	case runtimeDocker:
		missing, err := dockertest.MissingImages(ctx, images()...)
		if err != nil {
			t.Skipf("cannot check the images: %v", err)
		}
		if len(missing) > 0 {
			t.Skipf("images not built locally: %s (see deploy/compose/compose.yaml)", strings.Join(missing, ", "))
		}
	case runtimeNeonVM:
		kubeconfig := env("PIGEON_E2E_KUBECONFIG", os.Getenv("KUBECONFIG"))
		if kubeconfig == "" {
			home, _ := os.UserHomeDir()
			kubeconfig = home + "/.kube/config"
		}
		dc, err := neonvm.DynamicClient(kubeconfig)
		if err != nil {
			t.Fatalf("PIGEON_E2E_RUNTIME=neonvm: %v", err)
		}
		s.kube = dc
		s.kubeNamespace = env("PIGEON_E2E_NEONVM_NAMESPACE", "pigeon-computes")
	default:
		t.Fatalf("PIGEON_E2E_RUNTIME=%q: want %s or %s", s.runtime, runtimeDocker, runtimeNeonVM)
	}
	switch topo := env("PIGEON_E2E_TOPOLOGY", topologyStorcon); topo {
	case topologyStorcon:
		// The storage controller runs strict: its API wants a token
		// signed with the stack's key, which only Pigeon's side holds.
		keyFile := env("PIGEON_E2E_SIGNING_KEY_FILE", "../../../deploy/compose/secrets/signing-key.pem")
		pemData, err := os.ReadFile(keyFile)
		if err != nil {
			t.Fatalf("signing key for the storage controller: %v", err)
		}
		signer, err := crypto.ParseSignerPEM(pemData)
		if err != nil {
			t.Fatalf("%s: %v", keyFile, err)
		}
		s.storcon = &storcon.Client{
			BaseURL: env("PIGEON_E2E_STORCON_URL", "http://127.0.0.1:"+env("STORCON_PORT", "1234")),
			HTTP:    &http.Client{Timeout: 30 * time.Second},
			Tokens:  storconTokens{signer},
		}
	case topologyStatic:
	default:
		t.Fatalf("PIGEON_E2E_TOPOLOGY=%q: want %s or %s", topo, topologyStorcon, topologyStatic)
	}
	s.waitReady(t)
	token := env("PIGEON_API_TOKEN", "dev-api-token")
	auth := connect.ClientInterceptor(func(next connect.ClientFunc) connect.ClientFunc {
		return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
			ci, ok := connect.CallInfoForClientContext(ctx)
			if !ok {
				ctx, ci = connect.NewClientContext(ctx)
			}
			ci.RequestHeader().Set("Authorization", "Bearer "+token)
			return next(ctx, spec)
		}
	})
	hc := &http.Client{Timeout: time.Minute}
	cc := connect.NewClient(connecthttp.NewTransport(hc, s.api), auth)
	s.projects = projectv1connect.NewProjectServiceClient(cc)
	s.access = accessv1connect.NewAccessServiceClient(cc)
	s.branches = branchv1connect.NewBranchServiceClient(cc)
	s.endpoints = endpointv1connect.NewEndpointServiceClient(cc)
	s.ops = operationv1connect.NewOperationServiceClient(cc)
	s.snapshots = snapshotv1connect.NewSnapshotServiceClient(cc)
	s.anonymization = branchv1connect.NewAnonymizationServiceClient(cc)
	s.telemetry = projectv1connect.NewTelemetryServiceClient(cc)
	return s
}

// waitReady waits for Pigeon's /readyz.
func (s *stack) waitReady(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		resp, err := http.Get(s.api + "/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		if time.Now().After(deadline) {
			t.Fatalf("Pigeon at %s is not ready (%v); start the stack: docker compose -f deploy/compose/compose.yaml up -d --pull never --build", s.api, err)
		}
		time.Sleep(time.Second)
	}
}

// wait polls ops until each is terminal and fails unless all finished or
// were skipped.
func (s *stack) wait(ctx context.Context, projectID string, ops []*operationv1.Operation, poll time.Duration) error {
	for _, op := range ops {
		for {
			res, err := s.ops.GetOperation(ctx, operationv1.GetOperationRequest_builder{
				ProjectId: proto.String(projectID), OperationId: proto.String(op.GetId()),
			}.Build())
			if err != nil {
				return err
			}
			cur := res.GetOperation()
			switch cur.GetStatus() {
			case operationv1.Status_STATUS_FINISHED, operationv1.Status_STATUS_SKIPPED:
			case operationv1.Status_STATUS_FAILED, operationv1.Status_STATUS_ERROR, operationv1.Status_STATUS_CANCELLED:
				return fmt.Errorf("operation %s (%s) ended %s: %s", cur.GetId(), cur.GetAction(), cur.GetStatus(), cur.GetError())
			default:
				select {
				case <-ctx.Done():
					return fmt.Errorf("operation %s (%s) still %s: %w", cur.GetId(), cur.GetAction(), cur.GetStatus(), ctx.Err())
				case <-time.After(poll):
				}
				continue
			}
			break
		}
	}
	return nil
}

func (s *stack) endpointState(ctx context.Context, projectID, endpointID string) (endpointv1.ComputeState, error) {
	res, err := s.endpoints.GetEndpoint(ctx, endpointv1.GetEndpointRequest_builder{
		ProjectId: proto.String(projectID), EndpointId: proto.String(endpointID),
	}.Build())
	if err != nil {
		return 0, err
	}
	return res.GetEndpoint().GetState(), nil
}

// conn connects through the proxy, which wakes the endpoint's compute, and
// reports how long the connection took.
func (s *stack) conn(ctx context.Context, t *testing.T, uri string) (*pgx.Conn, time.Duration) {
	t.Helper()
	c, took, err := s.dial(ctx, uri, 3*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return c, took
}

// dial is conn without the test: it is safe in goroutines.
func (s *stack) dial(ctx context.Context, uri string, timeout time.Duration) (*pgx.Conn, time.Duration, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return nil, 0, err
	}
	u.Host = net.JoinHostPort(u.Hostname(), s.proxyPort)
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, 0, err
	}
	// Dial the proxy's address instead of resolving the endpoint name:
	// TLS still sends the name as SNI, which is how the proxy finds the
	// endpoint, and the host's DNS (a fake-IP proxy tool, say) no longer
	// matters.
	cfg.LookupFunc = func(context.Context, string) ([]string, error) { return []string{s.proxyHost}, nil }
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	c, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return nil, 0, fmt.Errorf("connect to %s as %s: %w", u.Hostname(), cfg.User, err)
	}
	return c, time.Since(start), nil
}

// postmasterStart identifies the PostgreSQL instance behind c: a restart
// or another compute has another start time.
func postmasterStart(ctx context.Context, c *pgx.Conn) (string, error) {
	var v string
	err := c.QueryRow(ctx, "SELECT pg_postmaster_start_time()::text").Scan(&v)
	return v, err
}

// checkLiveRole creates a role through the API while the compute runs and
// checks that apply_config (compute_ctl /configure) put it on the running
// compute without a restart, then that deleting it removes it there too.
// The proxy authenticates the new role with the verifier Pigeon hands it,
// and the compute accepts it only if compute_ctl created it.
func (s *stack) checkLiveRole(ctx context.Context, t *testing.T, owner *pgx.Conn, projectID, branchID, epID, domain, database string) {
	t.Helper()
	before, err := postmasterStart(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	const role = "e2e_live"
	cr, err := s.access.CreateRole(ctx, accessv1.CreateRoleRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID), Name: proto.String(role),
	}.Build())
	if err != nil {
		t.Fatalf("create role: %v", err)
	}
	octx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	err = s.wait(octx, projectID, cr.GetOperations(), 100*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("create role operations: %v", err)
	}
	uri := pgident.ConnString(role, cr.GetPassword(), epID, domain, database, false)
	rc, _, err := s.dial(ctx, uri, time.Minute)
	if err != nil {
		t.Fatalf("new role on the running compute: %v", err)
	}
	var user string
	if err := rc.QueryRow(ctx, "SELECT current_user").Scan(&user); err != nil || user != role {
		t.Errorf("current_user %q (%v), want %s", user, err, role)
	}
	after, err := postmasterStart(ctx, rc)
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close(ctx)
	if after != before {
		t.Errorf("the compute restarted for a new role: postmaster started %s, then %s", before, after)
	}

	del, err := s.access.DeleteRole(ctx, accessv1.DeleteRoleRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID), RoleName: proto.String(role),
	}.Build())
	if err != nil {
		t.Fatalf("delete role: %v", err)
	}
	octx, cancel = context.WithTimeout(ctx, 2*time.Minute)
	err = s.wait(octx, projectID, del.GetOperations(), 100*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("delete role operations: %v", err)
	}
	var exists bool
	if err := owner.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_roles WHERE rolname = $1)", role).Scan(&exists); err != nil || exists {
		t.Errorf("role %s on the compute after DeleteRole: %v %v", role, exists, err)
	}
	if rc, _, err := s.dial(ctx, uri, 30*time.Second); err == nil {
		_ = rc.Close(ctx)
		t.Errorf("deleted role %s can still connect", role)
	}
	t.Logf("role %s created and dropped on the running compute (postmaster started %s)", role, before)
}

// concurrentWake opens n connections at once to a suspended endpoint
// through the proxy. Each one makes the proxy call wake_compute (its
// wake_compute lock is off by default, permits=0), so Pigeon gets up to n
// concurrent wake-ups. All must succeed on one PostgreSQL instance, and
// exactly one compute must have been started for the endpoint since the
// suspend: on Docker one create and one start of its container (a
// duplicate start would replace the container, one per endpoint, and show
// as a second create); on NeonVM one new VirtualMachine.
func (s *stack) concurrentWake(ctx context.Context, t *testing.T, uri, epID string, n int, since time.Time) []*pgx.Conn {
	t.Helper()
	var vmsCreated func() []string
	if s.runtime == runtimeNeonVM {
		vmsCreated = s.watchVMs(ctx, t, epID, since)
	}
	conns := make([]*pgx.Conn, n)
	errs := make([]error, n)
	took := make([]time.Duration, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { conns[i], took[i], errs[i] = s.dial(ctx, uri, 3*time.Minute) })
	}
	wg.Wait()
	starts := map[string]int{}
	for i, c := range conns {
		if errs[i] != nil {
			t.Errorf("connection %d of %d: %v", i, n, errs[i])
			continue
		}
		v, err := postmasterStart(ctx, c)
		if err != nil {
			t.Errorf("connection %d: %v", i, err)
			continue
		}
		starts[v]++
	}
	if len(starts) != 1 {
		t.Errorf("connections landed on %d PostgreSQL instances: %v", len(starts), starts)
	}
	t.Logf("%d concurrent connections woke the compute: fastest %v, slowest %v", n, slices.Min(took), slices.Max(took))
	// The proxy's connect timeout is 2 s. A wake-up that took longer
	// almost always means the proxy dialed the suspended compute's old
	// address from its wake_compute cache first (--wake-compute-cache
	// idle_ttl must stay below the suspend timeout).
	if slowest := slices.Max(took); slowest > s.maxColdWake {
		t.Errorf("cold wake-up took %v, more than %v", slowest, s.maxColdWake)
	}

	if s.runtime == runtimeNeonVM {
		if vms := vmsCreated(); len(vms) != 1 {
			t.Errorf("VirtualMachines of %s created since the suspend: %v, want one", epID, vms)
		}
		return conns
	}
	evs, err := dockertest.ContainerEvents(ctx, since, time.Now(), "neon/endpoint-id="+epID)
	if err != nil {
		t.Fatalf("docker events: %v", err)
	}
	actions := map[string]int{}
	for _, ev := range evs {
		actions[ev.Action]++
	}
	if actions["create"] != 1 || actions["start"] != 1 {
		t.Errorf("compute containers of %s since the suspend: %v, want one create and one start", epID, actions)
	}
	return conns
}

// checkSafekeepers checks which safekeepers the compute behind c streams
// WAL to (neon.safekeepers, which compute_ctl writes from the spec's
// safekeeper_connstrings and safekeepers_generation as
// "g#<generation>:<host:port>,...": compute_tools/src/config.rs). With the
// storcon topology they must be the members storage_controller placed the
// compute's timeline on (GET .../locate), resolved to the addresses it
// registered, with its generation: Pigeon recorded them when it created
// the timeline, and the spec took them from there. With the static
// topology the setting is only logged.
func (s *stack) checkSafekeepers(ctx context.Context, t *testing.T, c *pgx.Conn, what string) {
	t.Helper()
	var value, tenant, timeline string
	err := c.QueryRow(ctx, "SELECT current_setting('neon.safekeepers'), current_setting('neon.tenant_id'), current_setting('neon.timeline_id')").
		Scan(&value, &tenant, &timeline)
	if err != nil {
		t.Fatalf("%s: read the neon settings: %v", what, err)
	}
	t.Logf("%s: timeline %s, neon.safekeepers=%q", what, timeline, value)
	if s.storcon == nil {
		return
	}
	rest, ok := strings.CutPrefix(value, "g#")
	genStr, list, ok2 := strings.Cut(rest, ":")
	gen, err := strconv.ParseUint(genStr, 10, 32)
	if !ok || !ok2 || err != nil {
		t.Fatalf("%s: neon.safekeepers=%q has no generation: the spec did not take a storcon-managed set", what, value)
	}
	got := strings.Split(list, ",")
	slices.Sort(got)

	tid, err := pgident.ParseTenantID(tenant)
	if err != nil {
		t.Fatal(err)
	}
	tlid, err := pgident.ParseTimelineID(timeline)
	if err != nil {
		t.Fatal(err)
	}
	loc, err := s.storcon.LocateTimeline(ctx, tid, tlid)
	if err != nil {
		t.Fatalf("%s: locate timeline %s: %v", what, timeline, err)
	}
	var want []string
	for _, id := range append(slices.Clone(loc.SkSet), loc.NewSkSet...) {
		sk, err := s.storcon.GetSafekeeper(ctx, id)
		if err != nil {
			t.Fatalf("%s: safekeeper %d: %v", what, id, err)
		}
		addr, err := storcon.SafekeeperAddr(sk)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(want, addr) {
			want = append(want, addr)
		}
	}
	slices.Sort(want)
	if uint32(gen) != loc.Generation || !slices.Equal(got, want) {
		t.Errorf("%s: compute uses generation %d %v, storage_controller has generation %d %v", what, gen, got, loc.Generation, want)
	}
	// compose.yaml runs three safekeepers in distinct zones, and the
	// storage controller places a timeline on three.
	if len(loc.SkSet) != 3 {
		t.Errorf("%s: timeline %s is on %d safekeepers, want 3", what, timeline, len(loc.SkSet))
	}
}

func exec(ctx context.Context, t *testing.T, c *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := c.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func count(ctx context.Context, t *testing.T, c *pgx.Conn) int {
	t.Helper()
	var n int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM e2e").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// p95 returns the nearest-rank 95th percentile.
func p95(ds []time.Duration) time.Duration {
	s := slices.Clone(ds)
	slices.Sort(s)
	return s[int(math.Ceil(0.95*float64(len(s))))-1]
}

func TestP95(t *testing.T) {
	var ds []time.Duration
	for i := 1; i <= 20; i++ {
		ds = append(ds, time.Duration(21-i)*time.Millisecond)
	}
	if got := p95(ds); got != 19*time.Millisecond {
		t.Errorf("p95 = %v", got)
	}
	if got := p95([]time.Duration{time.Second}); got != time.Second {
		t.Errorf("p95 of one = %v", got)
	}
}

// TestLoop runs the Phase 1a loop. See the package comment.
func TestLoop(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	runs := integer(t, "PIGEON_E2E_BRANCH_RUNS", 20)
	pgVersion := integer(t, "PIGEON_E2E_PG_VERSION", 19)
	branchP95 := duration(t, "PIGEON_E2E_BRANCH_P95", time.Second)
	suspendWait := duration(t, "PIGEON_E2E_SUSPEND_WAIT", 5*time.Minute)
	wakeConns := integer(t, "PIGEON_E2E_WAKE_CONNS", 20)

	// 1. A project whose computes suspend after the shortest timeout.
	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:      proto.String(fmt.Sprintf("e2e-%d", time.Now().Unix())),
		PgVersion: proto.Int32(int32(pgVersion)),
		Limits: projectv1.ProjectLimits_builder{
			MaxCu: proto.Float64(2), MaxBranches: proto.Int32(int32(runs + 5)),
		}.Build(),
		Defaults: projectv1.ProjectDefaults_builder{
			MinCu: proto.Float64(0.25), MaxCu: proto.Float64(1),
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID, epID := created.GetProject().GetId(), created.GetEndpoint().GetId()
	s.cleanupProject(t, projectID)
	t.Logf("project %s, endpoint %s", projectID, epID)
	octx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	err = s.wait(octx, projectID, created.GetOperations(), 200*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("project operations: %v", err)
	}
	var uri string
	for _, u := range created.GetConnectionUris() {
		if !u.GetPooled() {
			uri = u.GetUri()
		}
	}
	if uri == "" || created.GetPassword() == "" {
		t.Fatal("CreateProject returned no connection URI or password (is PIGEON_PROXY_DOMAIN set?)")
	}
	pu, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	domain := strings.TrimPrefix(pu.Hostname(), epID+".")

	// 2. Connect through the proxy (waking the compute) and run SQL.
	c, took := s.conn(ctx, t, uri)
	t.Logf("first connection (wake-up) took %v", took)
	exec(ctx, t, c, "CREATE TABLE e2e (id int PRIMARY KEY, note text)")
	exec(ctx, t, c, "INSERT INTO e2e SELECT g, 'parent' FROM generate_series(1, 100) g")
	var version string
	if err := c.QueryRow(ctx, "SHOW server_version_num").Scan(&version); err != nil || !strings.HasPrefix(version, strconv.Itoa(pgVersion)) {
		t.Errorf("server_version_num %q (%v), want %d", version, err, pgVersion)
	}
	s.checkSafekeepers(ctx, t, c, "project compute")
	s.checkLiveRole(ctx, t, c, projectID, created.GetBranch().GetId(), epID, domain, created.GetDatabase().GetName())
	_ = c.Close(ctx)

	// 3. A branch with its own compute sees the parent's data, and its
	// writes stay on the branch.
	br, err := s.branches.CreateBranch(ctx, branchv1.CreateBranchRequest_builder{
		ProjectId: proto.String(projectID),
		Endpoint: endpointv1.ComputeSettings_builder{
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create branch: %v", err)
	}
	if len(br.GetEndpoints()) != 1 {
		t.Fatalf("branch endpoints: %d", len(br.GetEndpoints()))
	}
	octx, cancel = context.WithTimeout(ctx, 5*time.Minute)
	err = s.wait(octx, projectID, br.GetOperations(), 200*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("branch operations: %v", err)
	}
	brURI := pgident.ConnString(created.GetRole().GetName(), created.GetPassword(), br.GetEndpoints()[0].GetId(),
		domain, created.GetDatabase().GetName(), false)
	bc, _ := s.conn(ctx, t, brURI)
	if n := count(ctx, t, bc); n != 100 {
		t.Errorf("branch sees %d rows, want 100", n)
	}
	exec(ctx, t, bc, "INSERT INTO e2e VALUES (101, 'branch')")
	s.checkSafekeepers(ctx, t, bc, "branch compute")
	_ = bc.Close(ctx)

	// 4. Branch creation latency, compute start excluded: CreateBranch
	// without an endpoint until its Operations finished.
	var ds []time.Duration
	for i := range runs {
		start := time.Now()
		res, err := s.branches.CreateBranch(ctx, branchv1.CreateBranchRequest_builder{
			ProjectId: proto.String(projectID), Name: proto.String(fmt.Sprintf("latency-%d", i)),
		}.Build())
		if err == nil {
			octx, cancel = context.WithTimeout(ctx, time.Minute)
			err = s.wait(octx, projectID, res.GetOperations(), 10*time.Millisecond)
			cancel()
		}
		if err != nil {
			t.Fatalf("branch %d: %v", i, err)
		}
		ds = append(ds, time.Since(start))
		del, err := s.branches.DeleteBranch(ctx, branchv1.DeleteBranchRequest_builder{
			ProjectId: proto.String(projectID), BranchId: proto.String(res.GetBranch().GetId()),
		}.Build())
		if err == nil {
			octx, cancel = context.WithTimeout(ctx, time.Minute)
			err = s.wait(octx, projectID, del.GetOperations(), 50*time.Millisecond)
			cancel()
		}
		if err != nil {
			t.Fatalf("delete branch %d: %v", i, err)
		}
	}
	got := p95(ds)
	t.Logf("branch creation over %d runs: p95 %v, min %v, max %v", runs, got, slices.Min(ds), slices.Max(ds))
	if got >= branchP95 {
		t.Errorf("branch creation p95 %v, want < %v", got, branchP95)
	}

	// 5. With no connections left, the compute suspends after its timeout
	// (plus a scale-to-zero sweep).
	deadline := time.Now().Add(suspendTimeout + suspendWait)
	for {
		st, err := s.endpointState(ctx, projectID, epID)
		if err != nil {
			t.Fatal(err)
		}
		if st == endpointv1.ComputeState_COMPUTE_STATE_IDLE {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("endpoint %s still %s after %v", epID, st, suspendTimeout+suspendWait)
		}
		time.Sleep(5 * time.Second)
	}
	t.Logf("endpoint %s suspended", epID)
	suspended := time.Now()

	// 6. Concurrent connections wake it once, and the data is there; the
	// branch's write did not reach the parent.
	conns := s.concurrentWake(ctx, t, uri, epID, wakeConns, suspended)
	defer func() {
		for _, c := range conns {
			if c != nil {
				_ = c.Close(ctx)
			}
		}
	}()
	if conns[0] == nil {
		t.FailNow()
	}
	c = conns[0]
	if n := count(ctx, t, c); n != 100 {
		t.Errorf("parent has %d rows after wake-up, want 100", n)
	}
	st, err := s.endpointState(ctx, projectID, epID)
	if err != nil || st != endpointv1.ComputeState_COMPUTE_STATE_ACTIVE {
		t.Errorf("endpoint after wake-up: %s %v", st, err)
	}
}

// TestSchemaOnly creates a schema-only branch (init_source schema-only) of
// a project's main branch: its compute must have the source's schema,
// owned by the project's role, with no rows, no trace of the load's
// temporary superuser, and neon.max_cluster_size set from the project's
// max_schema_only_branch_bytes.
func TestSchemaOnly(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	pgVersion := integer(t, "PIGEON_E2E_PG_VERSION", 19)

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:      proto.String(fmt.Sprintf("e2e-schema-%d", time.Now().Unix())),
		PgVersion: proto.Int32(int32(pgVersion)),
		Limits: projectv1.ProjectLimits_builder{
			MaxCu: proto.Float64(2), MaxSchemaOnlyBranchBytes: proto.Int64(512 << 20),
		}.Build(),
		Defaults: projectv1.ProjectDefaults_builder{
			MinCu: proto.Float64(0.25), MaxCu: proto.Float64(1),
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID, epID := created.GetProject().GetId(), created.GetEndpoint().GetId()
	s.cleanupProject(t, projectID)
	octx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	err = s.wait(octx, projectID, created.GetOperations(), 200*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("project operations: %v", err)
	}
	var uri string
	for _, u := range created.GetConnectionUris() {
		if !u.GetPooled() {
			uri = u.GetUri()
		}
	}
	pu, err := url.Parse(uri)
	if err != nil || created.GetPassword() == "" {
		t.Fatalf("CreateProject returned no usable connection URI (%v)", err)
	}
	domain := strings.TrimPrefix(pu.Hostname(), epID+".")
	role, database := created.GetRole().GetName(), created.GetDatabase().GetName()

	c, _ := s.conn(ctx, t, uri)
	for _, q := range []string{
		"CREATE SCHEMA app",
		"CREATE TYPE app.mood AS ENUM ('ok', 'sad')",
		"CREATE TABLE app.items (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, mood app.mood, note text)",
		"CREATE INDEX items_note ON app.items (note)",
		"INSERT INTO app.items (mood, note) SELECT 'ok', 'row ' || g FROM generate_series(1, 1000) g",
		"CREATE VIEW app.sad AS SELECT * FROM app.items WHERE mood = 'sad'",
		`CREATE FUNCTION app.double(x int) RETURNS int LANGUAGE plpgsql AS $f$ BEGIN RETURN x * 2; END $f$`,
		"CREATE FUNCTION app.triple(x int) RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT x * 3; END",
		"COMMENT ON TABLE app.items IS 'copied'",
	} {
		exec(ctx, t, c, q)
	}
	_ = c.Close(ctx)

	br, err := s.branches.CreateBranch(ctx, branchv1.CreateBranchRequest_builder{
		ProjectId:  proto.String(projectID),
		Name:       proto.String("schema"),
		InitSource: branchv1.InitSource_INIT_SOURCE_SCHEMA_ONLY.Enum(),
		Endpoint: endpointv1.ComputeSettings_builder{
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create schema-only branch: %v", err)
	}
	if k := br.GetBranch().GetParentId(); k != "" {
		t.Errorf("schema-only branch has parent %q", k)
	}
	start := time.Now()
	octx, cancel = context.WithTimeout(ctx, 10*time.Minute)
	err = s.wait(octx, projectID, br.GetOperations(), time.Second)
	cancel()
	if err != nil {
		t.Fatalf("schema-only branch operations: %v", err)
	}
	t.Logf("schema-only branch ready in %v", time.Since(start))

	bc, _ := s.conn(ctx, t, pgident.ConnString(role, created.GetPassword(), br.GetEndpoints()[0].GetId(), domain, database, false))
	defer func() { _ = bc.Close(ctx) }()
	var rows, double, triple int
	var owner, comment, restoreRoles, capMB string
	for _, q := range []struct {
		sql  string
		dest []any
	}{
		{"SELECT count(*) FROM app.items", []any{&rows}},
		{"SELECT app.double(21), app.triple(2)", []any{&double, &triple}},
		{"SELECT tableowner, obj_description('app.items'::regclass) FROM pg_tables WHERE schemaname = 'app' AND tablename = 'items'", []any{&owner, &comment}},
		{"SELECT count(*)::text FROM pg_roles WHERE rolname = 'pigeon_schema_restore'", []any{&restoreRoles}},
		{"SHOW neon.max_cluster_size", []any{&capMB}},
	} {
		if err := bc.QueryRow(ctx, q.sql).Scan(q.dest...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	if rows != 0 || double != 42 || triple != 6 || owner != role || comment != "copied" || restoreRoles != "0" || capMB != "512MB" {
		t.Errorf("schema-only branch: rows %d, double %d, triple %d, owner %q (want %q), comment %q, restore roles %s, cap %s",
			rows, double, triple, owner, role, comment, restoreRoles, capMB)
	}
	exec(ctx, t, bc, "INSERT INTO app.items (mood, note) VALUES ('sad', 'branch')")
	var sad int
	if err := bc.QueryRow(ctx, "SELECT count(*) FROM app.sad").Scan(&sad); err != nil || sad != 1 {
		t.Errorf("view on the schema-only branch: %d %v", sad, err)
	}
}

// TestSnapshots takes a snapshot of the root branch, writes more, and
// restores the snapshot to a new branch and onto the root branch (which
// keeps a backup branch with the later writes); then deletes the
// snapshot.
func TestSnapshots(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	pgVersion := integer(t, "PIGEON_E2E_PG_VERSION", 19)

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:      proto.String(fmt.Sprintf("e2e-snapshot-%d", time.Now().Unix())),
		PgVersion: proto.Int32(int32(pgVersion)),
		Limits:    projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2), MaxSnapshots: proto.Int32(5)}.Build(),
		Defaults: projectv1.ProjectDefaults_builder{
			MinCu: proto.Float64(0.25), MaxCu: proto.Float64(1),
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID, mainID, epID := created.GetProject().GetId(), created.GetBranch().GetId(), created.GetEndpoint().GetId()
	s.cleanupProject(t, projectID)
	waitOps := func(what string, ops []*operationv1.Operation) {
		t.Helper()
		start := time.Now()
		octx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if err := s.wait(octx, projectID, ops, 200*time.Millisecond); err != nil {
			t.Fatalf("%s operations: %v", what, err)
		}
		t.Logf("%s finished in %v", what, time.Since(start))
	}
	waitOps("project", created.GetOperations())
	var uri string
	for _, u := range created.GetConnectionUris() {
		if !u.GetPooled() {
			uri = u.GetUri()
		}
	}
	pu, err := url.Parse(uri)
	if err != nil || created.GetPassword() == "" {
		t.Fatalf("CreateProject returned no usable connection URI (%v)", err)
	}
	domain := strings.TrimPrefix(pu.Hostname(), epID+".")
	open := func(endpointID string) *pgx.Conn {
		c, _ := s.conn(ctx, t, pgident.ConnString(created.GetRole().GetName(), created.GetPassword(), endpointID,
			domain, created.GetDatabase().GetName(), false))
		return c
	}

	c := open(epID)
	exec(ctx, t, c, "CREATE TABLE e2e (id int PRIMARY KEY, note text)")
	exec(ctx, t, c, "INSERT INTO e2e SELECT g, 'before' FROM generate_series(1, 100) g")

	// A snapshot of the head, then more writes.
	sn, err := s.snapshots.CreateSnapshot(ctx, snapshotv1.CreateSnapshotRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(mainID), Name: proto.String("before"),
	}.Build())
	if err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	waitOps("create snapshot", sn.GetOperations())
	snapshotID := sn.GetSnapshot().GetId()
	got, err := s.snapshots.GetSnapshot(ctx, snapshotv1.GetSnapshotRequest_builder{
		ProjectId: proto.String(projectID), SnapshotId: proto.String(snapshotID),
	}.Build())
	if err != nil || got.GetSnapshot().GetState() != snapshotv1.State_STATE_READY || got.GetSnapshot().GetLsn() == "" {
		t.Fatalf("snapshot after create: %v %v", got, err)
	}
	t.Logf("snapshot %s at %s", snapshotID, got.GetSnapshot().GetLsn())
	exec(ctx, t, c, "INSERT INTO e2e SELECT g, 'after' FROM generate_series(101, 150) g")
	_ = c.Close(ctx)

	// Restore to a new root branch: it sees only the snapshot's rows.
	rn, err := s.snapshots.RestoreSnapshot(ctx, snapshotv1.RestoreSnapshotRequest_builder{
		ProjectId: proto.String(projectID), SnapshotId: proto.String(snapshotID), Name: proto.String("restored"),
		Endpoint: endpointv1.ComputeSettings_builder{
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("restore to a new branch: %v", err)
	}
	if rn.GetBranch().GetParentId() != "" || len(rn.GetEndpoints()) != 1 {
		t.Fatalf("restored branch: %v", rn)
	}
	waitOps("restore to a new branch", rn.GetOperations())
	rc := open(rn.GetEndpoints()[0].GetId())
	if n := count(ctx, t, rc); n != 100 {
		t.Errorf("restored branch sees %d rows, want 100", n)
	}
	exec(ctx, t, rc, "INSERT INTO e2e VALUES (1000, 'restored')")
	_ = rc.Close(ctx)

	// Restore onto the root branch: its compute restarts on the
	// snapshot's data, and the backup branch keeps the later writes.
	ro, err := s.snapshots.RestoreSnapshot(ctx, snapshotv1.RestoreSnapshotRequest_builder{
		ProjectId: proto.String(projectID), SnapshotId: proto.String(snapshotID),
		TargetBranchId: proto.String(mainID), PreserveUnderName: proto.String("main-before-restore"),
	}.Build())
	if err != nil {
		t.Fatalf("restore onto the root branch: %v", err)
	}
	waitOps("restore onto the root branch", ro.GetOperations())
	mc := open(epID)
	if n := count(ctx, t, mc); n != 100 {
		t.Errorf("root branch after restore sees %d rows, want 100", n)
	}
	_ = mc.Close(ctx)
	brs, err := s.branches.ListBranches(ctx, branchv1.ListBranchesRequest_builder{ProjectId: proto.String(projectID)}.Build())
	if err != nil {
		t.Fatal(err)
	}
	backup := ""
	for _, b := range brs.GetBranches() {
		if b.GetName() == "main-before-restore" {
			backup = b.GetId()
		}
	}
	if backup == "" {
		t.Fatalf("no backup branch: %v", brs)
	}
	be, err := s.endpoints.CreateEndpoint(ctx, endpointv1.CreateEndpointRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(backup),
	}.Build())
	if err != nil {
		t.Fatalf("endpoint on the backup branch: %v", err)
	}
	waitOps("backup endpoint", be.GetOperations())
	bc := open(be.GetEndpoint().GetId())
	if n := count(ctx, t, bc); n != 150 {
		t.Errorf("backup branch sees %d rows, want 150", n)
	}
	_ = bc.Close(ctx)

	// Deleting the snapshot leaves the restored branches working.
	del, err := s.snapshots.DeleteSnapshot(ctx, snapshotv1.DeleteSnapshotRequest_builder{
		ProjectId: proto.String(projectID), SnapshotId: proto.String(snapshotID),
	}.Build())
	if err != nil {
		t.Fatalf("delete snapshot: %v", err)
	}
	waitOps("delete snapshot", del.GetOperations())
	rc = open(rn.GetEndpoints()[0].GetId())
	if n := count(ctx, t, rc); n != 101 {
		t.Errorf("restored branch after the snapshot's deletion sees %d rows, want 101", n)
	}
	_ = rc.Close(ctx)
}

// cleanupProject registers a t.Cleanup that deletes projectID, retrying while
// background sweeps (such as scale-to-zero suspend_compute) hold the project lock.
func (s *stack) cleanupProject(t *testing.T, projectID string) {
	t.Helper()
	t.Cleanup(func() {
		var err error
		for range 30 {
			_, err = s.projects.DeleteProject(context.Background(), projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build())
			if connect.CodeOf(err) != connect.CodeAborted {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if err != nil {
			t.Errorf("delete project %s: %v", projectID, err)
		}
	})
}
