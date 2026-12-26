package tenant

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/core"
)

// RetryConfig configures the retries of failed exports and the buffer
// that keeps failed batches for later sends. Zero fields take the
// defaults.
//
// The buffer is in the worker's memory, per signal and replica, not in
// the metadata store (architecture §4.6): tenant data, Postgres log lines
// included, stay out of the control plane's database, whose write load
// does not grow with tenants' log volume; the data are disposable
// (metrics are cumulative, so the next scrape restores counters and
// histograms, and the compute's rsyslogd keeps its own queue); and a log
// batch can only be sent by the replica whose syslog receiver took it in.
type RetryConfig struct {
	// Attempts bounds the requests for one batch within one send, the
	// first included (default 3).
	Attempts int
	// InitialBackoff is the first wait after a retryable failure (default
	// 500 ms). Waits double, with jitter, up to MaxBackoff within a send
	// and up to MaxHold between sends.
	InitialBackoff time.Duration
	// MaxBackoff caps the wait between attempts within a send (default
	// 5 s).
	MaxBackoff time.Duration
	// MaxHold caps how long a project's buffer waits after a failed send
	// before the next one (default 5 m). A longer Retry-After is honoured,
	// up to MaxAge.
	MaxHold time.Duration
	// Budget bounds one project's send, requests and waits included
	// (default 20 s), so a slow receiver holds an export slot for a
	// bounded time and only once per hold.
	Budget time.Duration
	// MaxBatches and MaxBytes cap one project's buffer (defaults 32 and
	// 16 MiB); MaxAge drops batches older than it (default 15 m). The
	// oldest batches go first; the newest one is always kept.
	MaxBatches int
	MaxBytes   int64
	MaxAge     time.Duration
	// MaxTotalBytes caps the buffer of all projects for the signal on
	// this replica (default 256 MiB).
	MaxTotalBytes int64
}

func (c *RetryConfig) defaults() {
	if c.Attempts <= 0 {
		c.Attempts = 3
	}
	if c.InitialBackoff <= 0 {
		c.InitialBackoff = 500 * time.Millisecond
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = 5 * time.Second
	}
	if c.MaxHold <= 0 {
		c.MaxHold = 5 * time.Minute
	}
	if c.Budget <= 0 {
		c.Budget = 20 * time.Second
	}
	if c.MaxBatches <= 0 {
		c.MaxBatches = 32
	}
	if c.MaxBytes <= 0 {
		c.MaxBytes = 16 << 20
	}
	if c.MaxAge <= 0 {
		c.MaxAge = 15 * time.Minute
	}
	if c.MaxTotalBytes <= 0 {
		c.MaxTotalBytes = 256 << 20
	}
}

// dest is a project's receiver.
type dest struct {
	endpoint      string
	protocol      core.TelemetryProtocol
	headers       map[string]string
	resourceAttrs map[string]string
}

// outbox sends one signal's batches per project, retries the ones that
// fail and keeps them, bounded, for later sends. Projects are independent:
// each has its own queue and backoff, and a send never waits on another
// project's.
type outbox struct {
	cfg    RetryConfig
	signal string
	path   string
	exp    *Exporter
	m      *instruments
	log    *slog.Logger
	now    func() time.Time
	sleep  func(context.Context, time.Duration) error

	mu     sync.Mutex
	queues map[string]*queue // by project ID
	total  int64             // bytes in all queues
}

type queue struct {
	batches   []*batch
	bytes     int64
	sending   *batch // the batch a send is posting, never dropped under it
	busy      bool   // a send runs
	failures  int    // sends that ended in a retryable failure in a row
	notBefore time.Time
}

type batch struct {
	body    []byte
	created time.Time
	// once marks a batch admitted over the replica's cap: it gets one
	// send and is not kept if that fails.
	once bool
}

