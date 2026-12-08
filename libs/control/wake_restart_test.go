package control_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

// gate blocks a hook until the test opens it, and records what reached it.
type gate struct {
	mu      sync.Mutex
	seen    []string
	open    chan struct{}
	release sync.Once
}

func newGate() *gate { return &gate{open: make(chan struct{})} }

func (g *gate) pass(id string) {
	g.mu.Lock()
	g.seen = append(g.seen, id)
	g.mu.Unlock()
	<-g.open
}

func (g *gate) openUp() { g.release.Do(func() { close(g.open) }) }

func (g *gate) calls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.seen...)
}

// goErr runs fn in a goroutine of the current bubble and returns a
// channel with its error.
func goErr(fn func() error) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- fn() }()
	return ch
}

// A wake-up of a restarting endpoint must not start the new compute while
// restart_compute is still terminating the old one: starting it replaces
// (kills) the old compute and skips its clean shutdown.
func TestRaceRestartVsWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		term := newGate()
		defer term.openUp() // let blocked goroutines finish if the test fails
		e := newComputeEnv(t, func(c *control.ComputesConfig) {
			c.Terminate = func(_ context.Context, inst core.ComputeInstance) error {
				term.pass(inst.ComputeID)
				return nil
			}
		})
		ctx := context.Background()
		id := e.newProject(t).Endpoint.ID
		if _, err := e.cpu.WakeCompute(ctx, id); err != nil {
			t.Fatal(err)
		}
		old := e.endpoint(t, id)

		restarted := goErr(func() error { return runOp(t, e, core.ActionRestartCompute, id) })
		synctest.Wait()
		next := e.endpoint(t, id)
		if next.State != core.ComputeRestarting || len(term.calls()) != 1 {
			t.Fatalf("restart did not reach terminate: %+v %v", next, term.calls())
		}

		type result struct {
			w   control.Wake
			err error
		}
		woken := make(chan result, 1)
		go func() {
			w, err := e.cpu.WakeCompute(ctx, id)
			woken <- result{w, err}
		}()
		synctest.Wait()
		if n := e.rt.Created(); n != 1 {
			t.Fatalf("a wake-up started the new compute during the old one's shutdown (%d computes)", n)
		}
		if inst, err := e.rt.InspectCompute(ctx, id); err != nil || inst.ComputeID != old.ComputeID {
			t.Fatalf("old compute replaced before terminate returned: %+v %v", inst, err)
		}

		term.openUp()
		if err := <-restarted; err != nil {
			t.Fatal(err)
		}
		r := <-woken
		if r.err != nil || r.w.Compute.ComputeID != next.ComputeID {
			t.Fatalf("wake: %+v %v", r.w, r.err)
		}
		if got := e.endpoint(t, id); got.State != core.ComputeActive || got.ComputeID != next.ComputeID {
			t.Errorf("after restart: %+v", got)
		}
		if n := e.rt.Created(); n != 2 {
			t.Errorf("%d computes created, want 2", n)
		}
		if got := term.calls(); len(got) != 1 || got[0] != old.ComputeID {
			t.Errorf("terminated %v", got)
		}
	})
}

// A restarting endpoint whose old compute is already gone (the Operation
// died after terminating it) is started by the wake-up rather than left
// waiting for the Operation's retry.
func TestRaceWakeResumesRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newComputeEnv(t, nil)
		ctx := context.Background()
		id := e.newProject(t).Endpoint.ID
		if _, err := e.cpu.WakeCompute(ctx, id); err != nil {
			t.Fatal(err)
		}
		e.rt.Exit(id, core.ComputePhaseSucceeded, "terminated")
		e.setState(t, id, core.ComputeRestarting, "compute-next")
		w, err := e.cpu.WakeCompute(ctx, id)
		if err != nil || w.Compute.ComputeID != "compute-next" {
			t.Fatalf("wake: %+v %v", w, err)
		}
		if got := e.endpoint(t, id); got.State != core.ComputeActive || got.ComputeID != "compute-next" {
			t.Errorf("endpoint: %+v", got)
		}
	})
}
