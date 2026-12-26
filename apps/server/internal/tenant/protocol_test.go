package tenant

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

func TestOTLPGRPCExport(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotCT, gotAuth string
	var gotMetrics collmetricspb.ExportMetricsServiceRequest
	grpcStatus := "0"

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = r.URL.Path
		gotCT = r.Header.Get("Content-Type")
		gotAuth = r.Header.Get("Authorization")
		st := grpcStatus
		mu.Unlock()
		if len(body) < 5 {
			t.Errorf("short gRPC frame: %d bytes", len(body))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n := binary.BigEndian.Uint32(body[1:5])
		if int(n) != len(body)-5 {
			t.Errorf("frame length mismatch: header %d, body %d", n, len(body)-5)
		}
		mu.Lock()
		_ = proto.Unmarshal(body[5:], &gotMetrics)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/grpc+proto")
		w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
		w.WriteHeader(http.StatusOK)
		w.Header().Set("Grpc-Status", st)
		if st != "0" {
			w.Header().Set("Grpc-Message", "backend unavailable")
		}
	}))
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	defer srv.Close()

	exp := NewExporter(ExporterConfig{AllowInsecure: true})
	req := &collmetricspb.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("project_id", "p-grpc")}},
		}},
	}
	if err := exp.PostProtocol(context.Background(), core.TelemetryProtocolOTLPGRPC, srv.URL, map[string]string{"Authorization": "Bearer abc"}, MetricsPath, req); err != nil {
		t.Fatalf("otlp_grpc export: %v", err)
	}
	if gotPath != grpcMetricsPath || gotCT != "application/grpc+proto" || gotAuth != "Bearer abc" {
		t.Errorf("got path=%q ct=%q auth=%q", gotPath, gotCT, gotAuth)
	}
	if len(gotMetrics.GetResourceMetrics()) != 1 {
		t.Errorf("unmarshaled metrics = %+v", gotMetrics.GetResourceMetrics())
	}

	// UNAVAILABLE (14) must be retryable; PERMISSION_DENIED (7) must not.
	mu.Lock()
	grpcStatus = "14"
	mu.Unlock()
	err := exp.PostProtocol(context.Background(), core.TelemetryProtocolOTLPGRPC, srv.URL, nil, MetricsPath, req)
	var ee *ExportError
	if !errors.As(err, &ee) || !ee.Retryable() {
		t.Errorf("gRPC 14: got %v, want retryable ExportError", err)
	}

	mu.Lock()
	grpcStatus = "7"
	mu.Unlock()
	err = exp.PostProtocol(context.Background(), core.TelemetryProtocolOTLPGRPC, srv.URL, nil, MetricsPath, req)
	if !errors.As(err, &ee) || ee.Retryable() {
		t.Errorf("gRPC 7: got %v, want non-retryable ExportError", err)
	}
}

func TestDatadogExportMetricsAndLogs(t *testing.T) {
	var mu sync.Mutex
	var gotSeries ddSeriesPayload
	var gotLogs []ddLogEntry
	var gotAPIKey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		gotAPIKey = r.Header.Get("DD-API-KEY")
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content-type = %q", r.Header.Get("Content-Type"))
		}
		switch r.URL.Path {
		case datadogMetricsPath:
			if err := json.Unmarshal(body, &gotSeries); err != nil {
				t.Errorf("metrics json: %v", err)
			}
		case datadogLogsPath:
			if err := json.Unmarshal(body, &gotLogs); err != nil {
				t.Errorf("logs json: %v", err)
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	exp := NewExporter(ExporterConfig{AllowInsecure: true})
	headers := map[string]string{"DD-API-KEY": "dd-test-key"}
	ts := uint64(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC).UnixNano())
	mreq := &collmetricspb.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				strAttr("project_id", "p1"), strAttr("endpoint_id", "ep-1"),
			}},
			ScopeMetrics: []*metricspb.ScopeMetrics{{
				Metrics: []*metricspb.Metric{{
					Name: "lfc_hits",
					Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
						DataPoints: []*metricspb.NumberDataPoint{{
							TimeUnixNano: ts,
							Value:        &metricspb.NumberDataPoint_AsDouble{AsDouble: 42},
						}},
					}},
				}},
			}},
		}},
	}
	if err := exp.PostProtocol(context.Background(), core.TelemetryProtocolDatadog, srv.URL, headers, MetricsPath, mreq); err != nil {
		t.Fatalf("datadog metrics: %v", err)
	}
	if gotAPIKey != "dd-test-key" || len(gotSeries.Series) != 1 || gotSeries.Series[0].Metric != "lfc_hits" || gotSeries.Series[0].Points[0].Value != 42 {
		t.Errorf("datadog series = %+v (key=%q)", gotSeries, gotAPIKey)
	}

	lreq := &collogspb.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				strAttr("project_id", "p1"), strAttr("endpoint_id", "ep-1"), strAttr("compute_id", "c-1"),
			}},
			ScopeLogs: []*logspb.ScopeLogs{{
				LogRecords: []*logspb.LogRecord{{
					TimeUnixNano: ts,
					SeverityText: "err",
					Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "ERROR: division by zero"}},
				}},
			}},
		}},
	}
	if err := exp.PostProtocol(context.Background(), core.TelemetryProtocolDatadog, srv.URL, headers, LogsPath, lreq); err != nil {
		t.Fatalf("datadog logs: %v", err)
	}
	if len(gotLogs) != 1 || gotLogs[0].Service != "ep-1" || gotLogs[0].Hostname != "c-1" || gotLogs[0].Status != "err" || gotLogs[0].Message != "ERROR: division by zero" {
		t.Errorf("datadog logs = %+v", gotLogs)
	}
}

