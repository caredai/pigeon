// Package tenant is the tenant telemetry pipeline (architecture §4.6): it
// scrapes the exporters of running computes and receives their Postgres
// logs, and exports both, per project, to the OTLP/HTTP receiver the
// project configured (pigeon.project.v1.TelemetryService).
//
// Metrics are pushed as OTLP protobuf built directly from the scraped
// Prometheus samples, not through an OTel SDK MeterProvider: the samples
// are already aggregated by the exporters (cumulative counters,
// histograms) and keep their own timestamps, and a MeterProvider per
// project would need its own lifecycle, readers and cardinality limits for
// data Pigeon only forwards. The SDK stays reserved for Pigeon's own
// telemetry (internal/telemetry).
package tenant

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/core"
)

// ErrForbiddenAddress is returned when a receiver resolves to an address
// tenants may not reach: loopback, private, link-local, CGNAT, multicast
// or unspecified.
var ErrForbiddenAddress = errors.New("tenant: OTLP receiver address not allowed")

// ExporterConfig configures an Exporter.
type ExporterConfig struct {
	// AllowInsecure allows http receivers and receivers at private and
	// loopback addresses, for local stacks and tests. Without it, only
	// https receivers on public addresses are reached, so a tenant cannot
	// make the worker call into the platform network.
	AllowInsecure bool
	// Timeout bounds one export request (default 10 s).
	Timeout time.Duration
	// Transport, if set, replaces the guarded transport (tests).
	Transport http.RoundTripper
}

// Exporter posts tenant telemetry (OTLP/HTTP, OTLP/gRPC, or Datadog Intake)
// to tenants' receivers.
type Exporter struct {
	client        *http.Client
	h2cClient     *http.Client
	allowInsecure bool
}

// NewExporter returns an Exporter.
func NewExporter(cfg ExporterConfig) *Exporter {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	rt := cfg.Transport
	var h2cRT http.RoundTripper
	if rt == nil {
		d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
		if !cfg.AllowInsecure {
			d.Control = guardAddress
		}
		rt = &http.Transport{
			// No proxy: a proxy would dial on the tenant's behalf and
			// bypass the address guard.
			Proxy:                 nil,
			DialContext:           d.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          256,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: cfg.Timeout,
		}
		if cfg.AllowInsecure {
			protos := new(http.Protocols)
			protos.SetUnencryptedHTTP2(true)
			h2cRT = &http.Transport{
				Proxy:                 nil,
				DialContext:           d.DialContext,
				Protocols:             protos,
				MaxIdleConns:          64,
				MaxIdleConnsPerHost:   4,
				IdleConnTimeout:       90 * time.Second,
				ResponseHeaderTimeout: cfg.Timeout,
			}
		}
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	mainClient := &http.Client{
		Transport: rt,
		Timeout:   cfg.Timeout,
		// A redirect could point at a forbidden address or carry the
		// tenant's headers elsewhere.
		CheckRedirect: noRedirect,
	}
	h2cClient := mainClient
	if h2cRT != nil {
		h2cClient = &http.Client{
			Transport:     h2cRT,
			Timeout:       cfg.Timeout,
			CheckRedirect: noRedirect,
		}
	}
	return &Exporter{
		client:        mainClient,
		h2cClient:     h2cClient,
		allowInsecure: cfg.AllowInsecure,
	}
}

// guardAddress refuses connections to addresses tenants may not reach. It
// runs after name resolution, on the address actually dialled, so DNS
// cannot smuggle a private address past it.
func guardAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrForbiddenAddress, host)
	}
	if !publicAddr(ip) {
		return fmt.Errorf("%w: %s", ErrForbiddenAddress, ip)
	}
	return nil
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
}

// Signal paths under an OTLP/HTTP base URL.
const (
	MetricsPath = "/v1/metrics"
	LogsPath    = "/v1/logs"
)

// maxResponse is how much of a receiver's response is read.
const maxResponse = 64 << 10

// Post sends m to base+path over OTLP/HTTP with the tenant's headers. It
// fails on any non-2xx response; OTLP partial-success details are ignored.
// Errors name the receiver's host, never its headers; a failed request
// returns an *ExportError that says whether it may be retried.
func (e *Exporter) Post(ctx context.Context, base string, headers map[string]string, path string, m proto.Message) error {
	return e.PostProtocol(ctx, core.TelemetryProtocolOTLPHTTP, base, headers, path, m)
}

