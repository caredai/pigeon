package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/store"
)

// TestAssembleAndServe wires a whole process against a real database:
// PIGEON_TEST_DATABASE_URL must point at a PostgreSQL 17/18 database the
// test may write to. It does not touch Docker: the Docker client connects
// only when a compute starts.
func TestAssembleAndServe(t *testing.T) {
	url := os.Getenv("PIGEON_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PIGEON_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	suffix := fmt.Sprintf("%x", time.Now().UnixNano())
	schema, riverSchema := "t_app_"+suffix, "t_jobs_"+suffix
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
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := validConfig(t, RoleAll)
	cfg.DatabaseURL = url + sep + "search_path=" + schema
	cfg.RiverSchema = riverSchema

	// The schema exists, but Atlas has not recorded it: startup refuses.
	pool, err := openPool(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := store.ApplyMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := assemble(ctx, cfg, log); !errors.Is(err, store.ErrSchemaOutdated) {
		t.Fatalf("unrecorded migrations: %v", err)
	}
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

	for _, role := range []Role{RoleAll, RoleAPI, RoleWorker} {
		t.Run(string(role), func(t *testing.T) {
			cfg := cfg
			cfg.Role = role
			p, err := assemble(ctx, cfg, log)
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
			sctx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- serve(sctx, cfg, log, ln, p) }()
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
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
