package tenant

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// otlpStub is an OTLP/HTTP receiver that records what it is sent.
type otlpStub struct {
	*httptest.Server
	mu      sync.Mutex
	status  int
	metrics []*collmetricspb.ExportMetricsServiceRequest
	logs    []*collogspb.ExportLogsServiceRequest
	headers []http.Header
}

func newOTLPStub(t *testing.T) *otlpStub {
	t.Helper()
	s := &otlpStub{status: http.StatusOK}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.Header.Get("Content-Type") != "application/x-protobuf" {
			t.Errorf("content type %q", r.Header.Get("Content-Type"))
		}
		s.headers = append(s.headers, r.Header.Clone())
		switch r.URL.Path {
		case "/otlp" + MetricsPath:
			m := &collmetricspb.ExportMetricsServiceRequest{}
			if err := proto.Unmarshal(body, m); err != nil {
				t.Errorf("metrics body: %v", err)
			}
			s.metrics = append(s.metrics, m)
		case "/otlp" + LogsPath:
			m := &collogspb.ExportLogsServiceRequest{}
			if err := proto.Unmarshal(body, m); err != nil {
				t.Errorf("logs body: %v", err)
			}
			s.logs = append(s.logs, m)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(s.status)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *otlpStub) base() string { return s.URL + "/otlp" }

func resourceAttrs(attrs []*commonpb.KeyValue) map[string]string {
	out := map[string]string{}
	for _, kv := range attrs {
		out[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	return out
}

func TestExporterGuard(t *testing.T) {
	stub := newOTLPStub(t)
	ctx := context.Background()
	req := &collmetricspb.ExportMetricsServiceRequest{}

	// The stub listens on loopback, which tenants may not reach.
	guarded := NewExporter(ExporterConfig{})
	if err := guarded.Post(ctx, strings.Replace(stub.base(), "http://", "https://", 1), nil, MetricsPath, req); !errors.Is(err, ErrForbiddenAddress) {
		t.Fatalf("loopback: %v", err)
	}
	if err := guarded.Post(ctx, stub.base(), nil, MetricsPath, req); err == nil || !strings.Contains(err.Error(), "scheme") {
		t.Fatalf("http: %v", err)
	}
	for _, a := range []string{"10.1.2.3", "192.168.0.1", "169.254.169.254", "100.64.0.1", "::1", "fd00::1", "0.0.0.0", "::ffff:127.0.0.1"} {
		if publicAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s counted as public", a)
		}
	}
	for _, a := range []string{"8.8.8.8", "2001:4860:4860::8888"} {
		if !publicAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s counted as private", a)
		}
	}

	insecure := NewExporter(ExporterConfig{AllowInsecure: true})
	if err := insecure.Post(ctx, stub.base(), map[string]string{"Authorization": "Bearer t0ken"}, MetricsPath, req); err != nil {
		t.Fatal(err)
	}
	if got := stub.headers[0].Get("Authorization"); got != "Bearer t0ken" {
		t.Errorf("authorization header %q", got)
	}
	stub.status = http.StatusUnauthorized
	err := insecure.Post(ctx, stub.base(), map[string]string{"Authorization": "Bearer t0ken"}, MetricsPath, req)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "t0ken") {
		t.Fatalf("401: %v", err)
	}

	// Redirects are not followed.
	redirect := httptest.NewServer(http.RedirectHandler(stub.base()+MetricsPath, http.StatusTemporaryRedirect))
	defer redirect.Close()
	if err := insecure.Post(ctx, redirect.URL, nil, MetricsPath, req); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatalf("redirect: %v", err)
	}
}

const computeCtlMetrics = `# HELP compute_ctl_up Compute is up.
# TYPE compute_ctl_up gauge
compute_ctl_up{build_tag="x",status="running"} 1
# HELP compute_ctl_cplane_requests_total Control plane requests.
# TYPE compute_ctl_cplane_requests_total counter
compute_ctl_cplane_requests_total{rpc="GetSpec",http_status="200"} 3
# TYPE compute_ctl_lfc_prewarms_total counter
compute_ctl_lfc_prewarms_total 2
`

const sqlExporterMetrics = `# HELP lfc_hits LFC hits.
# TYPE lfc_hits gauge
lfc_hits 42
# HELP getpage_wait_seconds Getpage wait.
# TYPE getpage_wait_seconds histogram
getpage_wait_seconds_bucket{le="0.001"} 5
getpage_wait_seconds_bucket{le="0.01"} 8
getpage_wait_seconds_bucket{le="+Inf"} 10
getpage_wait_seconds_sum 0.5
getpage_wait_seconds_count 10
# TYPE pg_stats_userdb gauge
pg_stats_userdb{datname="a",kind="db_size"} 1
pg_stats_userdb{datname="b",kind="db_size"} 2
pg_stats_userdb{datname="c",kind="db_size"} 3
# TYPE pageserver_requests_sent_total counter
pageserver_requests_sent_total 99
`

