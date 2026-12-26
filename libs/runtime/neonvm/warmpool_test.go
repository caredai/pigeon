package neonvm

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

func TestWarmPoolReconcileAndClaim(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	dyn := fake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		GVR: "VirtualMachineList",
	})
	rt, err := New(dyn, Config{
		Image:           "ghcr.io/caredai/vm-compute-node-v19:test",
		Namespace:       "pigeon",
		WarmPoolSize:    2,
		WarmPoolBounds:  computeplan.Bounds{Min: 0.25, Max: 2},
		WarmPoolSpecURL: "http://pigeon-hooks:8080",
		WarmPoolSpecToken: func(id string) (string, error) {
			return "tok-" + id, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Reconcile creates 2 warm VMs, invisible to ListComputes.
	if err := rt.ReconcileWarmPool(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	listed, err := rt.ListComputes(ctx)
	if err != nil || len(listed) != 0 {
		t.Fatalf("ListComputes saw %d warm VMs, want 0 (err=%v)", len(listed), err)
	}
	raw, err := dyn.Resource(GVR).Namespace("pigeon").List(ctx, metav1.ListOptions{})
	if err != nil || len(raw.Items) != 2 {
		t.Fatalf("raw VMs = %d (err=%v), want 2", len(raw.Items), err)
	}

	// Mark the first warm VM Running with an IP.
	first := raw.Items[0].DeepCopy()
	_ = unstructured.SetNestedField(first.Object, "Running", "status", "phase")
	_ = unstructured.SetNestedField(first.Object, "10.0.0.42", "status", "podIP")
	if _, err := dyn.Resource(GVR).Namespace("pigeon").Update(ctx, first, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	// StartCompute claims the ready warm VM.
	inst, err := rt.StartCompute(ctx, core.ComputeLaunch{
		EndpointID: "ep-warm-1",
		ProjectID:  "proj-1",
		BranchID:   "br-1",
		ComputeID:  "cmp-1",
		Bounds:     computeplan.Bounds{Min: 0.5, Max: 1},
		SpecURL:    "http://pigeon-hooks:8080",
	})
	if err != nil {
		t.Fatalf("StartCompute: %v", err)
	}
	if !inst.WarmClaimed {
		t.Fatal("expected WarmClaimed = true")
	}
	if inst.ComputeID != "cmp-1" || !strings.HasPrefix(inst.AuthComputeID, core.WarmComputePrefix) || inst.AuthID() != inst.AuthComputeID {
		t.Errorf("unexpected IDs: compute=%q auth=%q", inst.ComputeID, inst.AuthComputeID)
	}
	if inst.HTTPAddr != "10.0.0.42:3080" {
		t.Errorf("HTTPAddr = %q, want 10.0.0.42:3080", inst.HTTPAddr)
	}

	// InspectCompute, ListComputes, ResizeCompute, and StopCompute find the claimed warm VM.
	insp, err := rt.InspectCompute(ctx, "ep-warm-1")
	if err != nil || insp.ComputeID != "cmp-1" {
		t.Fatalf("InspectCompute: %+v %v", insp, err)
	}
	listed, err = rt.ListComputes(ctx)
	if err != nil || len(listed) != 1 || listed[0].EndpointID != "ep-warm-1" {
		t.Fatalf("ListComputes after claim: %+v %v", listed, err)
	}
	if err := rt.ResizeCompute(ctx, "ep-warm-1", "cmp-1", computeplan.Bounds{Min: 0.5, Max: 2}); err != nil {
		t.Errorf("ResizeCompute on claimed warm VM: %v", err)
	}

	// Reconcile replaces the claimed VM back up to WarmPoolSize = 2.
	if err := rt.ReconcileWarmPool(ctx); err != nil {
		t.Fatal(err)
	}
	raw, _ = dyn.Resource(GVR).Namespace("pigeon").List(ctx, metav1.ListOptions{})
	if len(raw.Items) != 3 {
		t.Errorf("total VMs after refill = %d, want 3 (1 claimed + 2 warm)", len(raw.Items))
	}

	if err := rt.StopCompute(ctx, "ep-warm-1"); err != nil {
		t.Errorf("StopCompute claimed warm VM: %v", err)
	}
}

func TestWarmPoolReadyPromotion(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	dyn := fake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		GVR: "VirtualMachineList",
	})
	ready := false
	rt, err := New(dyn, Config{
		Image:           "ghcr.io/caredai/vm-compute-node-v19:test",
		Namespace:       "pigeon",
		WarmPoolSize:    1,
		WarmPoolBounds:  computeplan.Bounds{Min: 0.25, Max: 2},
		WarmPoolSpecURL: "http://pigeon-hooks:8080",
		WarmPoolReadyCheck: func(_ context.Context, _, _ string) bool {
			return ready
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.ReconcileWarmPool(ctx); err != nil {
		t.Fatal(err)
	}
	raw, _ := dyn.Resource(GVR).Namespace("pigeon").List(ctx, metav1.ListOptions{})
	if len(raw.Items) != 1 || raw.Items[0].GetLabels()[LabelWarmPool] != warmPoolWarmingValue {
		t.Fatalf("expected 1 warming VM, got %+v", raw.Items)
	}
	// Mark Running with IP, but compute_ctl is not yet ready.
	vm := raw.Items[0].DeepCopy()
	_ = unstructured.SetNestedField(vm.Object, "Running", "status", "phase")
	_ = unstructured.SetNestedField(vm.Object, "10.0.0.55", "status", "podIP")
	if _, err := dyn.Resource(GVR).Namespace("pigeon").Update(ctx, vm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := rt.ReconcileWarmPool(ctx); err != nil {
		t.Fatal(err)
	}
	// Still warming, so StartCompute must NOT claim it (falls back to cold boot).
	inst, err := rt.StartCompute(ctx, core.ComputeLaunch{
		EndpointID: "ep-cold",
		ProjectID:  "proj-1",
		BranchID:   "br-1",
		ComputeID:  "cmp-cold",
		Bounds:     computeplan.Bounds{Min: 0.25, Max: 1},
		SpecURL:    "http://pigeon-hooks:8080",
	})
	if err != nil || inst.WarmClaimed {
		t.Fatalf("warming VM should not be claimed: claimed=%v err=%v", inst.WarmClaimed, err)
	}
	// Once compute_ctl reports Empty, ReconcileWarmPool promotes it to ready.
	ready = true
	if err := rt.ReconcileWarmPool(ctx); err != nil {
		t.Fatal(err)
	}
	inst2, err := rt.StartCompute(ctx, core.ComputeLaunch{
		EndpointID: "ep-warm",
		ProjectID:  "proj-1",
		BranchID:   "br-1",
		ComputeID:  "cmp-warm",
		Bounds:     computeplan.Bounds{Min: 0.25, Max: 1},
		SpecURL:    "http://pigeon-hooks:8080",
	})
	if err != nil || !inst2.WarmClaimed {
		t.Fatalf("promoted warm VM should be claimed: claimed=%v err=%v", inst2.WarmClaimed, err)
	}
}

func TestExtraNetworkSecondaryIP(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	dyn := fake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		GVR: "VirtualMachineList",
	})
	rt, err := New(dyn, Config{
		Image:        "ghcr.io/caredai/vm-compute-node-v19:test",
		Namespace:    "pigeon",
		ExtraNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.StartCompute(ctx, core.ComputeLaunch{
		EndpointID: "ep-extra",
		ProjectID:  "proj-1",
		BranchID:   "br-1",
		ComputeID:  "cmp-1",
		Bounds:     computeplan.Bounds{Min: 0.25, Max: 1},
		SpecURL:    "http://pigeon-hooks:8080",
	}); err != nil {
		t.Fatal(err)
	}
	vm, err := dyn.Resource(GVR).Namespace("pigeon").Get(ctx, "compute-ep-extra", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(vm.Object, "Running", "status", "phase")
	_ = unstructured.SetNestedField(vm.Object, "10.200.0.10", "status", "extraNetIP")
	_ = unstructured.SetNestedField(vm.Object, "10.42.0.99", "status", "podIP")
	if _, err := dyn.Resource(GVR).Namespace("pigeon").Update(ctx, vm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	inst, err := rt.InspectCompute(ctx, "ep-extra")
	if err != nil {
		t.Fatal(err)
	}
	if inst.PostgresAddr != "10.200.0.10:5432" || inst.SecondaryIP != "10.42.0.99" {
		t.Errorf("got PostgresAddr=%q SecondaryIP=%q, want 10.200.0.10:5432 and 10.42.0.99", inst.PostgresAddr, inst.SecondaryIP)
	}
}
