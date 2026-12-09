package tenant

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	collmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

// scripted is an OTLP receiver that answers each request with the next
// scripted status (200 once the script runs out) and records the bodies
// it accepted.
type scripted struct {
	*httptest.Server
	mu         sync.Mutex
	script     []int
	retryAfter string
	requests   int
	accepted   [][]byte
}

func newScripted(t *testing.T, script ...int) *scripted {
	t.Helper()
	s := &scripted{script: script}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests++
		status := http.StatusOK
		if len(s.script) > 0 {
			status, s.script = s.script[0], s.script[1:]
		}
		if status == http.StatusOK {
			s.accepted = append(s.accepted, body)
		} else if s.retryAfter != "" {
			w.Header().Set("Retry-After", s.retryAfter)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *scripted) set(retryAfter string, script ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retryAfter, s.script = retryAfter, script
}

func (s *scripted) counts() (requests, accepted int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests, len(s.accepted)
}

func (s *scripted) dest() dest { return dest{endpoint: s.URL} }

// fakeClock is a settable clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type testOutbox struct {
	*outbox
	clock  *fakeClock
	reader *sdkmetric.ManualReader
	mu     sync.Mutex
	sleeps []time.Duration
}

func newTestOutbox(t *testing.T, cfg RetryConfig) *testOutbox {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	m, err := newInstruments(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	tb := &testOutbox{clock: clock, reader: reader}
	tb.outbox = newOutbox(cfg, signalMetrics, MetricsPath, NewExporter(ExporterConfig{AllowInsecure: true}), m, quiet, clock.now)
	// Record the waits instead of sleeping.
	tb.sleep = func(_ context.Context, d time.Duration) error {
		tb.mu.Lock()
		defer tb.mu.Unlock()
		tb.sleeps = append(tb.sleeps, d)
		return nil
	}
	return tb
}

func (tb *testOutbox) waits() []time.Duration {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return append([]time.Duration(nil), tb.sleeps...)
}

// counter sums the named counter's points by attribute set, and fails on
// any project attribute.
func (tb *testOutbox) counter(t *testing.T, name string) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := tb.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s: %T", name, m.Data)
			}
			for _, dp := range sum.DataPoints {
				if _, ok := dp.Attributes.Value(attribute.Key("project_id")); ok {
					t.Errorf("%s carries project_id", name)
				}
				var key []string
				for _, kv := range dp.Attributes.ToSlice() {
					key = append(key, string(kv.Key)+"="+kv.Value.String())
				}
				out[strings.Join(key, ",")] += dp.Value
			}
		}
	}
	return out
}

// numbered is a one-point metrics request that carries n.
func numbered(n int) *collmetricspb.ExportMetricsServiceRequest {
	return &collmetricspb.ExportMetricsServiceRequest{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
			Name: "n", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{
				Value: &metricspb.NumberDataPoint_AsInt{AsInt: int64(n)},
			}}}},
		}}}},
	}}}
}

func numberOf(t *testing.T, body []byte) int {
	t.Helper()
	m := &collmetricspb.ExportMetricsServiceRequest{}
	if err := proto.Unmarshal(body, m); err != nil {
		t.Fatal(err)
	}
	return int(m.GetResourceMetrics()[0].GetScopeMetrics()[0].GetMetrics()[0].GetGauge().GetDataPoints()[0].GetAsInt())
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"":                              0,
		"3":                             3 * time.Second,
		" 7 ":                           7 * time.Second,
		"-5":                            0,
		"soon":                          0,
		"999999999":                     maxRetryAfter,
		"Tue, 08 Dec 2026 12:00:30 GMT": 30 * time.Second,
		"Tue, 08 Dec 2026 11:00:00 GMT": 0,
	} {
		if got := parseRetryAfter(v, now); got != want {
			t.Errorf("%q: %s, want %s", v, got, want)
		}
	}
}

func TestExportErrorRetryable(t *testing.T) {
	ctx := context.Background()
	exp := NewExporter(ExporterConfig{AllowInsecure: true})
	for status, want := range map[int]bool{
		http.StatusBadRequest: false, http.StatusUnauthorized: false, http.StatusRequestEntityTooLarge: false,
		http.StatusInternalServerError: false, http.StatusTooManyRequests: true, http.StatusBadGateway: true,
		http.StatusServiceUnavailable: true, http.StatusGatewayTimeout: true,
	} {
		srv := newScripted(t, status)
		srv.retryAfter = "4"
		err := exp.post(ctx, srv.URL, nil, MetricsPath, nil)
		var ee *ExportError
		if !errors.As(err, &ee) || ee.Status != status || ee.Retryable() != want {
			t.Errorf("HTTP %d: %v (retryable %v)", status, err, ee != nil && ee.Retryable())
			continue
		}
		if want && ee.RetryAfter != 4*time.Second {
			t.Errorf("HTTP %d: Retry-After %s", status, ee.RetryAfter)
		}
		if !strings.Contains(err.Error(), "HTTP "+strconv.Itoa(status)) {
			t.Errorf("message %q", err)
		}
	}

	// A connection failure may pass later.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	err = exp.post(ctx, "http://"+addr, nil, MetricsPath, nil)
	if ee := (*ExportError)(nil); !errors.As(err, &ee) || !ee.Retryable() {
		t.Errorf("refused connection: %v", err)
	}
	// A refused address does not.
	err = NewExporter(ExporterConfig{}).post(ctx, "https://"+addr, nil, MetricsPath, nil)
	if ee := (*ExportError)(nil); !errors.As(err, &ee) || ee.Retryable() || !errors.Is(err, ErrForbiddenAddress) {
		t.Errorf("forbidden address: %v", err)
	}
}

