package control_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// snapshot takes a snapshot of a branch and runs its create_snapshot.
func (e *restoreEnv) snapshot(t *testing.T, in control.CreateSnapshotInput) core.Snapshot {
	t.Helper()
	in.ProjectID = e.res.Project.ID
	res, err := e.svc.CreateSnapshot(context.Background(), noIdem, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(res.Operations); !slices.Equal(got, []core.OperationAction{core.ActionCreateSnapshot}) {
		t.Fatalf("operations %v", got)
	}
	for range 2 {
		if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
			t.Fatal(err)
		}
	}
	e.store.FinishOperations()
	sn, err := e.svc.GetSnapshot(context.Background(), e.res.Project.ID, res.Snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	return sn
}

func TestSnapshotLifecycle(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main, tenant := e.res.Project.ID, e.res.Branch, e.res.Project.TenantID

	// Only root branches.
	dev := e.branch(t, "dev", "", 0)
	if _, err := e.svc.CreateSnapshot(ctx, noIdem, control.CreateSnapshotInput{ProjectID: pid, BranchID: dev.Branch.ID}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("snapshot of a child branch: %v", err)
	}
	for name, in := range map[string]control.CreateSnapshotInput{
		"LSN and time":  {BranchID: main.ID, Lsn: 0x10, Timestamp: time.Now().Add(-time.Minute)},
		"short expiry":  {BranchID: main.ID, ExpiresIn: time.Minute},
		"long name":     {BranchID: main.ID, Name: string(make([]rune, 257))},
		"future time":   {BranchID: main.ID, Timestamp: time.Now().Add(time.Hour)},
		"half a second": {BranchID: main.ID, ExpiresIn: time.Hour + time.Second/2},
	} {
		in.ProjectID = pid
		if _, err := e.svc.CreateSnapshot(ctx, noIdem, in); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// At the head: the timeline branches from main's at the LSN storage
	// chose, and is archived.
	sn := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID, ExpiresIn: 24 * time.Hour})
	if sn.State != core.SnapshotReady || sn.Lsn != e.st.Head || sn.SourceBranchID != main.ID || sn.ExpiresAt == nil ||
		!strings.HasPrefix(sn.Name, "main-manual-") {
		t.Fatalf("snapshot %+v", sn)
	}
	spec, ok := e.st.Timeline(tenant, sn.TimelineID)
	if !ok || spec.AncestorTimelineID != main.CurrentTimelineID || !e.st.Archived(sn.TimelineID) {
		t.Fatalf("snapshot timeline in storage: %+v %v archived=%v", spec, ok, e.st.Archived(sn.TimelineID))
	}
	if tl, _ := e.store.Timeline(sn.TimelineID); !tl.Archived {
		t.Fatalf("snapshot timeline not recorded archived: %+v", tl)
	}
	if sn.LogicalSize == nil || *sn.LogicalSize != controltest.DefaultLogicalSize {
		t.Fatalf("snapshot size %v", sn.LogicalSize)
	}
	// At an LSN, with a name.
	at := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID, Name: "before-migration", Lsn: 0x800000})
	if at.Lsn != 0x800000 || at.Name != "before-migration" || at.ExpiresAt != nil {
		t.Fatalf("snapshot at LSN %+v", at)
	}
	// Storage refuses an LSN in the future: the snapshot fails.
	res, err := e.svc.CreateSnapshot(ctx, noIdem, control.CreateSnapshotInput{ProjectID: pid, BranchID: main.ID, Lsn: e.st.Head + 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, res.Operations[0]); !core.IsOperationFailure(err) {
		t.Fatalf("future LSN: %v", err)
	}
	e.fail(t, res.Operations[0])
	if got, _ := e.svc.GetSnapshot(ctx, pid, res.Snapshot.ID); got.State != core.SnapshotFailed {
		t.Fatalf("refused snapshot %+v", got)
	}
	if list, err := e.svc.ListSnapshots(ctx, pid); err != nil || len(list) != 3 {
		t.Fatalf("list: %d %v", len(list), err)
	}

	// MaxSnapshots counts every live snapshot.
	if _, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, Limits: func() *core.ProjectLimits {
		l := testLimits
		l.MaxSnapshots = 3
		return &l
	}()}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateSnapshot(ctx, noIdem, control.CreateSnapshotInput{ProjectID: pid, BranchID: main.ID}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Fatalf("above max_snapshots: %v", err)
	}
	// Deleting the failed one frees a slot; it has no timeline to delete.
	del, err := e.svc.DeleteSnapshot(ctx, noIdem, pid, res.Snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, del.Operations[0]); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if _, err := e.svc.GetSnapshot(ctx, pid, res.Snapshot.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("deleted snapshot: %v", err)
	}

	// Rename, clear the expiry.
	got, err := e.svc.UpdateSnapshot(ctx, noIdem, control.UpdateSnapshotInput{
		ProjectID: pid, SnapshotID: sn.ID, Name: ptr("nightly"), ExpiresIn: ptr(time.Duration(0)),
	})
	if err != nil || got.Name != "nightly" || got.ExpiresAt != nil {
		t.Fatalf("update: %+v %v", got, err)
	}

	// Delete: the timeline goes from storage; the source branch's stays.
	del, err = e.svc.DeleteSnapshot(ctx, noIdem, pid, at.ID)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := runStorageOp(t, e.ops, del.Operations[0]); err != nil {
			t.Fatal(err)
		}
	}
	e.store.FinishOperations()
	if _, ok := e.st.Timeline(tenant, at.TimelineID); ok {
		t.Fatal("deleted snapshot's timeline still in storage")
	}
	if _, ok := e.st.Timeline(tenant, main.CurrentTimelineID); !ok {
		t.Fatal("main's timeline deleted")
	}
	if _, err := e.svc.DeleteSnapshot(ctx, noIdem, pid, at.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

// TestSnapshotSize: create_snapshot reads the timeline's logical size
// before it archives the timeline, once; a failed read leaves the size
// unknown and the snapshot ready.
func TestSnapshotSize(t *testing.T) {
	e := newRestoreEnv(t)
	main := e.res.Branch
	e.st.LogicalSize = func(pgident.TimelineID) int64 { return 5 << 30 }
	sn := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID})
	if sn.LogicalSize == nil || *sn.LogicalSize != 5<<30 {
		t.Fatalf("size %v", sn.LogicalSize)
	}
	calls := e.st.Calls()
	read, archived := slices.Index(calls, "TimelineLogicalSize"), slices.Index(calls, "SetTimelineArchived")
	if read < 0 || archived < read || slices.Contains(calls[read+1:], "TimelineLogicalSize") {
		t.Fatalf("storage calls %v", calls)
	}

	// Storage cannot answer: the snapshot completes with its size unknown.
	e.st.Err = func(method string) error {
		if method == "TimelineLogicalSize" {
			return errors.New("pageserver busy")
		}
		return nil
	}
	sn = e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID})
	if sn.State != core.SnapshotReady || sn.LogicalSize != nil || !e.st.Archived(sn.TimelineID) {
		t.Fatalf("snapshot %+v archived=%v", sn, e.st.Archived(sn.TimelineID))
	}
}

