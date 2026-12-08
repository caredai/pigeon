package jobs

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/caredai/pigeon/libs/core"
)

// memStore is a core.Store holding only Operations, with all-or-nothing
// transactions. With a pool, each transaction also opens a pgx transaction
// that commits with it, so Enqueue can insert River jobs.
type memStore struct {
	mu   sync.Mutex
	ops  map[string]core.Operation
	pool *pgxpool.Pool
}

func newMemStore(pool *pgxpool.Pool) *memStore {
	return &memStore{ops: map[string]core.Operation{}, pool: pool}
}

func (s *memStore) InTx(ctx context.Context, fn func(core.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx := &memTx{ops: maps.Clone(s.ops)}
	if s.pool != nil {
		ptx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = ptx.Rollback(context.WithoutCancel(ctx)) }()
		tx.ptx = ptx
	}
	if err := fn(tx); err != nil {
		return err
	}
	if tx.ptx != nil {
		if err := tx.ptx.Commit(ctx); err != nil {
			return err
		}
	}
	s.ops = tx.ops
	return nil
}

func (s *memStore) ReadTx(ctx context.Context, fn func(core.Tx) error) error {
	return s.InTx(ctx, fn)
}

// add creates Operations in scheduling, IDs in argument order.
func (s *memStore) add(t *testing.T, ops ...*core.Operation) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, op := range ops {
		if op.Status == "" {
			op.Status = core.OperationScheduling
		}
		s.ops[op.ID] = *op
	}
}

func (s *memStore) get(id string) core.Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ops[id]
}

func (s *memStore) set(id string, st core.OperationStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op := s.ops[id]
	op.Status = st
	s.ops[id] = op
}

type memTx struct {
	core.Tx // unimplemented methods panic
	ops     map[string]core.Operation
	ptx     pgx.Tx
}

func (tx *memTx) PgxTx() pgx.Tx { return tx.ptx }

func (tx *memTx) CreateOperation(_ context.Context, op *core.Operation) error {
	if _, ok := tx.ops[op.ID]; ok {
		return core.ErrAlreadyExists
	}
	tx.ops[op.ID] = *op
	return nil
}

func (tx *memTx) GetOperation(_ context.Context, projectID, id string) (core.Operation, error) {
	op, ok := tx.ops[id]
	if !ok || op.ProjectID != projectID {
		return core.Operation{}, core.ErrNotFound
	}
	return op, nil
}

func (tx *memTx) UpdateOperationStatus(_ context.Context, op *core.Operation, from core.OperationStatus) (bool, error) {
	cur, ok := tx.ops[op.ID]
	if !ok || cur.Status != from {
		return false, nil
	}
	cur.Status, cur.Error, cur.UpdatedAt = op.Status, op.Error, op.UpdatedAt
	tx.ops[op.ID] = cur
	return true, nil
}

func (tx *memTx) ListStaleOperations(_ context.Context, before time.Time, limit int) ([]core.Operation, error) {
	var out []core.Operation
	for _, id := range sortedIDs(tx.ops) {
		if op := tx.ops[id]; !op.Status.IsTerminal() && op.UpdatedAt.Before(before) {
			out = append(out, op)
		}
	}
	slices.SortStableFunc(out, func(a, b core.Operation) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
	return out[:min(len(out), limit)], nil
}

func (tx *memTx) HasEarlierUnfinishedOperation(_ context.Context, op *core.Operation) (bool, error) {
	for _, o := range tx.ops {
		if o.ProjectID == op.ProjectID && o.ID < op.ID && !o.Status.IsTerminal() &&
			(o.BranchID == "" || op.BranchID == "" || o.BranchID == op.BranchID) {
			return true, nil
		}
	}
	return false, nil
}

// recorder is an OperationHandler that records its calls and returns the
// next queued result.
type recorder struct {
	mu      sync.Mutex
	calls   []core.Operation
	results []error
	hook    func(core.Operation)
}

func (h *recorder) HandleOperation(_ context.Context, op core.Operation) error {
	h.mu.Lock()
	h.calls = append(h.calls, op)
	var err error
	if len(h.results) > 0 {
		err, h.results = h.results[0], h.results[1:]
	}
	hook := h.hook
	h.mu.Unlock()
	if hook != nil {
		hook(op)
	}
	return err
}

func (h *recorder) called() []core.Operation {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

var testNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func sortedIDs(m map[string]core.Operation) []string {
	ids := slices.Collect(maps.Keys(m))
	slices.SortFunc(ids, cmp.Compare)
	return ids
}