// exporterStub serves Prometheus text on /metrics.
func exporterStub(t *testing.T, body string) (host string, port int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	ap := netip.MustParseAddrPort(srv.Listener.Addr().String())
	return ap.Addr().String(), int(ap.Port())
}

func TestScraper(t *testing.T) {
	stub := newOTLPStub(t)
	ctlHost, ctlPort := exporterStub(t, computeCtlMetrics)
	_, sqlPort := exporterStub(t, sqlExporterMetrics)
	ctlAddr := net.JoinHostPort(ctlHost, strconv.Itoa(ctlPort))
	started := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	now := started.Add(time.Hour)

	sources := []Source{
		{Name: "compute_ctl", Path: "/metrics", Names: []string{"compute_ctl_up"}, Prefixes: []string{"compute_ctl_lfc_"}},
		{Name: "sql_exporter", Port: sqlPort, Path: "/metrics", Names: []string{"pg_stats_userdb"}, Prefixes: []string{"lfc_", "getpage_wait_seconds"}},
		// Nothing listens on port 1: the scrape fails without affecting the others.
		{Name: "missing", Port: 1, Path: "/metrics", Prefixes: []string{""}},
	}
	ep := func(id, compute string) core.Endpoint {
		return core.Endpoint{ID: id, ProjectID: "p1", BranchID: "b1", ComputeID: compute, State: core.ComputeActive}
	}
	targets := []control.TelemetryTarget{
		{
			Export:    core.TelemetryExport{ProjectID: "p1", OTLPEndpoint: stub.base(), Metrics: true},
			Headers:   map[string]string{"X-Key": "k1"},
			Endpoints: []core.Endpoint{ep("ep-a", "c-a"), ep("ep-old", "c-new")},
		},
		// Logs only: not scraped.
		{Export: core.TelemetryExport{ProjectID: "p2", OTLPEndpoint: stub.base(), Logs: true}, Endpoints: []core.Endpoint{{ID: "ep-p2", ComputeID: "c-p2", ProjectID: "p2"}}},
		// Headers that cannot be opened: skipped.
		{Export: core.TelemetryExport{ProjectID: "p3", OTLPEndpoint: stub.base(), Metrics: true}, Err: errors.New("bad key")},
	}
	computes := []core.ComputeInstance{
		{
			EndpointID: "ep-a", ProjectID: "p1", BranchID: "b1", ComputeID: "c-a", Phase: core.ComputePhaseRunning,
			PostgresAddr: net.JoinHostPort(ctlHost, "5432"), HTTPAddr: ctlAddr, StartedAt: started,
		},
		// A stale compute ID: not the endpoint's current compute.
		{
			EndpointID: "ep-old", ProjectID: "p1", BranchID: "b1", ComputeID: "c-old", Phase: core.ComputePhaseRunning,
			PostgresAddr: net.JoinHostPort(ctlHost, "5432"), HTTPAddr: ctlAddr,
		},
		{EndpointID: "ep-p2", ProjectID: "p2", ComputeID: "c-p2", Phase: core.ComputePhaseRunning, HTTPAddr: ctlAddr},
	}
	s, err := NewScraper(ScraperConfig{
		Targets:  func(context.Context) ([]control.TelemetryTarget, error) { return targets, nil },
		Computes: func(context.Context) ([]core.ComputeInstance, error) { return computes, nil },
		Exporter: NewExporter(ExporterConfig{AllowInsecure: true}),
		Sources:  sources, Log: quiet, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(stub.metrics) != 1 {
		t.Fatalf("%d metrics requests", len(stub.metrics))
	}
	if stub.headers[0].Get("X-Key") != "k1" {
		t.Errorf("headers: %v", stub.headers[0])
	}
	rms := stub.metrics[0].GetResourceMetrics()
	if len(rms) != 1 {
		t.Fatalf("resources: %v", rms)
	}
	res := resourceAttrs(rms[0].GetResource().GetAttributes())
	if res["project_id"] != "p1" || res["branch_id"] != "b1" || res["endpoint_id"] != "ep-a" || res["compute_id"] != "c-a" {
		t.Errorf("resource: %v", res)
	}
	got := map[string]*metricspb.Metric{}
	for _, sm := range rms[0].GetScopeMetrics() {
		for _, m := range sm.GetMetrics() {
			got[m.GetName()] = m
		}
	}
	for _, name := range []string{"compute_ctl_up", "compute_ctl_lfc_prewarms_total", "lfc_hits", "getpage_wait_seconds", "pg_stats_userdb"} {
		if got[name] == nil {
			t.Errorf("missing %s", name)
		}
	}
	for _, name := range []string{"compute_ctl_cplane_requests_total", "pageserver_requests_sent_total"} {
		if got[name] != nil {
			t.Errorf("%s not filtered", name)
		}
	}
	if sum := got["compute_ctl_lfc_prewarms_total"].GetSum(); !sum.GetIsMonotonic() || sum.GetDataPoints()[0].GetAsDouble() != 2 ||
		sum.GetDataPoints()[0].GetStartTimeUnixNano() != unixNano(started) || sum.GetDataPoints()[0].GetTimeUnixNano() != unixNano(now) {
		t.Errorf("counter: %v", sum)
	}
	h := got["getpage_wait_seconds"].GetHistogram().GetDataPoints()[0]
	if h.GetCount() != 10 || h.GetSum() != 0.5 || len(h.GetExplicitBounds()) != 2 ||
		h.GetBucketCounts()[0] != 5 || h.GetBucketCounts()[1] != 3 || h.GetBucketCounts()[2] != 2 {
		t.Errorf("histogram: %v", h)
	}
	if up := got["compute_ctl_up"].GetGauge().GetDataPoints()[0]; resourceAttrs(up.GetAttributes())["status"] != "running" {
		t.Errorf("gauge labels: %v", up)
	}

	// The point budget caps a compute's export.
	stub.metrics = nil
	s.cfg.MaxPoints = 3
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	points := 0
	for _, sm := range stub.metrics[0].GetResourceMetrics()[0].GetScopeMetrics() {
		for _, m := range sm.GetMetrics() {
			points += len(m.GetGauge().GetDataPoints()) + len(m.GetSum().GetDataPoints()) + len(m.GetHistogram().GetDataPoints())
		}
	}
	if points != 3 {
		t.Errorf("%d points with a budget of 3", points)
	}

	// A receiver error fails only that project's export.
	stub.status = http.StatusServiceUnavailable
	if err := s.Run(context.Background()); err != nil {
		t.Fatalf("run with a failing receiver: %v", err)
	}
}

func TestScraperBodyLimit(t *testing.T) {
	stub := newOTLPStub(t)
	host, port := exporterStub(t, "# TYPE lfc_hits gauge\nlfc_hits 1\n"+strings.Repeat("# filler\n", 1000))
	s, err := NewScraper(ScraperConfig{
		Targets: func(context.Context) ([]control.TelemetryTarget, error) {
			return []control.TelemetryTarget{{
				Export:    core.TelemetryExport{ProjectID: "p1", OTLPEndpoint: stub.base(), Metrics: true},
				Endpoints: []core.Endpoint{{ID: "ep-a", ProjectID: "p1", ComputeID: "c-a"}},
			}}, nil
		},
		Computes: func(context.Context) ([]core.ComputeInstance, error) {
			return []core.ComputeInstance{{EndpointID: "ep-a", ProjectID: "p1", ComputeID: "c-a", Phase: core.ComputePhaseRunning, PostgresAddr: net.JoinHostPort(host, "5432")}}, nil
		},
		Exporter:     NewExporter(ExporterConfig{AllowInsecure: true}),
		Sources:      []Source{{Name: "sql_exporter", Port: port, Path: "/metrics", Prefixes: []string{"lfc_"}}},
		MaxBodyBytes: 1024, Log: quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(stub.metrics) != 0 {
		t.Fatalf("an oversized scrape was exported: %v", stub.metrics)
	}
}

func TestParseSyslog(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		line, body, sev string
		num             logspb.SeverityNumber
		time            time.Time
		pid             string
	}{
		{
			line: `<131>1 2026-12-08T11:59:58.123456+00:00 compute-abc postgres 1234 - - [1-1] ERROR:  relation "x" does not exist`,
			body: `[1-1] ERROR:  relation "x" does not exist`, sev: "err", num: logspb.SeverityNumber_SEVERITY_NUMBER_ERROR,
			time: time.Date(2026, 12, 8, 11, 59, 58, 123456000, time.UTC), pid: "1234",
		},
		{
			line: `<134>1 2026-12-08T11:59:59Z h postgres 7 - [meta a="x]y" b="\"q\""] LOG:  duration: 1500.123 ms`,
			body: `LOG:  duration: 1500.123 ms`, sev: "info", num: logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
			time: time.Date(2026, 12, 8, 11, 59, 59, 0, time.UTC), pid: "7",
		},
		{line: "not syslog at all", body: "not syslog at all", time: now},
		{line: "<134>1 - h postgres - - - \ufeffhello \xff", body: "hello \ufffd", sev: "info", num: logspb.SeverityNumber_SEVERITY_NUMBER_INFO, time: now},
	} {
		rec := parseSyslog([]byte(tc.line), now)
		if got := rec.GetBody().GetStringValue(); got != tc.body {
			t.Errorf("%q: body %q, want %q", tc.line, got, tc.body)
		}
		if rec.GetSeverityText() != tc.sev || rec.GetSeverityNumber() != tc.num {
			t.Errorf("%q: severity %q %v", tc.line, rec.GetSeverityText(), rec.GetSeverityNumber())
		}
		if rec.GetTimeUnixNano() != unixNano(tc.time) || rec.GetObservedTimeUnixNano() != unixNano(now) {
			t.Errorf("%q: time %d", tc.line, rec.GetTimeUnixNano())
		}
		if attrs := resourceAttrs(rec.GetAttributes()); attrs["syslog.procid"] != tc.pid {
			t.Errorf("%q: attributes %v", tc.line, attrs)
		}
		if _, err := proto.Marshal(rec); err != nil {
			t.Errorf("%q: %v", tc.line, err)
		}
	}
}

func TestReceiver(t *testing.T) {
	stub := newOTLPStub(t)
	var mu sync.Mutex
	computes := []core.ComputeInstance{{
		EndpointID: "ep-a", ProjectID: "p1", BranchID: "b1", ComputeID: "c-a", Phase: core.ComputePhaseRunning,
		PostgresAddr: "127.0.0.1:5432",
	}}
	targets := []control.TelemetryTarget{{
		Export:    core.TelemetryExport{ProjectID: "p1", OTLPEndpoint: stub.base(), Logs: true},
		Headers:   map[string]string{"X-Key": "k1"},
		Endpoints: []core.Endpoint{{ID: "ep-a", ProjectID: "p1", BranchID: "b1", ComputeID: "c-a"}},
	}}
	r, err := NewReceiver(ReceiverConfig{
		Addr: "127.0.0.1:0",
		Targets: func(context.Context) ([]control.TelemetryTarget, error) {
			mu.Lock()
			defer mu.Unlock()
			return targets, nil
		},
		Computes: func(context.Context) ([]core.ComputeInstance, error) {
			mu.Lock()
			defer mu.Unlock()
			return computes, nil
		},
		Exporter: NewExporter(ExporterConfig{AllowInsecure: true}),
		Refresh:  time.Hour, FlushInterval: 20 * time.Millisecond, MaxLineBytes: 128, Log: quiet,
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
	lines := "<131>1 2026-12-08T11:59:58Z h postgres 42 - - ERROR:  boom\n" +
		"<134>1 2026-12-08T11:59:59Z h postgres 42 - - LOG:  " + strings.Repeat("x", 300) + "\r\n"
	if _, err := io.WriteString(conn, lines); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		stub.mu.Lock()
		defer stub.mu.Unlock()
		n := 0
		for _, l := range stub.logs {
			for _, rl := range l.GetResourceLogs() {
				for _, sl := range rl.GetScopeLogs() {
					n += len(sl.GetLogRecords())
				}
			}
		}
		return n == 2
	})
	stub.mu.Lock()
	rl := stub.logs[0].GetResourceLogs()[0]
	if res := resourceAttrs(rl.GetResource().GetAttributes()); res["project_id"] != "p1" || res["endpoint_id"] != "ep-a" || res["compute_id"] != "c-a" {
		t.Errorf("resource: %v", res)
	}
	if stub.headers[0].Get("X-Key") != "k1" {
		t.Errorf("headers: %v", stub.headers[0])
	}
	var recs []*logspb.LogRecord
	for _, l := range stub.logs {
		recs = append(recs, l.GetResourceLogs()[0].GetScopeLogs()[0].GetLogRecords()...)
	}
	stub.mu.Unlock()
	if recs[0].GetBody().GetStringValue() != "ERROR:  boom" || recs[0].GetSeverityNumber() != logspb.SeverityNumber_SEVERITY_NUMBER_ERROR {
		t.Errorf("first record: %v", recs[0])
	}
	// The long line was cut at MaxLineBytes.
	if n := len(recs[1].GetBody().GetStringValue()); n == 0 || n > 128 {
		t.Errorf("long line body: %d bytes", n)
	}

	// Once 127.0.0.1 belongs to another compute, the old connection is
	// closed at its next message.
	mu.Lock()
	computes[0].ComputeID = "c-b"
	targets[0].Endpoints[0].ComputeID = "c-b"
	mu.Unlock()
	if err := r.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "<134>1 - h postgres 42 - - LOG:  stale\n")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("connection of a replaced compute stays open")
	}
	_ = conn.Close()

	// A source that is no compute of an exporting project is refused.
	mu.Lock()
	computes[0].PostgresAddr = "10.9.9.9:5432"
	mu.Unlock()
	if err := r.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	conn, err = net.Dial("tcp", r.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("unknown source accepted")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
