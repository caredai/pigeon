package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/neon/storcon"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

// TestPageserverMove moves a running compute's tenant to the other
// pageserver of compose.yaml with the storage controller's migrate API.
// The storage controller reports the new attachment to Pigeon
// (notify-attach), whose apply_config hands the running compute the new
// pageserver (/configure): the same PostgreSQL instance then reads and
// writes through the other pageserver, without a restart (architecture
// §5.1 item 2). It needs the storcon topology and two pageservers.
func TestPageserverMove(t *testing.T) {
	s := newStack(t)
	if s.storcon == nil {
		t.Skip("needs the storcon topology")
	}
	ctx := context.Background()

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:   proto.String(fmt.Sprintf("e2e-move-%d", time.Now().Unix())),
		Limits: projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2)}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID := created.GetProject().GetId()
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

	c, _ := s.conn(ctx, t, uri)
	defer func() { _ = c.Close(context.Background()) }()
	exec(ctx, t, c, "CREATE TABLE moved (id int PRIMARY KEY, note text)")
	exec(ctx, t, c, "INSERT INTO moved SELECT g, 'before' FROM generate_series(1, 1000) g")
	var tenant, connstr, started string
	if err := c.QueryRow(ctx, "SELECT current_setting('neon.tenant_id'), current_setting('neon.pageserver_connstring'), pg_postmaster_start_time()::text").
		Scan(&tenant, &connstr, &started); err != nil {
		t.Fatal(err)
	}

	// The tenant has one shard; move it to the pageserver it is not on.
	var desc struct {
		Shards []struct {
			TenantShardID string `json:"tenant_shard_id"`
			NodeAttached  *int   `json:"node_attached"`
		} `json:"shards"`
	}
	s.storconCall(ctx, t, http.MethodGet, "/control/v1/tenant/"+tenant, nil, &desc)
	if len(desc.Shards) != 1 || desc.Shards[0].NodeAttached == nil {
		t.Fatalf("tenant %s: %+v", tenant, desc)
	}
	from := *desc.Shards[0].NodeAttached
	nodes := s.storconNodes(ctx, t)
	if len(nodes) < 2 {
		t.Skipf("the storage controller has %d pageserver(s); the move needs two", len(nodes))
	}
	to := nodes[0]
	if to == from {
		to = nodes[1]
	}
	t.Logf("tenant %s on pageserver %d (%s); moving it to %d", tenant, from, connstr, to)
	moved := time.Now()
	s.storconCall(ctx, t, http.MethodPut, "/control/v1/tenant/"+desc.Shards[0].TenantShardID+"/migrate",
		// prewarm false cuts over at once. The default, a graceful move,
		// first warms a secondary on the target and cuts over when its
		// heatmap is in, about 70 s on compose (2026-12-12); Pigeon handles
		// the cut-over notification the same way.
		map[string]any{"node_id": to, "origin_node_id": from, "migration_config": map[string]any{"prewarm": false}}, nil)

	// The compute learns the new pageserver without a restart.
	node, err := s.storcon.GetNode(ctx, uint64(to))
	if err != nil {
		t.Fatal(err)
	}
	deadline := moved.Add(2 * time.Minute)
	for {
		var now string
		if err := c.QueryRow(ctx, "SELECT current_setting('neon.pageserver_connstring')").Scan(&now); err != nil {
			t.Fatalf("the session ended during the move: %v", err)
		}
		if now != connstr && strings.Contains(now, fmt.Sprintf("%s:%d", node.ListenPgAddr, node.ListenPgPort)) {
			t.Logf("compute uses %s %v after the migrate call", now, time.Since(moved))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("compute still uses %s two minutes after the move to node %d (%s:%d)", now, to, node.ListenPgAddr, node.ListenPgPort)
		}
		time.Sleep(500 * time.Millisecond)
	}

	// The same instance writes and reads through the new pageserver. The
	// update touches every page, and a fresh relation has no cached pages.
	exec(ctx, t, c, "UPDATE moved SET note = 'after'")
	exec(ctx, t, c, "CREATE TABLE fresh AS SELECT g AS id FROM generate_series(1, 1000) g")
	var after, fresh int
	var again string
	if err := c.QueryRow(ctx, "SELECT (SELECT count(*) FROM moved WHERE note = 'after'), (SELECT count(*) FROM fresh), pg_postmaster_start_time()::text").
		Scan(&after, &fresh, &again); err != nil {
		t.Fatal(err)
	}
	if after != 1000 || fresh != 1000 {
		t.Errorf("after the move: %d updated rows, %d fresh rows, want 1000 each", after, fresh)
	}
	if again != started {
		t.Errorf("the compute restarted during the move: postmaster start %s, was %s", again, started)
	}

	// A new connection, after the cache is cold, reads the rows back.
	c2, _ := s.conn(ctx, t, uri)
	defer func() { _ = c2.Close(context.Background()) }()
	if err := c2.QueryRow(ctx, "SELECT count(*) FROM moved WHERE note = 'after'").Scan(&after); err != nil || after != 1000 {
		t.Errorf("a new session counts %d updated rows: %v", after, err)
	}
	desc.Shards = nil
	s.storconCall(ctx, t, http.MethodGet, "/control/v1/tenant/"+tenant, nil, &desc)
	if len(desc.Shards) != 1 || desc.Shards[0].NodeAttached == nil || *desc.Shards[0].NodeAttached != to {
		t.Errorf("tenant %s after the move: %+v", tenant, desc)
	}
}

// storconNodes lists the pageservers the storage controller knows.
func (s *stack) storconNodes(ctx context.Context, t *testing.T) []int {
	t.Helper()
	var nodes []struct {
		ID int `json:"id"`
	}
	s.storconCall(ctx, t, http.MethodGet, "/control/v1/node", nil, &nodes)
	ids := make([]int, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

// storconCall calls the storage controller with an admin token.
func (s *stack) storconCall(ctx context.Context, t *testing.T, method, path string, in, out any) {
	t.Helper()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.storcon.BaseURL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.storcon.Tokens.Token(ctx, storcon.ScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.storcon.HTTP.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, b)
		}
	}
}
