package computeplan

import (
	"errors"
	"testing"
	"time"
)

var l = DefaultLimits

func TestValidate(t *testing.T) {
	ok := []Bounds{{0.25, 0.25}, {0.25, 2}, {0.25, 8}, {0.5, 8.5 - 0.5}, {8, 16}, {16, 16}, {18, 18}, {56, 56}, {24, 24}}
	for _, b := range ok {
		if err := b.Validate(l); err != nil {
			t.Errorf("%v: %v", b, err)
		}
	}
	bad := []Bounds{
		{0, 1},      // below min
		{0.75, 1},   // not an offered size
		{1.5, 2},    // not an offered size
		{2, 1},      // min > max
		{0.25, 9},   // span > 8
		{8, 18},     // autoscaling above 16
		{17, 17},    // between 16 and 18
		{58, 58},    // above 56
		{16.25, 17}, // fractional above 1
	}
	for _, b := range bad {
		if err := b.Validate(l); !errors.Is(err, ErrInvalidBounds) {
			t.Errorf("%v: got %v, want ErrInvalidBounds", b, err)
		}
	}
}

// Values from Neon's docs (Compute Connection Limits table and the formula
// examples).
func TestMaxConnections(t *testing.T) {
	for _, tc := range []struct {
		b    Bounds
		want int
	}{
		{Bounds{0.25, 0.25}, 112},
		{Bounds{0.5, 0.5}, 225},
		{Bounds{1, 1}, 450},
		{Bounds{2, 2}, 901},
		{Bounds{3, 3}, 1351},
		{Bounds{4, 4}, 1802},
		{Bounds{5, 5}, 2253},
		{Bounds{6, 6}, 2703},
		{Bounds{7, 7}, 3154},
		{Bounds{8, 8}, 3604},
		{Bounds{9, 9}, 4000},
		{Bounds{56, 56}, 4000},
		{Bounds{0.25, 2}, 901},
		{Bounds{0.25, 4}, 901}, // capped at 8 × 0.25 = 2 CU
		{Bounds{2, 8}, 3604},
	} {
		if got := MaxConnections(tc.b); got != tc.want {
			t.Errorf("MaxConnections(%v) = %d, want %d", tc.b, got, tc.want)
		}
	}
	for _, tc := range []struct {
		cu   CU
		want int
	}{{0.25, 100}, {0.5, 202}, {1, 405}, {4, 1621}, {8, 3243}, {16, 3600}} {
		if got := PgBouncerDefaultPoolSize(Bounds{tc.cu, tc.cu}); got != tc.want {
			t.Errorf("pool size at %v = %d, want %d", tc.cu, got, tc.want)
		}
	}
}

func TestMaintenanceWorkMem(t *testing.T) {
	// Neon's docs list these as kB / 1024, truncated. Up to 16 CU they match
	// exactly. Fixed sizes are up to 0.2% lower in the docs, probably because
	// the VM's RAM is slightly below 4 GiB per CU.
	for _, tc := range []struct {
		cu     CU
		wantMB int64
	}{{0.25, 64}, {0.5, 64}, {1, 67}, {2, 134}, {4, 268}, {8, 537}, {16, 1074}, {24, 1610}, {32, 2146}, {56, 3754}} {
		kb := MaintenanceWorkMemKB(Bounds{tc.cu, tc.cu})
		got := kb / 1024
		if tc.cu <= 16 && got != tc.wantMB || tc.cu > 16 && (got < tc.wantMB || got > tc.wantMB*1002/1000) {
			t.Errorf("maintenance_work_mem at %v = %d kB (%d MB), want %d MB", tc.cu, kb, got, tc.wantMB)
		}
	}
}

func TestWorkersAndSharedBuffers(t *testing.T) {
	if got := MaxWorkerProcesses(Bounds{1, 4}); got != 21 {
		t.Errorf("MaxWorkerProcesses = %d, want 21", got)
	}
	// 0.25 CU: backends = 1 + 112 + 13 = 126 → 32 MB → floor of 128 MB.
	if got := SharedBuffersBytes(Bounds{0.25, 0.25}, l); got != 128*miB {
		t.Errorf("shared_buffers at 0.25 = %d", got)
	}
	// 8 CU: backends = 1 + 3604 + 29 = 3634 → (1023 + 930304) / 1024 = 909 MB.
	if got := SharedBuffersBytes(Bounds{8, 8}, l); got != 909*miB {
		t.Errorf("shared_buffers at 8 = %d MiB", got/miB)
	}
	// Fixed 24 CU: 75% of 96 GiB.
	if got := SharedBuffersBytes(Bounds{24, 24}, l); got != 72*giB {
		t.Errorf("shared_buffers at 24 = %d GiB", got/giB)
	}
}