func TestSnapshotUnarchivesSource(t *testing.T) {
	e := newRestoreEnv(t)
	main, tenant := e.res.Branch, e.res.Project.TenantID
	if err := e.st.SetTimelineArchived(context.Background(), tenant, main.CurrentTimelineID, true); err != nil {
		t.Fatal(err)
	}
	if err := e.store.InTx(context.Background(), func(tx core.Tx) error {
		return tx.SetTimelineArchived(context.Background(), main.CurrentTimelineID, true)
	}); err != nil {
		t.Fatal(err)
	}
	sn := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID})
	if sn.State != core.SnapshotReady || e.st.Archived(main.CurrentTimelineID) || !e.st.Archived(sn.TimelineID) {
		t.Fatalf("snapshot %+v, source archived %v", sn, e.st.Archived(main.CurrentTimelineID))
	}
}

func TestSnapshotAtTimestamp(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	ts := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	e.st.LsnAt = func(tl pgident.TimelineID, got time.Time) core.LsnAtTime {
		if tl != main.CurrentTimelineID || !got.Equal(ts) {
			t.Errorf("asked for %s at %s", tl, got)
		}
		return core.LsnAtTime{Lsn: 0x700000, Kind: core.LsnPresent}
	}
	in := control.CreateSnapshotInput{ProjectID: pid, BranchID: main.ID, Timestamp: ts}
	if _, err := e.svc.CreateSnapshot(ctx, noIdem, in); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Fatalf("no history reader: %v", err)
	}
	svc := control.New(e.store, e.jobs, control.Config{RegionID: "local", History: e.st})
	res, err := svc.CreateSnapshot(ctx, noIdem, in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Snapshot.Lsn != 0x700000 || res.Snapshot.SourceTimestamp == nil || !res.Snapshot.SourceTimestamp.Equal(ts) {
		t.Fatalf("snapshot %+v", res.Snapshot)
	}
	if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
		t.Fatal(err)
	}
	if lsn, ok := e.st.Lease(main.CurrentTimelineID); !ok || lsn != 0x700000 {
		t.Fatalf("branch point not leased: %s %v", lsn, ok)
	}
}

