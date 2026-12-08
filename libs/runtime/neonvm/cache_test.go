package neonvm

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// versioned makes the fake API server behave like the real one where the
// cache depends on it: every write gets a new resource version, and a
// merge patch carrying metadata.resourceVersion fails with a conflict when
// the object has moved on.
func versioned(fc *dynamicfake.FakeDynamicClient) {
	var rv atomic.Int64
	tracker := fc.Tracker()
	next := k8stesting.ObjectReaction(tracker)
	fc.PrependReactor("*", "virtualmachines", func(a k8stesting.Action) (bool, runtime.Object, error) {
		switch a := a.(type) {
		case k8stesting.CreateActionImpl, k8stesting.UpdateActionImpl:
		case k8stesting.PatchActionImpl:
			var p struct {
				Metadata struct {
					ResourceVersion string `json:"resourceVersion"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(a.GetPatch(), &p); err == nil && p.Metadata.ResourceVersion != "" {
				cur, err := tracker.Get(a.GetResource(), a.GetNamespace(), a.GetName())
				if err != nil {
					return true, nil, err
				}
				if cur.(*unstructured.Unstructured).GetResourceVersion() != p.Metadata.ResourceVersion {
					return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), a.GetName(), errors.New("object changed"))
				}
			}
		default:
			return false, nil, nil
		}
		_, obj, err := next(a)
		if err != nil {
			return true, obj, err
		}
		u := obj.(*unstructured.Unstructured).DeepCopy()
		u.SetResourceVersion(strconv.FormatInt(rv.Add(1), 10))
		if err := tracker.Update(GVR, u, u.GetNamespace()); err != nil {
			return true, nil, err
		}
		return true, u, nil
	})
}

// gate holds back watch events, so the cache goes stale on demand.
type gate struct {
	mu   sync.Mutex
	cond *sync.Cond
	held bool
}

func newGate() *gate {
	g := &gate{}
	g.cond = sync.NewCond(&g.mu)
	return g
}

func (g *gate) hold() { g.mu.Lock(); g.held = true; g.mu.Unlock() }

func (g *gate) release() {
	g.mu.Lock()
	g.held = false
	g.mu.Unlock()
	g.cond.Broadcast()
}

func (g *gate) wait() {
	g.mu.Lock()
	for g.held {
		g.cond.Wait()
	}
	g.mu.Unlock()
}

// gated passes the tracker's watch events through g.
func gated(fc *dynamicfake.FakeDynamicClient, g *gate) {
	fc.PrependWatchReactor("virtualmachines", func(a k8stesting.Action) (bool, watch.Interface, error) {
		in, err := fc.Tracker().Watch(GVR, a.GetNamespace())
		if err != nil {
			return true, nil, err
		}
		out := watch.NewFakeWithChanSize(100, false)
		go func() {
			defer out.Stop()
			for ev := range in.ResultChan() {
				g.wait()
				out.Action(ev.Type, ev.Object)
			}
		}()
		return true, &proxyWatch{FakeWatcher: out, in: in}, nil
	})
}

type proxyWatch struct {
	*watch.FakeWatcher
	in watch.Interface
}

func (w *proxyWatch) Stop() { w.in.Stop() }

func newCachedRuntime(t *testing.T) (*Runtime, *dynamicfake.FakeDynamicClient, *gate) {
	t.Helper()
	r, fc := newRuntime(t, Config{})
	versioned(fc)
	g := newGate()
	gated(fc, g)
	if err := r.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Stop)
	return r, fc, g
}

// reads counts the get and list calls that reached the API server.
func reads(fc *dynamicfake.FakeDynamicClient) (gets, lists int) {
	for _, a := range fc.Actions() {
		switch a.GetVerb() {
		case "get":
			gets++
		case "list":
			lists++
		}
	}
	return gets, lists
}

// settled waits until the cache holds VM name with no write pending.
func settled(t *testing.T, r *Runtime, name string, ok func(*unstructured.Unstructured) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if u, found := r.cache.Load().cached(name); found && (ok == nil || ok(u)) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("cache did not settle on %s", name)
}

func TestCacheReadYourWrites(t *testing.T) {
	r, fc, g := newCachedRuntime(t)
	ctx := context.Background()
	const name = "compute-ep-a"
	b := computeplan.Bounds{Min: 0.25, Max: 2}

	// The informer has not seen the new VM: reads go to the API server.
	g.hold()
	if _, err := r.StartCompute(ctx, launch("c1", b)); err != nil {
		t.Fatal(err)
	}
	fc.ClearActions()
	inst, err := r.InspectCompute(ctx, "ep-a")
	if err != nil || inst.ComputeID != "c1" {
		t.Fatalf("inspect before the informer saw the VM: %+v %v", inst, err)
	}
	if gets, _ := reads(fc); gets != 1 {
		t.Fatalf("%d API reads, want 1", gets)
	}
	if list, err := r.ListComputes(ctx); err != nil || len(list) != 1 || list[0].ComputeID != "c1" {
		t.Fatalf("list before the informer saw the VM: %+v %v", list, err)
	}
	g.release()
	settled(t, r, name, nil)

	// Once delivered, reads come from the cache.
	fc.ClearActions()
	if inst, err := r.InspectCompute(ctx, "ep-a"); err != nil || inst.ComputeID != "c1" || inst.Bounds != b {
		t.Fatalf("cached inspect: %+v %v", inst, err)
	}
	if list, err := r.ListComputes(ctx); err != nil || len(list) != 1 {
		t.Fatalf("cached list: %+v %v", list, err)
	}
	if _, err := r.InspectCompute(ctx, "ep-b"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("inspect a missing VM: %v", err)
	}
	// Only the miss went to the API server: another replica may have
	// just created the VM.
	if gets, lists := reads(fc); gets != 1 || lists != 0 {
		t.Fatalf("%d gets and %d lists with a warm cache, want 1 and 0", gets, lists)
	}
	setStatus(t, fc, name, map[string]any{"phase": "Running", "podIP": "10.0.0.7"})
	settled(t, r, name, func(u *unstructured.Unstructured) bool { return phase(u) == core.ComputePhaseRunning })

	// A resize against a stale cache: the conditional patch conflicts and
	// is retried on a fresh copy; reads see the new bounds before the
	// informer delivers them.
	g.hold()
	setStatus(t, fc, name, map[string]any{"phase": "Running", "podIP": "10.0.0.8"})
	nb := computeplan.Bounds{Min: 1, Max: 2}
	fc.ClearActions()
	if err := r.ResizeCompute(ctx, "ep-a", "c1", nb); err != nil {
		t.Fatal(err)
	}
	var patches int
	for _, a := range fc.Actions() {
		if a.GetVerb() == "patch" {
			patches++
		}
	}
	if gets, _ := reads(fc); patches != 2 || gets != 1 {
		t.Fatalf("resize on a stale cache: %d patches and %d gets, want a conflict and one retry", patches, gets)
	}
	if got := get(t, fc, name).GetAnnotations()[AnnotationBounds]; got != `{"min":{"cpu":"1","mem":"4294967296"},"max":{"cpu":"2","mem":"8589934592"}}` {
		t.Fatalf("bounds annotation %s", got)
	}
	if inst, err := r.InspectCompute(ctx, "ep-a"); err != nil || inst.Bounds != nb || inst.PostgresAddr != "10.0.0.8:5432" {
		t.Fatalf("inspect after resize: %+v %v", inst, err)
	}
	if list, err := r.ListComputes(ctx); err != nil || len(list) != 1 || list[0].Bounds != nb {
		t.Fatalf("list after resize: %+v %v", list, err)
	}
	g.release()
	settled(t, r, name, func(u *unstructured.Unstructured) bool { b, _ := vmBounds(u); return b == nb })
	fc.ClearActions()
	if inst, err := r.InspectCompute(ctx, "ep-a"); err != nil || inst.Bounds != nb {
		t.Fatalf("cached inspect after resize: %+v %v", inst, err)
	}
	if gets, _ := reads(fc); gets != 0 {
		t.Fatalf("%d API reads after the informer caught up", gets)
	}

	// Stop: the VM is read back once it is deleted.
	if err := r.StopCompute(ctx, "ep-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.InspectCompute(ctx, "ep-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("inspect after stop: %v", err)
	}

	// After Stop, reads go to the API server again.
	r.Stop()
	fc.ClearActions()
	if _, err := r.ListComputes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, lists := reads(fc); lists != 1 {
		t.Fatalf("%d API lists after Stop", lists)
	}
}

func TestCacheOnlyHoldsOwnVMs(t *testing.T) {
	r, fc, _ := newCachedRuntime(t)
	other, _ := New(fc, Config{Image: "x", Namespace: ns, Instance: "other", DeletePoll: time.Millisecond})
	ctx := context.Background()
	l := launch("c-other", computeplan.Bounds{Min: 0.25, Max: 1})
	l.EndpointID = "ep-o"
	if _, err := other.StartCompute(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, err := r.StartCompute(ctx, launch("c1", computeplan.Bounds{Min: 0.25, Max: 1})); err != nil {
		t.Fatal(err)
	}
	settled(t, r, "compute-ep-a", nil)
	list, err := r.ListComputes(ctx)
	if err != nil || len(list) != 1 || list[0].EndpointID != "ep-a" {
		t.Fatalf("list %+v %v", list, err)
	}
	if _, err := r.InspectCompute(ctx, "ep-o"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("inspect another instance's VM: %v", err)
	}
}

func TestCacheSyncTimeout(t *testing.T) {
	r, fc := newRuntime(t, Config{CacheSyncTimeout: 50 * time.Millisecond})
	fc.PrependReactor("list", "virtualmachines", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(GVR.GroupResource(), "", errors.New("no list permission"))
	})
	err := r.Start(context.Background())
	if err == nil {
		t.Fatal("Start succeeded without a list")
	}
	// Reads still work, from the API server.
	if _, err := r.InspectCompute(context.Background(), "ep-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("inspect without a cache: %v", err)
	}
	if r.cache.Load() != nil {
		t.Fatal("cache installed after a failed sync")
	}
}

func TestNewerVersion(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{{"12", "9", true}, {"9", "12", false}, {"9", "9", false}, {"x", "1", false}, {"", "1", false}} {
		if got := newerVersion(tt.a, tt.b); got != tt.want {
			t.Errorf("newerVersion(%q, %q) = %v", tt.a, tt.b, got)
		}
	}
}
