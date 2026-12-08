package control_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// history is a core.HistoryReader with a fixed readable range and one
// timestamp mapping.
type history struct {
	mu        sync.Mutex
	low, last pgident.Lsn
	at        core.LsnAtTime
	err       error
}

func (h *history) LsnByTimestamp(context.Context, pgident.TenantID, pgident.TimelineID, time.Time) (core.LsnAtTime, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.at, h.err
}

func (h *history) ReadableLsns(context.Context, pgident.TenantID, pgident.TimelineID) (pgident.Lsn, pgident.Lsn, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.low, h.last, h.err
}

func newTimeTravelEnv(t *testing.T) (*sweepEnv, *history) {
	t.Helper()
	h := &history{low: 0x1000000, last: 0x3000000, at: core.LsnAtTime{Lsn: 0x2000000, Kind: core.LsnPresent}}
	s := &sweepEnv{computeEnv: newComputeEnv(t, func(c *control.ComputesConfig) { c.History = h })}
	s.clock = time.Now().UTC()
	s.lastActive = s.clock
	s.sw = control.NewSweeper(s.svc, s.rt, control.SweeperConfig{
		Activity: func(context.Context, core.ComputeInstance) (time.Time, error) { return s.lastActive, nil },
		Now:      func() time.Time { return s.clock },
	})
	return s, h
}

func TestWakeTimeTravel(t *testing.T) {
	s, h := newTimeTravelEnv(t)
	ctx := context.Background()
	res := s.newProject(t)
	id := res.Endpoint.ID

	w, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Lsn: 0x2000000})
	if err != nil {
		t.Fatal(err)
	}
	key := core.TimeTravelRuntimeKey(id, res.Branch.CurrentTimelineID, 0x2000000)
	if !w.Cold || w.Compute.EndpointID != key || w.Endpoint.ID != id {
		t.Fatalf("wake: %+v", w)
	}
	launches := s.rt.Launches()
	if len(launches) != 1 || launches[0].EndpointID != key || launches[0].Bounds != control.TimeTravelBounds ||
		launches[0].SpecToken != "token-for-"+w.Compute.ComputeID {
		t.Fatalf("launches: %+v", launches)
	}
	// The endpoint's own compute is untouched.
	if got := s.endpoint(t, id); got.State != core.ComputeInit && got.State != core.ComputeIdle {
		t.Fatalf("endpoint state %s", got.State)
	}

	// The spec pull gets a static configuration on the same timeline.
	cc, err := s.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	if cc.StaticLsn != 0x2000000 || cc.Endpoint.ID != id || cc.Endpoint.ComputeID != w.Compute.ComputeID ||
		cc.Branch.CurrentTimelineID != res.Branch.CurrentTimelineID || cc.InheritedData || cc.SuspendTimeoutSeconds != -1 {
		t.Fatalf("config: %+v", cc)
	}

	// Again at the same point: warm, same compute. A timestamp that
	// resolves there joins it too.
	again, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Timestamp: time.Now().Add(-time.Minute)})
	if err != nil || again.Cold || again.Compute.ComputeID != w.Compute.ComputeID {
		t.Fatalf("again: %+v %v", again, err)
	}
	if n := len(s.rt.Launches()); n != 1 {
		t.Fatalf("%d launches", n)
	}

	// Another LSN: another compute.
	other, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Lsn: 0x2800000})
	if err != nil || other.Compute.ComputeID == w.Compute.ComputeID || other.Compute.EndpointID == key {
		t.Fatalf("other: %+v %v", other, err)
	}

	// Wrong targets.
	for name, target := range map[string]control.TimeTravelTarget{
		"before":  {Lsn: 0x800000},
		"after":   {Lsn: 0x4000000},
		"future":  {Timestamp: time.Now().Add(time.Hour)},
		"nothing": {},
	} {
		if _, err := s.cpu.WakeTimeTravel(ctx, id, target); !errors.Is(err, control.ErrWrongLsnOrTimestamp) {
			t.Errorf("%s: %v", name, err)
		}
	}
	h.mu.Lock()
	h.at = core.LsnAtTime{Lsn: 0x1000000, Kind: core.LsnPast}
	h.mu.Unlock()
	if _, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Timestamp: time.Now().Add(-time.Hour)}); !errors.Is(err, control.ErrWrongLsnOrTimestamp) {
		t.Errorf("past: %v", err)
	}
	h.mu.Lock()
	h.err = core.ErrStorageUnavailable
	h.mu.Unlock()
	if _, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Lsn: 0x2000000}); !errors.Is(err, control.ErrComputeNotReady) {
		t.Errorf("storage down: %v", err)
	}
	if _, err := s.cpu.WakeTimeTravel(ctx, "ep-missing", control.TimeTravelTarget{Lsn: 0x2000000}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown endpoint: %v", err)
	}
	suspendProject(t, s.env, res.Project.ID)
	if _, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Lsn: 0x2000000}); !errors.Is(err, control.ErrEndpointDisabled) {
		t.Errorf("suspended project: %v", err)
	}
}

