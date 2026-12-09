package store_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

func TestCoreStoreSnapshots(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	newID := func() string { return uuid.Must(uuid.NewV7()).String() }
	p := core.Project{
		ID: newID(), Name: "s", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
		Limits: core.ProjectLimits{MaxSnapshots: 7},
	}
	root := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	main := core.Branch{
		ID: newID(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: root.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	snapTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: root.ID, AncestorLsn: 0x1000, CreatedAt: now}
	op := core.Operation{
		ID: newID(), ProjectID: p.ID, BranchID: main.ID, Action: core.ActionCreateSnapshot,
		Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
	}
	ts := now.Add(-time.Hour)
	exp := now.Add(24 * time.Hour)
	snap := core.Snapshot{
		ID: newID(), ProjectID: p.ID, Name: "nightly", SourceBranchID: main.ID, TimelineID: snapTL.ID,
		SourceTimestamp: &ts, Frequency: core.BackupDaily, ExpiresAt: &exp, OperationID: op.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	in := func(fn func(tx core.Tx) error) error { return s.InTx(ctx, fn) }
	if err := in(func(tx core.Tx) error {
		for _, f := range []func() error{
			func() error { return tx.CreateProject(ctx, &p) },
			func() error { return tx.CreateTimeline(ctx, &root) },
			func() error { return tx.CreateTimeline(ctx, &snapTL) },
			func() error { return tx.CreateBranch(ctx, &main) },
			func() error { return tx.CreateOperation(ctx, &op) },
			func() error { return tx.CreateSnapshot(ctx, &snap) },
		} {
			if err := f(); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	want := snap
	want.Lsn, want.State = 0x1000, core.SnapshotCreating
	err := in(func(tx core.Tx) error {
		if got, err := tx.GetProject(ctx, p.ID); err != nil || got.Limits.MaxSnapshots != 7 {
			t.Errorf("limits: %+v %v", got.Limits, err)
		}
		for name, get := range map[string]func() (core.Snapshot, error){
			"id":        func() (core.Snapshot, error) { return tx.GetSnapshot(ctx, snap.ID) },
			"operation": func() (core.Snapshot, error) { return tx.GetSnapshotByOperation(ctx, op.ID) },
			"timeline":  func() (core.Snapshot, error) { return tx.GetSnapshotByTimeline(ctx, snapTL.ID) },
		} {
			if got, err := get(); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("by %s:\n got %+v %v\nwant %+v", name, got, err, want)
			}
		}
		if _, err := tx.GetSnapshot(ctx, newID()); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("unknown snapshot: %v", err)
		}
		if n, err := tx.CountSnapshots(ctx, p.ID); err != nil || n != 1 {
			t.Errorf("count: %d %v", n, err)
		}
		if kids, err := tx.ListChildTimelines(ctx, root.ID); err != nil || len(kids) != 1 || kids[0].ID != snapTL.ID {
			t.Errorf("children: %+v %v", kids, err)
		}
		// A live snapshot's timeline is nobody's orphan.
		if all, err := tx.ListOrphanedTimelines(ctx, now.Add(time.Hour), 10); err != nil || len(all) != 0 {
			t.Errorf("orphans of a live snapshot: %+v %v", all, err)
		}
		if err := tx.MarkTimelineReady(ctx, snapTL.ID, 0x1000); err != nil {
			return err
		}
		if got, err := tx.GetSnapshot(ctx, snap.ID); err != nil || got.State != core.SnapshotReady {
			t.Errorf("ready: %+v %v", got, err)
		}
		upd := snap
		upd.Name, upd.ExpiresAt, upd.UpdatedAt = "renamed", nil, now.Add(time.Minute)
		if err := tx.UpdateSnapshot(ctx, &upd); err != nil {
			return err
		}
		if got, err := tx.ListSnapshots(ctx, p.ID); err != nil || len(got) != 1 || got[0].Name != "renamed" || got[0].ExpiresAt != nil {
			t.Errorf("list after update: %+v %v", got, err)
		}
		// Expiry.
		if got, err := tx.ListExpiredSnapshots(ctx, now.Add(48*time.Hour), 10); err != nil || len(got) != 0 {
			t.Errorf("expired without expiry: %+v %v", got, err)
		}
		upd.ExpiresAt = &exp
		if err := tx.UpdateSnapshot(ctx, &upd); err != nil {
			return err
		}
		if got, err := tx.ListExpiredSnapshots(ctx, exp, 10); err != nil || len(got) != 1 || got[0].ID != snap.ID {
			t.Errorf("expired: %+v %v", got, err)
		}
		if got, err := tx.ListExpiredSnapshots(ctx, exp.Add(-time.Second), 10); err != nil || len(got) != 0 {
			t.Errorf("not yet expired: %+v %v", got, err)
		}

		// Logical size: unknown until create_snapshot records it.
		if got, err := tx.ListSnapshotSizes(ctx, []string{p.ID}); err != nil || len(got) != 0 {
			t.Errorf("sizes before any is known: %+v %v", got, err)
		}
		if err := tx.SetSnapshotLogicalSize(ctx, newID(), 1); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("size of an unknown snapshot: %v", err)
		}
		if err := tx.SetSnapshotLogicalSize(ctx, snap.ID, 123<<20); err != nil {
			return err
		}
		if got, err := tx.GetSnapshot(ctx, snap.ID); err != nil || got.LogicalSize == nil || *got.LogicalSize != 123<<20 {
			t.Errorf("size: %+v %v", got, err)
		}
		wantSizes := []core.SnapshotSize{{ProjectID: p.ID, SnapshotID: snap.ID, TimelineID: snapTL.ID, Bytes: 123 << 20}}
		if got, err := tx.ListSnapshotSizes(ctx, []string{"not-a-uuid", newID(), p.ID}); err != nil || !reflect.DeepEqual(got, wantSizes) {
			t.Errorf("sizes:\n got %+v %v\nwant %+v", got, err, wantSizes)
		}
		if got, err := tx.ListSnapshotSizes(ctx, []string{newID()}); err != nil || len(got) != 0 {
			t.Errorf("sizes of another project: %+v %v", got, err)
		}
		if got, err := tx.ListSnapshotSizes(ctx, nil); err != nil || len(got) != 0 {
			t.Errorf("sizes of no project: %+v %v", got, err)
		}
		// A deleted project's snapshots are not reported.
		if err := tx.SoftDeleteProject(ctx, p.ID, now); err != nil {
			return err
		}
		if got, err := tx.ListSnapshotSizes(ctx, []string{p.ID}); err != nil || len(got) != 0 {
			t.Errorf("sizes of a deleted project: %+v %v", got, err)
		}
		if err := tx.RecoverProject(ctx, p.ID, now); err != nil {
			return err
		}

		// A restore from the snapshot: a timeline that branches from it.
		restored := core.Timeline{
			ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: snapTL.ID,
			SourceSnapshotID: snap.ID, CreatedAt: now,
		}
		if err := tx.CreateTimeline(ctx, &restored); err != nil {
			return err
		}
		if got, err := tx.GetTimeline(ctx, restored.ID); err != nil || got.SourceSnapshotID != snap.ID {
			t.Errorf("restored timeline: %+v %v", got, err)
		}
		if ok, err := tx.IsRestoredTimeline(ctx, restored.ID); err != nil || !ok {
			t.Errorf("restored from a snapshot: %v %v", ok, err)
		}
		if ok, err := tx.IsRestoredTimeline(ctx, snapTL.ID); err != nil || ok {
			t.Errorf("snapshot timeline: %v %v", ok, err)
		}
		// A restore onto a branch from the snapshot records the snapshot,
		// not a source branch.
		rop := core.Operation{
			ID: newID(), ProjectID: p.ID, BranchID: main.ID, Action: core.ActionRestoreBranch,
			Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
		}
		r := core.BranchRestore{
			OperationID: rop.ID, ProjectID: p.ID, BranchID: main.ID, SourceSnapshotID: snap.ID,
			OldTimelineID: root.ID, NewTimelineID: restored.ID, BackupBranchID: newID(), BackupBranchName: "main_old",
			CreatedAt: now,
		}
		if err := tx.CreateOperation(ctx, &rop); err != nil {
			return err
		}
		if err := tx.CreateBranchRestore(ctx, &r); err != nil {
			return err
		}
		if got, err := tx.GetBranchRestore(ctx, rop.ID); err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("restore:\n got %+v %v\nwant %+v", got, err, r)
		}

		// Soft delete: the snapshot's timeline becomes the source
		// branch's orphan once nothing branches from it.
		dop := core.Operation{
			ID: newID(), ProjectID: p.ID, BranchID: main.ID, Action: core.ActionDeleteSnapshot,
			Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
		}
		if err := tx.CreateOperation(ctx, &dop); err != nil {
			return err
		}
		if err := tx.SoftDeleteSnapshot(ctx, snap.ID, dop.ID, now); err != nil {
			return err
		}
		if err := tx.SoftDeleteSnapshot(ctx, snap.ID, dop.ID, now); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("second delete: %v", err)
		}
		if _, err := tx.GetSnapshot(ctx, snap.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("deleted snapshot: %v", err)
		}
		if got, err := tx.GetSnapshotByOperation(ctx, dop.ID); err != nil || got.ID != snap.ID || got.DeletedAt == nil || got.DeleteOperationID != dop.ID {
			t.Errorf("by delete operation: %+v %v", got, err)
		}
		if n, err := tx.CountSnapshots(ctx, p.ID); err != nil || n != 0 {
			t.Errorf("count after delete: %d %v", n, err)
		}
		if got, err := tx.ListSnapshotSizes(ctx, []string{p.ID}); err != nil || len(got) != 0 {
			t.Errorf("sizes after delete: %+v %v", got, err)
		}
		if all, err := tx.ListOrphanedTimelines(ctx, now.Add(time.Hour), 10); err != nil || len(all) != 0 {
			t.Errorf("orphans with a child: %+v %v", all, err)
		}
		if err := tx.MarkTimelineDeleted(ctx, restored.ID, now); err != nil {
			return err
		}
		all, err := tx.ListOrphanedTimelines(ctx, now.Add(time.Hour), 10)
		if err != nil || len(all) != 1 || all[0].ID != snapTL.ID || all[0].BranchID != main.ID {
			t.Errorf("orphaned snapshot timeline: %+v %v", all, err)
		}
		if tls, err := tx.ListBranchOrphanedTimelines(ctx, main.ID); err != nil || len(tls) != 1 || tls[0].ID != snapTL.ID {
			t.Errorf("main owns: %+v %v", tls, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCoreStoreBackupSchedules(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	newID := func() string { return uuid.Must(uuid.NewV7()).String() }
	p := core.Project{
		ID: newID(), Name: "b", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	root := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	main := core.Branch{
		ID: newID(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: root.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	in := func(fn func(tx core.Tx) error) error { return s.InTx(ctx, fn) }
	if err := in(func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &p); err != nil {
			return err
		}
		if err := tx.CreateTimeline(ctx, &root); err != nil {
			return err
		}
		return tx.CreateBranch(ctx, &main)
	}); err != nil {
		t.Fatal(err)
	}
	entry := func(f core.BackupFrequency, next time.Time) core.BackupSchedule {
		e := core.BackupSchedule{
			BranchID: main.ID, ProjectID: p.ID, Frequency: f, Hour: 3,
			Retention: 7 * 24 * time.Hour, NextAt: next, CreatedAt: now, UpdatedAt: now,
		}
		switch f {
		case core.BackupWeekly:
			e.Weekday = 1
		case core.BackupMonthly:
			e.DayOfMonth = 1
		}
		return e
	}
	weekly, daily := entry(core.BackupWeekly, now.Add(2*time.Hour)), entry(core.BackupDaily, now.Add(time.Hour))
	err := in(func(tx core.Tx) error {
		if err := tx.ReplaceBackupSchedules(ctx, main.ID, []core.BackupSchedule{weekly, daily}); err != nil {
			return err
		}
		got, err := tx.ListBackupSchedules(ctx, main.ID)
		if err != nil || !reflect.DeepEqual(got, []core.BackupSchedule{daily, weekly}) {
			t.Errorf("schedule:\n got %+v %v", got, err)
		}
		if due, err := tx.ListDueBackupSchedules(ctx, now.Add(90*time.Minute), 10); err != nil || len(due) != 1 || due[0].Frequency != core.BackupDaily {
			t.Errorf("due: %+v %v", due, err)
		}
		if err := tx.SetBackupScheduleNext(ctx, main.ID, core.BackupDaily, now.Add(25*time.Hour), now); err != nil {
			return err
		}
		if due, err := tx.ListDueBackupSchedules(ctx, now.Add(3*time.Hour), 10); err != nil || len(due) != 1 || due[0].Frequency != core.BackupWeekly {
			t.Errorf("due after advancing: %+v %v", due, err)
		}
		if err := tx.SetBackupScheduleNext(ctx, main.ID, core.BackupMonthly, now, now); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("advance a missing entry: %v", err)
		}
		// A deleted branch's entries are never due.
		if err := tx.SoftDeleteBranch(ctx, main.ID, now); err != nil {
			return err
		}
		if due, err := tx.ListDueBackupSchedules(ctx, now.Add(72*time.Hour), 10); err != nil || len(due) != 0 {
			t.Errorf("due on a deleted branch: %+v %v", due, err)
		}
		if err := tx.ReplaceBackupSchedules(ctx, main.ID, nil); err != nil {
			return err
		}
		if got, err := tx.ListBackupSchedules(ctx, main.ID); err != nil || len(got) != 0 {
			t.Errorf("cleared: %+v %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
