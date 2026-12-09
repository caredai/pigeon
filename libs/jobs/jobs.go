// Package jobs runs Pigeon's background jobs on River (architecture §1.3
// rule 6, §4.3). It implements core.Jobs: Operations are enqueued in the
// transaction that creates them and executed by the OperationHandler
// registered for their action. The package holds no business logic; it
// only orders Operations, moves their status and retries them.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"

	"github.com/caredai/pigeon/libs/core"
)

// QueueOperations is the River queue that executes Operations.
const QueueOperations = "operations"

// Defaults for the zero fields of Config.
const (
	// DefaultSchema keeps River's tables apart from the Atlas-managed
	// schema, so Atlas never sees them as drift.
	DefaultSchema      = "river"
	DefaultMaxWorkers  = 10
	DefaultMaxAttempts = 10
	DefaultSnoozeDelay = 2 * time.Second
	DefaultRetryBase   = time.Second
	DefaultRetryMax    = 5 * time.Minute
	DefaultJobTimeout  = 10 * time.Minute
)

// stopCancelTimeout bounds how long Stop waits for cancelled jobs to return.
const stopCancelTimeout = 10 * time.Second

// Config configures a Client.
type Config struct {
	// Schema holds River's tables (default DefaultSchema). It must match
	// the schema Migrate used.
	Schema string
	// Handlers execute Operations, one per action. A Client without
	// handlers only inserts jobs (the api role); Start fails on it. In a
	// working Client, an Operation whose action has no handler fails.
	Handlers map[core.OperationAction]core.OperationHandler
	// Periodic tasks run on this Client's workers. River's leader enqueues
	// them, so every worker process should register the same tasks.
	Periodic []PeriodicTask
	// MaxWorkers caps the Operations executed at once by this process.
	MaxWorkers int
	// MaxAttempts is how often an Operation is tried before it fails.
	// Waiting for an earlier Operation does not use up attempts.
	MaxAttempts int
	// SnoozeDelay is how long a job waits before it checks again whether
	// the earlier Operations of its group have finished.
	SnoozeDelay time.Duration
	// RetryBase and RetryMax bound the exponential backoff between
	// attempts: RetryBase × 2^(attempt-1), at most RetryMax, ±20 % jitter.
	RetryBase time.Duration
	RetryMax  time.Duration
	// JobTimeout bounds one attempt, and one periodic run; a negative
	// value disables it.
	JobTimeout time.Duration
	// ActionTimeouts overrides JobTimeout for the Operations of some
	// actions, such as masking a large branch.
	ActionTimeouts map[core.OperationAction]time.Duration
	// Plugins are River hooks and middleware installed on the client, for
	// example the OpenTelemetry instrumentation apps/server adds. River
	// runs them around every insert and every job.
	Plugins []rivertype.Plugin
	Logger  *slog.Logger
	// OnOperationStatus, if set, is called inside the transaction that
	// moves an Operation to a new status, with the Operation as written.
	// An error rolls the status change back. apps/server uses it to queue
	// the operation.status webhook in the same transaction.
	OnOperationStatus func(ctx context.Context, tx core.Tx, op core.Operation) error
	// Now returns the time written to Operations; tests override it.
	Now func() time.Time
}

func (c *Config) withDefaults() Config {
	out := *c
	if out.Schema == "" {
		out.Schema = DefaultSchema
	}
	if out.MaxWorkers <= 0 {
		out.MaxWorkers = DefaultMaxWorkers
	}
	if out.MaxAttempts <= 0 {
		out.MaxAttempts = DefaultMaxAttempts
	}
	if out.SnoozeDelay <= 0 {
		out.SnoozeDelay = DefaultSnoozeDelay
	}
	if out.RetryBase <= 0 {
		out.RetryBase = DefaultRetryBase
	}
	if out.RetryMax <= 0 {
		out.RetryMax = DefaultRetryMax
	}
	if out.JobTimeout == 0 {
		out.JobTimeout = DefaultJobTimeout
	}
	if out.Logger == nil {
		out.Logger = slog.Default()
	}
	if out.Now == nil {
		out.Now = func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }
	}
	return out
}

// PgxTx is implemented by Store transactions that run on pgx (libs/store's
// Tx). Enqueue inserts jobs through it, so jobs and business writes commit
// together.
type PgxTx interface {
	PgxTx() pgx.Tx
}

// Client is the River client: it enqueues Operation jobs and, when it has
// handlers, executes them; when it has periodic tasks, it runs them.
type Client struct {
	river *river.Client[pgx.Tx]
	store core.Store
	cfg   Config
}

