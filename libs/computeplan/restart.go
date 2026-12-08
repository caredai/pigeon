package computeplan

import "strconv"

// restartRequired lists the GUCs Pigeon sets or lets users set that have
// PostgreSQL context "postmaster": compute_ctl's /configure only reloads, so
// changing any of them needs a restart Operation. Names are lower case.
var restartRequired = map[string]bool{
	"max_connections":                true,
	"superuser_reserved_connections": true,
	"reserved_connections":           true,
	"max_worker_processes":           true,
	"shared_buffers":                 true,
	"huge_pages":                     true,
	"max_prepared_transactions":      true,
	"max_locks_per_transaction":      true,
	"max_pred_locks_per_transaction": true,
	"max_wal_senders":                true,
	"max_replication_slots":          true,
	"wal_level":                      true,
	"shared_preload_libraries":       true,
	"track_commit_timestamp":         true,
	"autovacuum_worker_slots":        true,
	"io_method":                      true,
	"neon.max_file_cache_size":       true,
}

// RequiresRestart reports whether changing the named GUC needs a compute
// restart rather than a reload. Unknown names are treated as reloadable;
// the caller validates names against the allowlist first.
func RequiresRestart(name string) bool {
	return restartRequired[name]
}

// ReplicaFloorSettings are the GUCs whose value on a read replica must not be
// lower than on its primary; a replica copies them from the primary on start.
var ReplicaFloorSettings = []string{
	"max_connections",
	"max_prepared_transactions",
	"max_locks_per_transaction",
	"max_wal_senders",
	"max_worker_processes",
}

// ApplyReplicaFloor raises each ReplicaFloorSettings value of a replica's
// settings to the primary's where the primary's is higher: PostgreSQL
// refuses to replay WAL on a standby whose limits are below the primary's
// (hot standby "insufficient parameter settings"). Both maps hold integers
// for these names; a value missing on either side is left as it is (the
// compute then uses the image default on both). It changes replica in
// place and returns it.
func ApplyReplicaFloor(replica, primary map[string]string) map[string]string {
	for _, name := range ReplicaFloorSettings {
		p, err := strconv.Atoi(primary[name])
		if err != nil {
			continue
		}
		if r, err := strconv.Atoi(replica[name]); err == nil && r < p {
			replica[name] = primary[name]
		}
	}
	return replica
}
