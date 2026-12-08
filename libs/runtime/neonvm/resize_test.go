package neonvm

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// patchVM sets fields of the VM, as the autoscaler-agent and the NeonVM
// controller do.
func patchVM(t *testing.T, fc *dynamicfake.FakeDynamicClient, name string, fields map[string]any) {
	t.Helper()
	u := get(t, fc, name)
	for path, v := range fields {
		if err := unstructured.SetNestedField(u.Object, v, splitPath(path)...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fc.Resource(GVR).Namespace(ns).Update(context.Background(), u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func revision(v int64) map[string]any {
	return map[string]any{"revision": map[string]any{"value": v, "flags": int64(1)}, "updatedAt": "2026-12-08T12:00:00Z"}
}

func TestResizeCompute(t *testing.T) {
	r, fc := newRuntime(t, Config{})
	ctx := context.Background()
	const name = "compute-ep-a"
	if _, err := r.StartCompute(ctx, launch("c1", computeplan.Bounds{Min: 0.25, Max: 2})); err != nil {
		t.Fatal(err)
	}
	setStatus(t, fc, name, map[string]any{"phase": "Running", "podIP": "10.0.0.7"})
	inst, err := r.InspectCompute(ctx, "ep-a")
	if err != nil || inst.Bounds != (computeplan.Bounds{Min: 0.25, Max: 2}) || inst.Resizing {
		t.Fatalf("before resize: %+v %v", inst, err)
	}

	// Raising the minimum above the used size: the VM is resizing until
	// the agent has scaled it and NeonVM has acknowledged the revision.
	nb := computeplan.Bounds{Min: 1, Max: 2}
	if err := r.ResizeCompute(ctx, "ep-a", "c1", nb); err != nil {
		t.Fatal(err)
	}
	vm := get(t, fc, name)
	if got := str(t, vm, "spec", "guest", "memorySlots"); got != `{"max":8,"min":1,"use":1}` {
		t.Errorf("resize changed the immutable spec: %s", got)
	}
	if _, ok := vm.Object["spec"].(map[string]any)["targetRevision"]; ok {
		t.Error("Pigeon wrote spec.targetRevision, which belongs to the autoscaler-agent")
	}
	steps := []struct {
		fields   map[string]any
		resizing bool
	}{
		{nil, true}, // uses 1 slot, the minimum is 4
		{map[string]any{ // the agent's patch (pkg/agent/runner.go, doNeonVMRequest)
			"spec.guest.memorySlots.use": int64(4), "spec.guest.cpus.use": "1", "spec.targetRevision": revision(1),
			"status.phase": "Scaling",
		}, true},
		{map[string]any{"status.phase": "Running"}, true}, // revision not propagated yet
		{map[string]any{"status.currentRevision": revision(1)}, false},
		{map[string]any{"spec.targetRevision": revision(2)}, true}, // the agent's next change
		{map[string]any{"status.currentRevision": revision(2)}, false},
	}
	for i, s := range steps {
		if s.fields != nil {
			patchVM(t, fc, name, s.fields)
		}
		inst, err := r.InspectCompute(ctx, "ep-a")
		if err != nil || inst.Phase != core.ComputePhaseRunning || inst.Bounds != nb || inst.Resizing != s.resizing {
			t.Fatalf("step %d: %+v %v, want resizing=%v", i, inst, err, s.resizing)
		}
	}

	// Same bounds: nothing to write.
	fc.ClearActions()
	if err := r.ResizeCompute(ctx, "ep-a", "c1", nb); err != nil {
		t.Fatal(err)
	}
	for _, a := range fc.Actions() {
		if a.GetVerb() == "patch" {
			t.Fatal("unchanged bounds were patched")
		}
	}
	// Pinning the size inside the range is live too.
	if err := r.ResizeCompute(ctx, "ep-a", "c1", computeplan.Bounds{Min: 2, Max: 2}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []computeplan.Bounds{{Min: 0.25, Max: 4}, {Min: 0.25, Max: 16}} {
		if err := r.ResizeCompute(ctx, "ep-a", "c1", b); !errors.Is(err, core.ErrRestartRequired) {
			t.Errorf("%v beyond the VM's range: %v", b, err)
		}
	}
	if err := r.ResizeCompute(ctx, "ep-a", "c1", computeplan.Bounds{Min: 2, Max: 1}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("min > max: %v", err)
	}
	if err := r.ResizeCompute(ctx, "ep-a", "c0", nb); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("another compute ID: %v", err)
	}
	if err := r.ResizeCompute(ctx, "ep-b", "c1", nb); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("no VM: %v", err)
	}
	other, _ := New(fc, Config{Image: "x", Namespace: ns, Instance: "other"})
	if err := other.ResizeCompute(ctx, "ep-a", "c1", nb); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("another instance's VM: %v", err)
	}
}

func TestResizeFixedSize(t *testing.T) {
	r, fc := newRuntime(t, Config{})
	ctx := context.Background()
	if _, err := r.StartCompute(ctx, launch("c1", computeplan.Bounds{Min: 1, Max: 1})); err != nil {
		t.Fatal(err)
	}
	setStatus(t, fc, "compute-ep-a", map[string]any{"phase": "Running"})
	inst, err := r.InspectCompute(ctx, "ep-a")
	if err != nil || inst.Bounds != (computeplan.Bounds{Min: 1, Max: 1}) || inst.Resizing {
		t.Fatalf("fixed-size instance: %+v %v", inst, err)
	}
	if err := r.ResizeCompute(ctx, "ep-a", "c1", computeplan.Bounds{Min: 1, Max: 1}); err != nil {
		t.Fatalf("same bounds: %v", err)
	}
	// Without vm-monitor (AUTOSCALING unset) the VM cannot start
	// autoscaling.
	if err := r.ResizeCompute(ctx, "ep-a", "c1", computeplan.Bounds{Min: 0.25, Max: 1}); !errors.Is(err, core.ErrRestartRequired) {
		t.Fatalf("fixed size to autoscaled: %v", err)
	}
}

func TestPhases(t *testing.T) {
	for p, want := range map[string]core.ComputePhase{
		"": core.ComputePhasePending, "Pending": core.ComputePhasePending, "Running": core.ComputePhaseRunning,
		"Scaling": core.ComputePhaseRunning, "PreMigrating": core.ComputePhaseRunning, "Migrating": core.ComputePhaseRunning,
		"Succeeded": core.ComputePhaseSucceeded, "Failed": core.ComputePhaseFailed,
	} {
		u := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"phase": p}}}
		if got := phase(u); got != want {
			t.Errorf("%q: %s, want %s", p, got, want)
		}
	}
}
