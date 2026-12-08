package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/dockertest"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store"
)

// TestAssembleAndServe wires a whole process against a real PostgreSQL
// 17/18 database from libs/dockertest, and Valkey when
// PIGEON_TEST_VALKEY_URL is set. The compute runtime does not touch
// Docker: its client connects only when a compute starts.
func TestAssembleAndServe(t *testing.T) {
	ctx := context.Background()
	dbURL, riverSchema := testSchema(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := validConfig(t, RoleAll)
	cfg.DatabaseURL = dbURL
	cfg.RiverSchema = riverSchema
	storconCalls := make(chan string, 16)
	storconSrv := fakeStorcon(t, storconCalls)
	cfg.Storage.ControllerURL = storconSrv.URL
	cfg.Cache = CacheConfig{Size: 100, TTL: time.Minute, ValkeyURL: os.Getenv(dockertest.EnvValkeyURL)}
	cfg.ScaleToZeroInterval, cfg.ReaperInterval, cfg.ComputeStaleAfter = time.Second, time.Second, 2*cfg.WakeTimeout
	cfg.PurgeInterval, cfg.BranchExpiryInterval = time.Second, time.Second
	cfg.TimelineReapInterval, cfg.TimelineGrace = time.Second, time.Hour
	cfg.StuckOperationInterval, cfg.StuckOperationAfter = time.Second, time.Minute
	cfg.MaintenanceInterval, cfg.MaintenanceAfter, cfg.MaintenanceNotice = time.Second, 28*24*time.Hour, 24*time.Hour
	webhooksSeen, webhookSigner := fakeWebhookReceiver(t, &cfg)

	// The schema exists, but Atlas has not recorded it: startup refuses.
	pool, err := openPool(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := store.ApplyMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := assemble(ctx, cfg, log, assembly{}); !errors.Is(err, store.ErrSchemaOutdated) {
		t.Fatalf("unrecorded migrations: %v", err)
	}
	recordBaseline(t, pool)

	// api runs last: the project it creates enqueues jobs no worker
	// should pick up (they would start a compute).
	for _, role := range []Role{RoleAll, RoleWorker, RoleAPI} {
		t.Run(string(role), func(t *testing.T) {
			cfg := cfg
			cfg.Role = role
			if role == RoleAPI {
				// The api role serves notify-attach with storcon's topology.
				cfg.Storage.Topology, cfg.Storage.HookToken = TopologyStorcon, "hook-secret"
			}
			// The all role exercises the API, the database and River, so
			// it records telemetry for checkTelemetry.
			var tel *recorder
			if role == RoleAll {
				tel = newRecorder(t)
			}
			p, err := assemble(ctx, cfg, log, assembly{tel: tel.telemetry()})
			if err != nil {
				t.Fatal(err)
			}
			defer p.close()
			if (p.jobs != nil) != role.runsWorkers() || (len(p.routes) > 0) != role.servesAPI() {
				t.Fatalf("jobs %v routes %d", p.jobs != nil, len(p.routes))
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var mln net.Listener
			if (p.metering != nil) != role.servesAPI() {
				t.Fatalf("metering routes %v", p.metering != nil)
			}
			if p.metering != nil {
				if mln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now()
			sctx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- serve(sctx, cfg, log, ln, mln, p) }()
			base := "http://" + ln.Addr().String()

			get := func(path string, header http.Header) int {
				t.Helper()
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
				for k, v := range header {
					req.Header[k] = v
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				return resp.StatusCode
			}
			if code := get("/healthz", nil); code != http.StatusOK {
				t.Errorf("healthz = %d", code)
			}
			// The proxy's access-control lookup of an unknown endpoint
			// reaches the store through the hook.
			path := hook.ProxyPrefix + "/get_endpoint_access_control?endpointish=ep-unknown-123456&role=app"
			// 404 either way: an unknown endpoint, or no hook routes.
			want := http.StatusNotFound
			auth := http.Header{"Authorization": {"Bearer " + cfg.ProxyToken}}
			if code := get(path, auth); code != want {
				t.Errorf("access control = %d, want %d", code, want)
			}
			if role.servesAPI() {
				if code := get(path, nil); code != http.StatusUnauthorized {
					t.Errorf("access control without token = %d", code)
				}
			}
			if role.servesAPI() {
				checkAPI(t, base, cfg.APIToken, role == RoleAPI)
			}
			if role == RoleAll {
				checkStorage(t, base, cfg.APIToken, pool, storconCalls)
				checkHooks(t, base, cfg.ProxyToken, pool)
				checkMetering(t, "http://"+mln.Addr().String(), pool, webhooksSeen, webhookSigner)
			}
			if role == RoleAPI {
				checkNotifyAttach(t, base, cfg.Storage.HookToken, pool)
			}
			if role.runsWorkers() {
				checkSweeps(t, pool, riverSchema, started)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if tel != nil {
				tel.check(t, pool)
			}
		})
	}
}

// testSchema creates a fresh schema in the libs/dockertest database and
// returns a URL whose search_path selects it, and a River schema name.
// Both are dropped when the test ends.
func testSchema(t *testing.T) (dbURL, riverSchema string) {
	t.Helper()
	url := dockertest.Postgres(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%x", time.Now().UnixNano())
	schema := "t_app_" + suffix
	riverSchema = "t_jobs_" + suffix
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+riverSchema+" CASCADE")
		_ = admin.Close(context.Background())
	})
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	return url + sep + "search_path=" + schema, riverSchema
}

// recordBaseline records the newest migration as applied, as
// `atlas migrate set` does, so startup's migration check passes.
func recordBaseline(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	vs, err := store.MigrationVersions()
	if err != nil {
		t.Fatal(err)
	}
	// A baseline at the newest version, as `atlas migrate set` records it.
	if _, err := pool.Exec(ctx, `CREATE TABLE atlas_schema_revisions (
		version varchar PRIMARY KEY, description varchar NOT NULL, type bigint NOT NULL DEFAULT 2,
		applied bigint NOT NULL DEFAULT 0, total bigint NOT NULL DEFAULT 0, executed_at timestamptz NOT NULL DEFAULT now(),
		execution_time bigint NOT NULL DEFAULT 0, error text, error_stmt text, hash varchar NOT NULL DEFAULT '',
		partial_hashes jsonb, operator_version varchar NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO atlas_schema_revisions (version, description, type) VALUES ($1, 'baseline', 1)`, vs[len(vs)-1]); err != nil {
		t.Fatal(err)
	}
}

// fakeStorcon answers tenant and timeline creation like the storage
// controller and reports each call as "METHOD path".
func fakeStorcon(t *testing.T, calls chan<- string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/control/v1/node/") {
			_, _ = io.WriteString(w, `{"id":1,"listen_pg_addr":"ps-1","listen_pg_port":6400}`)
			return
		}
		calls <- r.Method + " " + r.URL.Path
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		if len(parts) == 4 && parts[3] == "timeline" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tenant_id": parts[2], "timeline_id": body["new_timeline_id"],
				"last_record_lsn": "0/14EE2C8", "pg_version": body["pg_version"],
			})
			return
		}
		_, _ = io.WriteString(w, `{"shards":[]}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// checkStorage creates a suspended project (so no compute starts) and waits
// for the worker's create_timeline to create the tenant and the root
// timeline through the storage controller and mark the timeline ready.
func checkStorage(t *testing.T, base, token string, pool *pgxpool.Pool, calls <-chan string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/pigeon.project.v1.ProjectService/CreateProject",
		strings.NewReader(`{"name":"stored","historyRetentionSeconds":"3600","limits":{"maxCu":4,"suspended":true}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d %s", resp.StatusCode, b)
	}
	var got []string
	timeout := time.After(15 * time.Second)
	for len(got) < 2 {
		select {
		case c := <-calls:
			got = append(got, c)
		case <-timeout:
			t.Fatalf("storage calls: %v", got)
		}
	}
	if got[0] != "POST /v1/tenant" || !strings.HasSuffix(got[1], "/timeline") {
		t.Fatalf("storage calls: %v", got)
	}
	for {
		var state string
		err := pool.QueryRow(context.Background(), `SELECT t.state FROM timelines t JOIN projects p ON p.id = t.project_id WHERE p.name = 'stored'`).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		if state == "ready" {
			return
		}
		select {
		case <-timeout:
			t.Fatalf("timeline state %s", state)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// checkHooks calls the proxy hooks with a real endpoint ID in the path and
// the query, so checkTelemetry sees their spans and metrics. It does not
// wake the endpoint: that would start a Docker container.
func checkHooks(t *testing.T, base, token string, pool *pgxpool.Pool) {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `SELECT id FROM endpoints LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		hook.ProxyPrefix + "/endpoints/" + id + "/jwks",
		hook.ProxyPrefix + "/get_endpoint_access_control?endpointish=" + id + "&role=app&session_id=s-1",
	} {
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode >= 500 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
}

// checkNotifyAttach sends storage_controller's notify-attach for a tenant
// Pigeon does not know and checks that the placement is stored with the
// node's address from the fake controller.
func checkNotifyAttach(t *testing.T, base, token string, pool *pgxpool.Pool) {
	t.Helper()
	tenant := pgident.NewTenantID()
	send := func(token string) int {
		body := fmt.Sprintf(`{"tenant_id":%q,"preferred_az":null,"stripe_size":null,"shards":[{"node_id":1,"shard_number":0}]}`, tenant)
		req, _ := http.NewRequest(http.MethodPut, base+hook.StorconPrefix+"/notify-attach", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := send("wrong"); code != http.StatusUnauthorized {
		t.Errorf("notify-attach with a bad token = %d", code)
	}
	if code := send(token); code != http.StatusOK {
		t.Fatalf("notify-attach = %d", code)
	}
	var url string
	if err := pool.QueryRow(context.Background(), `SELECT pageserver_url FROM tenant_shards WHERE tenant_id = $1`, tenant.String()).Scan(&url); err != nil || url != "postgres://no_user@ps-1:6400" {
		t.Fatalf("stored placement: %q %v", url, err)
	}
}

// checkAPI calls the public API over the Connect protocol with JSON: it
// rejects a missing token and, if create is set, creates a project, which
// enqueues its Operations' jobs through the insert-only River client.
func checkAPI(t *testing.T, base, token string, create bool) {
	t.Helper()
	call := func(method, body, tok string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, base+"/pigeon.project.v1.ProjectService/"+method, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := call("ListProjects", "{}", ""); code != http.StatusUnauthorized {
		t.Errorf("no token: %d", code)
	}
	if code, body := call("ListProjects", "{}", token); code != http.StatusOK {
		t.Errorf("list: %d %s", code, body)
	}
	if !create {
		return
	}
	code, body := call("CreateProject", `{"name":"demo","historyRetentionSeconds":"86400","limits":{"maxCu":4}}`, token)
	if code != http.StatusOK || !strings.Contains(body, `"ACTION_START_COMPUTE"`) {
		t.Errorf("create: %d %s", code, body)
	}
}

// checkSweeps waits until River's leader has run both compute sweeps since
// since. A run
// may fail when no Docker daemon answers the reaper; it still ran.
func checkSweeps(t *testing.T, pool *pgxpool.Pool, riverSchema string, since time.Time) {
	t.Helper()
	// The compute sweeps, the project purge, the branch expiry, the orphan
	// sweep, compute maintenance, the stuck-operation sweep, the usage
	// aggregator and the webhook sender, each completed at least once.
	const want = 9
	q := "SELECT count(DISTINCT args->>'task') FROM " + pgx.Identifier{riverSchema, "river_job"}.Sanitize() +
		" WHERE kind = 'periodic' AND state = 'completed' AND finalized_at > $1"
	deadline := time.Now().Add(30 * time.Second)
	for {
		var n int
		if err := pool.QueryRow(context.Background(), q, since).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d sweeps completed in 30s", n, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
