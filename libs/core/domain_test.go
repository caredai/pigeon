package core

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/caredai/pigeon/libs/computeplan"
)

var t0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func TestValidatePgVersion(t *testing.T) {
	if ValidatePgVersion(19, false) != nil || ValidatePgVersion(17, true) != nil {
		t.Fatal("rejected supported version")
	}
	for _, c := range []struct {
		v  int
		bl bool
	}{{17, false}, {16, true}, {18, true}, {20, true}} {
		if err := ValidatePgVersion(c.v, c.bl); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%d/%v: %v", c.v, c.bl, err)
		}
	}
}

func TestProjectSoftDelete(t *testing.T) {
	p := Project{}
	if p.IsDeleted() || p.Recoverable(t0) || !p.PurgeAt().IsZero() {
		t.Fatal("live project looks deleted")
	}
	p.DeletedAt = &t0
	if !p.Recoverable(t0.Add(SoftDeleteRetention-time.Second)) || p.Recoverable(t0.Add(SoftDeleteRetention)) {
		t.Fatal("recovery window")
	}
	if p.IsPurged() {
		t.Fatal("purged before the purge")
	}
	p.PurgedAt = &t0
	if !p.IsPurged() || p.Recoverable(t0) {
		t.Fatal("a purged project is not recoverable")
	}
}

func TestCheckCompute(t *testing.T) {
	pl := computeplan.DefaultLimits
	l := ProjectLimits{MinCU: 0.25, MaxCU: 8, SuspendTimeoutMin: 5 * time.Minute, SuspendTimeoutMax: time.Hour}
	cases := []struct {
		name    string
		b       computeplan.Bounds
		suspend int64
		want    error
	}{
		{"default ok", computeplan.Bounds{Min: 0.25, Max: 2}, 0, nil},
		{"bad size", computeplan.Bounds{Min: 0.3, Max: 2}, 0, ErrInvalidArgument},
		{"above cap", computeplan.Bounds{Min: 1, Max: 9}, 0, ErrLimitExceeded},
		{"suspend too short", computeplan.Bounds{Min: 1, Max: 2}, 60, ErrLimitExceeded},
		{"suspend too long", computeplan.Bounds{Min: 1, Max: 2}, 7200, ErrLimitExceeded},
		{"disable not allowed", computeplan.Bounds{Min: 1, Max: 2}, -1, ErrLimitExceeded},
		{"bad suspend", computeplan.Bounds{Min: 1, Max: 2}, 10, ErrInvalidArgument},
	}
	for _, c := range cases {
		_, err := l.CheckCompute(c.b, c.suspend, pl)
		if (c.want == nil) != (err == nil) || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}

	fixed := computeplan.Bounds{Min: 32, Max: 32}
	if _, err := (ProjectLimits{}).CheckCompute(fixed, -1, pl); !errors.Is(err, ErrLimitExceeded) {
		t.Errorf("fixed size without permission: %v", err)
	}
	// Fixed-size computes need suspension disabled, but not AllowDisableSuspend.
	if p, err := (ProjectLimits{AllowFixedSizeCompute: true}).CheckCompute(fixed, -1, pl); err != nil || p.Enabled {
		t.Errorf("fixed size allowed: %v %+v", err, p)
	}
}

