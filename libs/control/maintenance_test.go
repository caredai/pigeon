package control_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

type maintenanceEnv struct {
	*sweepEnv
	notices []control.MaintenanceScheduled
}

const (
	oldImage     = "compute:v1"
	currentImage = "compute:v2"
)

// 2026-12-07 is a Monday.
var maintenanceNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// weekend is Saturdays and Sundays, 03:00–04:00 UTC.
var weekend = core.MaintenanceWindow{Weekdays: []int{6, 7}, Start: 3 * time.Hour, End: 4 * time.Hour}

func newMaintenanceEnv(t *testing.T) *maintenanceEnv {
	t.Helper()
	m := &maintenanceEnv{sweepEnv: &sweepEnv{
		computeEnv: newComputeEnv(t, func(c *control.ComputesConfig) { c.Image = currentImage }),
		clock:      maintenanceNow,
	}}
	m.sw = control.NewSweeper(m.svc, m.rt, control.SweeperConfig{
		Image: currentImage,
		Now:   func() time.Time { return m.clock },
		OnMaintenanceScheduled: func(_ context.Context, tx core.Tx, n control.MaintenanceScheduled) error {
			// The hook runs in the transaction that sets the schedule.
			p, err := tx.GetProject(context.Background(), n.ProjectID)
			if err != nil || p.MaintenanceScheduledFor == nil || !p.MaintenanceScheduledFor.Equal(n.Start) {
				t.Errorf("hook sees %+v %v", p.MaintenanceScheduledFor, err)
			}
			m.notices = append(m.notices, n)
			return nil
		},
	})
	return m
}

// running creates a project whose primary compute runs image since
// started, and returns the project and endpoint IDs.
func (m *maintenanceEnv) running(t *testing.T, window *core.MaintenanceWindow, image string, started time.Time) (string, string) {
	t.Helper()
	res := m.newProject(t, func(in *control.CreateProjectInput) { in.MaintenanceWindow = window })
	if !res.Project.MaintenanceWindow.Equal(window) {
		t.Fatalf("window %+v", res.Project.MaintenanceWindow)
	}
	m.wake(t, res.Endpoint.ID)
	m.setStart(t, res.Endpoint.ID, image, started)
	return res.Project.ID, res.Endpoint.ID
}

