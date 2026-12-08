package jobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/caredai/pigeon/libs/core"
)

const project = "p1"

func newRunner(s core.Store, handlers map[core.OperationAction]core.OperationHandler) *runner {
	cfg := (&Config{Handlers: handlers, Now: func() time.Time { return testNow }}).withDefaults()
	return &runner{store: s, cfg: cfg}
}

func op(id, branch string, action core.OperationAction) *core.Operation {
	return &core.Operation{ID: id, ProjectID: project, BranchID: branch, Action: action, CreatedAt: testNow, UpdatedAt: testNow}
}

func jobOf(o *core.Operation) core.OperationJob {
	return core.OperationJob{OperationID: o.ID, ProjectID: o.ProjectID, Action: o.Action}
}

func isSnooze(err error) bool {
	var e *rivertype.JobSnoozeError
	return errors.As(err, &e)
}

func isCancel(err error) bool {
	var e *rivertype.JobCancelError
	return errors.As(err, &e)
}

func TestRunFinishes(t *testing.T) {
	s := newMemStore(nil)
	h := &recorder{}
	r := newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionStartCompute: h})
	a := op("01", "b1", core.ActionStartCompute)
	s.add(t, a)
	if err := r.run(context.Background(), jobOf(a), 1, 3); err != nil {
		t.Fatal(err)
	}
	if got := s.get(a.ID); got.Status != core.OperationFinished || !got.UpdatedAt.Equal(testNow) {
		t.Fatalf("operation: %+v", got)
	}
	calls := h.called()
	if len(calls) != 1 || calls[0].Status != core.OperationRunning {
		t.Fatalf("handler saw %+v", calls)
	}
	// A duplicate delivery of a finished Operation does nothing.
	if err := r.run(context.Background(), jobOf(a), 1, 3); err != nil || len(h.called()) != 1 {
		t.Fatalf("rerun: %v, %d calls", err, len(h.called()))
	}
}

func TestRunOnOperationStatus(t *testing.T) {
	s := newMemStore(nil)
	r := newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionStartCompute: &recorder{}})
	var seen []core.OperationStatus
	r.cfg.OnOperationStatus = func(_ context.Context, tx core.Tx, o core.Operation) error {
		if o.Status == core.OperationFinished && len(seen) == 1 {
			seen = append(seen, "refused")
			return errors.New("outbox down")
		}
		seen = append(seen, o.Status)
		return nil
	}
	a := op("01", "b1", core.ActionStartCompute)
	s.add(t, a)
	// The hook's error rolls the status change back and fails the attempt.
	if err := r.run(context.Background(), jobOf(a), 1, 3); err == nil {
		t.Fatal("run succeeded although the hook failed")
	}
	if got := s.get(a.ID); got.Status != core.OperationRunning {
		t.Fatalf("after a refused hook: %s", got.Status)
	}
	if err := r.run(context.Background(), jobOf(a), 2, 3); err != nil {
		t.Fatal(err)
	}
	want := []core.OperationStatus{core.OperationRunning, "refused", core.OperationFinished}
	if !slices.Equal(seen, want) || s.get(a.ID).Status != core.OperationFinished {
		t.Fatalf("hook saw %v, operation %s", seen, s.get(a.ID).Status)
	}
}

func TestRunOrdering(t *testing.T) {
	s := newMemStore(nil)
	h := &recorder{}
	r := newRunner(s, map[core.OperationAction]core.OperationHandler{
		core.ActionCreateTimeline: h, core.ActionStartCompute: h, core.ActionTenantConfig: h,
	})
	a := op("01", "b1", core.ActionCreateTimeline)
	b := op("02", "b2", core.ActionCreateTimeline)
	c := op("03", "b1", core.ActionStartCompute)
	p := op("04", "", core.ActionTenantConfig)
	d := op("05", "b2", core.ActionStartCompute)
	s.add(t, a, b, c, p, d)
	ctx := context.Background()

	run := func(o *core.Operation) error { return r.run(ctx, jobOf(o), 1, 3) }
	// c waits for a on b1; the project-level p waits for everything
	// earlier; d waits for b and for p.
	for _, o := range []*core.Operation{c, p, d} {
		if err := run(o); !isSnooze(err) {
			t.Fatalf("%s: %v, want snooze", o.ID, err)
		}
		if s.get(o.ID).Status != core.OperationScheduling {
			t.Fatalf("%s moved while waiting", o.ID)
		}
	}
	if err := run(b); err != nil {
		t.Fatal(err)
	}
	if err := run(d); !isSnooze(err) {
		t.Fatalf("d ran before p: %v", err)
	}
	if err := run(a); err != nil {
		t.Fatal(err)
	}
	for _, o := range []*core.Operation{c, p, d} {
		if err := run(o); err != nil {
			t.Fatalf("%s: %v", o.ID, err)
		}
	}
	var order []string
	for _, call := range h.called() {
		order = append(order, call.ID)
	}
	if got := strings.Join(order, ","); got != "02,01,03,04,05" {
		t.Fatalf("order %s", got)
	}
}

