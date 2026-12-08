package computeplan

import "testing"

func TestApplyReplicaFloor(t *testing.T) {
	small, big := Bounds{Min: 0.25, Max: 1}, Bounds{Min: 2, Max: 8}
	replica := PostgresSettings(small, DefaultLimits)
	primary := PostgresSettings(big, DefaultLimits)
	got := ApplyReplicaFloor(replica, primary)
	if got["max_connections"] != primary["max_connections"] || got["max_worker_processes"] != primary["max_worker_processes"] {
		t.Fatalf("raised: %v", got)
	}
	// shared_buffers is not a floor setting: it stays the replica's own.
	if got["shared_buffers"] != PostgresSettings(small, DefaultLimits)["shared_buffers"] {
		t.Fatalf("shared_buffers changed: %s", got["shared_buffers"])
	}
	// A bigger replica keeps its own values.
	replica = PostgresSettings(big, DefaultLimits)
	if got := ApplyReplicaFloor(replica, PostgresSettings(small, DefaultLimits)); got["max_connections"] != PostgresSettings(big, DefaultLimits)["max_connections"] {
		t.Fatalf("lowered: %v", got)
	}
	// Missing or non-numeric values are left alone.
	got = ApplyReplicaFloor(map[string]string{"max_wal_senders": "x"}, map[string]string{"max_wal_senders": "20", "max_locks_per_transaction": "128"})
	if got["max_wal_senders"] != "x" || got["max_locks_per_transaction"] != "" {
		t.Fatalf("missing: %v", got)
	}
}