func newOutbox(cfg RetryConfig, signal, path string, exp *Exporter, m *instruments, log *slog.Logger, now func() time.Time) *outbox {
	cfg.defaults()
	return &outbox{
		cfg: cfg, signal: signal, path: path, exp: exp, m: m, log: log, now: now,
		sleep: sleepCtx, queues: map[string]*queue{},
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// add queues m for the project, dropping the oldest batches beyond the
// caps.
func (o *outbox) add(ctx context.Context, projectID string, m proto.Message) error {
	body, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	b := &batch{body: body, created: o.now()}
	o.mu.Lock()
	defer o.mu.Unlock()
	q := o.queues[projectID]
	if q == nil {
		q = &queue{}
		o.queues[projectID] = q
	}
	q.batches = append(q.batches, b)
	q.bytes += int64(len(body))
	o.total += int64(len(body))
	o.m.buffer(ctx, o.signal, 1)
	o.expire(ctx, q)
	for len(q.batches) > o.cfg.MaxBatches || q.bytes > o.cfg.MaxBytes || o.total > o.cfg.MaxTotalBytes {
		if !o.dropOldest(ctx, q, dropOverflow) {
			break
		}
	}
	if o.total > o.cfg.MaxTotalBytes && len(q.batches) > 0 && q.batches[len(q.batches)-1] == b {
		// Other projects fill the replica's buffer.
		b.once = true
	}
	return nil
}

// dropOldest drops q's oldest batch other than the one being sent and the
// newest, and reports whether there was one.
func (o *outbox) dropOldest(ctx context.Context, q *queue, reason string) bool {
	for i, b := range q.batches[:len(q.batches)-1] {
		if b == q.sending {
			continue
		}
		o.removeAt(ctx, q, i)
		o.m.drop(ctx, o.signal, reason, 1)
		return true
	}
	return false
}

// expire drops q's batches older than MaxAge, unless being sent.
func (o *outbox) expire(ctx context.Context, q *queue) {
	cutoff := o.now().Add(-o.cfg.MaxAge)
	for i := 0; i < len(q.batches); {
		b := q.batches[i]
		if b != q.sending && b.created.Before(cutoff) {
			o.removeAt(ctx, q, i)
			o.m.drop(ctx, o.signal, dropExpired, 1)
			continue
		}
		i++
	}
}

func (o *outbox) removeAt(ctx context.Context, q *queue, i int) {
	n := int64(len(q.batches[i].body))
	q.batches = slices.Delete(q.batches, i, i+1)
	q.bytes -= n
	o.total -= n
	o.m.buffer(ctx, o.signal, -1)
}

func (o *outbox) remove(ctx context.Context, q *queue, b *batch) {
	if i := slices.Index(q.batches, b); i >= 0 {
		o.removeAt(ctx, q, i)
	}
}

// due returns the projects with batches waiting and no send running or
// held back.
func (o *outbox) due() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	var out []string
	for pid, q := range o.queues {
		if len(q.batches) > 0 && !q.busy && !now.Before(q.notBefore) {
			out = append(out, pid)
		}
	}
	return out
}

// pending reports whether the project has batches waiting.
func (o *outbox) pending(projectID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	q := o.queues[projectID]
	return q != nil && len(q.batches) > 0
}

// retain drops the queues of the projects keep rejects: they stopped
// exporting the signal.
func (o *outbox) retain(ctx context.Context, keep func(projectID string) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for pid, q := range o.queues {
		if keep(pid) {
			continue
		}
		for i := len(q.batches) - 1; i >= 0; i-- {
			if q.batches[i] != q.sending {
				o.removeAt(ctx, q, i)
				o.m.drop(ctx, o.signal, dropDisabled, 1)
			}
		}
		if !q.busy {
			delete(o.queues, pid)
		}
	}
}

// send posts the project's batches, oldest first, until the queue is
// empty or a retryable failure outlasts the attempts or the budget; the
// rest wait for a later send after a jittered, growing hold. A batch the
// receiver refuses for good is dropped. It returns at once while another
// send of the project runs or the project is held back.
func (o *outbox) send(ctx context.Context, projectID string, d dest) {
	o.mu.Lock()
	q := o.queues[projectID]
	if q == nil || q.busy || o.now().Before(q.notBefore) {
		o.mu.Unlock()
		return
	}
	q.busy = true
	o.expire(ctx, q)
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		q.busy, q.sending = false, nil
		if len(q.batches) == 0 {
			delete(o.queues, projectID)
		}
		o.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, o.cfg.Budget)
	defer cancel()
	for {
		o.mu.Lock()
		if len(q.batches) == 0 {
			o.mu.Unlock()
			return
		}
		b := q.batches[0]
		q.sending = b
		o.mu.Unlock()

		err := o.attempt(ctx, d, b)

		o.mu.Lock()
		q.sending = nil
		var ee *ExportError
		switch {
		case err == nil:
			o.remove(ctx, q, b)
			q.failures, q.notBefore = 0, time.Time{}
		case errors.As(err, &ee) && ee.Retryable() || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
			q.failures++
			hold := o.hold(q.failures)
			if ee != nil && ee.RetryAfter > hold {
				hold = min(ee.RetryAfter, o.cfg.MaxAge)
			}
			q.notBefore = o.now().Add(hold)
			if b.once {
				o.remove(ctx, q, b)
				o.m.drop(ctx, o.signal, dropOverflow, 1)
			}
			n := len(q.batches)
			o.mu.Unlock()
			o.log.WarnContext(ctx, "tenant "+o.signal+": export failed, kept for a retry",
				"project_id", projectID, "buffered_batches", n, "retry_in", hold, "error", err)
			return
		default:
			o.remove(ctx, q, b)
			o.m.drop(ctx, o.signal, dropRejected, 1)
			o.log.WarnContext(ctx, "tenant "+o.signal+": export rejected, batch dropped", "project_id", projectID, "error", err)
		}
		o.mu.Unlock()
	}
}

// attempt posts b, retrying a retryable failure in place while the
// attempts and the send's budget allow the wait.
func (o *outbox) attempt(ctx context.Context, d dest, b *batch) error {
	backoff := o.cfg.InitialBackoff
	for n := 1; ; n++ {
		err := o.exp.postProtocol(ctx, d.protocol, d.endpoint, d.headers, o.path, b.body)
		var ee *ExportError
		retryable := errors.As(err, &ee) && ee.Retryable()
		switch {
		case err == nil:
			o.m.export(ctx, o.signal, resultOK)
			return nil
		case retryable:
			o.m.export(ctx, o.signal, resultRetry)
		default:
			o.m.export(ctx, o.signal, resultError)
			return err
		}
		if n >= o.cfg.Attempts || ctx.Err() != nil {
			return err
		}
		wait := jitter(backoff)
		if ee.RetryAfter > 0 {
			wait = ee.RetryAfter
		}
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < wait {
			return err
		}
		if o.sleep(ctx, wait) != nil {
			return err
		}
		backoff = min(backoff*2, o.cfg.MaxBackoff)
	}
}

// hold is the jittered wait after the failures-th failed send in a row.
func (o *outbox) hold(failures int) time.Duration {
	d := o.cfg.InitialBackoff
	for i := 1; i < failures && d < o.cfg.MaxHold; i++ {
		d *= 2
	}
	return jitter(min(d, o.cfg.MaxHold))
}

// jitter returns a duration in [d/2, d).
func jitter(d time.Duration) time.Duration {
	if d < 2 {
		return d
	}
	return d/2 + rand.N(d/2)
}