func TestCacheAndDisk(t *testing.T) {
	// 1 CU: min(3 GiB, (4096 - 256) MiB / 1.1 ≈ 3491 MiB) = 3 GiB.
	if got := MaxFileCacheBytes(Bounds{0.25, 1}, l); got != 3*giB {
		t.Errorf("LFC at 1 CU = %d MiB", got/miB)
	}
	// 0.25 CU: min(768, 768 / 1.1 ≈ 698) MiB.
	if got := MaxFileCacheBytes(Bounds{0.25, 0.25}, l); got/miB != 698 {
		t.Errorf("LFC at 0.25 CU = %d MiB", got/miB)
	}
	if got := MaxFileCacheBytes(Bounds{32, 32}, l); got != 0 {
		t.Errorf("LFC on fixed size = %d", got)
	}
	if got := TempDiskBytes(Bounds{0.25, 1}); got != 20*giB {
		t.Errorf("temp disk at 1 CU = %d GiB", got/giB)
	}
	if got := TempDiskBytes(Bounds{4, 4}); got != 60*giB {
		t.Errorf("temp disk at 4 CU = %d GiB", got/giB)
	}
}

func TestPostgresSettings(t *testing.T) {
	s := PostgresSettings(Bounds{0.25, 2}, l)
	if s["max_connections"] != "901" || s["max_worker_processes"] != "17" || s["superuser_reserved_connections"] != "7" {
		t.Errorf("settings = %v", s)
	}
	if _, ok := s["io_method"]; ok {
		t.Errorf("io_method = %q, want the PostgreSQL default", s["io_method"])
	}
	if s["maintenance_work_mem"] != "65536kB" {
		t.Errorf("maintenance_work_mem = %s", s["maintenance_work_mem"])
	}
	// 0.25 CU has 1 GiB: min(768, (1024 - 256) / 1.1) MB.
	if s["neon.file_cache_size_limit"] != "698MB" {
		t.Errorf("neon.file_cache_size_limit = %s", s["neon.file_cache_size_limit"])
	}
	for name := range s {
		// Both reload; the vm-monitor changes the LFC limit at run time.
		if name != "maintenance_work_mem" && name != "neon.file_cache_size_limit" && !RequiresRestart(name) {
			t.Errorf("%s is CU-derived but not restart-required", name)
		}
	}
	f := PostgresSettings(Bounds{32, 32}, l)
	if f["huge_pages"] != "on" || f["neon.max_file_cache_size"] != "0" || f["neon.file_cache_size_limit"] != "" {
		t.Errorf("fixed-size settings = %v", f)
	}
	if RequiresRestart("work_mem") {
		t.Error("work_mem is reloadable")
	}
}

func TestSuspend(t *testing.T) {
	auto := Bounds{0.25, 2}
	for _, tc := range []struct {
		in      int64
		enabled bool
		after   time.Duration
	}{{0, true, 300 * time.Second}, {-1, false, 0}, {60, true, time.Minute}, {604800, true, 7 * 24 * time.Hour}} {
		p, err := ResolveSuspendTimeout(tc.in, auto, l)
		if err != nil || p.Enabled != tc.enabled || p.After != tc.after {
			t.Errorf("ResolveSuspendTimeout(%d) = %+v, %v", tc.in, p, err)
		}
	}
	for _, bad := range []int64{-2, 1, 59, 604801} {
		if _, err := ResolveSuspendTimeout(bad, auto, l); !errors.Is(err, ErrInvalidSuspendTimeout) {
			t.Errorf("%d: %v", bad, err)
		}
	}
	if _, err := ResolveSuspendTimeout(0, Bounds{24, 24}, l); !errors.Is(err, ErrInvalidSuspendTimeout) {
		t.Errorf("fixed size with default timeout: %v", err)
	}
	if p, err := ResolveSuspendTimeout(-1, Bounds{24, 24}, l); err != nil || p.Enabled {
		t.Errorf("fixed size disabled: %+v %v", p, err)
	}
}
