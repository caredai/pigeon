package core

import "context"

// OperationJob asks the job runner to execute one Operation. The runner uses
// OperationID as the job's unique key, and runs the Operations of one branch
// in ID (creation) order: a job whose earlier Operation on the same branch
// is unfinished waits for it.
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
