package hook_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/neon/storcon"
)

func TestNotifySafekeepers(t *testing.T) {
	ns := nodes{
		1: {ID: 1, ListenPgAddr: "sk-1", ListenPgPort: 5454},
		2: {ID: 2, ListenPgAddr: "fd00::2", ListenPgPort: 5454},
		3: {ID: 3, ListenPgAddr: "sk-3", ListenPgPort: 5454},
		4: {ID: 4},
	}
	e, mux := newAttachEnv(t, ns)
	ctx := context.Background()
	tenant, timeline := e.proj.Project.TenantID, e.proj.Branch.CurrentTimelineID
	placements := control.NewPlacements(e.store)
	topo := hook.StoredTopology{Shards: placements, Safekeepers: placements, Static: testTopology, Fallback: true}
	notify := func(token, body string) int {
		return putPath(mux, storcon.NotifySafekeepersPath, token, body).Code
	}
	body := func(gen uint32, ids ...uint64) string {
		sks := ""
		for i, id := range ids {
			if i > 0 {
				sks += ","
			}
			sks += fmt.Sprintf(`{"id":%d,"hostname":"sk-%d"}`, id, id)
		}
		return fmt.Sprintf(`{"tenant_id":%q,"timeline_id":%q,"generation":%d,"safekeepers":[%s]}`, tenant, timeline, gen, sks)
	}

	// Without a notification the static safekeepers apply, without a
	// generation.
	st, err := topo.Storage(ctx, tenant, timeline)
	if err != nil || !slices.Equal(st.Safekeepers, testTopology.Safekeepers) || st.SafekeepersGeneration != 0 {
		t.Fatalf("before: %+v %v", st, err)
	}

	for _, tc := range []struct {
		name, token, body string
		want              int
	}{
		{"no token", "", body(1, 1), http.StatusUnauthorized},
		{"wrong token", proxyToken, body(1, 1), http.StatusUnauthorized},
		{"malformed", storconToken, `{"tenant_id":`, http.StatusBadRequest},
		{"no safekeepers", storconToken, body(1), http.StatusBadRequest},
		{"generation 0", storconToken, body(0, 1), http.StatusBadRequest},
		{"twice", storconToken, body(1, 1, 1), http.StatusBadRequest},
		{"unknown safekeeper", storconToken, body(1, 9), http.StatusServiceUnavailable},
		{"safekeeper without address", storconToken, body(1, 4), http.StatusServiceUnavailable},
	} {
		if got := notify(tc.token, tc.body); got != tc.want {
			t.Errorf("%s: %d", tc.name, got)
		}
	}
	if _, err := placements.TimelineSafekeepers(ctx, timeline); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a failed notification stored safekeepers: %v", err)
	}

	// A running compute gets apply_config.
	e.store.FinishOperations()
	if _, err := e.cpu.WakeCompute(ctx, e.proj.Endpoint.ID); err != nil {
		t.Fatal(err)
	}
	applies := func() int {
		n := 0
		for _, op := range e.store.Operations(e.proj.Project.ID) {
			if op.Action == core.ActionApplyConfig {
				n++
			}
		}
		return n
	}

	// The joint configuration, then a retry of it, then the new members;
	// a late older generation is ignored.
	for _, step := range []struct {
		body    string
		applies int
	}{
		{body(2, 3, 1, 2), 1},
		{body(2, 3, 1, 2), 1},
		{body(3, 2, 3), 2},
		{body(2, 1), 2},
	} {
		if got := notify(storconToken, step.body); got != http.StatusOK {
			t.Fatalf("%s: %d", step.body, got)
		}
		if got := applies(); got != step.applies {
			t.Fatalf("%s: %d apply_config, want %d", step.body, got, step.applies)
		}
	}
	st, err = topo.Storage(ctx, tenant, timeline)
	if err != nil || !slices.Equal(st.Safekeepers, []string{"[fd00::2]:5454", "sk-3:5454"}) || st.SafekeepersGeneration != 3 {
		t.Fatalf("after: %+v %v", st, err)
	}
	// The spec carries them with the generation.
	spec, err := computespec.Build(computespec.Input{
		ProjectID: "p", BranchID: "b", EndpointID: "ep-x", TenantID: tenant, TimelineID: timeline,
		Mode: computespec.Mode{Kind: computespec.ModePrimary}, PgVersion: 19, Pageservers: st.Pageservers,
		Safekeepers: st.Safekeepers, SafekeepersGeneration: st.SafekeepersGeneration,
	})
	if err != nil || spec.SafekeepersGeneration == nil || *spec.SafekeepersGeneration != 3 || len(spec.SafekeeperConnstrings) != 2 {
		t.Fatalf("spec: %+v %v", spec, err)
	}
	// Other timelines keep the static safekeepers.
	other := e.proj.Branch.CurrentTimelineID
	other[0] ^= 1
	if st, err := topo.Storage(ctx, tenant, other); err != nil || st.SafekeepersGeneration != 0 {
		t.Fatalf("other timeline: %+v %v", st, err)
	}
}
