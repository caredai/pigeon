package api

import (
	"context"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
	snapshotv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/snapshot/v1"
)

// markSnapshotReady stands in for the create_snapshot operation's
// storage work.
func markSnapshotReady(t *testing.T, c *clients, id string, lsn pgident.Lsn) {
	t.Helper()
	err := c.store.InTx(context.Background(), func(tx core.Tx) error {
		sn, err := tx.GetSnapshot(context.Background(), id)
		if err != nil {
			return err
		}
		return tx.MarkTimelineReady(context.Background(), sn.TimelineID, lsn)
	})
	if err != nil {
		t.Fatal(err)
	}
	c.store.FinishOperations()
}

func TestSnapshots(t *testing.T) {
	c := newClients(t, testToken)
	ctx := context.Background()
	pr := createProjectRequest("demo")
	pr.GetLimits().SetMaxSnapshots(2)
	res, err := c.projects.CreateProject(ctx, pr)
	if err != nil {
		t.Fatal(err)
	}
	if res.GetProject().GetLimits().GetMaxSnapshots() != 2 {
		t.Errorf("max_snapshots: %v", res.GetProject().GetLimits())
	}
	c.store.FinishOperations()
	pid, mainID := res.GetProject().GetId(), res.GetBranch().GetId()

	cs := &snapshotv1.CreateSnapshotRequest{}
	cs.SetProjectId(pid)
	cs.SetBranchId(mainID)
	cs.SetLsn("bogus")
	_, err = c.snapshots.CreateSnapshot(ctx, cs)
	wantCode(t, "bad lsn", err, connect.CodeInvalidArgument)
	cs.SetLsn("0/169AD58")
	cs.SetName("before-migration")
	cs.SetExpiresIn(durationpb.New(24 * time.Hour))
	created, err := c.snapshots.CreateSnapshot(ctx, cs)
	if err != nil {
		t.Fatal(err)
	}
	sn := created.GetSnapshot()
	if sn.GetName() != "before-migration" || sn.GetSourceBranchId() != mainID ||
		sn.GetLsn() != "0/169AD58" || sn.GetState() != snapshotv1.State_STATE_CREATING ||
		!sn.HasExpireTime() || len(created.GetOperations()) != 1 ||
		created.GetOperations()[0].GetAction() != operationv1.Action_ACTION_CREATE_SNAPSHOT {
		t.Fatalf("create snapshot: %v", created)
	}
	lsn, _ := pgident.ParseLsn("0/169AD58")
	markSnapshotReady(t, c, sn.GetId(), lsn)

	gs := &snapshotv1.GetSnapshotRequest{}
	gs.SetProjectId(pid)
	gs.SetSnapshotId(sn.GetId())
	got, err := c.snapshots.GetSnapshot(ctx, gs)
	if err != nil || got.GetSnapshot().GetState() != snapshotv1.State_STATE_READY {
		t.Fatalf("get snapshot: %v %v", got, err)
	}

	us := &snapshotv1.UpdateSnapshotRequest{}
	us.SetProjectId(pid)
	us.SetSnapshotId(sn.GetId())
	us.SetName("renamed")
	us.SetExpiresIn(durationpb.New(0))
	upd, err := c.snapshots.UpdateSnapshot(ctx, us)
	if err != nil || upd.GetSnapshot().GetName() != "renamed" || upd.GetSnapshot().HasExpireTime() {
		t.Fatalf("update snapshot: %v %v", upd, err)
	}

	// Restore to a new root branch.
	rs := &snapshotv1.RestoreSnapshotRequest{}
	rs.SetProjectId(pid)
	rs.SetSnapshotId(sn.GetId())
	rs.SetName("restored")
	es := &endpointv1.ComputeSettings{}
	es.SetBounds(bounds(0.25, 1))
	rs.SetEndpoint(es)
	restored, err := c.snapshots.RestoreSnapshot(ctx, rs)
	if err != nil {
		t.Fatal(err)
	}
	if b := restored.GetBranch(); b.GetName() != "restored" || b.HasParentId() || len(restored.GetEndpoints()) != 1 ||
		len(restored.GetOperations()) != 3 || restored.GetOperations()[1].GetAction() != operationv1.Action_ACTION_DETACH_ANCESTOR {
		t.Errorf("restore to new: %v", restored)
	}
	if !restored.GetBranch().HasSnapshotRestoreTime() {
		t.Errorf("restored branch has no snapshot_restore_time: %v", restored.GetBranch())
	}
	c.store.FinishOperations()

	// Restore onto main keeps a backup.
	rs.ClearName()
	rs.ClearEndpoint()
	rs.SetTargetBranchId(mainID)
	rs.SetPreserveUnderName("main-old")
	onto, err := c.snapshots.RestoreSnapshot(ctx, rs)
	if err != nil {
		t.Fatal(err)
	}
	if onto.GetBranch().GetId() != mainID || len(onto.GetOperations()) == 0 ||
		onto.GetOperations()[0].GetAction() != operationv1.Action_ACTION_RESTORE_BRANCH {
		t.Errorf("restore onto: %v", onto)
	}
	c.store.FinishOperations()

	// Backup schedules.
	daily := &snapshotv1.BackupSchedule{}
	daily.SetFrequency(snapshotv1.Frequency_FREQUENCY_DAILY)
	daily.SetHour(3)
	daily.SetRetention(durationpb.New(7 * 24 * time.Hour))
	ub := &snapshotv1.UpdateBackupScheduleRequest{}
	ub.SetProjectId(pid)
	ub.SetBranchId(mainID)
	ub.SetSchedules([]*snapshotv1.BackupSchedule{daily})
	sched, err := c.snapshots.UpdateBackupSchedule(ctx, ub)
	if err != nil || len(sched.GetSchedules()) != 1 || !sched.GetSchedules()[0].HasNextSnapshotTime() ||
		sched.GetSchedules()[0].GetRetention().AsDuration() != 7*24*time.Hour {
		t.Fatalf("update schedule: %v %v", sched, err)
	}
	short := &snapshotv1.BackupSchedule{}
	short.SetFrequency(snapshotv1.Frequency_FREQUENCY_WEEKLY)
	short.SetWeekday(1)
	short.SetRetention(durationpb.New(time.Minute))
	ub.SetSchedules([]*snapshotv1.BackupSchedule{short})
	_, err = c.snapshots.UpdateBackupSchedule(ctx, ub)
	wantCode(t, "retention below minimum", err, connect.CodeInvalidArgument)
	gb := &snapshotv1.GetBackupScheduleRequest{}
	gb.SetProjectId(pid)
	gb.SetBranchId(mainID)
	gsch, err := c.snapshots.GetBackupSchedule(ctx, gb)
	if err != nil || len(gsch.GetSchedules()) != 1 ||
		gsch.GetSchedules()[0].GetFrequency() != snapshotv1.Frequency_FREQUENCY_DAILY {
		t.Errorf("get schedule: %v %v", gsch, err)
	}

	// The limit counts live snapshots.
	cs.ClearLsn()
	cs.SetName("second")
	if _, err := c.snapshots.CreateSnapshot(ctx, cs); err != nil {
		t.Fatal(err)
	}
	c.store.FinishOperations()
	cs.SetName("third")
	_, err = c.snapshots.CreateSnapshot(ctx, cs)
	wantCode(t, "max_snapshots", err, connect.CodeFailedPrecondition)

	ls := &snapshotv1.ListSnapshotsRequest{}
	ls.SetProjectId(pid)
	list, err := c.snapshots.ListSnapshots(ctx, ls)
	if err != nil || len(list.GetSnapshots()) != 2 {
		t.Errorf("list snapshots: %v %v", list, err)
	}

	ds := &snapshotv1.DeleteSnapshotRequest{}
	ds.SetProjectId(pid)
	ds.SetSnapshotId(sn.GetId())
	del, err := c.snapshots.DeleteSnapshot(ctx, ds)
	if err != nil || len(del.GetOperations()) != 1 ||
		del.GetOperations()[0].GetAction() != operationv1.Action_ACTION_DELETE_SNAPSHOT {
		t.Fatalf("delete snapshot: %v %v", del, err)
	}
	_, err = c.snapshots.GetSnapshot(ctx, gs)
	wantCode(t, "get deleted", err, connect.CodeNotFound)
}