func TestRunWaitsForFailedPredecessorToEnd(t *testing.T) {
	s := newMemStore(nil)
	h := &recorder{results: []error{errors.New("pageserver down")}}
	r := newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionCreateTimeline: h, core.ActionStartCompute: h})
	a := op("01", "b1", core.ActionCreateTimeline)
	c := op("02", "b1", core.ActionStartCompute)
	s.add(t, a, c)
	ctx := context.Background()
	// a errors and will be retried: it is still unfinished, so c waits.
	if err := r.run(ctx, jobOf(a), 1, 2); err == nil || isCancel(err) || isSnooze(err) {
		t.Fatalf("a: %v", err)
	}
	if err := r.run(ctx, jobOf(c), 1, 2); !isSnooze(err) {
		t.Fatalf("c ran while a retries: %v", err)
	}
	h.results = []error{errors.New("still down")}
	if err := r.run(ctx, jobOf(a), 2, 2); !isCancel(err) {
		t.Fatalf("a last attempt: %v", err)
	}
	// a failed; c runs and checks for itself what it needs.
	if err := r.run(ctx, jobOf(c), 1, 2); err != nil {
		t.Fatal(err)
	}
}

func TestRunSkipsAfterFailedDependency(t *testing.T) {
	s := newMemStore(nil)
	h := &recorder{results: []error{core.FailOperation(errors.New("bad LSN"))}}
	r := newRunner(s, map[core.OperationAction]core.OperationHandler{
		core.ActionRestoreBranch: h, core.ActionRestartCompute: h, core.ActionDeleteTimeline: h,
	})
	a := op("01", "b1", core.ActionRestoreBranch)
	b := op("02", "b1", core.ActionRestartCompute)
	b.DependsOn = a.ID
	// c's dependency is on another branch, outside its ordering group.
	c := op("03", "b2", core.ActionDeleteTimeline)
	c.DependsOn = a.ID
	s.add(t, a, b, c)
	ctx := context.Background()
	if err := r.run(ctx, jobOf(c), 1, 2); !isSnooze(err) {
		t.Fatalf("c ran before its dependency ended: %v", err)
	}
	if err := r.run(ctx, jobOf(a), 1, 2); !isCancel(err) {
		t.Fatalf("a: %v", err)
	}
	for _, o := range []*core.Operation{b, c} {
		if err := r.run(ctx, jobOf(o), 1, 2); err != nil {
			t.Fatalf("%s: %v", o.ID, err)
		}
		got := s.get(o.ID)
		if got.Status != core.OperationSkipped || !strings.Contains(got.Error, "01 (restore_branch) it depends on is failed") {
			t.Fatalf("%s: %+v", o.ID, got)
		}
	}
	if n := len(h.called()); n != 1 {
		t.Fatalf("%d handler calls, want only a's", n)
	}

	// After a successful dependency the dependent runs.
	d := op("04", "b1", core.ActionRestoreBranch)
	e := op("05", "b1", core.ActionRestartCompute)
	e.DependsOn = d.ID
	s.add(t, d, e)
	for _, o := range []*core.Operation{d, e} {
		if err := r.run(ctx, jobOf(o), 1, 2); err != nil {
			t.Fatalf("%s: %v", o.ID, err)
		}
	}
	if got := s.get(e.ID); got.Status != core.OperationFinished {
		t.Fatalf("e: %+v", got)
	}
}

