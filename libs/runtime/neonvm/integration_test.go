package neonvm

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// TestNeonVMCluster runs against a real NeonVM cluster: it starts a VM, waits
// for it to run and get an address, then stops it. It runs only when
// PIGEON_TEST_NEONVM_KUBECONFIG names a kubeconfig and
// PIGEON_TEST_NEONVM_IMAGE a VM compute image the cluster can use
// (vm-builder output, e.g. imported into k3d). compute_ctl inside cannot
// reach the spec URL, so the test checks only the runtime's part.
// PIGEON_TEST_NEONVM_NO_KVM=1 disables acceleration, for clusters without
// /dev/kvm.
func TestNeonVMCluster(t *testing.T) {
	kubeconfig, image := os.Getenv("PIGEON_TEST_NEONVM_KUBECONFIG"), os.Getenv("PIGEON_TEST_NEONVM_IMAGE")
	if kubeconfig == "" || image == "" {
		t.Skip("PIGEON_TEST_NEONVM_KUBECONFIG and PIGEON_TEST_NEONVM_IMAGE are not set")
	}
	r, err := NewFromKubeconfig(kubeconfig, Config{
		Image:               image,
		Namespace:           "default",
		Instance:            "pigeon-test",
		DisableAcceleration: os.Getenv("PIGEON_TEST_NEONVM_NO_KVM") == "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	const ep = "ep-pigeon-neonvm-test"
	t.Cleanup(func() { _ = r.StopCompute(context.Background(), ep) })

	launch := core.ComputeLaunch{
		EndpointID: ep, ProjectID: "pigeon-test", BranchID: "br-test", ComputeID: "c-test-1",
		Bounds: computeplan.Bounds{Min: 0.25, Max: 1}, SpecURL: "http://pigeon.invalid:8080", SpecToken: "x",
	}
	if _, err := r.StartCompute(ctx, launch); err != nil {
		t.Fatal(err)
	}
	var inst core.ComputeInstance
	for {
		inst, err = r.InspectCompute(ctx, ep)
		if err != nil {
			t.Fatal(err)
		}
		if inst.Phase == core.ComputePhaseRunning && inst.PostgresAddr != "" {
			break
		}
		if inst.Phase == core.ComputePhaseFailed {
			t.Fatalf("VM failed: %s", inst.Error)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("VM did not run: %+v", inst)
		case <-time.After(time.Second):
		}
	}
	t.Logf("running: %+v", inst)
	if again, err := r.StartCompute(ctx, launch); err != nil || again.ComputeID != "c-test-1" {
		t.Fatalf("retried start: %+v %v", again, err)
	}
	list, err := r.ListComputes(ctx)
	if err != nil || len(list) != 1 || list[0].EndpointID != ep {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := r.StopCompute(ctx, ep); err != nil {
		t.Fatal(err)
	}
	if _, err := r.InspectCompute(ctx, ep); err == nil {
		t.Fatal("VM still there after stop")
	}
}