func TestOutboxRetries(t *testing.T) {
	ctx := context.Background()
	srv := newScripted(t, http.StatusServiceUnavailable, http.StatusBadGateway)
	tb := newTestOutbox(t, RetryConfig{InitialBackoff: 100 * time.Millisecond})
	if err := tb.add(ctx, "p1", numbered(1)); err != nil {
		t.Fatal(err)
	}
	tb.send(ctx, "p1", srv.dest())
	if req, acc := srv.counts(); req != 3 || acc != 1 {
		t.Fatalf("%d requests, %d accepted", req, acc)
	}
	// Jittered exponential backoff: [50, 100) ms, then [100, 200) ms.
	w := tb.waits()
	if len(w) != 2 || w[0] < 50*time.Millisecond || w[0] >= 100*time.Millisecond || w[1] < 100*time.Millisecond || w[1] >= 200*time.Millisecond {
		t.Errorf("waits %v", w)
	}
	if tb.pending("p1") {
		t.Error("delivered batch still buffered")
	}
	got := tb.counter(t, "pigeon.tenant_telemetry.exports")
	if got["result=retry,signal=metrics"] != 2 || got["result=ok,signal=metrics"] != 1 {
		t.Errorf("exports %v", got)
	}
}

func TestOutboxRetryAfterAndRecovery(t *testing.T) {
	ctx := context.Background()
	srv := newScripted(t, http.StatusTooManyRequests)
	srv.retryAfter = "2"
	tb := newTestOutbox(t, RetryConfig{Attempts: 2})
	_ = tb.add(ctx, "p1", numbered(1))
	tb.send(ctx, "p1", srv.dest())
	if w := tb.waits(); len(w) != 1 || w[0] != 2*time.Second {
		t.Errorf("waits %v, want the Retry-After", w)
	}
	if _, acc := srv.counts(); acc != 1 {
		t.Fatalf("%d accepted", acc)
	}

	// A Retry-After beyond the send's budget holds the project back
	// without waiting in place; its batches stay, in order.
	srv.set("120", http.StatusTooManyRequests)
	_ = tb.add(ctx, "p1", numbered(2))
	tb.send(ctx, "p1", srv.dest())
	if w := tb.waits(); len(w) != 1 {
		t.Errorf("waited in place: %v", w)
	}
	_ = tb.add(ctx, "p1", numbered(3))
	tb.send(ctx, "p1", srv.dest()) // held back: no request
	if req, _ := srv.counts(); req != 3 {
		t.Errorf("%d requests while held back", req)
	}
	if len(tb.due()) != 0 {
		t.Error("held-back project due")
	}
	tb.clock.advance(2 * time.Minute)
	if d := tb.due(); len(d) != 1 || d[0] != "p1" {
		t.Errorf("due %v", d)
	}
	tb.send(ctx, "p1", srv.dest())
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.accepted) != 3 || numberOf(t, srv.accepted[1]) != 2 || numberOf(t, srv.accepted[2]) != 3 {
		t.Fatalf("accepted %d batches", len(srv.accepted))
	}
}

func TestOutboxHoldGrows(t *testing.T) {
	ctx := context.Background()
	srv := newScripted(t)
	srv.Close() // every request fails to connect
	tb := newTestOutbox(t, RetryConfig{Attempts: 1, InitialBackoff: time.Second, MaxHold: 4 * time.Second})
	_ = tb.add(ctx, "p1", numbered(1))
	var holds []time.Duration
	for range 4 {
		tb.send(ctx, "p1", srv.dest())
		holds = append(holds, tb.queues["p1"].notBefore.Sub(tb.clock.now()))
		tb.clock.advance(time.Minute)
	}
	// [0.5, 1), [1, 2), [2, 4), [2, 4) s.
	lo := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 2 * time.Second}
	for i, h := range holds {
		if h < lo[i] || h >= 2*lo[i] {
			t.Errorf("hold %d: %s", i, h)
		}
	}
	if !tb.pending("p1") {
		t.Error("failed batch not kept")
	}
}

