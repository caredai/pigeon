package tenant

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"go.opentelemetry.io/otel/metric"
	collmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

// Targets lists the projects that export telemetry
// (control.Service.TelemetryTargets).
type Targets func(ctx context.Context) ([]control.TelemetryTarget, error)

// Computes lists the runtime's computes (core.ComputeRuntime.ListComputes).
type Computes func(ctx context.Context) ([]core.ComputeInstance, error)

// ScraperConfig configures a Scraper. Zero limits take the defaults.
type ScraperConfig struct {
	Targets  Targets
	Computes Computes
	Exporter *Exporter
	// Sources default to DefaultSources.
	Sources []Source
	// Concurrency bounds the projects scraped and exported at once
	// (default 16).
	Concurrency int
	// ScrapeTimeout bounds one exporter scrape (default 5 s).
	ScrapeTimeout time.Duration
	// MaxBodyBytes bounds one exporter's response (default 4 MiB); a
	// larger one is cut off and fails.
	MaxBodyBytes int64
	// MaxPoints bounds the data points exported per compute and scrape
	// (default 5000); the rest are dropped.
	MaxPoints int
	// Retry configures the retries and the buffer of failed exports.
	Retry RetryConfig
	// Client scrapes the computes (default: a plain client). Computes are
	// on the platform network, which the tenant's receivers may not reach.
	Client        *http.Client
	Log           *slog.Logger
	MeterProvider metric.MeterProvider
	Now           func() time.Time
}

// Scraper scrapes the exporters of the running computes of every project
// that exports metrics and pushes the allowed families to the project's
// receiver, once per Run. A batch whose export fails is retried and kept,
// bounded, for the next runs on this replica.
type Scraper struct {
	cfg ScraperConfig
	m   *instruments
	out *outbox
}