func TestRestoreSnapshotToNewBranch(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject=%v", reject), func(t *testing.T) {
			e := newRestoreEnv(t)
			ctx := context.Background()
			pid, main, tenant := e.res.Project.ID, e.res.Branch, e.res.Project.TenantID
			sn := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID, Lsn: 0x800000})
			if reject {
				e.st.Err = func(method string) error {
					if method == "DetachAncestor" {
						return fmt.Errorf("%w: cannot flatten", core.ErrStorageRejected)
					}
					return nil
				}
			}
			for name, in := range map[string]control.RestoreSnapshotInput{
				"preserve without target": {PreserveUnderName: "x"},
				"name with target":        {TargetBranchID: main.ID, Name: "x"},
			} {
				in.ProjectID, in.SnapshotID = pid, sn.ID
				if _, err := e.svc.RestoreSnapshot(ctx, noIdem, in); !errors.Is(err, core.ErrInvalidArgument) {
					t.Errorf("%s: %v", name, err)
				}
			}
			res, err := e.svc.RestoreSnapshot(ctx, noIdem, control.RestoreSnapshotInput{
				ProjectID: pid, SnapshotID: sn.ID, Name: "restored", Endpoint: &control.ComputeSettings{},
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []core.OperationAction{core.ActionCreateTimeline, core.ActionDetachAncestor, core.ActionStartCompute}
			if got := actions(res.Operations); !slices.Equal(got, want) {
				t.Fatalf("operations %v", got)
			}
			if res.Operations[1].DependsOn != res.Operations[0].ID || res.Operations[2].DependsOn != res.Operations[1].ID {
				t.Fatalf("dependencies %+v", res.Operations)
			}
			b := res.Branch
			if b.ParentID != "" || b.Name != "restored" || len(res.Endpoints) != 1 {
				t.Fatalf("branch %+v", b)
			}
			// Branching from the snapshot unarchives its timeline.
			if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
				t.Fatal(err)
			}
			if e.st.Archived(sn.TimelineID) {
				t.Fatal("snapshot timeline still archived under a new child")
			}
			err = runStorageOp(t, e.ops, res.Operations[1])
			tl, _ := e.store.Timeline(b.CurrentTimelineID)
			spec, _ := e.st.Timeline(tenant, b.CurrentTimelineID)
			if reject {
				if !errors.Is(err, core.ErrOperationSkipped) || tl.AncestorTimelineID != sn.TimelineID {
					t.Fatalf("rejected detach: %v, timeline %+v", err, tl)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !tl.AncestorTimelineID.IsZero() || !spec.AncestorTimelineID.IsZero() || !e.st.Archived(sn.TimelineID) {
				t.Fatalf("timeline %+v, storage %+v, snapshot archived %v", tl, spec, e.st.Archived(sn.TimelineID))
			}
			if err := runStorageOp(t, e.ops, res.Operations[1]); err != nil {
				t.Fatalf("repeat detach: %v", err)
			}
			e.store.FinishOperations()
			// The data is inherited: the compute drops the subscriptions.
			if cc := e.config(t, res.Endpoints[0].ID); !cc.InheritedData {
				t.Fatal("restored branch: subscriptions kept")
			}
			// The restored branch is independent of the snapshot.
			del, err := e.svc.DeleteSnapshot(ctx, noIdem, pid, sn.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := runStorageOp(t, e.ops, del.Operations[0]); err != nil {
				t.Fatal(err)
			}
			if _, ok := e.st.Timeline(tenant, sn.TimelineID); ok {
				t.Fatal("snapshot timeline kept")
			}
		})
	}
}

