package jobs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime/debug"
	"time"

	"github.com/riverqueue/river"

	"github.com/caredai/pigeon/libs/core"
)

// OperationArgs is the River job that executes one Operation. OperationID
// is the unique key.
type OperationArgs struct {
	OperationID string               `json:"operation_id" river:"unique"`
	ProjectID   string               `json:"project_id"`
	Action      core.OperationAction `json:"action"`
}

// Kind implements river.JobArgs.
func (OperationArgs) Kind() string { return "operation" }

// InsertOpts implements river.JobArgsWithInsertOpts.
func (OperationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueOperations, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// operationWorker adapts runner to River.
type operationWorker struct {
	river.WorkerDefaults[OperationArgs]
	r *runner
}

func (w *operationWorker) Work(ctx context.Context, job *river.Job[OperationArgs]) error {
	j := core.OperationJob{OperationID: job.Args.OperationID, ProjectID: job.Args.ProjectID, Action: job.Args.Action}
	return w.r.run(ctx, j, job.Attempt, job.MaxAttempts)
}

func (w *operationWorker) NextRetry(job *river.Job[OperationArgs]) time.Time {
	return time.Now().Add(w.r.backoff(job.Attempt))
}

func (w *operationWorker) Timeout(job *river.Job[OperationArgs]) time.Duration {
	if d, ok := w.r.cfg.ActionTimeouts[job.Args.Action]; ok && d != 0 {
		return d
	}
	return w.r.cfg.JobTimeout
}

// settleTimeout bounds the transaction that records an attempt's outcome,
// which runs even when the attempt's context was cancelled.
const settleTimeout = 30 * time.Second

// runner executes Operation jobs against a core.Store. It returns River's
// control errors: nil completes the job, JobSnooze makes it wait without
// using an attempt, JobCancel ends it, and any other error retries it.
type runner struct {
	store core.Store
	cfg   Config
}

// backoff is the delay before the attempt after attempt.
func (r *runner) backoff(attempt int) time.Duration {
	d := r.cfg.RetryMax
	if attempt < 1 {
		attempt = 1
	}
	if attempt <= 30 {
		if e := r.cfg.RetryBase << (attempt - 1); e > 0 && e < d {
			d = e
		}
	}
	// ±20 % jitter spreads retries of Operations that failed together.
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

// errChanged means another writer moved the Operation between our read and
// our compare-and-set; the job looks again after a snooze.
var errChanged = errors.New("operation changed concurrently")

func (r *runner) run(ctx context.Context, j core.OperationJob, attempt, maxAttempts int) error {
	log := r.cfg.Logger.With("operation_id", j.OperationID, "project_id", j.ProjectID, "action", string(j.Action), "attempt", attempt)
	op, proceed, err := r.begin(ctx, j)
	switch {
	case errors.Is(err, core.ErrNotFound):
		// The project, and its Operations with it, is gone.
		return river.JobCancel(err)
	case errors.Is(err, errChanged):
		return river.JobSnooze(r.cfg.SnoozeDelay)
	case err != nil:
		return err
	case !proceed && !op.Status.IsTerminal():
		log.DebugContext(ctx, "operation waits for an earlier one")
		return river.JobSnooze(r.cfg.SnoozeDelay)
	case !proceed:
		return nil
	}

	herr := r.handle(ctx, op)
	to := core.OperationFinished
	switch {
	case herr == nil:
	case errors.Is(herr, core.ErrOperationSkipped):
		to = core.OperationSkipped
	case core.IsOperationFailure(herr) || attempt >= maxAttempts:
		to = core.OperationFailed
	default:
		to = core.OperationError
	}
	msg := ""
	if to == core.OperationFailed || to == core.OperationError {
		msg = herr.Error()
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	final, err := r.settle(sctx, op, to, msg)
	if err != nil {
		// The Operation stays running; the retry runs the handler again.
		return fmt.Errorf("jobs: record outcome %s of operation %s: %w", to, op.ID, err)
	}
	switch final {
	case core.OperationError:
		log.WarnContext(ctx, "operation attempt failed; retrying", "error", herr)
		return herr
	case core.OperationFailed:
		log.WarnContext(ctx, "operation failed", "error", herr)
		return river.JobCancel(herr)
	}
	log.InfoContext(ctx, "operation done", "status", string(final))
	return nil
}

// begin loads the Operation and moves it to running. proceed is false when
// the job has nothing to do (the Operation is terminal, or begin skipped it
// because the Operation it depends on failed or was cancelled) or must wait
// (an earlier Operation of its group, or the one it depends on, is
// unfinished).
func (r *runner) begin(ctx context.Context, j core.OperationJob) (op core.Operation, proceed bool, err error) {
	err = r.store.InTx(ctx, func(tx core.Tx) error {
		var err error
		if op, err = tx.GetOperation(ctx, j.ProjectID, j.OperationID); err != nil {
			return err
		}
		if op.Status.IsTerminal() {
			return nil
		}
		if op.Status == core.OperationCancelling {
			// Cancelled before it started: nothing runs, so nothing to undo.
			return r.move(ctx, tx, &op, core.OperationCancelled, "")
		}
		wait, err := tx.HasEarlierUnfinishedOperation(ctx, &op)
		if err != nil || wait {
			return err
		}
		if op.DependsOn != "" {
			dep, err := tx.GetOperation(ctx, op.ProjectID, op.DependsOn)
			if err != nil {
				return err
			}
			switch dep.Status {
			case core.OperationFailed, core.OperationCancelled:
				return r.move(ctx, tx, &op, core.OperationSkipped,
					fmt.Sprintf("operation %s (%s) it depends on is %s", dep.ID, dep.Action, dep.Status))
			}
			if !dep.Status.IsTerminal() {
				return nil
			}
		}
		proceed = true
		if op.Status == core.OperationRunning {
			// A rescued job: the previous attempt died mid-run.
			return nil
		}
		return r.move(ctx, tx, &op, core.OperationRunning, "")
	})
	return op, proceed, err
}

// move transitions op inside tx, failing with errChanged if the stored
// status is no longer op's.
func (r *runner) move(ctx context.Context, tx core.Tx, op *core.Operation, to core.OperationStatus, msg string) error {
	from := op.Status
	next := *op
	if err := next.Transition(to, r.cfg.Now()); err != nil {
		return err
	}
	next.Error = msg
	ok, err := tx.UpdateOperationStatus(ctx, &next, from)
	if err != nil {
		return err
	}
	if !ok {
		return errChanged
	}
	if h := r.cfg.OnOperationStatus; h != nil {
		if err := h(ctx, tx, next); err != nil {
			return err
		}
	}
	*op = next
	return nil
}

// handle calls the action's handler, turning a panic into an error.
func (r *runner) handle(ctx context.Context, op core.Operation) (err error) {
	h, ok := r.cfg.Handlers[op.Action]
	if !ok {
		return core.FailOperation(fmt.Errorf("no handler for action %s", op.Action))
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("handler panic: %v\n%s", p, debug.Stack())
		}
	}()
	return h.HandleOperation(ctx, op)
}

// cancelledOutcome maps a run's outcome when a cancel request moved the
// Operation to cancelling while the handler ran.
var cancelledOutcome = map[core.OperationStatus]core.OperationStatus{
	core.OperationFinished: core.OperationFinished,
	core.OperationSkipped:  core.OperationCancelled,
	core.OperationFailed:   core.OperationFailed,
	core.OperationError:    core.OperationCancelled,
}

// settle records the outcome of a run and returns the status the Operation
// ended in. If it is no longer running, a cancel request (cancelling) or
// another writer got there first; settle respects their status.
func (r *runner) settle(ctx context.Context, op core.Operation, to core.OperationStatus, msg string) (core.OperationStatus, error) {
	var final core.OperationStatus
	err := r.store.InTx(ctx, func(tx core.Tx) error {
		cur, err := tx.GetOperation(ctx, op.ProjectID, op.ID)
		if err != nil {
			return err
		}
		target := to
		switch cur.Status {
		case core.OperationRunning:
		case core.OperationCancelling:
			target = cancelledOutcome[to]
		default:
			final = cur.Status
			return nil
		}
		if err := r.move(ctx, tx, &cur, target, msg); err != nil {
			return err
		}
		final = cur.Status
		return nil
	})
	return final, err
}