// PostProtocol sends m to base using the configured wire protocol.
func (e *Exporter) PostProtocol(ctx context.Context, protocol core.TelemetryProtocol, base string, headers map[string]string, path string, m proto.Message) error {
	body, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	return e.postProtocol(ctx, protocol, base, headers, path, body)
}

// postProtocol dispatches an encoded OTLP protobuf payload to the target
// protocol.
func (e *Exporter) postProtocol(ctx context.Context, protocol core.TelemetryProtocol, base string, headers map[string]string, path string, body []byte) error {
	switch protocol.Effective() {
	case core.TelemetryProtocolOTLPGRPC:
		return e.postGRPC(ctx, base, headers, path, body)
	case core.TelemetryProtocolDatadog:
		return e.postDatadog(ctx, base, headers, path, body)
	default:
		return e.post(ctx, base, headers, path, body)
	}
}

// post sends an encoded OTLP/HTTP request.
func (e *Exporter) post(ctx context.Context, base string, headers map[string]string, path string, body []byte) error {
	_, err := e.postRaw(ctx, e.client, base, headers, path, "application/x-protobuf", nil, body)
	return err
}

// postRaw performs the guarded HTTP POST shared by OTLP/HTTP, OTLP/gRPC and
// Datadog Intake. It drains the response body so trailers are populated and
// returns the HTTP response headers+trailers on 2xx.
func (e *Exporter) postRaw(ctx context.Context, client *http.Client, base string, headers map[string]string, path, contentType string, extraHeaders map[string]string, body []byte) (*http.Response, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("tenant: OTLP endpoint: %w", err)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !e.allowInsecure) {
		return nil, fmt.Errorf("tenant: OTLP endpoint scheme %q not allowed", u.Scheme)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(base, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "pigeon-tenant-telemetry")
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			// url.Error repeats the URL; keep only the cause.
			err = ue.Err
		}
		// A refused address stays refused; any other transport failure
		// (refused or reset connection, timeout, DNS) may pass.
		return nil, &ExportError{Host: u.Host, Path: path, Err: err, retryable: !errors.Is(err, ErrForbiddenAddress)}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode/100 != 2 {
		ee := &ExportError{Host: u.Host, Path: path, Status: resp.StatusCode}
		switch resp.StatusCode {
		// The retryable codes of the OTLP/HTTP specification.
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			ee.retryable = true
			ee.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		}
		return nil, ee
	}
	return resp, nil
}

// ExportError is a failed OTLP export request.
type ExportError struct {
	Host string
	Path string
	// Status is the HTTP status, 0 when no response arrived.
	Status int
	// RetryAfter is the receiver's Retry-After, 0 if none.
	RetryAfter time.Duration
	// Err is the transport error when no response arrived.
	Err       error
	retryable bool
}

func (e *ExportError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("tenant: OTLP %s to %s: HTTP %d", e.Path, e.Host, e.Status)
	}
	return fmt.Sprintf("tenant: OTLP %s to %s: %v", e.Path, e.Host, e.Err)
}

func (e *ExportError) Unwrap() error { return e.Err }

// Retryable reports whether the same request may succeed later: transport
// failures other than a refused address, and HTTP 429, 502, 503 and 504.
func (e *ExportError) Retryable() bool { return e.retryable }

// maxRetryAfter caps a receiver's Retry-After.
const maxRetryAfter = time.Hour

// parseRetryAfter reads a Retry-After value, in seconds or as an HTTP
// date, and returns 0 when there is none or it does not parse.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	var d time.Duration
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		d = time.Duration(min(max(n, 0), int64(maxRetryAfter/time.Second))) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	return min(max(d, 0), maxRetryAfter)
}

// Get fetches a tenant-supplied URL, such as a Data API's JSON Web Key Set,
// through the same address guard, and fails if the body exceeds limit
// bytes.
func (e *Exporter) Get(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("tenant: URL: %w", err)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !e.allowInsecure) {
		return nil, fmt.Errorf("tenant: URL scheme %q not allowed", u.Scheme)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "pigeon")
	resp, err := e.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("tenant: GET %s: %w", u.Host, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tenant: GET %s: HTTP %d", u.Host, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("tenant: GET %s: %w", u.Host, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("tenant: GET %s: response exceeds %d bytes", u.Host, limit)
	}
	return b, nil
}