func TestRestoreSnapshotOntoBranch(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main, tenant := e.res.Project.ID, e.res.Branch, e.res.Project.TenantID
	sn := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID, Lsn: 0x800000})
	dev := e.branch(t, "dev", "", 0)
	if _, err := e.svc.UpdateBranch(ctx, noIdem, control.UpdateBranchInput{ProjectID: pid, BranchID: main.ID, Protected: ptr(true)}); err != nil {
		t.Fatal(err)
	}

	// A protected branch with a child, restored without a backup name:
	// the backup keeps the old data and takes the child.
	res, err := e.svc.RestoreSnapshot(ctx, noIdem, control.RestoreSnapshotInput{ProjectID: pid, SnapshotID: sn.ID, TargetBranchID: main.ID})
	if err != nil {
		t.Fatal(err)
	}
	want := []core.OperationAction{core.ActionRestoreBranch, core.ActionRestartCompute}
	if got := actions(res.Operations); !slices.Equal(got, want) {
		t.Fatalf("operations %v", got)
	}
	for range 2 {
		if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
			t.Fatal(err)
		}
	}
	e.store.FinishOperations()
	got := e.get(t, main.ID)
	tl, _ := e.store.Timeline(got.CurrentTimelineID)
	spec, _ := e.st.Timeline(tenant, got.CurrentTimelineID)
	if got.ParentID != "" || got.CurrentTimelineID == main.CurrentTimelineID || !tl.AncestorTimelineID.IsZero() || !spec.AncestorTimelineID.IsZero() {
		t.Fatalf("branch %+v, timeline %+v, storage %+v", got, tl, spec)
	}
	if !e.st.Archived(sn.TimelineID) {
		t.Fatal("snapshot timeline not archived again")
	}
	bs, _ := e.svc.ListBranches(ctx, pid)
	i := slices.IndexFunc(bs, func(b core.Branch) bool { return b.Kind == core.BranchBackup })
	if i < 0 {
		t.Fatalf("no backup in %+v", bs)
	}
	backup := bs[i]
	if backup.CurrentTimelineID != main.CurrentTimelineID || backup.ParentID != "" {
		t.Fatalf("backup %+v", backup)
	}
	if d := e.get(t, dev.Branch.ID); d.ParentID != backup.ID {
		t.Fatalf("dev %+v, want parent %s", d, backup.ID)
	}
	if cc := e.config(t, e.res.Endpoint.ID); !cc.InheritedData {
		t.Fatal("restored branch: subscriptions kept")
	}

	// A taken backup name; a schema-only target.
	if _, err := e.svc.RestoreSnapshot(ctx, noIdem, control.RestoreSnapshotInput{
		ProjectID: pid, SnapshotID: sn.ID, TargetBranchID: main.ID, PreserveUnderName: "dev",
	}); !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("taken backup name: %v", err)
	}
}