func TestLimitsValidate(t *testing.T) {
	pl := computeplan.DefaultLimits
	for _, l := range []ProjectLimits{
		{},
		{MinCU: 0.25, MaxCU: 16, MaxRolesPerBranch: 500},
		{MinCU: 2, MaxCU: 2},
		{MinCU: 18, AllowFixedSizeCompute: true},
		{MinCU: 8, MaxCU: 32, AllowFixedSizeCompute: true},
		{SuspendTimeoutMin: time.Minute, SuspendTimeoutMax: 7 * 24 * time.Hour},
		{MaxBranches: 10, MaxUnarchivedBranches: 10, MaxRootBranches: 3},
		{MaxUnarchivedBranches: 50, MaxRootBranches: 5},
		{HistoryRetentionMax: MaxHistoryRetention},
		{StorageQuotaBytes: 10 << 30, MaxSchemaOnlyBranchBytes: 10 << 30},
		{MaxSchemaOnlyBranchBytes: 1 << 30},
	} {
		if err := l.Validate(pl); err != nil {
			t.Errorf("%+v: %v", l, err)
		}
	}
	for _, l := range []ProjectLimits{
		{MinCU: 4, MaxCU: 2},
		{MinCU: -1},
		{MinCU: 0.1},
		{MaxCU: 1.5},
		{MaxCU: 64},
		{MinCU: 17},
		{MinCU: 17, MaxCU: 17, AllowFixedSizeCompute: true},
		{MinCU: 20},
		{SuspendTimeoutMin: time.Hour, SuspendTimeoutMax: time.Minute},
		{SuspendTimeoutMin: time.Second},
		{SuspendTimeoutMax: 8 * 24 * time.Hour},
		{SuspendTimeoutMax: 90*time.Second + time.Millisecond},
		{MaxBranches: -1},
		{MaxActiveComputes: -1},
		{MaxRolesPerBranch: 501},
		{MaxSnapshots: -1},
		{MaxBranches: 5, MaxUnarchivedBranches: 6},
		{MaxBranches: 5, MaxRootBranches: 6},
		{StorageQuotaBytes: -1},
		{MaxSchemaOnlyBranchBytes: -1},
		{StorageQuotaBytes: 1 << 30, MaxSchemaOnlyBranchBytes: 2 << 30},
		{MaxSchemaOnlyBranchBytes: (math.MaxInt32 + 1) << 20},
		{HistoryRetentionMax: -time.Second},
		{HistoryRetentionMax: MaxHistoryRetention + time.Second},
		{HistoryRetentionMax: time.Hour + time.Millisecond},
	} {
		if err := l.Validate(pl); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", l, err)
		}
	}
	if err := (ProjectLimits{HistoryRetentionMax: 24 * time.Hour}).CheckHistoryRetention(48 * time.Hour); !errors.Is(err, ErrLimitExceeded) {
		t.Error(err)
	}
	for _, d := range []time.Duration{-time.Second, MaxHistoryRetention + time.Second, time.Millisecond} {
		if err := (ProjectLimits{}).CheckHistoryRetention(d); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("history %v: %v", d, err)
		}
	}
}

func TestFitBounds(t *testing.T) {
	pl := computeplan.DefaultLimits
	def := computeplan.Bounds{Min: 0.25, Max: 2}
	for _, c := range []struct {
		l    ProjectLimits
		want computeplan.Bounds
	}{
		{ProjectLimits{}, def},
		{ProjectLimits{MinCU: 1, MaxCU: 8}, computeplan.Bounds{Min: 1, Max: 2}},
		{ProjectLimits{MaxCU: 0.5}, computeplan.Bounds{Min: 0.25, Max: 0.5}},
		{ProjectLimits{MinCU: 10}, computeplan.Bounds{Min: 10, Max: 10}},
		{ProjectLimits{MinCU: 8, MaxCU: 32, AllowFixedSizeCompute: true}, computeplan.Bounds{Min: 8, Max: 8}},
		{ProjectLimits{MinCU: 24, AllowFixedSizeCompute: true}, computeplan.Bounds{Min: 24, Max: 24}},
	} {
		if got := c.l.FitBounds(def, pl); got != c.want {
			t.Errorf("%+v: %+v, want %+v", c.l, got, c.want)
		}
		if err := c.l.Validate(pl); err != nil {
			t.Errorf("%+v: %v", c.l, err)
		}
	}
}

func TestNames(t *testing.T) {
	for _, n := range []string{"app", "neon", "pgx_user", strings.Repeat("a", 63)} {
		if err := ValidateRoleName(n); err != nil {
			t.Errorf("role %q: %v", n, err)
		}
	}
	for _, n := range []string{"", "pg_monitor", "cloud_admin", "public", strings.Repeat("a", 64)} {
		if ValidateRoleName(n) == nil {
			t.Errorf("role %q accepted", n)
		}
	}
	if ValidateDatabaseName("neondb") != nil || ValidateDatabaseName("template1") == nil {
		t.Error("database names")
	}
}