var _ core.Jobs = (*Client)(nil)

// New creates a Client on pool. store is where workers read and update
// Operations; it may be nil for a Client without handlers.
func New(pool *pgxpool.Pool, store core.Store, cfg Config) (*Client, error) {
	cfg = cfg.withDefaults()
	rc := &river.Config{
		Schema:      cfg.Schema,
		Logger:      cfg.Logger,
		MaxAttempts: cfg.MaxAttempts,
		JobTimeout:  cfg.JobTimeout,
		Plugins:     cfg.Plugins,
	}
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	if len(cfg.Handlers) > 0 {
		if store == nil {
			return nil, errors.New("jobs: handlers need a store")
		}
		r := &runner{store: store, cfg: cfg}
		if err := river.AddWorkerSafely(workers, &operationWorker{r: r}); err != nil {
			return nil, fmt.Errorf("jobs: %w", err)
		}
		queues[QueueOperations] = river.QueueConfig{MaxWorkers: cfg.MaxWorkers}
	}
	if len(cfg.Periodic) > 0 {
		w, periodic, err := periodicJobs(cfg.Periodic, cfg.JobTimeout)
		if err != nil {
			return nil, err
		}
		if err := river.AddWorkerSafely(workers, w); err != nil {
			return nil, fmt.Errorf("jobs: %w", err)
		}
		queues[QueuePeriodic] = river.QueueConfig{MaxWorkers: len(cfg.Periodic)}
		rc.PeriodicJobs = periodic
	}
	if len(queues) > 0 {
		rc.Workers = workers
		rc.Queues = queues
	}
	c, err := river.NewClient(riverpgxv5.New(pool), rc)
	if err != nil {
		return nil, fmt.Errorf("jobs: %w", err)
	}
	return &Client{river: c, store: store, cfg: cfg}, nil
}

// Enqueue implements core.Jobs. tx must implement PgxTx. A job whose
// Operation already has one is skipped (OperationID is the unique key).
func (c *Client) Enqueue(ctx context.Context, tx core.Tx, jobs ...core.OperationJob) error {
	if len(jobs) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(jobs))
	for i, j := range jobs {
		if j.OperationID == "" || j.ProjectID == "" || j.Action == "" {
			return fmt.Errorf("jobs: incomplete operation job %+v", j)
		}
		params[i] = river.InsertManyParams{Args: OperationArgs{
			OperationID: j.OperationID, ProjectID: j.ProjectID, Action: j.Action,
		}}
	}
	ptx, err := pgxTxOf(tx)
	if err != nil {
		return err
	}
	if _, err := c.river.InsertManyTx(ctx, ptx, params); err != nil {
		return fmt.Errorf("jobs: enqueue: %w", err)
	}
	return nil
}

// pgxTxOf returns the pgx transaction under a Store transaction.
func pgxTxOf(tx core.Tx) (pgx.Tx, error) {
	var ptx pgx.Tx
	if p, ok := tx.(PgxTx); ok {
		ptx = p.PgxTx()
	}
	if ptx == nil {
		return nil, fmt.Errorf("jobs: transaction %T has no pgx transaction", tx)
	}
	return ptx, nil
}

// Start begins executing jobs. It returns at once; Stop ends the work.
func (c *Client) Start(ctx context.Context) error {
	if len(c.cfg.Handlers) == 0 && len(c.cfg.Periodic) == 0 {
		return errors.New("jobs: a client without handlers or periodic tasks cannot start")
	}
	return c.river.Start(ctx)
}

// Stop waits for running jobs to finish, or until ctx is done, at which
// point it cancels them; their Operations stay running and are retried.
func (c *Client) Stop(ctx context.Context) error {
	err := c.river.Stop(ctx)
	if err != nil && ctx.Err() != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopCancelTimeout)
		defer cancel()
		return c.river.StopAndCancel(cctx)
	}
	return err
}

// Migrate creates schema (empty: DefaultSchema) if needed and creates or
// upgrades River's tables in it. River owns these tables, so they stay out
// of libs/store's Atlas schema; `pigeon migrate` runs this after the Atlas
// migrations.
func Migrate(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	if schema == "" {
		schema = DefaultSchema
	}
	if _, err := pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{schema}.Sanitize()); err != nil {
		return fmt.Errorf("jobs: migrate: %w", err)
	}
	m, err := rivermigrate.New(riverpgxv5.New(pool), &rivermigrate.Config{Schema: schema})
	if err != nil {
		return fmt.Errorf("jobs: migrate: %w", err)
	}
	if _, err := m.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("jobs: migrate: %w", err)
	}
	return nil
}
