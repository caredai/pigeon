package metering_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/metering"
)

// memBucket is a BackupBucket in memory.
type memBucket map[string][]byte

func (b memBucket) List(_ context.Context, prefix string) ([]string, error) {
	var keys []string
	for k := range b {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func (b memBucket) Get(_ context.Context, key string) (io.ReadCloser, error) {
	data, ok := b[key]
	if !ok {
		return nil, fmt.Errorf("no object %s", key)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// ndjsonGz is a backup object: one event per line, gzipped.
func ndjsonGz(t *testing.T, events ...map[string]any) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := zw.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReconcile(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	clock := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	t0 := clock.Add(-40 * time.Minute)
	x1 := incremental("x1", core.MetricProxyIOBytes, f.endpoint.ID, t0, t0.Add(time.Minute), 4096, map[string]any{"direction": "egress"})
	x2 := incremental("x2", core.MetricProxyIOBytes, f.endpoint.ID, t0.Add(time.Minute), t0.Add(2*time.Minute), 1024, map[string]any{"direction": "egress"})
	x3 := incremental("x3", core.MetricProxyIOBytes, f.endpoint.ID, t0.Add(2*time.Minute), t0.Add(3*time.Minute), 512, map[string]any{"direction": "egress"})
	e1 := incremental("e1", core.MetricEffectiveComputeSeconds, f.endpoint.ID, t0, t0.Add(time.Minute), 60, nil)

	// x1 arrived as a push; x2 and e1 were lost.
	parsed, err := metering.Parse(core.UsageSourceProxy, body(t, x1))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.InTx(ctx, func(tx core.Tx) error {
		_, err := tx.InsertUsageSamples(ctx, parsed.Samples, t0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	bucket := memBucket{
		"proxy/year=2026/month=12/day=08/hour=11/11:21:00Z_a.ndjson.gz": ndjsonGz(t, x1, x2),
		// Written within the settle time: left for a later run.
		"proxy/year=2026/month=12/day=08/hour=11/11:55:00Z_b.ndjson.gz": ndjsonGz(t, x3),
		// Older than the lookback.
		"proxy/year=2026/month=12/day=08/hour=07/07:00:00Z_c.ndjson.gz": ndjsonGz(t,
			incremental("old", core.MetricProxyIOBytes, f.endpoint.ID, t0, t0, 1, map[string]any{"direction": "egress"})),
		"autoscaler/year=2026/month=12/day=08/hour=11/11:21:30Z_d.ndjson.gz": ndjsonGz(t, e1),
		"autoscaler/year=2026/month=12/day=08/hour=11/not-a-backup.json":     []byte("{}"),
	}
	r, err := metering.NewReconciler(metering.ReconcilerConfig{
		Store: f.store, Bucket: bucket,
		Sources: []metering.BackupSource{
			{Source: core.UsageSourceProxy, Prefix: "proxy"},
			{Source: core.UsageSourceAutoscaler, Prefix: "autoscaler/"},
		},
		Now: func() time.Time { return clock },
	})
	if err != nil {
		t.Fatal(err)
	}
	keys := func() []string {
		var ks []string
		for _, s := range f.store.Usage() {
			ks = append(ks, s.IdempotencyKey)
		}
		sort.Strings(ks)
		return ks
	}
	n, err := r.Run(ctx)
	if err != nil || n != 2 {
		t.Fatalf("first run: %d %v", n, err)
	}
	if got := strings.Join(keys(), ","); got != "e1,x1,x2" {
		t.Fatalf("samples %s", got)
	}
	if n, err := r.Run(ctx); err != nil || n != 0 {
		t.Fatalf("second run: %d %v", n, err)
	}
	clock = clock.Add(10 * time.Minute)
	if n, err := r.Run(ctx); err != nil || n != 1 {
		t.Fatalf("after the settle time: %d %v", n, err)
	}
	if got := strings.Join(keys(), ","); got != "e1,x1,x2,x3" {
		t.Fatalf("samples %s", got)
	}

	if _, err := metering.NewReconciler(metering.ReconcilerConfig{
		Store: f.store, Bucket: bucket, Sources: []metering.BackupSource{{Source: core.UsageSourcePageserver}},
	}); err == nil {
		t.Fatal("pageserver backups accepted")
	}
}
