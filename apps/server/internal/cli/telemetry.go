package cli

import (
	"time"

	"github.com/spf13/pflag"

	"github.com/caredai/pigeon/apps/server/internal/app"
)

// addTenantTelemetryFlags adds the flags of the tenant telemetry export
// (architecture §4.6). PIGEON_SECRETS_KEY is read in PreRunE.
func addTenantTelemetryFlags(f *pflag.FlagSet, cfg *app.Config) {
	t := &cfg.TenantTelemetry
	f.DurationVar(&t.MetricsInterval, "tenant-metrics-interval", time.Minute, "how often the worker scrapes the computes of projects that export metrics and pushes them to their OTLP receivers (0: never)")
	f.StringVar(&t.LogsAddr, "tenant-logs-addr", "", "address of the worker's syslog receiver for compute Postgres logs, e.g. :10514 (empty: none)")
	f.StringVar(&t.LogsExportHost, "tenant-logs-export-host", "", "that receiver as computes reach it, host:port; computes of projects that export logs forward there (needs --runtime neonvm; empty: off)")
	f.StringVar(&t.LogsTLSCertFile, "tenant-logs-tls-cert-file", "", "TLS certificate (PEM) for --tenant-logs-addr; reloaded when the file changes")
	f.StringVar(&t.LogsTLSKeyFile, "tenant-logs-tls-key-file", "", "TLS private key (PEM) for --tenant-logs-addr")
	f.StringVar(&t.LogsClientCAFile, "tenant-logs-client-ca-file", "", "CA bundle (PEM) that authenticates syslog client certificates (mTLS) on --tenant-logs-addr")
	f.Float64Var(&t.LogsMaxPerSecond, "tenant-logs-max-per-second", 1000, "maximum sustained syslog lines per second per project (-1: unlimited)")
	f.IntVar(&t.LogsBurst, "tenant-logs-burst", 2000, "maximum burst syslog lines per project")
	f.BoolVar(&t.AllowInsecure, "tenant-telemetry-allow-insecure", false, "let projects export to http receivers and to private or loopback addresses (local stacks only)")
}
