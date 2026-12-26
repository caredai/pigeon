package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/caredai/pigeon/apps/server/internal/tenant"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/jobs"
	"github.com/caredai/pigeon/libs/neon/computespec"
)

// TenantTelemetryConfig configures the export of tenants' compute metrics
// and Postgres logs to their own OTLP receivers (architecture §4.6).
type TenantTelemetryConfig struct {
	// SecretsKey (PIGEON_SECRETS_KEY) is the base64 AES-256 key that
	// seals stored secrets such as export headers. Every process needs
	// the same key; without it, exports with headers are refused.
	SecretsKey string
	// MetricsInterval is how often the worker scrapes the computes of
	// projects that export metrics; 0 never.
	MetricsInterval time.Duration
	// LogsAddr is where the worker's syslog receiver listens, such as
	// ":10514"; empty runs none.
	LogsAddr string
	// LogsExportHost is that receiver as computes reach it (host:port).
	// Computes of projects that export logs get it as logs_export_host;
	// empty sends no compute's logs anywhere. It needs the neonvm
	// runtime: the Docker compute image runs no rsyslogd, and compute_ctl
	// fails to start without one.
	LogsExportHost string
	// LogsTLSCertFile and LogsTLSKeyFile enable TLS on the syslog receiver
	// (reloaded automatically when files change). LogsClientCAFile enables
	// client certificate authentication (mTLS) on the syslog receiver.
	LogsTLSCertFile  string
	LogsTLSKeyFile   string
	LogsClientCAFile string
	// LogsMaxPerSecond and LogsBurst bound per-project syslog ingestion
	// rate (defaults: 1000/s and 2000 burst; negative rate disables).
	LogsMaxPerSecond float64
	LogsBurst        int
	// AllowInsecure lets projects export to http receivers and to
	// private and loopback addresses: local stacks and tests only.
	AllowInsecure bool
}

func (t *TenantTelemetryConfig) validate(c *Config) []error {
	var errs []error
	if t.SecretsKey != "" {
		if _, err := crypto.ParseEnvelopeKey(t.SecretsKey); err != nil {
			errs = append(errs, fmt.Errorf("secrets key (PIGEON_SECRETS_KEY): %w", err))
		}
	}
	if c.Role.runsWorkers() && t.MetricsInterval != 0 && t.MetricsInterval < jobs.MinPeriodicInterval {
		errs = append(errs, fmt.Errorf("tenant metrics interval %s must be 0 (off) or at least %s", t.MetricsInterval, jobs.MinPeriodicInterval))
	}
	if t.LogsAddr != "" {
		if _, _, err := net.SplitHostPort(t.LogsAddr); err != nil {
			errs = append(errs, fmt.Errorf("tenant logs address (--tenant-logs-addr) %q: %w", t.LogsAddr, err))
		}
	}
	if (t.LogsTLSCertFile == "") != (t.LogsTLSKeyFile == "") {
		errs = append(errs, errors.New("tenant logs TLS needs both --tenant-logs-tls-cert-file and --tenant-logs-tls-key-file"))
	}
	if t.LogsTLSCertFile != "" && t.LogsAddr == "" {
		errs = append(errs, errors.New("tenant logs TLS needs --tenant-logs-addr"))
	}
	if t.LogsClientCAFile != "" && t.LogsTLSCertFile == "" {
		errs = append(errs, errors.New("tenant logs client CA (--tenant-logs-client-ca-file) needs --tenant-logs-tls-cert-file and --tenant-logs-tls-key-file"))
	}
	if t.LogsExportHost != "" {
		if err := computespec.ValidateHostPort(t.LogsExportHost); err != nil {
			errs = append(errs, fmt.Errorf("tenant logs export host (--tenant-logs-export-host): %w", err))
		}
		if c.Runtime != RuntimeNeonVM {
			errs = append(errs, errors.New("tenant logs export host (--tenant-logs-export-host) needs --runtime neonvm: Docker computes run no rsyslogd"))
		}
	}
	return errs
}

// secrets is the envelope that seals stored secrets, nil without a key.
// Validate has checked the key.
func (t *TenantTelemetryConfig) secrets() core.SecretBox {
	if t.SecretsKey == "" {
		return nil
	}
	env, err := crypto.ParseEnvelopeKey(t.SecretsKey)
	if err != nil {
		return nil
	}
	return env
}

func (t *TenantTelemetryConfig) serviceConfig(c *control.Config) {
	if box := t.secrets(); box != nil {
		c.Secrets = box
	}
	c.AllowInsecureTelemetry = t.AllowInsecure
}

// tenantTelemetry wires the worker's tenant metrics scraper (a periodic
// task) and log receiver (a background loop). svc returns the worker's
// Service, which exists only after the task list.
func tenantTelemetry(cfg TenantTelemetryConfig, p *process, svc func() *control.Service, rt core.ComputeRuntime, mp metric.MeterProvider, log *slog.Logger) ([]jobs.PeriodicTask, error) {
	if cfg.MetricsInterval == 0 && cfg.LogsAddr == "" {
		return nil, nil
	}
	exp := tenant.NewExporter(tenant.ExporterConfig{AllowInsecure: cfg.AllowInsecure})
	targets := func(ctx context.Context) ([]control.TelemetryTarget, error) { return svc().TelemetryTargets(ctx) }
	var tasks []jobs.PeriodicTask
	if cfg.MetricsInterval != 0 {
		s, err := tenant.NewScraper(tenant.ScraperConfig{
			Targets: targets, Computes: rt.ListComputes, Exporter: exp,
			Log: log, MeterProvider: mp,
		})
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, jobs.PeriodicTask{Name: "tenant_metrics", Interval: cfg.MetricsInterval, Run: s.Run})
	}
	if cfg.LogsAddr != "" {
		var logsTLS *tls.Config
		if cfg.LogsTLSCertFile != "" {
			clientAuth := tls.NoClientCert
			if cfg.LogsClientCAFile != "" {
				clientAuth = tls.RequireAndVerifyClientCert
			}
			st := &crypto.ServerTLS{
				CertFile:     cfg.LogsTLSCertFile,
				KeyFile:      cfg.LogsTLSKeyFile,
				ClientCAFile: cfg.LogsClientCAFile,
				ClientAuth:   clientAuth,
				OnReloadError: func(err error) {
					log.Warn("tenant logs: TLS files changed but did not load; keeping previous ones", "error", err)
				},
			}
			var err error
			if logsTLS, err = st.Config(); err != nil {
				return nil, fmt.Errorf("tenant logs TLS: %w", err)
			}
		}
		r, err := tenant.NewReceiver(tenant.ReceiverConfig{
			Addr: cfg.LogsAddr, Targets: targets, Computes: rt.ListComputes, Exporter: exp,
			TLSConfig: logsTLS, MaxLogsPerSecond: cfg.LogsMaxPerSecond, LogBurst: cfg.LogsBurst,
			Log: log, MeterProvider: mp,
		})
		if err != nil {
			return nil, err
		}
		// Bind now, so a taken port fails the start.
		if err := r.Listen(); err != nil {
			return nil, err
		}
		p.closers = append(p.closers, r.Close)
		p.background = append(p.background, func(ctx context.Context) {
			if err := r.Run(ctx); err != nil {
				log.Error("tenant log receiver stopped", "error", err)
			}
		})
	}
	return tasks, nil
}