func TestRunRetries(t *testing.T) {
	s := newMemStore(nil)
	h := &recorder{results: []error{errors.New("boom 1"), errors.New("boom 2"), errors.New("boom 3")}}
	r := newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: h})
	a := op("01", "b1", core.ActionApplyConfig)
	s.add(t, a)
	ctx := context.Background()
	for attempt := 1; attempt <= 2; attempt++ {
		err := r.run(ctx, jobOf(a), attempt, 3)
		if err == nil || isCancel(err) || isSnooze(err) {
			t.Fatalf("attempt %d: %v, want a retryable error", attempt, err)
		}
		if got := s.get(a.ID); got.Status != core.OperationError || got.Error != fmt.Sprintf("boom %d", attempt) {
			t.Fatalf("attempt %d: %+v", attempt, got)
		}
	}
	if err := r.run(ctx, jobOf(a), 3, 3); !isCancel(err) {
		t.Fatalf("last attempt: %v", err)
	}
	if got := s.get(a.ID); got.Status != core.OperationFailed || got.Error != "boom 3" {
		t.Fatalf("after last attempt: %+v", got)
	}
	if n := len(h.called()); n != 3 {
		t.Fatalf("%d calls", n)
	}
}

func TestRunRecoversAfterError(t *testing.T) {
	s := newMemStore(nil)
	h := &recorder{results: []error{errors.New("transient")}}
	r := newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: h})
	a := op("01", "b1", core.ActionApplyConfig)
	s.add(t, a)
	if err := r.run(context.Background(), jobOf(a), 1, 3); err == nil {
		t.Fatal("want error")
	}
	if err := r.run(context.Background(), jobOf(a), 2, 3); err != nil {
		t.Fatal(err)
	}
	if got := s.get(a.ID); got.Status != core.OperationFinished || got.Error != "" {
		t.Fatalf("%+v", got)
	}
}

func TestRunOutcomes(t *testing.T) {
	tests := []struct {
		name    string
		result  error
		panics  bool
		noHdlr  bool
		want    core.OperationStatus
		wantErr func(error) bool
	}{
		{name: "skipped", result: fmt.Errorf("already there: %w", core.ErrOperationSkipped), want: core.OperationSkipped, wantErr: func(err error) bool { return err == nil }},
		{name: "permanent", result: core.FailOperation(errors.New("bad spec")), want: core.OperationFailed, wantErr: isCancel},
		{name: "panic", panics: true, want: core.OperationError, wantErr: func(err error) bool { return err != nil && !isCancel(err) }},
		{name: "no handler", noHdlr: true, want: core.OperationFailed, wantErr: isCancel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newMemStore(nil)
			var h core.OperationHandler = core.OperationHandlerFunc(func(context.Context, core.Operation) error {
				if tt.panics {
					panic("nil map")
				}
				return tt.result
			})
			handlers := map[core.OperationAction]core.OperationHandler{core.ActionRestoreBranch: h}
			if tt.noHdlr {
				handlers = map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: h}
			}
			r := newRunner(s, handlers)
			a := op("01", "b1", core.ActionRestoreBranch)
			s.add(t, a)
			err := r.run(context.Background(), jobOf(a), 1, 5)
			if !tt.wantErr(err) {
				t.Fatalf("run returned %v", err)
			}
			if got := s.get(a.ID); got.Status != tt.want {
				t.Fatalf("status %s, want %s (%s)", got.Status, tt.want, got.Error)
			}
		})
	}
}

func TestRunMissingOperation(t *testing.T) {
	r := newRunner(newMemStore(nil), map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: &recorder{}})
	err := r.run(context.Background(), core.OperationJob{OperationID: "gone", ProjectID: project, Action: core.ActionApplyConfig}, 1, 3)
	if !isCancel(err) || !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestRunCancel(t *testing.T) {
	ctx := context.Background()
	t.Run("before start", func(t *testing.T) {
		s := newMemStore(nil)
		h := &recorder{}
		r := newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: h})
		a := op("01", "b1", core.ActionApplyConfig)
		a.Status = core.OperationCancelling
		s.add(t, a)
		if err := r.run(ctx, jobOf(a), 1, 3); err != nil {
			t.Fatal(err)
		}
		if s.get(a.ID).Status != core.OperationCancelled || len(h.called()) != 0 {
			t.Fatalf("%+v, %d calls", s.get(a.ID), len(h.called()))
		}
	})
	for _, tt := range []struct {
		result error
		want   core.OperationStatus
	}{
		{nil, core.OperationFinished},
		{errors.New("interrupted"), core.OperationCancelled},
		{core.ErrOperationSkipped, core.OperationCancelled},
		{core.FailOperation(errors.New("bad")), core.OperationFailed},
	} {
		t.Run(fmt.Sprintf("during run %v", tt.result), func(t *testing.T) {
			s := newMemStore(nil)
			h := &recorder{results: []error{tt.result}}
			h.hook = func(o core.Operation) { s.set(o.ID, core.OperationCancelling) }
			r := newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: h})
			a := op("01", "b1", core.ActionApplyConfig)
			s.add(t, a)
			err := r.run(ctx, jobOf(a), 1, 3)
			if tt.want == core.OperationFailed {
				if !isCancel(err) {
					t.Fatalf("%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := s.get(a.ID).Status; got != tt.want {
				t.Fatalf("status %s, want %s", got, tt.want)
			}
		})
	}
}

