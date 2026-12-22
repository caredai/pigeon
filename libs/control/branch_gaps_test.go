package control_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

type fakeSlotCleaner struct {
	dropAll      atomic.Int32
	dropInactive atomic.Int32
}

func (f *fakeSlotCleaner) DropAllSlots(context.Context, core.ComputeInstance) error {
	f.dropAll.Add(1)
	return nil
}

func (f *fakeSlotCleaner) DropInactiveSlots(context.Context, core.ComputeInstance, time.Duration) error {
	f.dropInactive.Add(1)
	return nil
}

func TestAutoArchiveOnUnarchivedLimit(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStore()
	svc := control.New(st, &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})

	proj, err := svc.CreateProject(ctx, control.Idempotency{}, control.CreateProjectInput{
		Name:   "auto-arch",
		Limits: core.ProjectLimits{MaxUnarchivedBranches: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()

	// Create child 1 (unarchived count is now 2 = max).
	b1, err := svc.CreateBranch(ctx, control.Idempotency{}, control.CreateBranchInput{
		ProjectID: proj.Project.ID, Name: "child-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()

	// Creating child 2 should auto-archive child-1 instead of failing!
	b2, err := svc.CreateBranch(ctx, control.Idempotency{}, control.CreateBranchInput{
		ProjectID: proj.Project.ID, Name: "child-2",
	})
	if err != nil {
		t.Fatalf("CreateBranch at unarchived limit should auto-archive: %v", err)
	}
	foundArchive := false
	for _, op := range b2.Operations {
		if op.Action == core.ActionArchiveTimeline && op.BranchID == b1.Branch.ID {
			foundArchive = true
		}
	}
	if !foundArchive {
		t.Errorf("expected archive_timeline op for %s in %+v", b1.Branch.ID, b2.Operations)
	}
	got1, err := svc.GetBranch(ctx, proj.Project.ID, b1.Branch.ID)
	if err != nil || !got1.Branch.Archived {
		t.Errorf("child-1 should be marked archived: %+v %v", got1.Branch, err)
	}
}

func TestTimeTravelPerProjectCap(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStore()
	svc := control.New(st, &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})
	proj, err := svc.CreateProject(ctx, control.Idempotency{}, control.CreateProjectInput{Name: "tt-cap"})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()

	rt := controltest.NewRuntime()
	hist := &fakeHistory{low: pgident.Lsn(100), last: pgident.Lsn(500)}
	computes := control.NewComputes(st, rt, control.ComputesConfig{
		SpecURL:                 "http://pigeon.test",
		History:                 hist,
		MaxTimeTravelPerProject: 2,
	})
	if _, err := computes.WakeTimeTravel(ctx, proj.Endpoint.ID, control.TimeTravelTarget{Lsn: 100}); err != nil {
		t.Fatalf("tt 1: %v", err)
	}
	if _, err := computes.WakeTimeTravel(ctx, proj.Endpoint.ID, control.TimeTravelTarget{Lsn: 200}); err != nil {
		t.Fatalf("tt 2: %v", err)
	}
	// Reusing an existing target at LSN 100 still works.
	if _, err := computes.WakeTimeTravel(ctx, proj.Endpoint.ID, control.TimeTravelTarget{Lsn: 100}); err != nil {
		t.Fatalf("tt reuse: %v", err)
	}
	// A 3rd distinct target exceeds the cap.
	if _, err := computes.WakeTimeTravel(ctx, proj.Endpoint.ID, control.TimeTravelTarget{Lsn: 300}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Errorf("tt 3: got %v, want ErrLimitExceeded", err)
	}
}

type fakeHistory struct {
	low, last pgident.Lsn
}

func (f *fakeHistory) LsnByTimestamp(context.Context, pgident.TenantID, pgident.TimelineID, time.Time) (core.LsnAtTime, error) {
	return core.LsnAtTime{Lsn: f.last, Kind: core.LsnPresent}, nil
}

func (f *fakeHistory) ReadableLsns(context.Context, pgident.TenantID, pgident.TimelineID) (pgident.Lsn, pgident.Lsn, error) {
	return f.low, f.last, nil
}

func TestSlotGCAndMaintenanceNotices(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStore()
	svc := control.New(st, &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})
	proj, err := svc.CreateProject(ctx, control.Idempotency{}, control.CreateProjectInput{
		Name:   "slot-maint",
		Limits: core.ProjectLimits{AllowFixedSizeCompute: true, AllowDisableSuspend: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()
	if _, err := svc.UpdateProject(ctx, control.Idempotency{}, control.UpdateProjectInput{
		ProjectID: proj.Project.ID, EnableLogicalReplication: true,
	}); err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()

	cleaner := &fakeSlotCleaner{}
	rt := controltest.NewRuntime()
	computes := control.NewComputes(st, rt, control.ComputesConfig{
		SpecURL:     "http://pigeon.test",
		Image:       "v1",
		SlotCleaner: cleaner,
	})

	// Wake the endpoint then suspend it so it enters ComputeIdle.
	if _, err := computes.WakeCompute(ctx, proj.Endpoint.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.InTx(ctx, func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(ctx, proj.Endpoint.ID)
		if err != nil {
			return err
		}
		for _, stNext := range []core.ComputeState{core.ComputeSuspending, core.ComputeIdle} {
			from := ep.Generation
			cid := ep.ComputeID
			if stNext == core.ComputeIdle {
				cid = ""
			}
			if _, err := ep.Transition(stNext, cid, time.Now().UTC()); err != nil {
				return err
			}
			if _, err := tx.TransitionEndpoint(ctx, &ep, from); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Idle endpoint older than 40h gets drop_slots_pending flagged by CleanInactiveSlots.
	now := time.Now().UTC().Add(48 * time.Hour)
	var notices []control.MaintenanceScheduled
	sw := control.NewSweeper(svc, rt, control.SweeperConfig{
		Image:           "v2",
		SlotCleaner:     cleaner,
		SlotIdleTimeout: 40 * time.Hour,
		Now:             func() time.Time { return now },
		OnMaintenanceScheduled: func(_ context.Context, _ core.Tx, n control.MaintenanceScheduled) error {
			notices = append(notices, n)
			return nil
		},
		OnLargeMaintenanceNotice: func(_ context.Context, _ core.Tx, n control.MaintenanceScheduled) error {
			notices = append(notices, n)
			return nil
		},
	})
	n, err := sw.CleanInactiveSlots(ctx)
	if err != nil || n != 1 {
		t.Fatalf("CleanInactiveSlots idle = (%d, %v), want (1, nil)", n, err)
	}
	// Waking the primary triggers DropAllSlots and clears drop_slots_pending.
	if _, err := computes.WakeCompute(ctx, proj.Endpoint.ID); err != nil {
		t.Fatal(err)
	}
	if cleaner.dropAll.Load() != 1 {
		t.Errorf("dropAll = %d, want 1", cleaner.dropAll.Load())
	}
	// Active compute gets DropInactiveSlots called on sweep.
	n, err = sw.CleanInactiveSlots(ctx)
	if err != nil || n != 1 || cleaner.dropInactive.Load() != 1 {
		t.Errorf("CleanInactiveSlots active = (%d, %v, calls=%d)", n, err, cleaner.dropInactive.Load())
	}

	// UrgentMaintenance restarts active outdated compute immediately outside any window.
	restarted, err := sw.UrgentMaintenance(ctx, nil)
	if err != nil || restarted != 1 {
		t.Fatalf("UrgentMaintenance = (%d, %v), want (1, nil)", restarted, err)
	}
	if len(notices) != 1 || !notices[0].Urgent {
		t.Errorf("urgent notice = %+v", notices)
	}
	st.FinishOperations()

	// >16 CU compute gets per-compute ManualRestartRequired notice (deduplicated).
	suspendOff := int64(computeplan.SuspendDisabled)
	large, err := svc.CreateBranch(ctx, control.Idempotency{}, control.CreateBranchInput{
		ProjectID: proj.Project.ID, Name: "large-br",
		Endpoint: &control.ComputeSettings{
			Bounds:                computeplan.Bounds{Min: 20, Max: 20},
			SuspendTimeoutSeconds: &suspendOff,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()
	if _, err := computes.WakeCompute(ctx, large.Endpoints[0].ID); err != nil {
		t.Fatal(err)
	}
	now = time.Now().UTC().Add(30 * 24 * time.Hour)
	notices = nil
	if _, err := sw.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	foundManual := false
	for _, m := range notices {
		if m.ManualRestartRequired && len(m.EndpointIDs) == 1 && m.EndpointIDs[0] == large.Endpoints[0].ID {
			foundManual = true
		}
	}
	if !foundManual {
		t.Errorf("expected ManualRestartRequired notice for >16 CU endpoint, got %+v", notices)
	}
	// Calling Maintain again does not duplicate the notice for the same compute/image.
	notices = nil
	if _, err := sw.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	for _, m := range notices {
		if m.ManualRestartRequired {
			t.Errorf("duplicate ManualRestartRequired notice: %+v", m)
		}
	}
}
