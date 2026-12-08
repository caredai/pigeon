package store_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/caredai/pigeon/libs/store"
	"github.com/caredai/pigeon/libs/store/db"
)

// newStore connects to PIGEON_TEST_DATABASE_URL (an empty database the test
// may own), applies the migrations in a fresh schema, and returns a Store.
func newStore(t *testing.T) *store.Store {
	t.Helper()
	url := os.Getenv("PIGEON_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PIGEON_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	schema := "t_" + uuid.NewString()[:8]
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(context.Background())
	})
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.ApplyMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return store.New(pool)
}

func ptr[T any](v T) *T { return &v }

func TestProjectBranchEndpointFlow(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	pid := uuid.Must(uuid.NewV7())
	tl := "0123456789abcdef0123456789abcdef"
	bid := uuid.Must(uuid.NewV7())

	err := s.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		if err := q.CreateProject(ctx, db.CreateProjectParams{
			ID: pid, Name: "demo", RegionID: "local", TenantID: "fedcba9876543210fedcba9876543210",
			PgVersion: 19, HistoryRetentionSeconds: 86400, Limits: []byte(`{}`), Defaults: []byte(`{}`), CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := q.CreateTimeline(ctx, db.CreateTimelineParams{TimelineID: tl, ProjectID: pid, CreatedAt: now}); err != nil {
			return err
		}
		if err := q.CreateBranch(ctx, db.CreateBranchParams{
			ID: bid, ProjectID: pid, Name: "main", Kind: "standard", CurrentTimelineID: tl, IsDefault: true, CreatedAt: now,
		}); err != nil {
			return err
		}
		return q.CreateEndpoint(ctx, db.CreateEndpointParams{
			ID: "ep-demo-1", ProjectID: pid, BranchID: bid, Type: "read_write",
			MinCu: 0.25, MaxCu: 2, SuspendTimeoutSeconds: 0, PgSettings: []byte(`{}`), CreatedAt: now,
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	// A second primary on the same branch is refused.
	err = s.CreateEndpoint(ctx, db.CreateEndpointParams{
		ID: "ep-demo-2", ProjectID: pid, BranchID: bid, Type: "read_write",
		MinCu: 0.25, MaxCu: 2, PgSettings: []byte(`{}`), CreatedAt: now,
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("second primary: %v", err)
	}

	// Generation compare-and-swap: the second writer with a stale
	// generation loses.
	row, err := s.TransitionEndpoint(ctx, db.TransitionEndpointParams{
		ID: "ep-demo-1", Generation: 0, State: "starting", ComputeID: ptr("c1"), LastStartedAt: &now, UpdatedAt: now,
	})
	if err != nil || row.OldComputeID != nil || row.ProjectID != pid {
		t.Fatalf("transition: %+v %v", row, err)
	}
	_, err = s.TransitionEndpoint(ctx, db.TransitionEndpointParams{
		ID: "ep-demo-1", Generation: 0, State: "idle", UpdatedAt: now,
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("stale transition: %v", err)
	}
	ep, err := s.GetEndpointByComputeID(ctx, ptr("c1"))
	if err != nil || ep.Generation != 1 || ep.State != "starting" {
		t.Fatalf("endpoint %+v %v", ep, err)
	}
	if c, err := s.CountActiveComputes(ctx, pid); err != nil || c != 0 {
		t.Fatalf("default-branch computes must not count: %d %v", c, err)
	}

	// Restore swap is a compare-and-swap on the current timeline.
	tl2 := "1123456789abcdef0123456789abcdef"
	if err := s.CreateTimeline(ctx, db.CreateTimelineParams{
		TimelineID: tl2, ProjectID: pid, AncestorTimelineID: &tl, AncestorLsn: ptr(int64(0x1000000)), CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int64{1, 0} {
		n, err := s.SwapBranchTimeline(ctx, db.SwapBranchTimelineParams{
			ID: bid, OldTimelineID: tl, NewTimelineID: tl2, UpdatedAt: now,
		})
		if err != nil || n != want {
			t.Fatalf("swap %d: %d %v", i, n, err)
		}
	}
}

func TestOperationsAndIdempotency(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	pid := uuid.Must(uuid.NewV7())
	if err := s.CreateProject(ctx, db.CreateProjectParams{
		ID: pid, Name: "ops", RegionID: "local", TenantID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		PgVersion: 19, Limits: []byte(`{}`), Defaults: []byte(`{}`), CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	var ids []uuid.UUID
	for range 3 {
		id := uuid.Must(uuid.NewV7())
		ids = append(ids, id)
		if err := s.CreateOperation(ctx, db.CreateOperationParams{ID: id, ProjectID: pid, Action: "create_timeline", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.UpdateOperationStatus(ctx, db.UpdateOperationStatusParams{ID: ids[0], FromStatus: "scheduling", Status: "running", UpdatedAt: now})
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, _ := s.UpdateOperationStatus(ctx, db.UpdateOperationStatusParams{ID: ids[0], FromStatus: "scheduling", Status: "running", UpdatedAt: now}); n != 0 {
		t.Fatal("status CAS ignored")
	}
	op, err := s.GetOperation(ctx, db.GetOperationParams{ProjectID: pid, ID: ids[0]})
	if err != nil || op.Attempt != 1 {
		t.Fatalf("%+v %v", op, err)
	}
	page, err := s.ListOperations(ctx, db.ListOperationsParams{ProjectID: pid, BeforeID: uuid.Max, PageSize: 2})
	if err != nil || len(page) != 2 || page[0].ID != ids[2] {
		t.Fatalf("page: %v %v", page, err)
	}

	key := db.PutIdempotencyKeyParams{
		Principal: "upstream", Key: "k1", RequestHash: []byte{1}, Response: []byte{2},
		CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
	}
	for i, want := range []int64{1, 0} {
		if n, err := s.PutIdempotencyKey(ctx, key); err != nil || n != want {
			t.Fatalf("put %d: %d %v", i, n, err)
		}
	}
	if _, err := s.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{Principal: "upstream", Key: "k1", Now: now.Add(25 * time.Hour)}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expired key: %v", err)
	}
}