func TestRunRescued(t *testing.T) {
	s := newMemStore(nil)
	h := &recorder{}
	r := newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: h})
	a := op("01", "b1", core.ActionApplyConfig)
	a.Status = core.OperationRunning
	s.add(t, a)
	if err := r.run(context.Background(), jobOf(a), 2, 3); err != nil {
		t.Fatal(err)
	}
	if s.get(a.ID).Status != core.OperationFinished || len(h.called()) != 1 {
		t.Fatal("rescued job did not finish")
	}
}

// A writer that moves the Operation between the read and the write makes
// the job look again later instead of overwriting it.
func TestRunConcurrentChange(t *testing.T) {
	s := newMemStore(nil)
	r := newRunner(&racingStore{memStore: s}, map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: &recorder{}})
	a := op("01", "b1", core.ActionApplyConfig)
	s.add(t, a)
	if err := r.run(context.Background(), jobOf(a), 1, 3); !isSnooze(err) {
		t.Fatalf("%v", err)
	}
	if s.get(a.ID).Status != core.OperationScheduling {
		t.Fatal("moved")
	}
}

type racingStore struct{ *memStore }

func (s *racingStore) InTx(ctx context.Context, fn func(core.Tx) error) error {
	return s.memStore.InTx(ctx, func(tx core.Tx) error { return fn(racingTx{tx}) })
}

type racingTx struct{ core.Tx }

func (racingTx) UpdateOperationStatus(context.Context, *core.Operation, core.OperationStatus) (bool, error) {
	return false, nil
}

func TestBackoff(t *testing.T) {
	r := newRunner(newMemStore(nil), nil)
	for attempt, base := range map[int]time.Duration{0: time.Second, 1: time.Second, 2: 2 * time.Second, 5: 16 * time.Second, 9: 256 * time.Second, 10: 5 * time.Minute, 100: 5 * time.Minute} {
		for range 20 {
			d := r.backoff(attempt)
			if d < base*8/10 || d > base*12/10 {
				t.Fatalf("attempt %d: %s not within 20%% of %s", attempt, d, base)
			}
		}
	}
}

func TestWorkerAdapter(t *testing.T) {
	s := newMemStore(nil)
	h := &recorder{}
	w := &operationWorker{r: newRunner(s, map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: h})}
	a := op("01", "b1", core.ActionApplyConfig)
	s.add(t, a)
	job := &river.Job[OperationArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: 3},
		Args:   OperationArgs{OperationID: a.ID, ProjectID: a.ProjectID, Action: a.Action},
	}
	if err := w.Work(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if s.get(a.ID).Status != core.OperationFinished {
		t.Fatal("not finished")
	}
	if d := time.Until(w.NextRetry(job)); d <= 0 || d > 2*time.Second {
		t.Fatalf("next retry in %s", d)
	}
	if w.Timeout(job) != DefaultJobTimeout {
		t.Fatal("timeout")
	}
	opts := (OperationArgs{}).InsertOpts()
	if opts.Queue != QueueOperations || !opts.UniqueOpts.ByArgs {
		t.Fatalf("insert opts %+v", opts)
	}
}

func TestClientConfig(t *testing.T) {
	h := map[core.OperationAction]core.OperationHandler{core.ActionApplyConfig: &recorder{}}
	if _, err := New(nil, nil, Config{Handlers: h}); err == nil {
		t.Fatal("handlers without a store")
	}
	c, err := New(nil, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err == nil {
		t.Fatal("insert-only client started")
	}
	job := core.OperationJob{OperationID: "x", ProjectID: project, Action: core.ActionApplyConfig}
	var plain core.Tx = racingTx{}
	for _, tx := range []core.Tx{plain, &memTx{}} {
		if err := c.Enqueue(context.Background(), tx, job); err == nil || !strings.Contains(err.Error(), "no pgx transaction") {
			t.Fatalf("%T: %v", tx, err)
		}
	}
	if err := c.Enqueue(context.Background(), plain); err != nil {
		t.Fatal("empty enqueue")
	}
	if err := c.Enqueue(context.Background(), &memTx{}, core.OperationJob{OperationID: "x"}); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatal("incomplete job")
	}
}
