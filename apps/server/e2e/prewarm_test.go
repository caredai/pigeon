package e2e

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

// TestPrewarm checks LFC offload and prewarm through endpoint_storage
// (architecture §4.4): a primary that read a table saves its LFC state
// every PIGEON_LFC_OFFLOAD_INTERVAL, and the compute RestartEndpoint
// starts loads it back. It skips when the compute has no LFC.
func TestPrewarm(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	offload := duration(t, "PIGEON_E2E_LFC_OFFLOAD_INTERVAL", 15*time.Second)

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:   proto.String(fmt.Sprintf("e2e-prewarm-%d", time.Now().Unix())),
		Limits: projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2)}.Build(),
		Defaults: projectv1.ProjectDefaults_builder{
			MinCu: proto.Float64(1), MaxCu: proto.Float64(1),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID, epID := created.GetProject().GetId(), created.GetEndpoint().GetId()
	t.Cleanup(func() {
		_, err := s.projects.DeleteProject(context.Background(), projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build())
		if err != nil {
			t.Errorf("delete project %s: %v", projectID, err)
		}
	})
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

	// The neon extension (LFC statistics, prewarm progress) lives in the
	// postgres database; the LFC is the instance's, so the table can be in
	// the project's own database.
	pu, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	pu.Path = "/postgres"
	statsURI := pu.String()
	c, _ := s.conn(ctx, t, statsURI)
	data, _ := s.conn(ctx, t, uri)
	var cachePath, maxSize, limit string
	if err := c.QueryRow(ctx, "SELECT current_setting('neon.file_cache_path', true), current_setting('neon.max_file_cache_size', true), current_setting('neon.file_cache_size_limit', true)").Scan(&cachePath, &maxSize, &limit); err != nil {
		t.Fatal(err)
	}
	t.Logf("LFC: path %q, max %s, limit %s", cachePath, maxSize, limit)
	if cachePath == "" || maxSize == "0" {
		t.Skip("the compute runs without an LFC")
	}

	// About 16 MB of heap, read once so it is in the LFC.
	exec(ctx, t, data, "CREATE TABLE warm AS SELECT g AS id, repeat('x', 300) AS pad FROM generate_series(1, 50000) g")
	var rows int
	if err := data.QueryRow(ctx, "SELECT count(*) FROM warm").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	_ = data.Close(ctx)
	used := lfcUsedPages(ctx, t, c)
	t.Logf("%d rows read, %d LFC pages in use", rows, used)
	if used == 0 {
		t.Fatal("the LFC holds no pages after reading the table")
	}
	_ = c.Close(ctx)

	// Two offload intervals: at least one offload after the read.
	time.Sleep(2*offload + 5*time.Second)
	// A connection right before the restart leaves the old address in the
	// proxy's wake_compute cache.
	warm, _ := s.conn(ctx, t, statsURI)
	var before string
	if err := warm.QueryRow(ctx, "SELECT inet_server_addr()::text").Scan(&before); err != nil {
		t.Fatal(err)
	}
	_ = warm.Close(ctx)
	res, err := s.endpoints.RestartEndpoint(ctx, endpointv1.RestartEndpointRequest_builder{
		ProjectId: proto.String(projectID), EndpointId: proto.String(epID),
	}.Build())
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	octx, cancel = context.WithTimeout(ctx, 3*time.Minute)
	err = s.wait(octx, projectID, res.GetOperations(), 200*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("restart operations: %v", err)
	}

	// The new compute loads the saved state on start. The first connection
	// goes straight to it: restart_compute told the proxy to drop the old
	// compute's cached address, which would otherwise cost the proxy's 2 s
	// connect timeout.
	c, took := s.conn(ctx, t, statsURI)
	var after string
	if err := c.QueryRow(ctx, "SELECT inet_server_addr()::text").Scan(&after); err != nil {
		t.Fatal(err)
	}
	t.Logf("first connection after the restart took %v; compute address %s, was %s", took, after, before)
	if took > maxStaleFree {
		t.Errorf("the first connection after the restart took %v (limit %v): the proxy dialed the old compute", took, maxStaleFree)
	}
	defer func() { _ = c.Close(context.Background()) }()
	var restarted string
	if err := c.QueryRow(ctx, "SELECT pg_postmaster_start_time()::text").Scan(&restarted); err != nil {
		t.Fatal(err)
	}
	waitFrom := time.Now()
	deadline := waitFrom.Add(time.Minute)
	for {
		var total, prewarmed, skipped, workers int
		err := c.QueryRow(ctx, "SELECT total_pages, prewarmed_pages, skipped_pages, active_workers FROM neon.get_prewarm_info()").Scan(&total, &prewarmed, &skipped, &workers)
		if err != nil {
			t.Fatal(err)
		}
		// Done once every saved page was loaded or skipped. active_workers
		// may stay 1 after that (seen 2026-12-12), so it does not decide.
		if total > 0 && prewarmed+skipped >= total {
			t.Logf("compute started %s prewarmed %d of %d pages (%d skipped), done %v after the first query, %d LFC pages in use",
				restarted, prewarmed, total, skipped, time.Since(waitFrom), lfcUsedPages(ctx, t, c))
			if prewarmed < total/2 {
				t.Errorf("prewarm loaded %d of %d pages", prewarmed, total)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no finished prewarm a minute after the restart: total %d, prewarmed %d, workers %d", total, prewarmed, workers)
		}
		time.Sleep(time.Second)
	}
}

func lfcUsedPages(ctx context.Context, t *testing.T, c *pgx.Conn) int64 {
	t.Helper()
	var n int64
	if err := c.QueryRow(ctx, "SELECT coalesce(max(lfc_value), 0) FROM neon.neon_lfc_stats WHERE lfc_key = 'file_cache_used_pages'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
