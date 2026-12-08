package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/core"
)

// DefaultStuckAfter is how long an unfinished Operation may stay unchanged
// before FailStuckOperations looks at its job.
const DefaultStuckAfter = 30 * time.Minute

// stuckBatch caps the Operations one FailStuckOperations run reads.
const stuckBatch = 1000

// FailStuckOperations marks failed every unfinished Operation (scheduling,
// running, error or cancelling) unchanged for stuckAfter (DefaultStuckAfter
// if not positive) whose River job will never run again: River has no job
// for it (River's cleaner removed it, or it was deleted by hand), or the job
// is completed, cancelled or discarded. Such an Operation would otherwise
// hold its locks (the conflict matrix) forever. An Operation whose job is
// still available, scheduled, retryable, pending or running is left alone,
// however old: a long handler or a job waiting for an earlier Operation is
// not stuck. The check and the update share one transaction, and the update
// is a compare-and-set on the status, so a job that settles the Operation
// meanwhile wins. It returns how many Operations it failed. The worker runs
// it as a periodic task.
func (c *Client) FailStuckOperations(ctx context.Context, stuckAfter time.Duration) (int, error) {
	if c.store == nil {
		return 0, errors.New("jobs: failing stuck operations needs a store")
	}
	if stuckAfter <= 0 {
		stuckAfter = DefaultStuckAfter
	}
	cutoff := c.cfg.Now().Add(-stuckAfter)
	var ops []core.Operation
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		ops, err = tx.ListStaleOperations(ctx, cutoff, stuckBatch)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("jobs: list stale operations: %w", err)
	}
	n := 0
	var errs []error
	for _, op := range ops {
		failed, err := c.failIfStuck(ctx, op, cutoff)
		if err != nil {
			errs = append(errs, fmt.Errorf("jobs: operation %s: %w", op.ID, err))
			continue
		}
		if failed {
			n++
		}
	}
	return n, errors.Join(errs...)
}

func (c *Client) failIfStuck(ctx context.Context, op core.Operation, cutoff time.Time) (bool, error) {
	failed := false
	err := c.store.InTx(ctx, func(tx core.Tx) error {
		cur, err := tx.GetOperation(ctx, op.ProjectID, op.ID)
		if err != nil {
			return err
		}
		if cur.Status.IsTerminal() || !cur.UpdatedAt.Before(cutoff) {
			return nil
		}
		ptx, err := pgxTxOf(tx)
		if err != nil {
			return err
		}
		state, err := c.jobState(ctx, ptx, cur.ID)
		if err != nil {
			return err
		}
		job := "has no job"
		switch state {
		case "":
		case "completed", "cancelled", "discarded":
			job = "its job is " + state
		default:
			return nil // the job will still run
		}
		from := cur.Status
		if err := cur.Transition(core.OperationFailed, c.cfg.Now()); err != nil {
			return err
		}
		cur.Error = fmt.Sprintf("operation stuck in %s since %s and %s", from, op.UpdatedAt.Format(time.RFC3339), job)
		ok, err := tx.UpdateOperationStatus(ctx, &cur, from)
		if err != nil {
			return err
		}
		if ok && c.cfg.OnOperationStatus != nil {
			if err := c.cfg.OnOperationStatus(ctx, tx, cur); err != nil {
				return err
			}
		}
		if ok {
			failed = true
			c.cfg.Logger.Warn("failed a stuck operation", "operation_id", cur.ID, "project_id", cur.ProjectID,
				"action", string(cur.Action), "status", string(from), "job", job)
		}
		return nil
	})
	if errors.Is(err, core.ErrNotFound) {
		return false, nil // the project is gone
	}
	return failed, err
}

// jobState returns the state of the newest River job of an Operation, or ""
// if there is none. The containment match uses River's GIN index on args.
func (c *Client) jobState(ctx context.Context, tx pgx.Tx, operationID string) (string, error) {
	q := "SELECT state::text FROM " + pgx.Identifier{c.cfg.Schema, "river_job"}.Sanitize() +
		" WHERE kind = $1 AND args @> jsonb_build_object('operation_id', $2::text) ORDER BY id DESC LIMIT 1"
	var state string
	err := tx.QueryRow(ctx, q, OperationArgs{}.Kind(), operationID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read job state: %w", err)
	}
	return state, nil
}