func TestBranchExpiry(t *testing.T) {
	b := Branch{ID: "br1", ParentID: "br0"}
	if err := b.SetExpiry(MaxBranchTTL+time.Second, t0, false); err == nil {
		t.Fatal("accepted TTL above 30 days")
	}
	if err := b.SetExpiry(24*time.Hour, t0, true); err == nil {
		t.Fatal("parent may not expire")
	}
	if err := b.SetExpiry(24*time.Hour, t0, false); err != nil {
		t.Fatal(err)
	}
	if b.CanBeParent() == nil {
		t.Fatal("expiring branch can be a parent")
	}
	b.RenewExpiry(t0.Add(time.Hour))
	if !b.ExpiresAt.Equal(t0.Add(25 * time.Hour)) {
		t.Fatalf("renewed expiry %v", b.ExpiresAt)
	}
	for _, p := range []Branch{{Protected: true}, {Default: true}} {
		if p.SetExpiry(time.Hour, t0, false) == nil {
			t.Errorf("%+v may not expire", p)
		}
	}
	if err := b.SetExpiry(0, t0, false); err != nil || b.IsExpiring() {
		t.Fatal("clear expiry")
	}
}

func TestBranchRestoreRules(t *testing.T) {
	root := Branch{ID: "root"}
	child := Branch{ID: "c", ParentID: "root"}
	if root.CanResetFromParent() == nil || child.CanResetFromParent() != nil {
		t.Fatal("reset from parent")
	}
	if !RestoreNeedsPreserveName(&child, "c", false) || !RestoreNeedsPreserveName(&child, "root", true) ||
		RestoreNeedsPreserveName(&child, "root", false) {
		t.Fatal("preserve name rule")
	}
	if got := BackupBranchName("main", t0); got != "main_old_2026-12-07T12:00:00Z" {
		t.Fatal(got)
	}
	if got := BackupBranchName(strings.Repeat("é", MaxBranchNameLen), t0); utf8.RuneCountInString(got) != MaxBranchNameLen || !strings.HasSuffix(got, "_old_2026-12-07T12:00:00Z") {
		t.Errorf("long backup name: %d characters: %q", utf8.RuneCountInString(got), got)
	}
}

func TestBranchCanDelete(t *testing.T) {
	cases := []struct {
		name        string
		b           Branch
		hasChildren bool
		ok          bool
	}{
		{"plain", Branch{ID: "b"}, false, true},
		{"default", Branch{ID: "b", Default: true}, false, false},
		{"protected", Branch{ID: "b", Protected: true}, false, false},
		{"parent", Branch{ID: "b"}, true, false},
	}
	for _, c := range cases {
		err := c.b.CanDelete(c.hasChildren)
		if c.ok != (err == nil) || (err != nil && !errors.Is(err, ErrInvalidArgument)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestComputeLifecycle(t *testing.T) {
	e := Endpoint{ID: "ep-a", State: ComputeInit}
	if _, err := e.Transition(ComputeStarting, "", t0); err == nil {
		t.Fatal("start without compute ID")
	}
	steps := []struct {
		next ComputeState
		cid  string
	}{
		{ComputeStarting, "c1"},
		{ComputeActive, ""},
		{ComputeSuspending, ""},
		{ComputeIdle, ""},
		{ComputeStarting, "c2"},
		{ComputeActive, ""},
	}
	for i, s := range steps {
		gen, err := e.Transition(s.next, s.cid, t0.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if gen != uint64(i+1) {
			t.Fatalf("generation %d after step %d", gen, i)
		}
	}
	if e.IsCurrentCompute("c1") || !e.IsCurrentCompute("c2") {
		t.Fatal("stale compute ID accepted")
	}
	if _, err := e.Transition(ComputeIdle, "", t0); err == nil {
		t.Fatal("active → idle without suspending")
	}
	if !ComputeActive.IsRunning() || ComputeIdle.IsRunning() {
		t.Fatal("IsRunning")
	}
}
