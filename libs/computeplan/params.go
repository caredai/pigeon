package computeplan

import (
	"math"
	"strconv"
)

const (
	kiB = 1 << 10
	miB = 1 << 20
	giB = 1 << 30
)

// Neon's connection formula constants.
const (
	connectionsPerCU          = 450.61
	minMaxConnections         = 100
	maxMaxConnections         = 4000
	SuperuserReservedConns    = 7
	maxSizeOverMinForConns CU = 8 // compute_size = min(max_cu, 8 × min_cu)
)

// MaxConnections is Neon's max_connections for bounds b:
// clamp(floor(min(max_cu, 8 × min_cu) × 450.61), 100, 4000).
func MaxConnections(b Bounds) int {
	size := min(b.Max, maxSizeOverMinForConns*b.Min)
	n := int(math.Floor(float64(size) * connectionsPerCU))
	return min(max(n, minMaxConnections), maxMaxConnections)
}

// MaxWorkerProcesses is Neon's max_worker_processes: 13 + 2 × floor(max_cu).
func MaxWorkerProcesses(b Bounds) int {
	return 13 + 2*int(math.Floor(float64(b.Max)))
}

// SharedBuffersBytes is Neon's shared_buffers. Up to 16 CU it is
// max(128 MiB, ceil((1 + max_connections + max_worker_processes) × 256 KiB)
// in MiB); the LFC holds the rest of the working set. Fixed-size computes
// have no LFC and use 75% of RAM.
func SharedBuffersBytes(b Bounds, l Limits) int64 {
	if b.IsFixedSize(l) {
		return b.Max.RAMBytes() * 3 / 4
	}
	backends := int64(1 + MaxConnections(b) + MaxWorkerProcesses(b))
	mb := (1023 + backends*256) / 1024
	return max(mb, 128) * miB
}

// MaintenanceWorkMemKB is Neon's default maintenance_work_mem in kB, from
// the min_cu RAM: max(RAM_bytes × 1024 / 63963136, 65536).
func MaintenanceWorkMemKB(b Bounds) int64 {
	return max(b.Min.RAMBytes()*1024/63_963_136, 65_536)
}

// MaxFileCacheBytes is the LFC cap for neon.max_file_cache_size, the size the
// vm-monitor uses at max_cu: min(0.75 × RAM, (RAM − 256 MiB) / 1.1). It is
// zero for fixed-size computes, which disable the LFC.
func MaxFileCacheBytes(b Bounds, l Limits) int64 {
	if b.IsFixedSize(l) {
		return 0
	}
	ram := float64(b.Max.RAMBytes())
	return int64(math.Min(0.75*ram, (ram-256*miB)/1.1))
}

// FileCacheLimitBytes is the initial neon.file_cache_size_limit: the size
// the vm-monitor gives the LFC at min_cu, by MaxFileCacheBytes's formula.
// On NeonVM the vm-monitor resizes it with the compute (ALTER SYSTEM,
// which overrides this); computes without one (the Docker runtime) keep
// it. Without it the limit stays 0 and the LFC holds nothing, so there is
// nothing to offload or prewarm either. Zero for fixed-size computes.
func FileCacheLimitBytes(b Bounds, l Limits) int64 {
	if b.IsFixedSize(l) {
		return 0
	}
	ram := float64(b.Min.RAMBytes())
	return max(0, int64(math.Min(0.75*ram, (ram-256*miB)/1.1)))
}

// TempDiskBytes sizes a compute's local disk (LFC and temp files):
// max(20 GiB, 15 GiB × max_cu).
func TempDiskBytes(b Bounds) int64 {
	return max(int64(20*giB), int64(math.Ceil(15*float64(b.Max)))*giB)
}

// PgBouncerDefaultPoolSize is 0.9 × max_connections.
func PgBouncerDefaultPoolSize(b Bounds) int {
	return MaxConnections(b) * 9 / 10
}

// PgBouncerSettings are the ComputeSpec pgbouncer_settings overrides. The
// image defaults (default_pool_size=64, max_prepared_statements=0) are wrong
// for Neon's behavior, so every compute sends these.
func PgBouncerSettings(b Bounds) map[string]string {
	return map[string]string{
		"pool_mode":               "transaction",
		"max_client_conn":         "10000",
		"default_pool_size":       strconv.Itoa(PgBouncerDefaultPoolSize(b)),
		"max_prepared_statements": "1000",
		"query_wait_timeout":      "120",
	}
}

// PostgresSettings are the platform GUCs for ComputeSpec cluster.settings:
// the CU-derived ones. All but maintenance_work_mem need a restart to change
// (see RequiresRestart). Values use PostgreSQL units: kB for memory.
//
// io_method stays at PG 19's default, worker: the neon smgr declares that it
// reads synchronously, so the buffer manager gives relations it owns the
// io_method=sync read path (prefetch advice, then the read) under any
// io_method, and only local files go to the I/O workers (PG 19 task N9).
func PostgresSettings(b Bounds, l Limits) map[string]string {
	s := map[string]string{
		"max_connections":                strconv.Itoa(MaxConnections(b)),
		"superuser_reserved_connections": strconv.Itoa(SuperuserReservedConns),
		"max_worker_processes":           strconv.Itoa(MaxWorkerProcesses(b)),
		"shared_buffers":                 strconv.FormatInt(SharedBuffersBytes(b, l)/kiB, 10) + "kB",
		"maintenance_work_mem":           strconv.FormatInt(MaintenanceWorkMemKB(b), 10) + "kB",
	}
	if lfc := MaxFileCacheBytes(b, l); lfc > 0 {
		s["neon.max_file_cache_size"] = strconv.FormatInt(lfc/miB, 10) + "MB"
		s["neon.file_cache_size_limit"] = strconv.FormatInt(FileCacheLimitBytes(b, l)/miB, 10) + "MB"
	} else {
		s["neon.max_file_cache_size"] = "0"
		s["huge_pages"] = "on"
	}
	return s
}