func selfSignedTLSConfig(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	srvTLS := &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS13,
	}
	cliTLS := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}
	return srvTLS, cliTLS
}

func TestSyslogTLSSecondaryIPAndRateLimit(t *testing.T) {
	stub := newOTLPStub(t)
	srvTLS, cliTLS := selfSignedTLSConfig(t)

	// Primary address is an unrelated extraNetwork IP; SecondaryIP is 127.0.0.1
	// so loopback traffic is admitted via SecondaryIP.
	targets := []control.TelemetryTarget{{
		Export:    core.TelemetryExport{ProjectID: "p1", OTLPEndpoint: stub.base(), Logs: true},
		Endpoints: []core.Endpoint{{ID: "ep-1", ProjectID: "p1", ComputeID: "c-1", State: core.ComputeActive}},
	}}
	computes := []core.ComputeInstance{{
		EndpointID: "ep-1", ProjectID: "p1", BranchID: "b1", ComputeID: "c-1",
		Phase: core.ComputePhaseRunning, PostgresAddr: "10.99.0.5:5432", SecondaryIP: "127.0.0.1",
	}}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	r, err := NewReceiver(ReceiverConfig{
		Addr:             "127.0.0.1:0",
		Targets:          func(context.Context) ([]control.TelemetryTarget, error) { return targets, nil },
		Computes:         func(context.Context) ([]core.ComputeInstance, error) { return computes, nil },
		Exporter:         NewExporter(ExporterConfig{AllowInsecure: true}),
		TLSConfig:        srvTLS,
		MaxLogsPerSecond: 1,
		LogBurst:         3, // allow only 3 records at fixed timestamp
		FlushInterval:    50 * time.Millisecond,
		Log:              quiet,
		Now:              func() time.Time { return now },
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

	// Wait briefly for initial refresh.
	time.Sleep(50 * time.Millisecond)

	conn, err := tls.Dial("tcp", r.Addr().String(), cliTLS)
	if err != nil {
		t.Fatalf("tls dial syslog receiver: %v", err)
	}
	// Send 10 log lines at the same fixed clock tick; burst=3 must cap delivered records to 3.
	for range 10 {
		if _, err := io.WriteString(conn, "<134>1 2026-12-22T12:00:00Z pg postgres 123 - - hello tls\n"); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.Close()

	// Wait for flush and stop.
	time.Sleep(150 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	stub.mu.Lock()
	defer stub.mu.Unlock()
	total := 0
	for _, req := range stub.logs {
		for _, rl := range req.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				total += len(sl.GetLogRecords())
			}
		}
	}
	if total != 3 {
		t.Errorf("delivered %d log records through TLS+SecondaryIP+rate-limit, want 3", total)
	}
}

func TestPGSyslogReassemblyAndCustomResourceAttrs(t *testing.T) {
	reasm := &pgSyslogReassembler{maxBytes: 4096}
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	lines := []string{
		`<134>1 2026-12-26T08:00:00Z pg postgres 42 - - [7-1] ERROR: syntax error`,
		`<134>1 2026-12-26T08:00:00Z pg postgres 42 - - [7-2] DETAIL: near "FROM"`,
		`<134>1 2026-12-26T08:00:00Z pg postgres 42 - - [7-3] STATEMENT: SELECT FROM`,
		`<134>1 2026-12-26T08:00:01Z pg postgres 42 - - [8-1] LOG: checkpoint complete`,
		`<134>1 2026-12-26T08:00:02Z pg postgres 42 - - plain message`,
	}
	var out []*logspb.LogRecord
	for _, l := range lines {
		out = append(out, reasm.push(parseSyslog([]byte(l), now))...)
	}
	out = append(out, reasm.flushAll()...)
	if len(out) != 3 {
		t.Fatalf("got %d reassembled records, want 3", len(out))
	}
	wantFirst := "ERROR: syntax error\nDETAIL: near \"FROM\"\nSTATEMENT: SELECT FROM"
	if got := out[0].GetBody().GetStringValue(); got != wantFirst {
		t.Errorf("record 0 = %q, want %q", got, wantFirst)
	}
	if got := out[1].GetBody().GetStringValue(); got != "LOG: checkpoint complete" {
		t.Errorf("record 1 = %q", got)
	}
	if got := out[2].GetBody().GetStringValue(); got != "plain message" {
		t.Errorf("record 2 = %q", got)
	}

	res := instanceResource(&core.ComputeInstance{
		ProjectID: "p1", BranchID: "b1", EndpointID: "ep1", ComputeID: "c1",
	}, map[string]string{"env": "prod", "team": "core"})
	attrs := resourceAttrs(res.GetAttributes())
	if attrs["env"] != "prod" || attrs["team"] != "core" || attrs["project_id"] != "p1" {
		t.Errorf("resource attrs = %v", attrs)
	}
}
