package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/caredai/pigeon/libs/core"
)

// newPool connects to PIGEON_TEST_DATABASE_URL and migrates River into a
// fresh schema, dropped when the test ends. It returns the pool and the
// schema.
func newPool(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	url := os.Getenv("PIGEON_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PIGEON_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	// River caps schema names at 46 characters.
	schema := fmt.Sprintf("t_jobs_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		pool.Close()
	})
	if err := Migrate(ctx, pool, schema); err != nil {
		t.Fatal(err)
	}
	// Migrating twice is a no-op.
	if err := Migrate(ctx, pool, schema); err != nil {
		t.Fatal(err)
	}
	return pool, schema
}

func countJobs(t *testing.T, pool *pgxpool.Pool, schema, state string) int {
	t.Helper()
	q := "SELECT count(*) FROM " + pgx.Identifier{schema, "river_job"}.Sanitize()
	args := []any{}
	if state != "" {
		q += " WHERE state = $1"
		args = append(args, state)
	}
	var n int
	if err := pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// enqueue creates ops and their jobs in one transaction.
func enqueue(ctx context.Context, s *memStore, c *Client, ops ...*core.Operation) error {
	return s.InTx(ctx, func(tx core.Tx) error {
		jobs := make([]core.OperationJob, len(ops))
		for i, o := range ops {
			if o.Status == "" {
				o.Status = core.OperationScheduling
			}
			if err := tx.CreateOperation(ctx, o); err != nil {
				return err
			}
			jobs[i] = jobOf(o)
		}
		return c.Enqueue(ctx, tx, jobs...)
	})
}

func TestIntegrationEnqueueIsTransactional(t *testing.T) {
	pool, schema := newPool(t)
	ctx := context.Background()
	s := newMemStore(pool)
	c, err := New(pool, nil, Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	a, b := op("01", "b1", core.ActionStartCompute), op("02", "b1", core.ActionSuspendCompute)
	if err := enqueue(ctx, s, c, a, b); err != nil {
		t.Fatal(err)
	}
	if n := countJobs(t, pool, schema, "available"); n != 2 {
		t.Fatalf("%d jobs", n)
	}
	// A rolled-back transaction leaves no job behind.
	err = s.InTx(ctx, func(tx core.Tx) error {
		if err := c.Enqueue(ctx, tx, jobOf(op("03", "b1", core.ActionApplyConfig))); err != nil {
			return err
		}
		return errors.New("rollback")
	})
	if err == nil || err.Error() != "rollback" {
		t.Fatal(err)
	}
	// The Operation ID is the unique key: enqueueing again is a no-op.
	err = s.InTx(ctx, func(tx core.Tx) error { return c.Enqueue(ctx, tx, jobOf(a), jobOf(b)) })
	if err != nil {
		t.Fatal(err)
	}
	if n := countJobs(t, pool, schema, ""); n != 2 {
		t.Fatalf("%d jobs after rollback and duplicate", n)
	}
}

// ordered is a handler that records the order in which Operations start
// and end, and fails the first attempt of the Operations in flaky.
type ordered struct {
	mu     sync.Mutex
	events []string
	flaky  map[string]bool
	done   chan string
}

func (h *ordered) HandleOperation(ctx context.Context, op core.Operation) error {
	h.mu.Lock()
	h.events = append(h.events, "start "+op.ID)
	fail := h.flaky[op.ID]
	delete(h.flaky, op.ID)
	h.mu.Unlock()
	select {
	case <-time.After(100 * time.Millisecond):
	case <-ctx.Done():
		return ctx.Err()
	}
	h.mu.Lock()
	h.events = append(h.events, "end "+op.ID)
	h.mu.Unlock()
	if fail {
		return errors.New("transient")
	}
	h.done <- op.ID
	return nil
}

func TestIntegrationRunsInOrderWithRetries(t *testing.T) {
	pool, schema := newPool(t)
	ctx := context.Background()
	s := newMemStore(pool)
	h := &ordered{flaky: map[string]bool{"01": true}, done: make(chan string, 10)}
	handlers := map[core.OperationAction]core.OperationHandler{
		core.ActionCreateTimeline: h, core.ActionStartCompute: h, core.ActionTenantConfig: h,
	}
	c, err := New(pool, s, Config{
		Schema: schema, Handlers: handlers, MaxWorkers: 4,
		SnoozeDelay: 50 * time.Millisecond, RetryBase: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Stop(sctx); err != nil {
			t.Error(err)
		}
	})

	// 01 and 02 share branch b1; 03 is on b2 and may run alongside them;
	// the project-level 04 waits for all three.
	a := op("01", "b1", core.ActionCreateTimeline)
	b := op("02", "b1", core.ActionStartCompute)
	other := op("03", "b2", core.ActionCreateTimeline)
	proj := op("04", "", core.ActionTenantConfig)
	if err := enqueue(ctx, s, c, a, b, other, proj); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(30 * time.Second)
	for range 4 {
		select {
		case <-h.done:
		case <-deadline:
			t.Fatalf("timed out; events %v, ops %+v", h.events, s.ops)
		}
	}

	h.mu.Lock()
	events := h.events
	h.mu.Unlock()
	pos := map[string]int{}
	for i, e := range events {
		pos[e] = i // the last occurrence: after the retry for 01
	}
	before := func(x, y string) {
		t.Helper()
		if pos[x] >= pos[y] {
			t.Errorf("%q not before %q in %v", x, y, events)
		}
	}
	before("end 01", "start 02")
	before("end 02", "start 04")
	before("end 03", "start 04")
	if n := strings.Count(strings.Join(events, ","), "start 01"); n != 2 {
		t.Errorf("01 started %d times, want 2 (one retry): %v", n, events)
	}
	waitFor(t, func() bool { return countJobs(t, pool, schema, "completed") == 4 })
	for _, id := range sortedIDs(s.ops) {
		if st := s.get(id).Status; st != core.OperationFinished {
			t.Errorf("%s: %s", id, st)
		}
	}
}

func TestIntegrationFailsAfterMaxAttempts(t *testing.T) {
	pool, schema := newPool(t)
	ctx := context.Background()
	s := newMemStore(pool)
	var mu sync.Mutex
	calls := 0
	h := core.OperationHandlerFunc(func(context.Context, core.Operation) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return errors.New("pageserver unreachable")
	})
	c, err := New(pool, s, Config{
		Schema: schema, Handlers: map[core.OperationAction]core.OperationHandler{core.ActionDeleteTimeline: h},
		MaxAttempts: 3, RetryBase: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Stop(context.Background()) })
	a := op("01", "b1", core.ActionDeleteTimeline)
	if err := enqueue(ctx, s, c, a); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return s.get(a.ID).Status == core.OperationFailed })
	if got := s.get(a.ID); got.Error != "pageserver unreachable" {
		t.Fatalf("%+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 3 {
		t.Fatalf("%d calls", calls)
	}
	waitFor(t, func() bool { return countJobs(t, pool, schema, "cancelled") == 1 })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in 30s")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
