package control_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

// Wake-ups during an in-flight suspend answer busy and start nothing;
// once the suspend reaches idle, the next wake-up starts one fresh compute.
func TestRaceSuspendVsWake(t *testing.T) {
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

		suspended := goErr(func() error { return runOp(t, e, core.ActionSuspendCompute, id) })
		synctest.Wait()
		if got := e.endpoint(t, id); got.State != core.ComputeSuspending {
			t.Fatalf("state %s", got.State)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 20)
		for range 20 {
			wg.Go(func() {
				_, err := e.cpu.WakeCompute(ctx, id)
				errs <- err
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if !errors.Is(err, control.ErrComputeBusy) {
				t.Fatalf("wake during suspend: %v", err)
			}
		}
		if n := e.rt.Created(); n != 1 {
			t.Fatalf("%d computes created during suspend", n)
		}

		term.openUp()
		if err := <-suspended; err != nil {
			t.Fatal(err)
		}
		if got := e.endpoint(t, id); got.State != core.ComputeIdle {
			t.Fatalf("after suspend: %s", got.State)
		}
		var mu sync.Mutex
		ids := map[string]bool{}
		for range 20 {
			wg.Go(func() {
				w, err := e.cpu.WakeCompute(ctx, id)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				ids[w.Compute.ComputeID] = true
				mu.Unlock()
			})
		}
		wg.Wait()
		if len(ids) != 1 || ids[old.ComputeID] || e.rt.Created() != 2 {
			t.Errorf("wake after suspend: ids %v, %d computes", ids, e.rt.Created())
		}
	})
}

// The scale-to-zero sweep reads an endpoint, then waits on compute_ctl's
// activity. If the compute dies and a wake-up replaces it meanwhile, the
// sweep's verdict is about the old compute and must not suspend the new
// one. The same holds when restart_compute replaces it (a stale suspend
// after a restart).
func TestRaceScaleToZeroVsWake(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace func(t *testing.T, e *computeEnv, id string)
	}{
		{"wake after exit", func(t *testing.T, e *computeEnv, id string) {
			e.rt.Exit(id, core.ComputePhaseFailed, "oom")
			if _, err := e.cpu.WakeCompute(context.Background(), id); err != nil {
				t.Fatal(err)
			}
		}},
		{"restart", func(t *testing.T, e *computeEnv, id string) {
			if err := runOp(t, e, core.ActionRestartCompute, id); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				activity := newGate()
				defer activity.openUp()
				e := newComputeEnv(t, nil)
				ctx := context.Background()
				res := e.newProject(t)
				id := res.Endpoint.ID
				if _, err := e.cpu.WakeCompute(ctx, id); err != nil {
					t.Fatal(err)
				}
				old := e.endpoint(t, id)
				sw := control.NewSweeper(e.svc, e.rt, control.SweeperConfig{
					Activity: func(_ context.Context, inst core.ComputeInstance) (time.Time, error) {
						activity.pass(inst.ComputeID)
						return time.Now().Add(-24 * time.Hour), nil // idle for long
					},
				})
				type result struct {
					n   int
					err error
				}
				swept := make(chan result, 1)
				go func() {
					n, err := sw.SuspendIdle(ctx)
					swept <- result{n, err}
				}()
				synctest.Wait()
				if got := activity.calls(); len(got) != 1 || got[0] != old.ComputeID {
					t.Fatalf("activity %v", got)
				}

				tc.replace(t, e, id)
				cur := e.endpoint(t, id)
				if cur.State != core.ComputeActive || cur.ComputeID == old.ComputeID {
					t.Fatalf("replaced: %+v", cur)
				}

				activity.openUp()
				if r := <-swept; r.err != nil || r.n != 0 {
					t.Fatalf("sweep: %d %v", r.n, r.err)
				}
				if got := e.endpoint(t, id); got.State != core.ComputeActive || got.ComputeID != cur.ComputeID {
					t.Errorf("stale sweep changed the endpoint: %+v", got)
				}
				for _, op := range e.store.Operations(res.Project.ID) {
					if op.Action == core.ActionSuspendCompute && !op.Status.IsTerminal() {
						t.Errorf("stale sweep scheduled %+v", op)
					}
				}
				if inst, err := e.rt.InspectCompute(ctx, id); err != nil || inst.ComputeID != cur.ComputeID || inst.Phase != core.ComputePhaseRunning {
					t.Errorf("runtime: %+v %v", inst, err)
				}
			})
		})
	}
}

// suspend_compute terminates the compute the runtime runs, under its own
// compute ID (compute_ctl checks the compute_id claim of the token), even
// when the endpoint row names another compute or a later generation; and a
// terminate that compute_ctl rejects still ends in a stopped compute and
// an idle endpoint.
func TestRaceSuspendTerminateMismatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		term := newGate()
		term.openUp()
		e := newComputeEnv(t, func(c *control.ComputesConfig) {
			c.Terminate = func(_ context.Context, inst core.ComputeInstance) error {
				term.pass(inst.ComputeID)
				return errors.New("compute_ctl: 401 compute_id mismatch")
			}
		})
		ctx := context.Background()
		id := e.newProject(t).Endpoint.ID
		if _, err := e.cpu.WakeCompute(ctx, id); err != nil {
			t.Fatal(err)
		}
		running := e.endpoint(t, id).ComputeID
		// The row moved on (a restart claimed a new ID, then the sweep
		// scheduled a suspend) while the runtime still runs the old one.
		e.setState(t, id, core.ComputeRestarting, "compute-next")
		e.setState(t, id, core.ComputeSuspending, "compute-next")

		if err := runOp(t, e, core.ActionSuspendCompute, id); err != nil {
			t.Fatal(err)
		}
		if got := term.calls(); len(got) != 1 || got[0] != running {
			t.Errorf("terminated %v, want [%s]", got, running)
		}
		if _, err := e.rt.InspectCompute(ctx, id); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("compute still there: %v", err)
		}
		if got := e.endpoint(t, id); got.State != core.ComputeIdle || got.ComputeID != "" {
			t.Errorf("endpoint: %+v", got)
		}
	})
}
