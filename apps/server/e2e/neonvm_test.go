package e2e

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
	"github.com/caredai/pigeon/libs/runtime/neonvm"
)

// deploymentsGVR is the resource of the Data API's PostgREST Deployments.
var deploymentsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}

// watchVMs starts watching the endpoint's VirtualMachines and returns a
// function that stops the watch (after a short grace for late events) and
// returns the names of the VMs created at or after since. A duplicate start
// shows as a second name: a replacement VM gets a new name (compute ID).
func (s *stack) watchVMs(ctx context.Context, t *testing.T, epID string, since time.Time) func() []string {
	t.Helper()
	wctx, cancel := context.WithCancel(ctx)
	w, err := s.kube.Resource(neonvm.GVR).Namespace(s.kubeNamespace).Watch(wctx, metav1.ListOptions{
		LabelSelector: neonvm.LabelEndpoint + "=" + epID,
	})
	if err != nil {
		cancel()
		t.Fatalf("watch VirtualMachines of %s: %v", epID, err)
	}
	// creationTimestamp has whole seconds.
	cutoff := since.Truncate(time.Second)
	var mu sync.Mutex
	seen := map[types.UID]string{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range w.ResultChan() {
			if ev.Type != watch.Added && ev.Type != watch.Modified {
				continue
			}
			u, ok := ev.Object.(*unstructured.Unstructured)
			if !ok || u.GetDeletionTimestamp() != nil {
				continue
			}
			// Claimed warm-pool VMs were created earlier; count them by
			// their newly assigned endpoint label rather than creation time.
			if u.GetCreationTimestamp().Time.Before(cutoff) && u.GetLabels()[neonvm.LabelWarmID] == "" {
				continue
			}
			mu.Lock()
			seen[u.GetUID()] = u.GetName()
			mu.Unlock()
		}
	}()
	return func() []string {
		time.Sleep(2 * time.Second)
		w.Stop()
		cancel()
		<-done
		mu.Lock()
		defer mu.Unlock()
		names := make([]string, 0, len(seen))
		for _, n := range seen {
			names = append(names, n)
		}
		slices.Sort(names)
		return names
	}
}

// dataAPIGone waits until the PostgREST Deployment of a branch is gone
// from the NeonVM namespace (runtimeNeonVM).
func (s *stack) dataAPIGone(ctx context.Context, t *testing.T, branchID string, within time.Duration) {
	t.Helper()
	deps := s.kube.Resource(deploymentsGVR).Namespace(s.kubeNamespace)
	deadline := time.Now().Add(within)
	for {
		list, err := deps.List(ctx, metav1.ListOptions{LabelSelector: "pigeon.branch-id=" + branchID})
		if err != nil {
			t.Fatalf("list PostgREST Deployments of %s: %v", branchID, err)
		}
		if len(list.Items) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("PostgREST Deployment of branch %s still exists %v after the project's deletion", branchID, within)
		}
		time.Sleep(time.Second)
	}
}

// quantile returns the q-quantile (0 < q <= 1) of ds by the nearest-rank
// method.
func quantile(ds []time.Duration, q float64) time.Duration {
	s := slices.Clone(ds)
	slices.Sort(s)
	i := int(float64(len(s))*q+0.999999) - 1
	return s[max(0, min(i, len(s)-1))]
}

// TestColdStart measures cold wake-ups through the proxy (roadmap Phase 1b
// exit criterion: cold-start wake-up p99). It runs only with
// PIGEON_E2E_COLD_RUNS set. Each run stops the project's compute by
// suspending the project (suspend_project, which also tells the proxies to
// drop the endpoint's cached address), lifts the suspension, and times one
// connection plus SELECT 1, which wakes a fresh compute: a container on
// Docker, a VM on NeonVM. Idle suspension would take the 60 s suspend
// timeout per run. PIGEON_E2E_COLD_P99, if set, is the p99 the runs must
// stay under.
func TestColdStart(t *testing.T) {
	runs := integer(t, "PIGEON_E2E_COLD_RUNS", 1)
	if env("PIGEON_E2E_COLD_RUNS", "") == "" {
		t.Skip("set PIGEON_E2E_COLD_RUNS to measure cold starts")
	}
	s := newStack(t)
	ctx := context.Background()
	limits := func(suspended bool) *projectv1.ProjectLimits {
		return projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2), Suspended: proto.Bool(suspended)}.Build()
	}
	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:   proto.String(fmt.Sprintf("e2e-coldstart-%d", time.Now().Unix())),
		Limits: limits(false),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID, epID := created.GetProject().GetId(), created.GetEndpoint().GetId()
	t.Cleanup(func() {
		if _, err := s.projects.DeleteProject(context.Background(), projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build()); err != nil {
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
	if uri == "" {
		t.Fatal("CreateProject returned no connection URI (is PIGEON_PROXY_DOMAIN set?)")
	}
	// The first connection caches the role secret and access control in
	// the proxy, so the runs time the wake-up, not the first auth.
	c, _ := s.conn(ctx, t, uri)
	exec(ctx, t, c, "SELECT 1")
	_ = c.Close(ctx)

	setSuspended := func(v bool) {
		t.Helper()
		upd, err := s.projects.UpdateProject(ctx, projectv1.UpdateProjectRequest_builder{
			ProjectId: proto.String(projectID), Limits: limits(v),
		}.Build())
		if err != nil {
			t.Fatalf("suspended=%v: %v", v, err)
		}
		octx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		if err := s.wait(octx, projectID, upd.GetOperations(), 100*time.Millisecond); err != nil {
			t.Fatalf("suspended=%v operations: %v", v, err)
		}
	}
	ds := make([]time.Duration, 0, runs)
	for i := range runs {
		setSuspended(true)
		deadline := time.Now().Add(time.Minute)
		for {
			st, err := s.endpointState(ctx, projectID, epID)
			if err != nil {
				t.Fatal(err)
			}
			if st == endpointv1.ComputeState_COMPUTE_STATE_IDLE {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("run %d: endpoint %s still %s a minute after suspend_project", i, epID, st)
			}
			time.Sleep(200 * time.Millisecond)
		}
		setSuspended(false)
		start := time.Now()
		c, _, err := s.dial(ctx, uri, 3*time.Minute)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		exec(ctx, t, c, "SELECT 1")
		d := time.Since(start)
		_ = c.Close(ctx)
		ds = append(ds, d)
		t.Logf("run %d: cold wake-up to SELECT 1 in %v", i, d)
	}
	p50, p95, p99 := quantile(ds, 0.50), quantile(ds, 0.95), quantile(ds, 0.99)
	t.Logf("cold start over %d runs (%s): p50 %v, p95 %v, p99 %v, min %v, max %v",
		runs, s.runtime, p50, p95, p99, slices.Min(ds), slices.Max(ds))
	if limit := duration(t, "PIGEON_E2E_COLD_P99", 0); limit > 0 && p99 > limit {
		t.Errorf("cold start p99 %v, want at most %v", p99, limit)
	}
}
