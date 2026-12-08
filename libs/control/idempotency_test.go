package control_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

func TestIdempotencyReplay(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	idem := control.Idempotency{Principal: "platform", Key: "k1"}
	in := control.CreateProjectInput{Name: "p", HistoryRetention: time.Hour, Limits: testLimits}

	first, err := e.svc.CreateProject(ctx, idem, in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.CreateProject(ctx, idem, in)
	if err != nil {
		t.Fatal(err)
	}
	// The password is never stored, so the replay has none.
	if first.Password == "" || again.Password != "" {
		t.Errorf("passwords: first %q, replay %q", first.Password, again.Password)
	}
	if !reflect.DeepEqual(withoutPassword(first), again) {
		t.Errorf("replay differs:\n%+v\n%+v", first, again)
	}
	if n, _, _ := e.store.Counts(); n != 1 || len(e.store.Jobs()) != 2 {
		t.Errorf("replay wrote: %d projects, %d jobs", n, len(e.store.Jobs()))
	}

	// Same key, different body.
	in2 := in
	in2.Name = "other"
	if _, err := e.svc.CreateProject(ctx, idem, in2); !errors.Is(err, control.ErrIdempotencyMismatch) {
		t.Errorf("different body: %v", err)
	}
	// Same key and body for another method.
	if _, err := e.svc.DeleteProject(ctx, idem, first.Project.ID); !errors.Is(err, control.ErrIdempotencyMismatch) {
		t.Errorf("different method: %v", err)
	}
	// Keys are scoped to the principal.
	if _, err := e.svc.CreateProject(ctx, control.Idempotency{Principal: "other", Key: "k1"}, in); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := e.store.Counts(); n != 2 {
		t.Errorf("other principal: %d projects", n)
	}
	if _, err := e.svc.CreateProject(ctx, control.Idempotency{Key: string(make([]byte, 256))}, in); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("long key: %v", err)
	}
}

// A failed request stores nothing, so the client may retry with the same
// key once the conflict clears.
func TestIdempotencyAfterFailure(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res, err := e.svc.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "p", Limits: testLimits})
	if err != nil {
		t.Fatal(err)
	}
	idem := control.Idempotency{Principal: "platform", Key: "branch-1"}
	in := control.CreateBranchInput{ProjectID: res.Project.ID, Name: "dev"}
	if _, err := e.svc.CreateBranch(ctx, idem, in); !errors.Is(err, control.ErrLocked) {
		t.Fatalf("locked: %v", err)
	}
	e.store.FinishOperations()
	first, err := e.svc.CreateBranch(ctx, idem, in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.CreateBranch(ctx, idem, in)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("replay: %v", err)
	}
}

func TestIdempotencyExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newEnv(t).store
		svc := control.New(st, &nopJobs{}, control.Config{IdempotencyTTL: time.Hour, RoleSecret: controltest.RoleSecret()})
		ctx := context.Background()
		idem := control.Idempotency{Principal: "platform", Key: "k"}
		in := control.CreateProjectInput{Name: "p"}
		first, err := svc.CreateProject(ctx, idem, in)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour - time.Microsecond)
		if again, err := svc.CreateProject(ctx, idem, in); err != nil || again.Project.ID != first.Project.ID {
			t.Fatalf("before expiry: %v", err)
		}
		time.Sleep(time.Microsecond)
		later, err := svc.CreateProject(ctx, idem, in)
		if err != nil || later.Project.ID == first.Project.ID {
			t.Fatalf("after expiry: %v", err)
		}
		// The renewed record replays the new response.
		if again, err := svc.CreateProject(ctx, idem, in); err != nil || again.Project.ID != later.Project.ID {
			t.Fatalf("renewed key: %v", err)
		}
		if n, _, _ := st.Counts(); n != 2 {
			t.Errorf("%d projects", n)
		}
	})
}

// nopJobs is a core.Jobs that accepts everything, for tests that do not
// look at committed jobs.
type nopJobs struct{}