// setStart rewrites when an endpoint's compute started and from which
// image.
func (m *maintenanceEnv) setStart(t *testing.T, id, image string, started time.Time) {
	t.Helper()
	err := m.store.InTx(context.Background(), func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(context.Background(), id)
		if err != nil {
			return err
		}
		from := ep.Generation
		ep.ImageVersion, ep.LastStartedAt, ep.Generation = image, started, from+1
		if ok, err := tx.TransitionEndpoint(context.Background(), &ep, from); err != nil || !ok {
			t.Fatalf("set start: %v %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (m *maintenanceEnv) sweep(t *testing.T, want int) {
	t.Helper()
	if n, err := m.sw.Maintain(context.Background()); err != nil || n != want {
		t.Fatalf("Maintain at %v: %d %v, want %d", m.clock, n, err, want)
	}
}

func (m *maintenanceEnv) scheduled(t *testing.T, projectID string) *time.Time {
	t.Helper()
	p, err := m.svc.GetProject(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	return p.MaintenanceScheduledFor
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestMaintenanceRestartsInWindow(t *testing.T) {
	m := newMaintenanceEnv(t)
	month := maintenanceNow.Add(-27 * 24 * time.Hour)
	pid, id := m.running(t, &weekend, oldImage, month)
	// Not eligible: the current image, a compute above 16 CU, one that
	// will not have run 28 days by the window.
	current, _ := m.running(t, &weekend, currentImage, month)
	big, bigID := m.running(t, &weekend, oldImage, month)
	err := m.store.InTx(context.Background(), func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(context.Background(), bigID)
		if err != nil {
			return err
		}
		ep.Bounds = computeplan.Bounds{Min: 32, Max: 32}
		return tx.UpdateEndpointSettings(context.Background(), &ep)
	})
	if err != nil {
		t.Fatal(err)
	}
	recent, _ := m.running(t, &weekend, oldImage, maintenanceNow.Add(-5*24*time.Hour))

	// Monday: the next weekend window at least a day away is Saturday
	// 03:00, by which the compute has run 31 days.
	m.sweep(t, 1)
	sat := at("2026-12-12T03:00:00Z")
	if got := m.scheduled(t, pid); got == nil || !got.Equal(sat) {
		t.Fatalf("scheduled for %v", got)
	}
	want := control.MaintenanceScheduled{ProjectID: pid, Start: sat, End: at("2026-12-12T04:00:00Z"), EndpointIDs: []string{id}}
	if len(m.notices) != 1 || !noticeEqual(m.notices[0], want) {
		t.Fatalf("notices %+v", m.notices)
	}
	for _, other := range []string{current, big, recent} {
		if got := m.scheduled(t, other); got != nil {
			t.Fatalf("project %s scheduled for %v", other, got)
		}
	}

	// Nothing changes until the window, and no second notice.
	m.clock = sat.Add(-time.Minute)
	m.sweep(t, 0)
	if len(m.notices) != 1 || m.unfinished(pid)[core.ActionRestartCompute] != 0 {
		t.Fatalf("before the window: %d notices, %v", len(m.notices), m.unfinished(pid))
	}

	// Inside the window: restart_compute, and the schedule is cleared.
	m.clock = sat.Add(10 * time.Minute)
	m.sweep(t, 1)
	if got := m.unfinished(pid); got[core.ActionRestartCompute] != 1 {
		t.Fatalf("operations %v", got)
	}
	if got := m.scheduled(t, pid); got != nil {
		t.Fatalf("still scheduled for %v", got)
	}
	// While the restart runs, the compute is not scheduled again.
	m.sweep(t, 0)
	if len(m.notices) != 1 {
		t.Fatalf("notices %+v", m.notices)
	}

	// The restart records the current image, which ends maintenance.
	if err := runOp(t, m.computeEnv, core.ActionRestartCompute, id); err != nil {
		t.Fatal(err)
	}
	m.store.FinishOperations()
	if ep := m.endpoint(t, id); ep.State != core.ComputeActive || ep.ImageVersion != currentImage {
		t.Fatalf("after restart: %s %q", ep.State, ep.ImageVersion)
	}
	// Months later, only the compute that was too recent is due; the
	// restarted one runs the current image.
	m.clock = m.clock.Add(60 * 24 * time.Hour)
	m.sweep(t, 1)
	if m.scheduled(t, pid) != nil || m.scheduled(t, recent) == nil {
		t.Fatalf("scheduled: %v %v", m.scheduled(t, pid), m.scheduled(t, recent))
	}
}

func noticeEqual(a, b control.MaintenanceScheduled) bool {
	return a.ProjectID == b.ProjectID && a.Start.Equal(b.Start) && a.End.Equal(b.End) && slices.Equal(a.EndpointIDs, b.EndpointIDs)
}

func TestMaintenanceDefaultWindowAndNotice(t *testing.T) {
	m := newMaintenanceEnv(t)
	pid, _ := m.running(t, nil, "", maintenanceNow.Add(-40*24*time.Hour))
	// Every day 03:00–04:00 by default; Tuesday 03:00 is less than a day
	// away at Monday 12:00, so Wednesday's.
	m.sweep(t, 1)
	if got := m.scheduled(t, pid); got == nil || !got.Equal(at("2026-12-09T03:00:00Z")) {
		t.Fatalf("scheduled for %v", got)
	}

	// Without a current image there is nothing to move to.
	sw := control.NewSweeper(m.svc, m.rt, control.SweeperConfig{Now: func() time.Time { return m.clock }})
	if n, err := sw.Maintain(context.Background()); err != nil || n != 0 {
		t.Fatalf("no image: %d %v", n, err)
	}
}

func TestMaintenanceMissedWindow(t *testing.T) {
	m := newMaintenanceEnv(t)
	pid, id := m.running(t, &weekend, oldImage, maintenanceNow.Add(-27*24*time.Hour))
	m.sweep(t, 1)

	// The worker was down all through Saturday's window: new notice for
	// the next window a day away (not Sunday 03:00, which is closer).
	m.clock = at("2026-12-12T05:00:00Z")
	m.sweep(t, 1)
	next := at("2026-12-19T03:00:00Z")
	if got := m.scheduled(t, pid); got == nil || !got.Equal(next) {
		t.Fatalf("rescheduled for %v", got)
	}
	if len(m.notices) != 2 || !m.notices[1].Start.Equal(next) {
		t.Fatalf("notices %+v", m.notices)
	}
	if got := m.unfinished(pid); got[core.ActionRestartCompute] != 0 {
		t.Fatalf("restarted outside the window: %v", got)
	}

	// The compute suspends meanwhile: nothing is due, and the schedule
	// is cleared. Its next start runs the current image.
	m.setState(t, id, core.ComputeIdle, "")
	m.sweep(t, 0)
	if got := m.scheduled(t, pid); got != nil {
		t.Fatalf("still scheduled for %v", got)
	}
}

func TestMaintenanceRestartedForAnotherReason(t *testing.T) {
	m := newMaintenanceEnv(t)
	ctx := context.Background()
	pid, id := m.running(t, &weekend, oldImage, maintenanceNow.Add(-27*24*time.Hour))
	m.sweep(t, 1)

	// A restart through the API before the window: its Operation makes
	// the compute not due, and the schedule goes.
	if _, err := m.svc.RestartEndpoint(ctx, noIdem, pid, id); err != nil {
		t.Fatal(err)
	}
	m.sweep(t, 0)
	if got := m.scheduled(t, pid); got != nil {
		t.Fatalf("still scheduled for %v", got)
	}
	if err := runOp(t, m.computeEnv, core.ActionRestartCompute, id); err != nil {
		t.Fatal(err)
	}
	m.store.FinishOperations()
	m.clock = at("2026-12-12T03:10:00Z")
	m.sweep(t, 0)
	if len(m.notices) != 1 {
		t.Fatalf("notices %+v", m.notices)
	}
}

func TestMaintenanceWaitsForLocks(t *testing.T) {
	m := newMaintenanceEnv(t)
	ctx := context.Background()
	res := m.newProject(t, func(in *control.CreateProjectInput) { in.MaintenanceWindow = &weekend })
	pid, id := res.Project.ID, res.Endpoint.ID
	m.wake(t, id)
	m.setStart(t, id, oldImage, maintenanceNow.Add(-27*24*time.Hour))
	m.sweep(t, 1)

	// In the window, an apply_config holds the endpoint: no restart yet,
	// and the schedule stays for the next sweep.
	if _, err := m.svc.CreateRole(ctx, noIdem, control.CreateRoleInput{ProjectID: pid, BranchID: res.Branch.ID, Name: "app"}); err != nil {
		t.Fatal(err)
	}
	m.clock = at("2026-12-12T03:00:00Z")
	m.sweep(t, 0)
	if got := m.scheduled(t, pid); got == nil {
		t.Fatal("schedule dropped while locked")
	}
	m.store.FinishOperations()
	m.clock = m.clock.Add(30 * time.Minute)
	m.sweep(t, 1)
	if got := m.unfinished(pid); got[core.ActionRestartCompute] != 1 || m.scheduled(t, pid) != nil {
		t.Fatalf("after the lock: %v %v", got, m.scheduled(t, pid))
	}
}

func TestMaintenanceWindowUpdate(t *testing.T) {
	m := newMaintenanceEnv(t)
	ctx := context.Background()
	pid, _ := m.running(t, &weekend, oldImage, maintenanceNow.Add(-27*24*time.Hour))
	m.sweep(t, 1)

	// The same window, weekdays in another order, keeps the schedule.
	same := core.MaintenanceWindow{Weekdays: []int{7, 6}, Start: 3 * time.Hour, End: 4 * time.Hour}
	up, err := m.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, MaintenanceWindow: &same})
	if err != nil || up.Project.MaintenanceScheduledFor == nil || !slices.Equal(up.Project.MaintenanceWindow.Weekdays, []int{6, 7}) {
		t.Fatalf("same window: %+v %v", up.Project, err)
	}
	// Another window clears it; the next sweep gives new notice.
	mon := core.MaintenanceWindow{Weekdays: []int{1}, Start: 22 * time.Hour, End: 23*time.Hour + 30*time.Minute}
	up, err = m.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, MaintenanceWindow: &mon})
	if err != nil || up.Project.MaintenanceScheduledFor != nil || m.scheduled(t, pid) != nil {
		t.Fatalf("new window: %+v %v", up.Project, err)
	}
	m.sweep(t, 1)
	if got := m.scheduled(t, pid); got == nil || !got.Equal(at("2026-12-14T22:00:00Z")) {
		t.Fatalf("scheduled for %v", got)
	}

	for _, bad := range []core.MaintenanceWindow{
		{Weekdays: []int{1}, Start: 3 * time.Hour, End: 3*time.Hour + 30*time.Minute},
		{Weekdays: []int{0}, Start: 3 * time.Hour, End: 4 * time.Hour},
		{Start: 3 * time.Hour, End: 4 * time.Hour},
	} {
		if _, err := m.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, MaintenanceWindow: &bad}); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		}
		in := control.CreateProjectInput{Name: "bad", Limits: testLimits, MaintenanceWindow: &bad}
		if _, err := m.svc.CreateProject(ctx, noIdem, in); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("create %+v: %v", bad, err)
		}
	}
}

// A compute start records the image it started from.
func TestStartRecordsImage(t *testing.T) {
	e := newComputeEnv(t, func(c *control.ComputesConfig) { c.Image = "compute:v9" })
	res := e.newProject(t)
	w, err := e.cpu.WakeCompute(context.Background(), res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w.Endpoint.ImageVersion != "compute:v9" || e.endpoint(t, res.Endpoint.ID).ImageVersion != "compute:v9" {
		t.Fatalf("image %q / %q", w.Endpoint.ImageVersion, e.endpoint(t, res.Endpoint.ID).ImageVersion)
	}
	if inst, err := e.rt.InspectCompute(context.Background(), res.Endpoint.ID); err != nil || inst.Image != "compute:v9" {
		t.Fatalf("runtime image %q %v", inst.Image, err)
	}
}
