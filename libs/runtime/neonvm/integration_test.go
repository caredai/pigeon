package neonvm

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// TestNeonVMCluster runs against a real NeonVM cluster: it starts a VM with
// the informer cache on, waits for it to run and get an address, resizes it
// live, then stops it. It runs only when PIGEON_TEST_NEONVM_KUBECONFIG
// names a kubeconfig and PIGEON_TEST_NEONVM_IMAGE a VM compute image the
// cluster can use (vm-builder output, e.g. imported into k3d). compute_ctl
// inside cannot reach the spec URL, so the test checks only the runtime's
// part. The resize needs the autoscaler-agent and autoscale-scheduler on
// the cluster; PIGEON_TEST_NEONVM_RESIZE=0 skips it. On arm64, where QEMU
// cannot hotplug CPUs, set PIGEON_TEST_NEONVM_CPU_SCALING_MODE=SysfsScaling.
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
		CPUScalingMode:      os.Getenv("PIGEON_TEST_NEONVM_CPU_SCALING_MODE"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	const ep = "ep-pigeon-neonvm-test"
	t.Cleanup(func() { _ = r.StopCompute(context.Background(), ep) })

	launch := core.ComputeLaunch{
		EndpointID: ep, ProjectID: "pigeon-test", BranchID: "br-test", ComputeID: "c-test-1",
		Bounds: computeplan.Bounds{Min: 0.25, Max: 1}, SpecURL: "http://pigeon.invalid:8080", SpecToken: "x",
	}
	start := time.Now()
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
	t.Logf("running after %v: %+v", time.Since(start).Round(time.Millisecond), inst)
	if again, err := r.StartCompute(ctx, launch); err != nil || again.ComputeID != "c-test-1" {
		t.Fatalf("retried start: %+v %v", again, err)
	}
	list, err := r.ListComputes(ctx)
	if err != nil || len(list) != 1 || list[0].EndpointID != ep {
		t.Fatalf("list: %+v %v", list, err)
	}
	if os.Getenv("PIGEON_TEST_NEONVM_RESIZE") != "0" {
		resizeOnCluster(ctx, t, r, ep, launch.ComputeID)
	}
	if err := r.StopCompute(ctx, ep); err != nil {
		t.Fatal(err)
	}
	if _, err := r.InspectCompute(ctx, ep); err == nil {
		t.Fatal("VM still there after stop")
	}
}

// resizeOnCluster raises the minimum of the running VM: the
// autoscaler-agent scales it up and NeonVM acknowledges the agent's
// revision.
func resizeOnCluster(ctx context.Context, t *testing.T, r *Runtime, ep, computeID string) {
	t.Helper()
	big := computeplan.Bounds{Min: 0.5, Max: 1}
	start := time.Now()
	if err := r.ResizeCompute(ctx, ep, computeID, big); err != nil {
		t.Fatal(err)
	}
	for {
		inst, err := r.InspectCompute(ctx, ep)
		if err != nil {
			t.Fatal(err)
		}
		if inst.Bounds == big && !inst.Resizing && inst.Phase == core.ComputePhaseRunning {
			break
		}
		select {
		case <-ctx.Done():
			if vm, err := r.getLive(context.Background(), r.vmName(ep)); err == nil {
				t.Logf("spec %v\nstatus %v", vm.Object["spec"], vm.Object["status"])
			}
			t.Fatalf("VM did not settle into %v: %+v", big, inst)
		case <-time.After(500 * time.Millisecond):
		}
	}
	vm, err := r.getLive(ctx, r.vmName(ep))
	if err != nil {
		t.Fatal(err)
	}
	use, _ := nestedInt(vm, "spec", "guest", "memorySlots", "use")
	target, tok := nestedInt(vm, "spec", "targetRevision", "revision", "value")
	current, cok := nestedInt(vm, "status", "currentRevision", "revision", "value")
	if use < slots(big.Min) || !tok || !cok || current != target {
		t.Fatalf("after resize: memorySlots.use %d, targetRevision %d (%v), currentRevision %d (%v)", use, target, tok, current, cok)
	}
	t.Logf("resized to %v in %v: memorySlots.use %d, revision %d acknowledged",
		big, time.Since(start).Round(time.Millisecond), use, current)
	// Beyond the range the VM was created with: a restart.
	if err := r.ResizeCompute(ctx, ep, computeID, computeplan.Bounds{Min: 0.25, Max: 2}); !errors.Is(err, core.ErrRestartRequired) {
		t.Fatalf("resize beyond the VM's range: %v", err)
	}
}
