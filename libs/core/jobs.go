package core

import (
	"context"
	"errors"
)

// OperationJob asks the job runner to execute one Operation. The runner uses
// OperationID as the job's unique key, and runs Operations in ID (creation)
// order within their ordering group: a job waits while an earlier
// Operation of the same branch, or an earlier project-level Operation (one
// without a branch), is unfinished. A project-level Operation waits for
// every earlier unfinished Operation of its project. Waiting ends when the
// earlier Operation reaches any terminal state, failure included: a
// handler checks the state it depends on rather than assuming its
// predecessors succeeded.
type OperationJob struct {
	OperationID string
	ProjectID   string
	Action      OperationAction
}

// Jobs is the background job port (River in libs/jobs). Enqueue inserts the
// jobs inside tx, so they exist if and only if tx commits. An
// implementation reaches its driver's transaction through an interface it
// defines and the Store's Tx implements (for pgx, a PgxTx() method).
type Jobs interface {
	Enqueue(ctx context.Context, tx Tx, jobs ...OperationJob) error
}

// OperationHandler executes the data-plane side of Operations of one
// action. The job runner registers one per OperationAction, moves the
// Operation to running before calling it and records the outcome after:
//
//   - nil: finished.
//   - an error wrapping ErrOperationSkipped: skipped (nothing to do).
//   - an error from FailOperation: failed, without retrying.
//   - any other error: error, retried with backoff until the job's
//     attempts run out, then failed.
//
// A retry, or a job rescued after a worker crash, calls the handler again
// for the same Operation, so handlers must be idempotent. They run outside
// any Store transaction and open their own when they write metadata.
type OperationHandler interface {
	HandleOperation(ctx context.Context, op Operation) error
}

// OperationHandlerFunc adapts a function to OperationHandler.
type OperationHandlerFunc func(ctx context.Context, op Operation) error

// HandleOperation calls f.
func (f OperationHandlerFunc) HandleOperation(ctx context.Context, op Operation) error {
	return f(ctx, op)
}

// ErrOperationSkipped tells the job runner that the Operation had nothing
// to do; it ends as skipped.
var ErrOperationSkipped = errors.New("operation skipped")

// permanentError marks a handler error that retrying cannot fix.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// FailOperation wraps err so that the job runner fails the Operation at
// once instead of retrying it. It returns nil for a nil err.
func FailOperation(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err}
}

// IsOperationFailure reports whether err came from FailOperation.
func IsOperationFailure(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}