func TestWakeTimeTravelDisabled(t *testing.T) {
	e := newComputeEnv(t, nil)
	res := e.newProject(t)
	if _, err := e.cpu.WakeTimeTravel(context.Background(), res.Endpoint.ID, control.TimeTravelTarget{Lsn: 0x2000000}); !errors.Is(err, control.ErrWrongLsnOrTimestamp) {
		t.Fatal(err)
	}
}

func TestWakeTimeTravelFailedCompute(t *testing.T) {
	s, _ := newTimeTravelEnv(t)
	ctx := context.Background()
	res := s.newProject(t)
	s.rt.FailStartWith(core.ErrComputeUnavailable)
	if _, err := s.cpu.WakeTimeTravel(ctx, res.Endpoint.ID, control.TimeTravelTarget{Lsn: 0x2000000}); !errors.Is(err, control.ErrComputeNotReady) {
		t.Fatal(err)
	}
	s.rt.FailStartWith(nil)
	w, err := s.cpu.WakeTimeTravel(ctx, res.Endpoint.ID, control.TimeTravelTarget{Lsn: 0x2000000})
	if err != nil || !w.Cold {
		t.Fatalf("%+v %v", w, err)
	}
}

func TestReapTimeTravel(t *testing.T) {
	s, _ := newTimeTravelEnv(t)
	ctx := context.Background()
	res := s.newProject(t)
	id := res.Endpoint.ID
	w, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Lsn: 0x2000000})
	if err != nil {
		t.Fatal(err)
	}
	// The orphan sweep leaves it alone.
	if _, err := s.sw.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.rt.InspectCompute(ctx, w.Compute.EndpointID); err != nil {
		t.Fatalf("reap stopped it: %v", err)
	}
	// Active: kept.
	if n, err := s.sw.ReapTimeTravel(ctx); err != nil || n != 0 {
		t.Fatalf("active: %d %v", n, err)
	}
	// Idle: stopped and forgotten.
	s.clock = s.clock.Add(time.Minute)
	if n, err := s.sw.ReapTimeTravel(ctx); err != nil || n != 1 {
		t.Fatalf("idle: %d %v", n, err)
	}
	if _, err := s.rt.InspectCompute(ctx, w.Compute.EndpointID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("still running: %v", err)
	}
	if _, err := s.cpu.ComputeConfig(ctx, w.Compute.ComputeID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("config after reap: %v", err)
	}
	// The next connection starts a fresh one.
	s.lastActive = s.clock
	w2, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Lsn: 0x2000000})
	if err != nil || !w2.Cold || w2.Compute.ComputeID == w.Compute.ComputeID {
		t.Fatalf("again: %+v %v", w2, err)
	}
	// An exited one goes at once.
	s.rt.Exit(w2.Compute.EndpointID, core.ComputePhaseFailed, "boom")
	if n, err := s.sw.ReapTimeTravel(ctx); err != nil || n != 1 {
		t.Fatalf("exited: %d %v", n, err)
	}
	// A suspended project's go too.
	if _, err := s.cpu.WakeTimeTravel(ctx, id, control.TimeTravelTarget{Lsn: 0x2000000}); err != nil {
		t.Fatal(err)
	}
	suspendProject(t, s.env, res.Project.ID)
	if n, err := s.sw.ReapTimeTravel(ctx); err != nil || n != 1 {
		t.Fatalf("suspended: %d %v", n, err)
	}
	if list, _ := s.rt.ListComputes(ctx); len(list) != 0 {
		t.Fatalf("left: %+v", list)
	}
}