func TestOutboxCapsAndDrops(t *testing.T) {
	ctx := context.Background()
	srv := newScripted(t)
	srv.set("", http.StatusServiceUnavailable, http.StatusServiceUnavailable)
	tb := newTestOutbox(t, RetryConfig{Attempts: 1, MaxBatches: 3, MaxAge: 10 * time.Minute})

	// Count: five batches into a buffer of three keep the newest three.
	for i := 1; i <= 5; i++ {
		_ = tb.add(ctx, "p1", numbered(i))
	}
	// Age: the next batch arrives after the others expired.
	_ = tb.add(ctx, "p2", numbered(1))
	tb.clock.advance(11 * time.Minute)
	_ = tb.add(ctx, "p2", numbered(2))
	tb.send(ctx, "p2", srv.dest()) // 503: kept

	// Rejected for good: dropped, the next batch still goes.
	srv.set("", http.StatusBadRequest)
	tb.clock.advance(10 * time.Minute) // past p2's hold; p1's batches expire
	_ = tb.add(ctx, "p1", numbered(6))
	_ = tb.add(ctx, "p1", numbered(7))
	tb.send(ctx, "p1", srv.dest())
	srv.mu.Lock()
	if len(srv.accepted) != 1 || numberOf(t, srv.accepted[0]) != 7 {
		t.Errorf("accepted %d batches", len(srv.accepted))
	}
	srv.mu.Unlock()

	// Bytes: a buffer smaller than two batches keeps the newest.
	tb.cfg.MaxBytes = int64(len(mustMarshal(t, numbered(8)))) + 1
	srv.set("", http.StatusServiceUnavailable)
	tb.clock.advance(time.Hour)
	tb.send(ctx, "p2", srv.dest()) // p2's batch expired first
	_ = tb.add(ctx, "p3", numbered(8))
	_ = tb.add(ctx, "p3", numbered(9))
	if q := tb.queues["p3"]; len(q.batches) != 1 {
		t.Errorf("p3 keeps %d batches", len(q.batches))
	}

	// Disabled: the project stopped exporting.
	tb.retain(ctx, func(pid string) bool { return pid != "p3" })
	if tb.pending("p3") {
		t.Error("p3 kept after it stopped exporting")
	}

	got := tb.counter(t, "pigeon.tenant_telemetry.dropped_batches")
	want := map[string]int64{
		"reason=overflow,signal=metrics": 3, // p1 1-2, p3 8
		"reason=expired,signal=metrics":  5, // p2 1, p1 3-5, p2 2
		"reason=rejected,signal=metrics": 1, // p1 6
		"reason=disabled,signal=metrics": 1, // p3 9
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("dropped %s: %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
	if b := tb.counter(t, "pigeon.tenant_telemetry.buffered_batches"); b["signal=metrics"] != 0 {
		t.Errorf("buffered %v", b)
	}
}

func TestOutboxReplicaCap(t *testing.T) {
	ctx := context.Background()
	srv := newScripted(t, http.StatusServiceUnavailable)
	size := int64(len(mustMarshal(t, numbered(1))))
	tb := newTestOutbox(t, RetryConfig{Attempts: 1, MaxTotalBytes: 2 * size})
	_ = tb.add(ctx, "p1", numbered(1))
	_ = tb.add(ctx, "p2", numbered(2))
	// Over the replica's cap: p3's only batch gets one send and is not
	// kept; the other projects' batches stay.
	_ = tb.add(ctx, "p3", numbered(3))
	tb.send(ctx, "p3", srv.dest())
	if tb.pending("p3") || !tb.pending("p1") || !tb.pending("p2") {
		t.Errorf("p1 %v, p2 %v, p3 %v", tb.pending("p1"), tb.pending("p2"), tb.pending("p3"))
	}
	if tb.total != 2*size {
		t.Errorf("total %d", tb.total)
	}
}

func TestOutboxIsolation(t *testing.T) {
	ctx := context.Background()
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	defer close(release) // before Close, which waits for the handler
	fast := newScripted(t)
	tb := newTestOutbox(t, RetryConfig{Budget: 200 * time.Millisecond})
	_ = tb.add(ctx, "slow", numbered(1))
	_ = tb.add(ctx, "fast", numbered(2))

	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		tb.send(ctx, "slow", dest{endpoint: slow.URL})
	}()
	tb.send(ctx, "fast", fast.dest())
	if _, acc := fast.counts(); acc != 1 || time.Since(start) > 150*time.Millisecond {
		t.Errorf("fast project: %d accepted after %s", acc, time.Since(start))
	}
	<-done
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("slow send took %s, budget 200ms", el)
	}
	if !tb.pending("slow") {
		t.Error("timed-out batch not kept")
	}
	// Held back: the next send returns at once.
	start = time.Now()
	tb.send(ctx, "slow", dest{endpoint: slow.URL})
	if el := time.Since(start); el > 50*time.Millisecond {
		t.Errorf("held-back send took %s", el)
	}
}