func TestSnapshotOutlivesBranch(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main, tenant := e.res.Project.ID, e.res.Branch, e.res.Project.TenantID
	base := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID})
	// A second root branch, from the snapshot.
	res, err := e.svc.RestoreSnapshot(ctx, noIdem, control.RestoreSnapshotInput{ProjectID: pid, SnapshotID: base.ID, Name: "root2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range res.Operations {
		if err := runStorageOp(t, e.ops, op); err != nil {
			t.Fatal(err)
		}
	}
	e.store.FinishOperations()
	root2 := res.Branch
	sn := e.snapshot(t, control.CreateSnapshotInput{BranchID: root2.ID})
	if _, err := e.svc.UpdateBackupSchedule(ctx, noIdem, pid, root2.ID, []control.BackupScheduleEntry{
		{Frequency: core.BackupDaily, Hour: 1, Retention: 24 * time.Hour},
	}); err != nil {
		t.Fatal(err)
	}

	del, err := e.svc.DeleteBranch(ctx, noIdem, pid, root2.ID)
	if err != nil {
		t.Fatal(err)
	}
	// delete_timeline finishes but keeps the timeline the snapshot's
	// branches from.
	if err := runStorageOp(t, e.ops, opFor(del.Operations, core.ActionDeleteTimeline)); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if _, ok := e.st.Timeline(tenant, root2.CurrentTimelineID); !ok {
		t.Fatal("timeline under a snapshot deleted")
	}
	if got, err := e.svc.GetSnapshot(ctx, pid, sn.ID); err != nil || got.State != core.SnapshotReady {
		t.Fatalf("snapshot after its branch went: %+v %v", got, err)
	}
	if err := e.store.ReadTx(ctx, func(tx core.Tx) error {
		ss, err := tx.ListBackupSchedules(ctx, root2.ID)
		if err == nil && len(ss) != 0 {
			t.Errorf("backup schedule of a deleted branch: %+v", ss)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Still restorable.
	if _, err := e.svc.RestoreSnapshot(ctx, noIdem, control.RestoreSnapshotInput{ProjectID: pid, SnapshotID: sn.ID}); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	// A restore from it is still creating its timeline: deleting the
	// snapshot leaves the snapshot's timeline to the orphan sweep.
	d, err := e.svc.DeleteSnapshot(ctx, noIdem, pid, sn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, d.Operations[0]); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.st.Timeline(tenant, sn.TimelineID); !ok {
		t.Fatal("snapshot timeline deleted under a child")
	}
}

func TestSnapshotDeleteFreesBranchTimeline(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main, tenant := e.res.Project.ID, e.res.Branch, e.res.Project.TenantID
	base := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID})
	res, err := e.svc.RestoreSnapshot(ctx, noIdem, control.RestoreSnapshotInput{ProjectID: pid, SnapshotID: base.ID, Name: "root2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range res.Operations {
		if err := runStorageOp(t, e.ops, op); err != nil {
			t.Fatal(err)
		}
	}
	e.store.FinishOperations()
	root2 := res.Branch
	sn := e.snapshot(t, control.CreateSnapshotInput{BranchID: root2.ID})
	del, err := e.svc.DeleteBranch(ctx, noIdem, pid, root2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, opFor(del.Operations, core.ActionDeleteTimeline)); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	d, err := e.svc.DeleteSnapshot(ctx, noIdem, pid, sn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, d.Operations[0]); err != nil {
		t.Fatal(err)
	}
	for _, id := range []pgident.TimelineID{sn.TimelineID, root2.CurrentTimelineID} {
		if _, ok := e.st.Timeline(tenant, id); ok {
			t.Errorf("timeline %s kept", id)
		}
		if tl, _ := e.store.Timeline(id); tl.DeletedAt == nil {
			t.Errorf("timeline %s not marked deleted", id)
		}
	}
}

func TestBackupSchedules(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	dev := e.branch(t, "dev", "", 0)
	daily := control.BackupScheduleEntry{Frequency: core.BackupDaily, Hour: 3, Retention: 7 * 24 * time.Hour}
	// The weekly slot falls three days from today, after the steps below
	// that run the sweeper; a fixed weekday made "next day" see it due
	// as well on some days of the week.
	weekday := (time.Now().UTC().Weekday() + 3) % 7
	isoWeekday := int(weekday)
	if isoWeekday == 0 {
		isoWeekday = 7
	}
	weekly := control.BackupScheduleEntry{Frequency: core.BackupWeekly, Hour: 4, Weekday: isoWeekday, Retention: 30 * 24 * time.Hour}
	for name, tc := range map[string]struct {
		branch  string
		entries []control.BackupScheduleEntry
	}{
		"child branch":   {dev.Branch.ID, []control.BackupScheduleEntry{daily}},
		"twice daily":    {main.ID, []control.BackupScheduleEntry{daily, daily}},
		"hour 24":        {main.ID, []control.BackupScheduleEntry{{Frequency: core.BackupDaily, Hour: 24, Retention: time.Hour}}},
		"weekly no day":  {main.ID, []control.BackupScheduleEntry{{Frequency: core.BackupWeekly, Retention: time.Hour}}},
		"short keep":     {main.ID, []control.BackupScheduleEntry{{Frequency: core.BackupDaily, Retention: time.Minute}}},
		"unknown period": {main.ID, []control.BackupScheduleEntry{{Frequency: "hourly", Retention: time.Hour}}},
	} {
		if _, err := e.svc.UpdateBackupSchedule(ctx, noIdem, pid, tc.branch, tc.entries); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ss, err := e.svc.UpdateBackupSchedule(ctx, noIdem, pid, main.ID, []control.BackupScheduleEntry{weekly, daily})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 || ss[0].Frequency != core.BackupDaily || ss[1].NextAt.Weekday() != weekday || ss[1].NextAt.Hour() != 4 {
		t.Fatalf("schedule %+v", ss)
	}
	got, err := e.svc.GetBackupSchedule(ctx, pid, main.ID)
	if err != nil || len(got) != 2 {
		t.Fatalf("get: %+v %v", got, err)
	}

	clock := ss[0].NextAt
	sw := control.NewSweeper(e.svc, e.rt, control.SweeperConfig{Now: func() time.Time { return clock }})
	run := func(step string, want int) {
		t.Helper()
		if n, err := sw.Snapshots(ctx); err != nil || n != want {
			t.Fatalf("%s: %d %v, want %d", step, n, err, want)
		}
	}
	run("daily due", 1)
	list, _ := e.svc.ListSnapshots(ctx, pid)
	if len(list) != 1 || list[0].Frequency != core.BackupDaily || list[0].ExpiresAt == nil || list[0].SourceBranchID != main.ID {
		t.Fatalf("scheduled snapshot %+v", list)
	}
	run("not due again", 0)
	if got, _ := e.svc.GetBackupSchedule(ctx, pid, main.ID); !got[0].NextAt.Equal(ss[0].NextAt.Add(24 * time.Hour)) {
		t.Fatalf("next %s", got[0].NextAt)
	}
	// While the snapshot's create_snapshot is unfinished, the next one
	// still schedules (shared locks).
	clock = clock.Add(24 * time.Hour)
	run("next day", 1)
	e.store.FinishOperations()

	// A full project skips the slot but moves on.
	l := testLimits
	l.MaxSnapshots = 2
	if _, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, Limits: &l}); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(24 * time.Hour)
	run("full", 0)
	if got, _ := e.svc.GetBackupSchedule(ctx, pid, main.ID); !got[0].NextAt.After(clock) {
		t.Fatalf("slot not skipped: %s", got[0].NextAt)
	}

	// Expiry deletes them after their retention.
	clock = clock.Add(8 * 24 * time.Hour)
	if n, err := sw.ExpireSnapshots(ctx); err != nil || n != 2 {
		t.Fatalf("expired %d %v", n, err)
	}
	if list, _ := e.svc.ListSnapshots(ctx, pid); len(list) != 0 {
		t.Fatalf("after expiry %+v", list)
	}
	// Clearing the schedule.
	if ss, err := e.svc.UpdateBackupSchedule(ctx, noIdem, pid, main.ID, nil); err != nil || len(ss) != 0 {
		t.Fatalf("clear: %+v %v", ss, err)
	}
}

func TestSnapshotRestoreCooldown(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	sn := e.snapshot(t, control.CreateSnapshotInput{BranchID: main.ID, Lsn: 0x800000})
	if got := e.get(t, main.ID); got.SnapshotRestoredAt != nil {
		t.Fatalf("snapshot restore time before any restore: %v", got.SnapshotRestoredAt)
	}

	// Onto a branch: the swap records the time.
	before := time.Now().Add(-time.Millisecond)
	res, err := e.svc.RestoreSnapshot(ctx, noIdem, control.RestoreSnapshotInput{ProjectID: pid, SnapshotID: sn.ID, TargetBranchID: main.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if got := e.get(t, main.ID); got.SnapshotRestoredAt == nil || got.SnapshotRestoredAt.Before(before) {
		t.Fatalf("snapshot restore time %v, want after %v", got.SnapshotRestoredAt, before)
	}

	// A child of the restored branch cannot be reset from it, at the head,
	// an LSN or (refused before storage is asked) a timestamp.
	dev := e.branch(t, "dev", main.ID, 0)
	if _, err := e.svc.ResetBranch(ctx, noIdem, pid, dev.Branch.ID, ""); !errors.Is(err, core.ErrFailedPrecondition) ||
		!strings.Contains(err.Error(), "snapshot restore cooldown") {
		t.Fatalf("reset during the cooldown: %v", err)
	}
	svc := control.New(e.store, e.jobs, control.Config{RegionID: "local", History: e.st})
	e.st.LsnAt = func(pgident.TimelineID, time.Time) core.LsnAtTime {
		t.Error("storage asked for a timestamp during the cooldown")
		return core.LsnAtTime{Lsn: 0x800000, Kind: core.LsnPresent}
	}
	for name, in := range map[string]control.RestoreBranchInput{
		"lsn":       {SourceLsn: 0x800000},
		"timestamp": {SourceTimestamp: time.Now().Add(-time.Minute)},
	} {
		in.ProjectID, in.BranchID, in.SourceBranchID = pid, dev.Branch.ID, main.ID
		if _, err := svc.RestoreBranch(ctx, noIdem, in); !errors.Is(err, core.ErrFailedPrecondition) ||
			!strings.Contains(err.Error(), "snapshot restore cooldown") {
			t.Fatalf("restore from the parent at a %s during the cooldown: %v", name, err)
		}
	}

	// With the cooldown off, the reset goes through.
	off := control.New(e.store, e.jobs, control.Config{RegionID: "local", SnapshotRestoreCooldown: -1})
	if _, err := off.ResetBranch(ctx, noIdem, pid, dev.Branch.ID, ""); err != nil {
		t.Fatalf("reset without a cooldown: %v", err)
	}
	e.store.FinishOperations()

	// The restored branch itself may use its own history once the restore
	// finished.
	if _, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: main.ID, SourceBranchID: main.ID, SourceLsn: 0x10, PreserveUnderName: "main_pitr",
	}); err != nil {
		t.Fatalf("own-history restore after the snapshot restore: %v", err)
	}
	e.store.FinishOperations()

	// To a new branch: the branch carries the time from the start.
	nb, err := e.svc.RestoreSnapshot(ctx, noIdem, control.RestoreSnapshotInput{ProjectID: pid, SnapshotID: sn.ID, Name: "restored"})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.get(t, nb.Branch.ID); got.SnapshotRestoredAt == nil || !got.SnapshotRestoredAt.Equal(got.CreatedAt) {
		t.Fatalf("new branch: snapshot restore time %v, created %v", got.SnapshotRestoredAt, got.CreatedAt)
	}
}
