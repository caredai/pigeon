package hook_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/neon/storcon"
	"github.com/caredai/pigeon/libs/pgident"
)

const storconToken = "storcon-secret"

// nodes is a hook.Nodes over a map; a missing node fails. A node serves
// as a safekeeper too, at its libpq address.
type nodes map[uint64]storcon.Node

func (n nodes) GetNode(_ context.Context, id uint64) (*storcon.Node, error) {
	node, ok := n[id]
	if !ok {
		return nil, fmt.Errorf("node %d: unavailable", id)
	}
	return &node, nil
}

func (n nodes) GetSafekeeper(ctx context.Context, id uint64) (*storcon.Safekeeper, error) {
	node, err := n.GetNode(ctx, id)
	if err != nil {
		return nil, err
	}
	return &storcon.Safekeeper{ID: id, Host: node.ListenPgAddr, Port: int32(node.ListenPgPort)}, nil
}

func newAttachEnv(t *testing.T, ns nodes) (*env, *http.ServeMux) {
	t.Helper()
	e := newEnv(t, nil, nil)
	h, err := hook.New(hook.Config{
		Computes: e.cpu, Topology: testTopology, JWKS: crypto.JWKS{Keys: []crypto.JWK{e.signer.JWK()}},
		ProxyToken: proxyToken, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Storcon: &hook.StorconHook{Notifier: e.svc, Nodes: ns, Token: storconToken},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Register(mux)
	return e, mux
}

func put(mux *http.ServeMux, token, body string) *httptest.ResponseRecorder {
	return putPath(mux, storcon.NotifyAttachPath, token, body)
}

func putPath(mux *http.ServeMux, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, hook.StorconPrefix+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestNotifyAttach(t *testing.T) {
	ns := nodes{
		1: {ID: 1, ListenPgAddr: "ps-1", ListenPgPort: 6400},
		2: {ID: 2, ListenPgAddr: "fd00::2", ListenPgPort: 6400},
		3: {ID: 3},
	}
	e, mux := newAttachEnv(t, ns)
	ctx := context.Background()
	tenant := e.proj.Project.TenantID
	topo := hook.StoredTopology{Shards: control.NewPlacements(e.store), Static: testTopology}

	if _, err := topo.Storage(ctx, tenant, e.proj.Branch.CurrentTimelineID); err == nil {
		t.Error("stored topology without a placement and without fallback")
	}
	fallback := topo
	fallback.Fallback = true
	if st, err := fallback.Storage(ctx, tenant, e.proj.Branch.CurrentTimelineID); err != nil || st.Pageservers[0].LibpqURL != "postgresql://pageserver:6400" {
		t.Errorf("fallback: %+v %v", st, err)
	}

	unsharded := fmt.Sprintf(`{"tenant_id":%q,"preferred_az":"az-1","stripe_size":null,"shards":[{"node_id":1,"shard_number":0}]}`, tenant)
	for _, tc := range []struct {
		name, token, body string
		want              int
	}{
		{"no token", "", unsharded, http.StatusUnauthorized},
		{"wrong token", proxyToken, unsharded, http.StatusUnauthorized},
		{"malformed", storconToken, `{"tenant_id":`, http.StatusBadRequest},
		{"no shards", storconToken, fmt.Sprintf(`{"tenant_id":%q,"shards":[]}`, tenant), http.StatusBadRequest},
		{"one shard with a stripe", storconToken, fmt.Sprintf(`{"tenant_id":%q,"stripe_size":2048,"shards":[{"node_id":1,"shard_number":0}]}`, tenant), http.StatusBadRequest},
		{"missing shard", storconToken, fmt.Sprintf(`{"tenant_id":%q,"stripe_size":2048,"shards":[{"node_id":1,"shard_number":0},{"node_id":1,"shard_number":2}]}`, tenant), http.StatusBadRequest},
		{"unknown node", storconToken, fmt.Sprintf(`{"tenant_id":%q,"shards":[{"node_id":9,"shard_number":0}]}`, tenant), http.StatusServiceUnavailable},
		{"node without address", storconToken, fmt.Sprintf(`{"tenant_id":%q,"shards":[{"node_id":3,"shard_number":0}]}`, tenant), http.StatusServiceUnavailable},
	} {
		if rec := put(mux, tc.token, tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	if _, err := control.NewPlacements(e.store).TenantShards(ctx, tenant); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a failed notification stored a placement: %v", err)
	}

	// Unsharded, then a retry of the same request.
	for range 2 {
		if rec := put(mux, storconToken, unsharded); rec.Code != http.StatusOK {
			t.Fatalf("unsharded: %d %s", rec.Code, rec.Body)
		}
	}
	st, err := topo.Storage(ctx, tenant, e.proj.Branch.CurrentTimelineID)
	want := []computespec.Shard{{PageserverID: 1, LibpqURL: "postgres://no_user@ps-1:6400"}}
	if err != nil || fmt.Sprint(st.Pageservers) != fmt.Sprint(want) || st.StripeSize != 0 || len(st.Safekeepers) != 3 {
		t.Fatalf("unsharded topology: %+v %v", st, err)
	}

	// A split over two pageservers.
	split := fmt.Sprintf(`{"tenant_id":%q,"preferred_az":null,"stripe_size":2048,"shards":[{"node_id":2,"shard_number":1},{"node_id":1,"shard_number":0}]}`, tenant)
	if rec := put(mux, storconToken, split); rec.Code != http.StatusOK {
		t.Fatalf("split: %d %s", rec.Code, rec.Body)
	}
	st, err = topo.Storage(ctx, tenant, e.proj.Branch.CurrentTimelineID)
	want = []computespec.Shard{
		{Number: 0, Count: 2, PageserverID: 1, LibpqURL: "postgres://no_user@ps-1:6400"},
		{Number: 1, Count: 2, PageserverID: 2, LibpqURL: "postgres://no_user@[fd00::2]:6400"},
	}
	if err != nil || fmt.Sprint(st.Pageservers) != fmt.Sprint(want) || st.StripeSize != 2048 {
		t.Fatalf("split topology: %+v %v", st, err)
	}
	// The spec builder accepts it.
	if _, err := computespec.Build(computespec.Input{
		ProjectID: "p", BranchID: "b", EndpointID: "ep-x", TenantID: tenant, TimelineID: pgident.NewTimelineID(),
		Mode: computespec.Mode{Kind: computespec.ModePrimary}, PgVersion: 19, Pageservers: st.Pageservers, StripeSize: st.StripeSize,
		Safekeepers: st.Safekeepers,
	}); err != nil {
		t.Fatalf("spec from the split: %v", err)
	}
}

func TestNotifyAttachNotServedByDefault(t *testing.T) {
	e := newEnv(t, nil, nil)
	req := httptest.NewRequest(http.MethodPut, hook.StorconPrefix+storcon.NotifyAttachPath, strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestImportComplete(t *testing.T) {
	e, mux := newAttachEnv(t, nodes{})
	ctx := context.Background()
	tenant := e.proj.Project.TenantID

	// Create a new timeline in creating state for success and error cases.
	tlOK := pgident.NewTimelineID()
	tlErr := pgident.NewTimelineID()
	if err := e.store.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateTimeline(ctx, &core.Timeline{ID: tlOK, ProjectID: e.proj.Project.ID, State: core.TimelineCreating}); err != nil {
			return err
		}
		return tx.CreateTimeline(ctx, &core.Timeline{ID: tlErr, ProjectID: e.proj.Project.ID, State: core.TimelineCreating})
	}); err != nil {
		t.Fatal(err)
	}

	okBody := fmt.Sprintf(`{"tenant_id":%q,"timeline_id":%q}`, tenant, tlOK)
	if rec := putPath(mux, storcon.ImportCompletePath, "", okBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := putPath(mux, storcon.ImportCompletePath, storconToken, `{"tenant_id":`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed: %d", rec.Code)
	}

	// Success marks creating timeline ready and is idempotent.
	for range 2 {
		if rec := putPath(mux, storcon.ImportCompletePath, storconToken, okBody); rec.Code != http.StatusOK {
			t.Fatalf("import ok: %d %s", rec.Code, rec.Body)
		}
	}
	got, ok := e.store.Timeline(tlOK)
	if !ok || got.State != core.TimelineReady || got.DeletedAt != nil {
		t.Fatalf("timeline after ok: %+v %v", got, ok)
	}

	// Non-empty error marks creating timeline deleted and is idempotent.
	errBody := fmt.Sprintf(`{"tenant_id":%q,"timeline_id":%q,"error":"import failed"}`, tenant, tlErr)
	for range 2 {
		if rec := putPath(mux, storcon.ImportCompletePath, storconToken, errBody); rec.Code != http.StatusOK {
			t.Fatalf("import err: %d %s", rec.Code, rec.Body)
		}
	}
	got, ok = e.store.Timeline(tlErr)
	if !ok || got.DeletedAt == nil {
		t.Fatalf("timeline after err: %+v %v", got, ok)
	}
}
