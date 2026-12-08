package computespec

// The postgresql.conf settings every compute gets. compute_ctl writes only
// what the spec carries (compute_tools/src/config.rs); Neon's control
// plane fills spec.cluster.settings from the compute image's manifest
// (compute/manifest.yaml, pg_settings), and without them PostgreSQL
// listens only on localhost, does not load neon, and has no WAL
// backpressure. Taken from ../neon compute/manifest.yaml at 632cde7f1
// (checked 2026-12-08). User settings override these, except the names in
// reservedSettings.

// PreloadLibraries is the shared_preload_libraries value of every compute.
// The manifest leaves it to the control plane; neon_local sets the same
// value (control_plane/src/endpoint.rs).
const PreloadLibraries = "neon"

// commonSettings is pg_settings.common, plus shared_preload_libraries and
// per_version["17"].common (io_combine_limit), which Pigeon applies to
// PostgreSQL 19 as well: the manifest has no entry for 19 yet.
// hot_standby is left out: compute_ctl writes it for replicas and static
// computes, and PostgreSQL ignores it on a primary.
var commonSettings = map[string]string{
	"client_connection_check_interval":    "60000",
	"effective_io_concurrency":            "20",
	"maintenance_io_concurrency":          "100",
	"fsync":                               "off",
	"idle_in_transaction_session_timeout": "300000",
	"listen_addresses":                    "*",
	"log_connections":                     "on",
	"log_disconnections":                  "on",
	"log_temp_files":                      "1048576",
	"log_error_verbosity":                 "terse",
	"log_min_error_statement":             "panic",
	"max_connections":                     "100",
	"max_replication_flush_lag":           "10GB",
	"max_replication_slots":               "10",
	"max_replication_write_lag":           "500MB",
	"max_wal_senders":                     "10",
	"max_wal_size":                        "1024",
	"wal_keep_size":                       "0",
	"wal_level":                           "replica",
	"wal_log_hints":                       "off",
	"wal_sender_timeout":                  "10000",
	"neon.unstable_extensions":            "rag,rag_bge_small_en_v15,rag_jina_reranker_v1_tiny_en,pg_mooncake,anon",
	"neon.protocol_version":               "3",
	"password_encryption":                 "scram-sha-256",
	"restart_after_crash":                 "off",
	"superuser_reserved_connections":      "7",
	"synchronous_standby_names":           "walproposer",
	"shared_preload_libraries":            PreloadLibraries,
	"io_combine_limit":                    "1",
}

// replicaSettings is per_version["17"].replica, for read replicas and
// static computes.
var replicaSettings = map[string]string{
	"recovery_prefetch": "off",
}

// baseSettings returns the default settings for a compute in mode m.
func baseSettings(m ModeKind) map[string]string {
	out := make(map[string]string, len(commonSettings)+len(replicaSettings))
	for k, v := range commonSettings {
		out[k] = v
	}
	if m != ModePrimary {
		for k, v := range replicaSettings {
			out[k] = v
		}
	}
	return out
}
