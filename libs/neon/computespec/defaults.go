package computespec

import "slices"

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

// commonSettings is pg_settings.common plus shared_preload_libraries.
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
}

// versionSettings is one pg_settings.per_version entry: common applies to
// every compute of that major version, replica on top of it to read
// replicas and static computes.
type versionSettings struct {
	common, replica map[string]string
}

// perVersion is pg_settings.per_version. The manifest has no entry above
// 17 (checked 2026-12-08, ../neon image/v19 61d37a414, same file as
// 632cde7f1), so a newer major takes the newest entry below it. The 19
// entry is Pigeon's: 17's settings (the read-stream io_combine_limit, and
// recovery_prefetch), which still exist in 19, plus output_plugin_libraries.
// PostgreSQL 19 lets logical decoding load only the output plugins that
// setting names (upstream 5d47df21e89; default "pgoutput, test_decoding"),
// and the compute also ships wal2json, which Neon offers as a decoder
// plugin. Without it pg_create_logical_replication_slot(..., 'wal2json')
// fails on 19 (found by wal2json's own tests, 2026-12-08).
var perVersion = map[int]versionSettings{
	19: {
		common: map[string]string{
			"io_combine_limit":        "1",
			"output_plugin_libraries": "pgoutput, test_decoding, wal2json",
			// Invalidate replication slots idle for 40 hours (PG 18+).
			"idle_replication_slot_timeout": "144000",
		},
		replica: map[string]string{"recovery_prefetch": "off"},
	},
	17: {
		common:  map[string]string{"io_combine_limit": "1"},
		replica: map[string]string{"recovery_prefetch": "off"},
	},
	16: {replica: map[string]string{"recovery_prefetch": "off"}},
	15: {replica: map[string]string{"recovery_prefetch": "off"}},
	14: {},
}

// manifestVersion returns the perVersion key that applies to PostgreSQL
// major version v: v itself, or the newest entry below it. ok is false
// for versions older than every entry.
func manifestVersion(v int) (key int, ok bool) {
	for k := range perVersion {
		if k <= v && k > key {
			key, ok = k, true
		}
	}
	return key, ok
}

// baseSettings returns the default settings for a compute of PostgreSQL
// major version v in mode m; ok is false if the manifest covers no such
// version.
func baseSettings(v int, m ModeKind) (map[string]string, bool) {
	key, ok := manifestVersion(v)
	if !ok {
		return nil, false
	}
	pv := perVersion[key]
	out := make(map[string]string, len(commonSettings)+len(pv.common)+len(pv.replica))
	for _, src := range []map[string]string{commonSettings, pv.common} {
		for k, v := range src {
			out[k] = v
		}
	}
	if m != ModePrimary {
		for k, v := range pv.replica {
			out[k] = v
		}
	}
	return out, true
}

// UnstableExtensions returns the neon.unstable_extensions setting of
// every compute: extensions a session creates only with
// neon.allow_unstable_extensions on.
func UnstableExtensions() string { return commonSettings["neon.unstable_extensions"] }

// PreloadedLibraries returns the shared_preload_libraries a compute of
// PostgreSQL pgVersion starts with when the deployment preloads defaults
// (Input.DefaultPreloadLibraries), before any library an endpoint or
// branch adds.
func PreloadedLibraries(pgVersion int, defaults []string) []string {
	out := []string{PreloadLibraries}
	for _, lib := range defaults {
		if v, ok := preloadable[lib]; ok && v <= pgVersion && !slices.Contains(out, lib) {
			out = append(out, lib)
		}
	}
	return out
}
