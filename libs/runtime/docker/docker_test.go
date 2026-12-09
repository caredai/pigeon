package docker

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

const testImage = "pigeon/compute-node-v19:dev"

func launch(ep, computeID string) core.ComputeLaunch {
	return core.ComputeLaunch{
		EndpointID: ep, ProjectID: "p1", BranchID: "b1", ComputeID: computeID,
		Bounds:  computeplan.Bounds{Min: 0.25, Max: 2},
		SpecURL: "http://pigeon:8080", SpecToken: "tok-" + computeID,
	}
}

func newRuntime(t *testing.T, f *fakeAPI, cfg Config) *Runtime {
	t.Helper()
	if cfg.Image == "" {
		cfg.Image = testImage
	}
	r, err := New(f, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStartCompute(t *testing.T) {
	f := newFakeAPI(testImage)
	r := newRuntime(t, f, Config{Network: "pigeon-dev", EnforceLimits: true, Env: []string{"RUST_LOG=info"}})
	ctx := context.Background()
	inst, err := r.StartCompute(ctx, launch("ep-a", "c1"))
	if err != nil {
		t.Fatal(err)
	}
	want := core.ComputeInstance{
		EndpointID: "ep-a", ProjectID: "p1", BranchID: "b1", ComputeID: "c1", Phase: core.ComputePhaseRunning,
		PostgresAddr: "172.18.0.2:5432", HTTPAddr: "172.18.0.2:3080", Image: testImage,
		StartedAt: time.Date(2026, 12, 7, 12, 0, 0, 5e8, time.UTC),
	}
	if !reflect.DeepEqual(inst, want) {
		t.Fatalf("instance:\n got %+v\nwant %+v", inst, want)
	}

	c := f.find("pigeon-compute-ep-a")
	if c == nil {
		t.Fatal("no container")
	}
	wantCmd := []string{
		"--pgdata", "/var/db/postgres/compute",
		"--connstr", "postgresql://cloud_admin@localhost:5432/postgres",
		"--pgbin", "/usr/local/bin/postgres",
		"--compute-id", "c1",
		"--control-plane-uri", "http://pigeon:8080",
	}
	if !slices.Equal(c.Config.Entrypoint, []string{"/usr/local/bin/compute_ctl"}) || !slices.Equal(c.Config.Cmd, wantCmd) {
		t.Errorf("command %v %v", c.Config.Entrypoint, c.Config.Cmd)
	}
	if !slices.Equal(c.Config.Env, []string{"RUST_LOG=info", "NEON_CONTROL_PLANE_TOKEN=tok-c1"}) {
		t.Errorf("env %v", c.Config.Env)
	}
	if c.Config.Labels[LabelInstance] != DefaultInstance || c.Config.Labels[LabelEndpoint] != "ep-a" || c.Config.Labels[LabelComputeID] != "c1" {
		t.Errorf("labels %v", c.Config.Labels)
	}
	if c.HostConfig.NetworkMode != "pigeon-dev" || c.HostConfig.NanoCPUs != 2e9 || c.HostConfig.Memory != 8<<30 {
		t.Errorf("host config: network %q cpus %d memory %d", c.HostConfig.NetworkMode, c.HostConfig.NanoCPUs, c.HostConfig.Memory)
	}
	if len(c.HostConfig.PortBindings) != 0 {
		t.Errorf("ports published: %v", c.HostConfig.PortBindings)
	}

	// The same ComputeID again is a no-op: a retried Operation.
	f.callLog()
	again, err := r.StartCompute(ctx, launch("ep-a", "c1"))
	if err != nil || !reflect.DeepEqual(again, want) {
		t.Fatalf("restart same compute: %+v %v", again, err)
	}
	if calls := f.callLog(); len(calls) != 0 {
		t.Fatalf("calls on retry: %v", calls)
	}

	// A new ComputeID replaces the old container.
	next, err := r.StartCompute(ctx, launch("ep-a", "c2"))
	if err != nil {
		t.Fatal(err)
	}
	if next.ComputeID != "c2" || next.Phase != core.ComputePhaseRunning {
		t.Fatalf("%+v", next)
	}
	calls := f.callLog()
	wantCalls := []string{"stop c001 timeout=10", "remove c001 force=true volumes=true", "create pigeon-compute-ep-a", "start c002"}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("calls %v, want %v", calls, wantCalls)
	}
}

func TestStartComputeReplacesExited(t *testing.T) {
	f := newFakeAPI(testImage)
	r := newRuntime(t, f, Config{})
	ctx := context.Background()
	if _, err := r.StartCompute(ctx, launch("ep-a", "c1")); err != nil {
		t.Fatal(err)
	}
	f.exit("pigeon-compute-ep-a", 1, false)
	inst, err := r.InspectCompute(ctx, "ep-a")
	if err != nil || inst.Phase != core.ComputePhaseFailed || inst.Error != "compute_ctl exited with code 1" || inst.PostgresAddr != "" {
		t.Fatalf("exited: %+v %v", inst, err)
	}
	// Starting the same ComputeID after it exited starts afresh.
	inst, err = r.StartCompute(ctx, launch("ep-a", "c1"))
	if err != nil || inst.Phase != core.ComputePhaseRunning {
		t.Fatalf("%+v %v", inst, err)
	}
	if f.find("c001") != nil {
		t.Fatal("old container kept")
	}
}

func TestStartComputeStartsCreated(t *testing.T) {
	f := newFakeAPI(testImage)
	r := newRuntime(t, f, Config{})
	ctx := context.Background()
	// A previous attempt created the container and died before starting it.
	if _, err := f.ContainerCreate(ctx, r.createOptions(launch("ep-a", "c1"), "pigeon-compute-ep-a", testImage)); err != nil {
		t.Fatal(err)
	}
	f.callLog()
	inst, err := r.StartCompute(ctx, launch("ep-a", "c1"))
	if err != nil || inst.Phase != core.ComputePhaseRunning {
		t.Fatalf("%+v %v", inst, err)
	}
	if calls := f.callLog(); !slices.Equal(calls, []string{"start c001"}) {
		t.Fatalf("calls %v", calls)
	}
}

// TestStartComputeConcurrent: two control-plane replicas wake the same
// endpoint and start the same ComputeID. The one whose create loses the
// name race returns the other's container instead of an error.
func TestStartComputeConcurrent(t *testing.T) {
	f := newFakeAPI(testImage)
	r := newRuntime(t, f, Config{})
	ctx := context.Background()
	var other core.ComputeInstance
	var otherErr error
	f.onCreate = func() { other, otherErr = r.StartCompute(ctx, launch("ep-a", "c1")) }
	inst, err := r.StartCompute(ctx, launch("ep-a", "c1"))
	if err != nil || otherErr != nil {
		t.Fatalf("%v; other %v", err, otherErr)
	}
	if inst.ComputeID != "c1" || inst.Phase != core.ComputePhaseRunning || inst.PostgresAddr != other.PostgresAddr {
		t.Fatalf("%+v, other %+v", inst, other)
	}
	n := 0
	for _, c := range f.callLog() {
		if strings.HasPrefix(c, "start ") {
			n++
		}
	}
	if n != 1 || len(f.containers) != 1 {
		t.Fatalf("%d starts, %d containers", n, len(f.containers))
	}
}

func TestStartComputePublishedPorts(t *testing.T) {
	f := newFakeAPI(testImage)
	r := newRuntime(t, f, Config{PublishPorts: true})
	inst, err := r.StartCompute(context.Background(), launch("ep-a", "c1"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(inst.PostgresAddr, "127.0.0.1:400") || !strings.HasPrefix(inst.HTTPAddr, "127.0.0.1:400") || inst.PostgresAddr == inst.HTTPAddr {
		t.Fatalf("addresses %q %q", inst.PostgresAddr, inst.HTTPAddr)
	}
	if inst.PoolerAddr != "" {
		t.Fatalf("pooler %q: the image runs no PgBouncer under compute_ctl", inst.PoolerAddr)
	}
	c := f.find("pigeon-compute-ep-a")
	if c.HostConfig.NanoCPUs != 0 || c.HostConfig.Memory != 0 {
		t.Fatal("limits set without EnforceLimits")
	}
}

func TestStartComputeImages(t *testing.T) {
	ctx := context.Background()
	f := newFakeAPI()
	r := newRuntime(t, f, Config{})
	_, err := r.StartCompute(ctx, launch("ep-a", "c1"))
	if !errors.Is(err, core.ErrComputeUnavailable) {
		t.Fatalf("missing image: %v", err)
	}
	if slices.ContainsFunc(f.callLog(), func(s string) bool { return strings.HasPrefix(s, "pull") }) {
		t.Fatal("pulled without PullImages")
	}

	f.pullable["custom:1"] = true
	r = newRuntime(t, f, Config{PullImages: true})
	l := launch("ep-a", "c1")
	l.Image = "custom:1"
	inst, err := r.StartCompute(ctx, l)
	if err != nil || inst.Image != "custom:1" {
		t.Fatalf("%+v %v", inst, err)
	}
	if calls := f.callLog(); calls[0] != "pull custom:1" {
		t.Fatalf("calls %v", calls)
	}
}

func TestStartComputeFailureCleansUp(t *testing.T) {
	f := newFakeAPI(testImage)
	f.failStart = errors.New("port is already allocated")
	r := newRuntime(t, f, Config{})
	if _, err := r.StartCompute(context.Background(), launch("ep-a", "c1")); err == nil || !strings.Contains(err.Error(), "already allocated") {
		t.Fatalf("%v", err)
	}
	if len(f.containers) != 0 {
		t.Fatal("container left behind")
	}
}

func TestStartComputeInvalid(t *testing.T) {
	r := newRuntime(t, newFakeAPI(testImage), Config{})
	for _, l := range []core.ComputeLaunch{{EndpointID: "ep-a", ComputeID: "c1"}, {EndpointID: "ep-a", SpecURL: "u"}, {ComputeID: "c", SpecURL: "u"}} {
		if _, err := r.StartCompute(context.Background(), l); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%+v: %v", l, err)
		}
	}
}

func TestInstances(t *testing.T) {
	f := newFakeAPI(testImage)
	r := newRuntime(t, f, Config{})
	other := newRuntime(t, f, Config{Instance: "other", NamePrefix: "other-"})
	ctx := context.Background()
	for _, ep := range []string{"ep-b", "ep-a"} {
		if _, err := r.StartCompute(ctx, launch(ep, "c-"+ep)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := other.StartCompute(ctx, launch("ep-z", "c-z")); err != nil {
		t.Fatal(err)
	}
	list, err := r.ListComputes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].EndpointID != "ep-a" || list[1].EndpointID != "ep-b" {
		t.Fatalf("list %+v", list)
	}
	// A container with the endpoint's name that another instance owns is
	// left alone.
	foreign := newRuntime(t, f, Config{Instance: "third", NamePrefix: "other-"})
	if _, err := foreign.InspectCompute(ctx, "ep-z"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("inspect foreign: %v", err)
	}
	if err := foreign.StopCompute(ctx, "ep-z"); err == nil {
		t.Fatal("stopped a foreign container")
	}
	if _, err := foreign.StartCompute(ctx, launch("ep-z", "c-new")); err == nil {
		t.Fatal("replaced a foreign container")
	}
}

func TestStopCompute(t *testing.T) {
	f := newFakeAPI(testImage)
	r := newRuntime(t, f, Config{StopTimeout: 3 * time.Second})
	ctx := context.Background()
	if _, err := r.StartCompute(ctx, launch("ep-a", "c1")); err != nil {
		t.Fatal(err)
	}
	f.callLog()
	if err := r.StopCompute(ctx, "ep-a"); err != nil {
		t.Fatal(err)
	}
	if calls := f.callLog(); !slices.Equal(calls, []string{"stop c001 timeout=3", "remove c001 force=true volumes=true"}) {
		t.Fatalf("calls %v", calls)
	}
	if _, err := r.InspectCompute(ctx, "ep-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("after stop: %v", err)
	}
	// Stopping again is fine.
	if err := r.StopCompute(ctx, "ep-a"); err != nil {
		t.Fatal(err)
	}
}

func TestResizeCompute(t *testing.T) {
	ctx := context.Background()
	for _, enforce := range []bool{false, true} {
		f := newFakeAPI(testImage)
		r := newRuntime(t, f, Config{EnforceLimits: enforce})
		if _, err := r.StartCompute(ctx, launch("ep-a", "c1")); err != nil {
			t.Fatal(err)
		}
		// The same maximum fits the container's limits either way.
		if err := r.ResizeCompute(ctx, "ep-a", "c1", computeplan.Bounds{Min: 1, Max: 2}); err != nil {
			t.Fatalf("enforce=%v, same max: %v", enforce, err)
		}
		err := r.ResizeCompute(ctx, "ep-a", "c1", computeplan.Bounds{Min: 0.25, Max: 4})
		if enforce != errors.Is(err, core.ErrRestartRequired) || (!enforce && err != nil) {
			t.Fatalf("enforce=%v, new max: %v", enforce, err)
		}
		if err := r.ResizeCompute(ctx, "ep-a", "c0", computeplan.Bounds{Min: 1, Max: 2}); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("other compute ID: %v", err)
		}
		if err := r.ResizeCompute(ctx, "ep-b", "c1", computeplan.Bounds{Min: 1, Max: 2}); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("no compute: %v", err)
		}
	}
}

func TestPhase(t *testing.T) {
	tests := []struct {
		s     container.State
		phase core.ComputePhase
		err   string
	}{
		{container.State{Status: container.StateCreated}, core.ComputePhasePending, ""},
		{container.State{Status: container.StateRestarting}, core.ComputePhasePending, ""},
		{container.State{Status: container.StateRunning}, core.ComputePhaseRunning, ""},
		{container.State{Status: container.StateExited}, core.ComputePhaseSucceeded, ""},
		{container.State{Status: container.StateExited, ExitCode: 137, OOMKilled: true}, core.ComputePhaseFailed, "out of memory"},
		{container.State{Status: container.StateExited, ExitCode: 2, Error: "boom"}, core.ComputePhaseFailed, "boom"},
		{container.State{Status: container.StateDead}, core.ComputePhaseFailed, "container is dead"},
	}
	for _, tt := range tests {
		p, e := phase(&tt.s)
		if p != tt.phase || e != tt.err {
			t.Errorf("%+v: %s %q, want %s %q", tt.s, p, e, tt.phase, tt.err)
		}
	}
}

func TestNew(t *testing.T) {
	f := newFakeAPI()
	if _, err := New(nil, Config{Image: "x"}); err == nil {
		t.Error("nil client")
	}
	if _, err := New(f, Config{}); err == nil {
		t.Error("no image")
	}
	if _, err := New(f, Config{Image: "x", HostIP: "localhost"}); err == nil {
		t.Error("bad host IP")
	}
}

func TestRemoteExtBaseURL(t *testing.T) {
	r := &Runtime{cfg: Config{RemoteExtBaseURL: "https://assets.example/extensions"}}
	opts := r.createOptions(launch("ep-a", "c1"), "pigeon-compute-ep-a", testImage)
	cmd := opts.Config.Cmd
	if len(cmd) < 2 || cmd[len(cmd)-2] != "--remote-ext-base-url" || cmd[len(cmd)-1] != "https://assets.example/extensions" {
		t.Errorf("command %v", cmd)
	}
}
