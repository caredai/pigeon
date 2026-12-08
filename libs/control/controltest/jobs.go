package controltest

import (
	"context"
	"fmt"
	"sync"

	"github.com/caredai/pigeon/libs/core"
)

// Jobs is a core.Jobs that enqueues into a Store transaction. The jobs show
// up in Store.Jobs once the transaction commits.
type Jobs struct {
	mu  sync.Mutex
	err error
}

var _ core.Jobs = (*Jobs)(nil)

// FailWith makes the next Enqueue calls fail with err (nil to stop).
func (j *Jobs) FailWith(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.err = err
}

// Enqueue implements core.Jobs.
func (j *Jobs) Enqueue(_ context.Context, tx core.Tx, jobs ...core.OperationJob) error {
	j.mu.Lock()
	err := j.err
	j.mu.Unlock()
	if err != nil {
		return err
	}
	t, ok := tx.(*Tx)
	if !ok {
		return fmt.Errorf("controltest: Enqueue needs a controltest transaction, got %T", tx)
	}
	if err := t.write(); err != nil {
		return err
	}
	t.jobs = append(t.jobs, jobs...)
	return nil
}