func (*nopJobs) Enqueue(context.Context, core.Tx, ...core.OperationJob) error { return nil }

func TestConcurrentIdempotentCreates(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	idem := control.Idempotency{Principal: "platform", Key: "same"}
	in := control.CreateProjectInput{Name: "p", Limits: testLimits}
	const n = 16
	results := make([]control.CreateProjectResult, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { results[i], errs[i] = e.svc.CreateProject(ctx, idem, in) })
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil || !reflect.DeepEqual(withoutPassword(results[i]), withoutPassword(results[0])) {
			t.Fatalf("request %d: %v", i, errs[i])
		}
	}
	if p, b, ep := e.store.Counts(); p != 1 || b != 1 || ep != 1 {
		t.Errorf("created %d projects, %d branches, %d endpoints", p, b, ep)
	}
}

// Branch limits hold under concurrent creates because every mutation
// locks the project first.
func TestConcurrentBranchLimit(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t, func(in *control.CreateProjectInput) { in.Limits.MaxBranches = 4 })
	const n = 12
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID})
		})
	}
	wg.Wait()
	ok, limited := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, core.ErrLimitExceeded):
			limited++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if ok != 3 || limited != n-3 {
		t.Errorf("%d created, %d limited", ok, limited)
	}
}

// Of concurrent changes to one endpoint, exactly one wins; the others get
// ErrLocked until its Operation finishes.
func TestConcurrentEndpointUpdates(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			_, errs[i] = e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{
				ProjectID: res.Project.ID, EndpointID: res.Endpoint.ID,
				Bounds: &computeplan.Bounds{Min: 1, Max: computeplan.CU(1 + i)},
			})
		})
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, control.ErrLocked):
			t.Errorf("unexpected: %v", err)
		}
	}
	if ok != 1 {
		t.Errorf("%d updates won", ok)
	}
	e.checkJobs(t, res.Project.ID)
}

// staleStore hides idempotency records from the first read-write
// transaction, as READ COMMITTED does for a concurrent request that commits
// after this one started.
type staleStore struct {
	*controltest.Store
	stale bool
}

type staleTx struct{ core.Tx }

func (staleTx) GetIdempotencyRecord(context.Context, string, string, time.Time) (core.IdempotencyRecord, error) {
	return core.IdempotencyRecord{}, core.ErrNotFound
}

func (s *staleStore) InTx(ctx context.Context, fn func(core.Tx) error) error {
	return s.Store.InTx(ctx, func(tx core.Tx) error {
		if s.stale {
			s.stale = false
			return fn(staleTx{tx})
		}
		return fn(tx)
	})
}

func TestIdempotencyLostRace(t *testing.T) {
	st := controltest.NewStore()
	ss := &staleStore{Store: st}
	svc := control.New(ss, &nopJobs{}, control.Config{RoleSecret: controltest.RoleSecret()})
	ctx := context.Background()
	idem := control.Idempotency{Principal: "platform", Key: "k"}
	in := control.CreateProjectInput{Name: "p"}
	first, err := svc.CreateProject(ctx, idem, in)
	if err != nil {
		t.Fatal(err)
	}

	// The loser's own write rolls back and it answers with the winner's
	// response.
	ss.stale = true
	again, err := svc.CreateProject(ctx, idem, in)
	if err != nil || again.Password != "" || !reflect.DeepEqual(withoutPassword(first), again) {
		t.Fatalf("lost race: %v", err)
	}
	if n, _, _ := st.Counts(); n != 1 {
		t.Errorf("%d projects", n)
	}

	// A loser with a different body still gets the mismatch.
	ss.stale = true
	in.Name = "other"
	if _, err := svc.CreateProject(ctx, idem, in); !errors.Is(err, control.ErrIdempotencyMismatch) {
		t.Errorf("lost race, different body: %v", err)
	}
}

// withoutPassword clears what an idempotent replay cannot return.
func withoutPassword(r control.CreateProjectResult) control.CreateProjectResult {
	r.Password = ""
	return r
}