// NewScraper returns a Scraper.
func NewScraper(cfg ScraperConfig) (*Scraper, error) {
	if cfg.Targets == nil || cfg.Computes == nil || cfg.Exporter == nil {
		return nil, errors.New("tenant: scraper needs Targets, Computes and an Exporter")
	}
	if cfg.Sources == nil {
		cfg.Sources = DefaultSources
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 16
	}
	if cfg.ScrapeTimeout <= 0 {
		cfg.ScrapeTimeout = 5 * time.Second
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 4 << 20
	}
	if cfg.MaxPoints <= 0 {
		cfg.MaxPoints = 5000
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	m, err := newInstruments(cfg.MeterProvider)
	if err != nil {
		return nil, err
	}
	return &Scraper{cfg: cfg, m: m, out: newOutbox(cfg.Retry, signalMetrics, MetricsPath, cfg.Exporter, m, cfg.Log, cfg.Now)}, nil
}

// projectScrape is one project's computes and receiver.
type projectScrape struct {
	target   control.TelemetryTarget
	computes []core.ComputeInstance
}

// Run scrapes every exporting project once. A failing scrape or export
// affects only its compute or project, which is logged and counted; Run
// fails only when the targets or computes cannot be listed.
func (s *Scraper) Run(ctx context.Context) error {
	targets, err := s.cfg.Targets(ctx)
	if err != nil {
		return fmt.Errorf("tenant: telemetry targets: %w", err)
	}
	var work []projectScrape
	exporting := map[string]bool{}
	for _, t := range targets {
		if !t.Export.Metrics {
			continue
		}
		exporting[t.Export.ProjectID] = true
		if t.Err != nil {
			// Its buffer stays until it expires: the headers may open
			// again.
			s.cfg.Log.WarnContext(ctx, "tenant metrics: export skipped", "project_id", t.Export.ProjectID, "error", t.Err)
			s.m.export(ctx, signalMetrics, resultError)
			continue
		}
		work = append(work, projectScrape{target: t})
	}
	s.out.retain(ctx, func(pid string) bool { return exporting[pid] })
	if len(work) == 0 {
		return nil
	}
	computes, err := s.cfg.Computes(ctx)
	if err != nil {
		return fmt.Errorf("tenant: list computes: %w", err)
	}
	running := runningComputes(computes)
	for i := range work {
		for _, ep := range work[i].target.Endpoints {
			if c, ok := running[ep.ID]; ok && c.ComputeID == ep.ComputeID && c.ProjectID == ep.ProjectID {
				work[i].computes = append(work[i].computes, c)
			}
		}
	}

	sem := make(chan struct{}, s.cfg.Concurrency)
	var wg sync.WaitGroup
	for _, w := range work {
		if len(w.computes) == 0 && !s.out.pending(w.target.Export.ProjectID) {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		}
		wg.Go(func() {
			defer func() { <-sem }()
			s.project(ctx, &w)
		})
	}
	wg.Wait()
	return nil
}

// runningComputes indexes the running computes by endpoint.
func runningComputes(cs []core.ComputeInstance) map[string]core.ComputeInstance {
	out := map[string]core.ComputeInstance{}
	for _, c := range cs {
		if c.Phase == core.ComputePhaseRunning && c.EndpointID != "" {
			out[c.EndpointID] = c
		}
	}
	return out
}

// project scrapes one project's computes and exports the result.
func (s *Scraper) project(ctx context.Context, w *projectScrape) {
	req := &collmetricspb.ExportMetricsServiceRequest{}
	extraAttrs := w.target.Export.ResourceAttributes
	for i := range w.computes {
		c := &w.computes[i]
		rm := &metricspb.ResourceMetrics{Resource: instanceResource(c, extraAttrs)}
		budget := s.cfg.MaxPoints
		for j := range s.cfg.Sources {
			src := &s.cfg.Sources[j]
			if budget <= 0 {
				s.m.scrape(ctx, src.Name, resultTruncated)
				continue
			}
			sm, err := s.scrape(ctx, c, src, &budget)
			switch {
			case err != nil:
				s.cfg.Log.DebugContext(ctx, "tenant metrics: scrape failed",
					"project_id", c.ProjectID, "endpoint_id", c.EndpointID, "source", src.Name, "error", err)
				s.m.scrape(ctx, src.Name, resultError)
				continue
			case budget <= 0:
				s.m.scrape(ctx, src.Name, resultTruncated)
			default:
				s.m.scrape(ctx, src.Name, resultOK)
			}
			if len(sm.Metrics) > 0 {
				rm.ScopeMetrics = append(rm.ScopeMetrics, sm)
			}
		}
		if len(rm.ScopeMetrics) > 0 {
			req.ResourceMetrics = append(req.ResourceMetrics, rm)
		}
	}
	e := &w.target.Export
	if len(req.ResourceMetrics) > 0 {
		if err := s.out.add(ctx, e.ProjectID, req); err != nil {
			s.cfg.Log.WarnContext(ctx, "tenant metrics: encode failed", "project_id", e.ProjectID, "error", err)
		}
	}
	// Buffered batches go first, oldest first; a held-back project's
	// batch waits in the buffer.
	s.out.send(ctx, e.ProjectID, dest{endpoint: e.OTLPEndpoint, protocol: e.Protocol, headers: w.target.Headers})
}

// scrape reads one exporter of c and converts its allowed families.
func (s *Scraper) scrape(ctx context.Context, c *core.ComputeInstance, src *Source, budget *int) (*metricspb.ScopeMetrics, error) {
	addr := c.HTTPAddr
	if src.Port != 0 {
		host, _, err := net.SplitHostPort(c.PostgresAddr)
		if err != nil {
			return nil, fmt.Errorf("postgres address %q: %w", c.PostgresAddr, err)
		}
		addr = net.JoinHostPort(host, strconv.Itoa(src.Port))
	}
	if addr == "" {
		return nil, errors.New("no address")
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.ScrapeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+src.Path, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", string(expfmt.NewFormat(expfmt.TypeTextPlain)))
	resp, err := s.cfg.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body := &limitedReader{r: resp.Body, n: s.cfg.MaxBodyBytes}
	p := expfmt.NewTextParser(model.UTF8Validation)
	families, err := p.TextToMetricFamilies(body)
	if body.exceeded {
		return nil, fmt.Errorf("response above %d bytes", s.cfg.MaxBodyBytes)
	}
	if err != nil {
		return nil, err
	}
	now := unixNano(s.cfg.Now())
	start := unixNano(c.StartedAt)
	sm := &metricspb.ScopeMetrics{Scope: &commonpb.InstrumentationScope{Name: "pigeon/" + src.Name}}
	names := make([]string, 0, len(families))
	for name := range families {
		if src.allows(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if *budget <= 0 {
			break
		}
		if m, _ := convertFamily(families[name], start, now, budget); m != nil {
			sm.Metrics = append(sm.Metrics, m)
		}
	}
	return sm, nil
}

// limitedReader reads at most n bytes and records whether there was
// more.
type limitedReader struct {
	r        io.Reader
	n        int64
	exceeded bool
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		var one [1]byte
		if k, _ := l.r.Read(one[:]); k > 0 {
			l.exceeded = true
		}
		return 0, io.EOF
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	k, err := l.r.Read(p)
	l.n -= int64(k)
	return k, err
}