// TestScraperBuffersFailedExports checks that a run's batch that fails is
// delivered by a later run, before that run's own.
func TestScraperBuffersFailedExports(t *testing.T) {
	stub := newOTLPStub(t)
	host, port := exporterStub(t, "# TYPE lfc_hits gauge\nlfc_hits 1\n")
	clock := &fakeClock{t: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	enabled := true
	s, err := NewScraper(ScraperConfig{
		Targets: func(context.Context) ([]control.TelemetryTarget, error) {
			return []control.TelemetryTarget{{
				Export:    core.TelemetryExport{ProjectID: "p1", OTLPEndpoint: stub.base(), Metrics: enabled},
				Endpoints: []core.Endpoint{{ID: "ep-a", ProjectID: "p1", ComputeID: "c-a"}},
			}}, nil
		},
		Computes: func(context.Context) ([]core.ComputeInstance, error) {
			return []core.ComputeInstance{{EndpointID: "ep-a", ProjectID: "p1", ComputeID: "c-a", Phase: core.ComputePhaseRunning, PostgresAddr: net.JoinHostPort(host, "5432")}}, nil
		},
		Exporter: NewExporter(ExporterConfig{AllowInsecure: true}),
		Sources:  []Source{{Name: "sql_exporter", Port: port, Path: "/metrics", Prefixes: []string{"lfc_"}}},
		Retry:    RetryConfig{Attempts: 1, InitialBackoff: time.Second},
		Log:      quiet, Now: clock.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stub.status = http.StatusServiceUnavailable
	if err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
	stub.metrics = nil // the stub records refused requests too
	first := clock.now()
	clock.advance(time.Minute)
	stub.status = http.StatusOK
	if err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(stub.metrics) != 2 {
		t.Fatalf("%d metrics requests accepted", len(stub.metrics))
	}
	ts := func(m *collmetricspb.ExportMetricsServiceRequest) uint64 {
		return m.GetResourceMetrics()[0].GetScopeMetrics()[0].GetMetrics()[0].GetGauge().GetDataPoints()[0].GetTimeUnixNano()
	}
	if ts(stub.metrics[0]) != unixNano(first) || ts(stub.metrics[1]) != unixNano(clock.now()) {
		t.Errorf("order: %d, %d", ts(stub.metrics[0]), ts(stub.metrics[1]))
	}

	// A project that stops exporting loses its buffer.
	stub.status = http.StatusServiceUnavailable
	clock.advance(time.Minute)
	_ = s.Run(ctx)
	if !s.out.pending("p1") {
		t.Fatal("failed batch not kept")
	}
	enabled = false
	_ = s.Run(ctx)
	if s.out.pending("p1") {
		t.Error("buffer kept after metrics were turned off")
	}
}

// TestReceiverRetriesLogs checks that a log batch the receiver refuses is
// kept and delivered by a later flush.
func TestReceiverRetriesLogs(t *testing.T) {
	srv := newScripted(t, http.StatusServiceUnavailable, http.StatusServiceUnavailable)
	r, err := NewReceiver(ReceiverConfig{
		Addr: "127.0.0.1:0",
		Targets: func(context.Context) ([]control.TelemetryTarget, error) {
			return []control.TelemetryTarget{{
				Export:    core.TelemetryExport{ProjectID: "p1", OTLPEndpoint: srv.URL, Logs: true},
				Endpoints: []core.Endpoint{{ID: "ep-a", ProjectID: "p1", ComputeID: "c-a"}},
			}}, nil
		},
		Computes: func(context.Context) ([]core.ComputeInstance, error) {
			return []core.ComputeInstance{{EndpointID: "ep-a", ProjectID: "p1", ComputeID: "c-a", Phase: core.ComputePhaseRunning, PostgresAddr: "127.0.0.1:5432"}}, nil
		},
		Exporter: NewExporter(ExporterConfig{AllowInsecure: true}),
		Refresh:  time.Hour, FlushInterval: 10 * time.Millisecond,
		Retry: RetryConfig{Attempts: 1, InitialBackoff: 10 * time.Millisecond, MaxHold: 20 * time.Millisecond},
		Log:   quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	conn, err := net.Dial("tcp", r.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "<131>1 2026-12-08T11:59:58Z h postgres 42 - - ERROR:  boom\n"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, acc := srv.counts(); return acc == 1 })
	if req, _ := srv.counts(); req != 3 {
		t.Errorf("%d requests, want two refused and one accepted", req)
	}
}

func mustMarshal(t *testing.T, m proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
