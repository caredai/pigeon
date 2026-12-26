package tenant

import (
	"slices"
	"strings"
)

// A Source is one Prometheus exporter of a compute and the metric
// families tenants receive from it.
type Source struct {
	// Name identifies the source in Pigeon's own metrics and in the
	// exported instrumentation scope ("pigeon/<name>").
	Name string
	// Port is the exporter's port on the compute's host; 0 means
	// compute_ctl's external HTTP server (ComputeInstance.HTTPAddr).
	Port int
	// Path is the scrape path.
	Path string
	// Names are exported metric family names; Prefixes export every
	// family that starts with one of them.
	Names    []string
	Prefixes []string
}

// allows reports whether the family is exported.
func (s *Source) allows(family string) bool {
	if slices.Contains(s.Names, family) {
		return true
	}
	for _, p := range s.Prefixes {
		if strings.HasPrefix(family, p) {
			return true
		}
	}
	return false
}

// DefaultSources are the exporters of the Neon compute image, as of neon
// fa504217c (checked 2026-12-08):
//
//   - compute_ctl's external server (:3080) serves /metrics without
//     authentication (compute_tools/src/http/server.rs); its tenant-facing
//     families are in compute_tools/src/metrics.rs.
//   - sql_exporter with the neon_collector on :9399
//     (compute/vm-image-spec-bookworm.yaml, compute/etc/neon_collector.jsonnet,
//     the metric names in compute/etc/sql_exporter/*.libsonnet). The
//     autoscaling collector on :9499 is internal and not scraped.
//   - postgres_exporter on :9187, started with --no-collector.database.
//   - pgbouncer_exporter on :9127.
//
// The lists leave out families that describe Neon internals
// (pageserver request and connection counters, LSNs, the control-plane
// request counters) or that would leak platform details.
var DefaultSources = []Source{
	{
		Name: "compute_ctl", Path: "/metrics",
		Names: []string{
			"compute_ctl_up", "compute_pg_current_downtime_ms", "compute_pg_downtime_ms_total",
		},
		Prefixes: []string{"compute_ctl_lfc_"},
	},
	{
		Name: "sql_exporter", Port: 9399, Path: "/metrics",
		Names: []string{
			"checkpoints_req", "checkpoints_timed",
			"compute_backpressure_throttling_seconds_total",
			"compute_logical_snapshot_files", "compute_logical_snapshots_bytes",
			"compute_max_connections",
			"compute_pg_oldest_frozen_xid_age", "compute_pg_oldest_mxid_age",
			"compute_subscriptions_count",
			"connection_counts", "db_total_size", "max_cluster_size",
			"pg_stats_userdb",
			"replication_delay_bytes", "replication_delay_seconds",
			"retained_wal", "wal_is_lost",
		},
		Prefixes: []string{"lfc_", "file_cache_read_wait_seconds", "file_cache_write_wait_seconds", "getpage_wait_seconds"},
	},
	{
		Name: "postgres_exporter", Port: 9187, Path: "/metrics",
		Names: []string{"pg_up", "pg_postmaster_start_time_seconds"},
		Prefixes: []string{
			"pg_stat_database_", "pg_stat_activity_", "pg_locks_", "pg_replication_",
			"pg_stat_bgwriter_", "pg_stat_checkpointer_", "pg_stat_wal_",
		},
	},
	{
		Name: "pgbouncer_exporter", Port: 9127, Path: "/metrics",
		Prefixes: []string{"pgbouncer_"},
	},
	{
		// Host-level metrics exposed by Vector in vm-builder NeonVM images
		// (neon-autoscaling pkg/agent/config.go). Unavailable on Docker
		// computes, where a failed scrape is silently skipped.
		Name: "host_metrics", Port: 9100, Path: "/metrics",
		Prefixes: []string{
			"host_cpu_", "host_load", "host_memory_", "host_filesystem_", "host_disk_", "host_network_",
		},
	},
}
