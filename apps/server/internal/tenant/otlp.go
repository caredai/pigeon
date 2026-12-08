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
	"strings"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"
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

// Exporter posts OTLP/HTTP protobuf requests to tenants' receivers.
type Exporter struct {
	client        *http.Client
	allowInsecure bool
}

// NewExporter returns an Exporter.
func NewExporter(cfg ExporterConfig) *Exporter {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	rt := cfg.Transport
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
	}
	return &Exporter{
		client: &http.Client{
			Transport: rt,
			Timeout:   cfg.Timeout,
			// A redirect could point at a forbidden address or carry the
			// tenant's headers elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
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

// Post sends m to base+path with the tenant's headers. It fails on any
// non-2xx response; OTLP partial-success details are ignored. Errors name
// the receiver's host, never its headers.
func (e *Exporter) Post(ctx context.Context, base string, headers map[string]string, path string, m proto.Message) error {
	u, err := url.Parse(base)
	if err != nil {
		return fmt.Errorf("tenant: OTLP endpoint: %w", err)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !e.allowInsecure) {
		return fmt.Errorf("tenant: OTLP endpoint scheme %q not allowed", u.Scheme)
	}
	body, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(base, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("User-Agent", "pigeon-tenant-telemetry")
	resp, err := e.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			// url.Error repeats the URL; keep only the cause.
			err = ue.Err
		}
		return fmt.Errorf("tenant: OTLP %s to %s: %w", path, u.Host, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("tenant: OTLP %s to %s: HTTP %d", path, u.Host, resp.StatusCode)
	}
	return nil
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
