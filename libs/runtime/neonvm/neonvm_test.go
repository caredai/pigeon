package neonvm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

const ns = "computes"

func newRuntime(t *testing.T, cfg Config) (*Runtime, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	fc := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{GVR: "VirtualMachineList"})
	if cfg.Image == "" {
		cfg.Image = "pigeon/vm-compute-node-v19:test"
	}
	cfg.Namespace = ns
	cfg.DeletePoll = time.Millisecond
	r, err := New(fc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r, fc
}

func launch(id string, b computeplan.Bounds) core.ComputeLaunch {
	return core.ComputeLaunch{
		EndpointID: "ep-a", ProjectID: "proj", BranchID: "br-a", ComputeID: id,
		Bounds: b, SpecURL: "http://pigeon:8080", SpecToken: "tok",
	}
}

func get(t *testing.T, fc *dynamicfake.FakeDynamicClient, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := fc.Resource(GVR).Namespace(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func setStatus(t *testing.T, fc *dynamicfake.FakeDynamicClient, name string, status map[string]any) {
	t.Helper()
	u := get(t, fc, name)
	u.Object["status"] = status
	if _, err := fc.Resource(GVR).Namespace(ns).Update(context.Background(), u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func str(t *testing.T, u *unstructured.Unstructured, path ...string) string {
	t.Helper()
	v, _, err := unstructured.NestedFieldNoCopy(u.Object, path...)
	if err != nil {
		t.Fatal(err)
	}
	switch v := v.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func envOf(t *testing.T, u *unstructured.Unstructured) map[string]string {
	t.Helper()
	env, _, _ := unstructured.NestedSlice(u.Object, "spec", "guest", "env")
	out := map[string]string{}
	for _, e := range env {
		m := e.(map[string]any)
		out[m["name"].(string)] = m["value"].(string)
	}
	return out
}

func TestAutoscaledVirtualMachine(t *testing.T) {
	r, fc := newRuntime(t, Config{Env: map[string]string{"RUST_LOG": "info"}})
	inst, err := r.StartCompute(context.Background(), launch("c1", computeplan.Bounds{Min: 0.25, Max: 2}))
	if err != nil {
		t.Fatal(err)
	}
	if inst.Phase != core.ComputePhasePending || inst.ComputeID != "c1" || inst.PostgresAddr != "" {
		t.Fatalf("instance %+v", inst)
	}
	vm := get(t, fc, "compute-ep-a")
	for k, want := range map[string]string{
		LabelInstance: "default", LabelEndpoint: "ep-a", LabelProject: "proj",
		LabelBranch: "br-a", LabelComputeID: "c1", LabelAutoscaling: "true",
	} {
		if got := vm.GetLabels()[k]; got != want {
			t.Errorf("label %s = %q, want %q", k, got, want)
		}
	}
	var bounds struct {
		Min, Max struct{ CPU, Mem string }
	}
	if err := json.Unmarshal([]byte(vm.GetAnnotations()[AnnotationBounds]), &bounds); err != nil {
		t.Fatal(err)
	}
	if bounds.Min.CPU != "250m" || bounds.Min.Mem != "1073741824" || bounds.Max.CPU != "2" || bounds.Max.Mem != "8589934592" {
		t.Errorf("bounds %+v", bounds)
	}
	if got := vm.GetAnnotations()[AnnotationBillingEP]; got != "ep-a" {
		t.Errorf("billing endpoint %q", got)
	}
	for path, want := range map[string]string{
		"spec.schedulerName":                 "autoscale-scheduler",
		"spec.guest.cpus.min":                "250m",
		"spec.guest.cpus.max":                "2",
		"spec.guest.cpus.use":                "250m",
		"spec.guest.memorySlotSize":          "1073741824",
		"spec.guest.memorySlots":             `{"max":8,"min":1,"use":1}`,
		"spec.guest.rootDisk.image":          "pigeon/vm-compute-node-v19:test",
		"spec.enableAcceleration":            "true",
		"spec.disks":                         `[{"emptyDisk":{"enableQuotas":true,"size":"32212254720"},"mountPath":"/var/db/postgres/compute","name":"pgdata"}]`,
		"spec.guest.args":                    `["--pgdata","/var/db/postgres/compute/pgdata","--connstr","postgresql://cloud_admin@127.0.0.1:5432/postgres","--pgbin","/usr/local/bin/postgres","--compute-id","c1","--control-plane-uri","http://pigeon:8080","--set-disk-quota-for-fs","/var/db/postgres/compute","--filecache-connstr","host=127.0.0.1 port=5432 dbname=postgres user=cloud_admin sslmode=disable application_name=vm-monitor"]`,
		"spec.terminationGracePeriodSeconds": "10",
	} {
		if got := str(t, vm, splitPath(path)...); got != want {
			t.Errorf("%s = %s, want %s", path, got, want)
		}
	}
	env := envOf(t, vm)
	if env["AUTOSCALING"] != "true" || env["NEON_CONTROL_PLANE_TOKEN"] != "tok" || env["RUST_LOG"] != "info" {
		t.Errorf("env %v", env)
	}
}

func splitPath(p string) []string {
	var out []string
	start := 0
	for i := range len(p) {
		if p[i] == '.' {
			out = append(out, p[start:i])
			start = i + 1
		}
	}
	return append(out, p[start:])
}

func TestFixedSizeVirtualMachine(t *testing.T) {
	r, fc := newRuntime(t, Config{DisableAcceleration: true})
	for _, b := range []computeplan.Bounds{{Min: 1, Max: 1}, {Min: 24, Max: 24}} {
		if _, err := r.StartCompute(context.Background(), launch("c-"+b.Max.String(), b)); err != nil {
			t.Fatal(err)
		}
		vm := get(t, fc, "compute-ep-a")
		if _, ok := vm.GetLabels()[LabelAutoscaling]; ok {
			t.Errorf("%v: autoscaling label on a fixed-size compute", b)
		}
		if _, ok := vm.GetAnnotations()[AnnotationBounds]; ok {
			t.Errorf("%v: bounds annotation on a fixed-size compute", b)
		}
		// The autoscaler-agent bills every VM with this annotation, scaled
		// or not (neon-autoscaling pkg/agent/billing/billing.go collect):
		// fixed-size and Time Travel computes are metered too.
		if got := vm.GetAnnotations()[AnnotationBillingEP]; got != "ep-a" {
			t.Errorf("%v: billing endpoint %q", b, got)
		}
		if _, ok := envOf(t, vm)["AUTOSCALING"]; ok {
			t.Errorf("%v: AUTOSCALING set on a fixed-size compute", b)
		}
		if got := str(t, vm, "spec", "enableAcceleration"); got != "false" {
			t.Errorf("enableAcceleration %s", got)
		}
	}
	vm := get(t, fc, "compute-ep-a")
	if got := str(t, vm, "spec", "guest", "memorySlots"); got != `{"max":96,"min":96,"use":96}` {
		t.Errorf("24 CU slots %s", got)
	}
}

func TestStartIsIdempotentAndReplaces(t *testing.T) {
	r, fc := newRuntime(t, Config{})
	ctx := context.Background()
	b := computeplan.Bounds{Min: 0.25, Max: 1}
	if _, err := r.StartCompute(ctx, launch("c1", b)); err != nil {
		t.Fatal(err)
	}
	uid := get(t, fc, "compute-ep-a").GetUID()
	setStatus(t, fc, "compute-ep-a", map[string]any{"phase": "Running", "podIP": "10.0.0.7"})
	inst, err := r.StartCompute(ctx, launch("c1", b))
	if err != nil {
		t.Fatal(err)
	}
	if inst.Phase != core.ComputePhaseRunning || inst.PostgresAddr != "10.0.0.7:5432" ||
		inst.PoolerAddr != "10.0.0.7:6432" || inst.HTTPAddr != "10.0.0.7:3080" {
		t.Fatalf("retried start %+v", inst)
	}
	if get(t, fc, "compute-ep-a").GetUID() != uid {
		t.Fatal("retried start replaced the VM")
	}
	if _, err := r.StartCompute(ctx, launch("c2", b)); err != nil {
		t.Fatal(err)
	}
	if got := get(t, fc, "compute-ep-a").GetLabels()[LabelComputeID]; got != "c2" {
		t.Fatalf("compute id %q after replace", got)
	}
	// A VM that ended is replaced even for the same compute ID.
	setStatus(t, fc, "compute-ep-a", map[string]any{"phase": "Failed"})
	inst, err = r.InspectCompute(ctx, "ep-a")
	if err != nil || inst.Phase != core.ComputePhaseFailed || inst.Error == "" {
		t.Fatalf("inspect failed VM: %+v %v", inst, err)
	}
	if inst, err = r.StartCompute(ctx, launch("c2", b)); err != nil || inst.Phase != core.ComputePhasePending {
		t.Fatalf("restart after failure: %+v %v", inst, err)
	}
}

func TestExtraNetIP(t *testing.T) {
	r, fc := newRuntime(t, Config{ExtraNetwork: true, MultusNetwork: "neonvm-system/neonvm-overlay-for-vms", CPUScalingMode: "SysfsScaling"})
	if _, err := r.StartCompute(context.Background(), launch("c1", computeplan.Bounds{Min: 0.5, Max: 1})); err != nil {
		t.Fatal(err)
	}
	vm := get(t, fc, "compute-ep-a")
	if got := str(t, vm, "spec", "cpuScalingMode"); got != "SysfsScaling" {
		t.Errorf("cpuScalingMode %s", got)
	}
	if got := str(t, vm, "spec", "extraNetwork"); got != `{"enable":true,"interface":"net1","multusNetwork":"neonvm-system/neonvm-overlay-for-vms"}` {
		t.Errorf("extraNetwork %s", got)
	}
	setStatus(t, fc, "compute-ep-a", map[string]any{"phase": "Migrating", "podIP": "10.0.0.7", "extraNetIP": "10.100.0.3"})
	inst, err := r.InspectCompute(context.Background(), "ep-a")
	if err != nil || inst.Phase != core.ComputePhaseRunning || inst.PostgresAddr != "10.100.0.3:5432" {
		t.Fatalf("%+v %v", inst, err)
	}
}

func TestStopListAndOwnership(t *testing.T) {
	r, fc := newRuntime(t, Config{})
	other, _ := New(fc, Config{Image: "x", Namespace: ns, Instance: "other", DeletePoll: time.Millisecond})
	ctx := context.Background()
	b := computeplan.Bounds{Min: 0.25, Max: 1}
	for _, ep := range []string{"ep-b", "ep-a"} {
		l := launch("c-"+ep, b)
		l.EndpointID = ep
		if _, err := r.StartCompute(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	list, err := r.ListComputes(ctx)
	if err != nil || len(list) != 2 || list[0].EndpointID != "ep-a" || list[1].EndpointID != "ep-b" {
		t.Fatalf("list %+v %v", list, err)
	}
	if l, err := other.ListComputes(ctx); err != nil || len(l) != 0 {
		t.Fatalf("other instance lists %+v %v", l, err)
	}
	if _, err := other.InspectCompute(ctx, "ep-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("other instance inspect: %v", err)
	}
	if err := other.StopCompute(ctx, "ep-a"); err == nil {
		t.Fatal("other instance stopped a VM it does not own")
	}
	if err := r.StopCompute(ctx, "ep-a"); err != nil {
		t.Fatal(err)
	}
	if err := r.StopCompute(ctx, "ep-a"); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	if _, err := r.InspectCompute(ctx, "ep-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("inspect after stop: %v", err)
	}
}

func TestInvalidLaunch(t *testing.T) {
	r, _ := newRuntime(t, Config{})
	l := launch("c1", computeplan.Bounds{Min: 0.25, Max: 1})
	l.SpecURL = ""
	if _, err := r.StartCompute(context.Background(), l); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("got %v", err)
	}
}

func TestMilliCPU(t *testing.T) {
	for c, want := range map[computeplan.CU]string{0.25: "250m", 0.5: "500m", 1: "1", 8: "8", 56: "56"} {
		if got := milliCPU(c); got != want {
			t.Errorf("%v: %s, want %s", c, got, want)
		}
	}
}

func TestComputeCtlArgsRemoteExt(t *testing.T) {
	c := launch("c1", computeplan.Bounds{})
	if args := (&Runtime{}).computeCtlArgs(c); slices.Contains(args, any("--remote-ext-base-url")) {
		t.Errorf("args without base URL: %v", args)
	}
	args := (&Runtime{cfg: Config{RemoteExtBaseURL: "https://assets.example/extensions"}}).computeCtlArgs(c)
	if n := len(args); args[n-2] != "--remote-ext-base-url" || args[n-1] != "https://assets.example/extensions" {
		t.Errorf("args %v", args)
	}
}
