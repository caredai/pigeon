package metering

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// BackupBucket lists and reads the objects of a usage backup bucket
// (S3Bucket).
type BackupBucket interface {
	// List returns the keys under prefix.
	List(ctx context.Context, prefix string) ([]string, error)
	// Get opens an object.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
}

// BackupSource is where one source backs up the events it pushes: the
// proxy's --metric-backup-collection-remote-storage or the
// autoscaler-agent's billing.clients.s3, under Prefix.
type BackupSource struct {
	Source core.UsageSource
	Prefix string
}

// ReconcilerConfig configures a Reconciler.
type ReconcilerConfig struct {
	Store  core.Store
	Bucket BackupBucket
	// Sources must be the proxy, the autoscaler-agent or both: only their
	// incremental metrics are lost for good when a push is dropped. The
	// pageserver's gauges are not reconciled, since its next push
	// supersedes a missing one, and a late gauge would report a stale
	// size in the window it is counted in.
	Sources []BackupSource
	// Lookback is how far back each run reads; default 3 h. A sample older
	// than the usage retention is not recovered.
	Lookback time.Duration
	// Settle leaves objects younger than this for a later run, while their
	// pushes may still be retried; default 10 min.
	Settle time.Duration
	// Log defaults to slog.Default(); Now to time.Now.
	Log *slog.Logger
	Now func() time.Time
}

// Reconciler recovers the usage samples whose pushes Pigeon never stored
// from the sources' object-storage backups (roadmap Phase 1 metering).
// The backups hold the same events, with the same idempotency keys, as
// the pushes, so it inserts every incremental event of the backup objects
// written in the lookback window: the store skips those already received,
// and what it inserts counts as recovered, in the window in which it is
// recovered.
type Reconciler struct {
	cfg ReconcilerConfig

	mu sync.Mutex
	// done remembers objects read by an earlier run, by source and key,
	// with their time; it forgets them once they leave the window.
	done map[string]time.Time
}

// NewReconciler checks cfg.
func NewReconciler(cfg ReconcilerConfig) (*Reconciler, error) {
	if cfg.Store == nil || cfg.Bucket == nil {
		return nil, errors.New("metering: reconciler needs a store and a bucket")
	}
	if len(cfg.Sources) == 0 {
		return nil, errors.New("metering: reconciler needs at least one backup source")
	}
	for _, s := range cfg.Sources {
		if s.Source != core.UsageSourceProxy && s.Source != core.UsageSourceAutoscaler {
			return nil, fmt.Errorf("metering: cannot reconcile %q backups: only the proxy's and the autoscaler-agent's", s.Source)
		}
	}
	if cfg.Lookback <= 0 {
		cfg.Lookback = 3 * time.Hour
	}
	if cfg.Settle <= 0 {
		cfg.Settle = 10 * time.Minute
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Reconciler{cfg: cfg, done: map[string]time.Time{}}, nil
}

// backupKey matches the key layout all three Neon sources use:
// <prefix>year=YYYY/month=MM/day=DD/hour=HH/HH:MM:SSZ_<id>.ndjson.gz.
var backupKey = regexp.MustCompile(`year=(\d{4})/month=(\d{2})/day=(\d{2})/hour=(\d{2})/(\d{2}):(\d{2}):(\d{2})Z_[^/]+\.ndjson\.gz$`)

// objectTime is when the object was written, from its key.
func objectTime(key string) (time.Time, bool) {
	m := backupKey.FindStringSubmatch(key)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02T15:04:05Z", m[1]+"-"+m[2]+"-"+m[3]+"T"+m[5]+":"+m[6]+":"+m[7]+"Z")
	if err != nil || t.Hour() != atoi2(m[4]) {
		return time.Time{}, false
	}
	return t, true
}

func atoi2(s string) int { return int(s[0]-'0')*10 + int(s[1]-'0') }

// Run reads the backup objects of the window it has not read yet and
// returns how many samples it recovered.
func (r *Reconciler) Run(ctx context.Context) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.cfg.Now().UTC()
	from, to := now.Add(-r.cfg.Lookback), now.Add(-r.cfg.Settle)
	for k, t := range r.done {
		if t.Before(from) {
			delete(r.done, k)
		}
	}
	total := 0
	var errs []error
	for _, src := range r.cfg.Sources {
		prefix := src.Prefix
		if prefix != "" && !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		for h := from.Truncate(time.Hour); !h.After(to); h = h.Add(time.Hour) {
			keys, err := r.cfg.Bucket.List(ctx, prefix+h.Format("year=2006/month=01/day=02/hour=15/"))
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, key := range keys {
				t, ok := objectTime(key)
				if !ok || t.Before(from) || t.After(to) {
					continue
				}
				id := string(src.Source) + "\x00" + key
				if _, seen := r.done[id]; seen {
					continue
				}
				n, err := r.object(ctx, src.Source, key, now)
				if err != nil {
					errs = append(errs, err)
					continue
				}
				r.done[id] = t
				total += n
				if n > 0 {
					r.cfg.Log.WarnContext(ctx, "usage recovered from a backup: pushes were lost",
						"source", src.Source, "object", key, "samples", n)
				}
			}
		}
	}
	return total, errors.Join(errs...)
}

// reconcileChunk bounds the samples of one insert.
const reconcileChunk = 1000

// object inserts the incremental samples of one backup object.
func (r *Reconciler) object(ctx context.Context, source core.UsageSource, key string, now time.Time) (int, error) {
	body, err := r.cfg.Bucket.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	zr, err := gzip.NewReader(body)
	if err != nil {
		return 0, fmt.Errorf("metering: backup %s: %w", key, err)
	}
	defer zr.Close()
	metrics := kept[source]
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var samples []core.UsageSample
	invalid := 0
	for sc.Scan() {
		line := sc.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		s, use, err := parseEvent(source, metrics, json.RawMessage(append([]byte(nil), line...)))
		switch {
		case err != nil:
			invalid++
		case use && metrics[s.Metric]:
			samples = append(samples, s)
		}
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("metering: backup %s: %w", key, err)
	}
	if invalid > 0 {
		r.cfg.Log.WarnContext(ctx, "usage backup events skipped", "source", source, "object", key, "invalid", invalid)
	}
	inserted := 0
	for len(samples) > 0 {
		n := min(len(samples), reconcileChunk)
		k := 0
		err := r.cfg.Store.InTx(ctx, func(tx core.Tx) (err error) {
			k, err = tx.InsertUsageSamples(ctx, samples[:n], now)
			return err
		})
		if err != nil {
			return inserted, fmt.Errorf("metering: backup %s: %w", key, err)
		}
		inserted += k
		samples = samples[n:]
	}
	return inserted, nil
}
