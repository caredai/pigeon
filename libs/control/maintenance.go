package control

import (
	"context"
	"errors"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// Compute maintenance (architecture §4.4; Neon's "Updates" guide). A new
// compute image reaches an endpoint only when its compute restarts, which
// any start or restart does: it records the image it started from
// (Endpoint.ImageVersion). The maintenance sweep restarts the rest: an
// active compute of at most core.MaintenanceMaxCU that still runs an older
// image and has run for MaintenanceAfter by the start of its project's
// next maintenance window. It first gives notice: it sets the project's
// MaintenanceScheduledFor to a window occurrence at least
// MaintenanceNotice away and calls OnMaintenanceScheduled in the same
// transaction (the maintenance.scheduled webhook). Inside that window it
// schedules restart_compute for each such compute, as RestartEndpoint
// does, and clears the schedule. A compute restarted in the meantime for
// any other reason runs the current image and is left alone.

// DefaultMaintenanceWindow is the maintenance window of projects that set
// none: every day, 03:00–04:00 UTC.
var DefaultMaintenanceWindow = core.MaintenanceWindow{
	Weekdays: []int{1, 2, 3, 4, 5, 6, 7}, Start: 3 * time.Hour, End: 4 * time.Hour,
}

// Defaults of the maintenance settings in SweeperConfig.
const (
	DefaultMaintenanceAfter  = 28 * 24 * time.Hour
	DefaultMaintenanceNotice = 24 * time.Hour
)

// MaintenanceScheduled is the notice that maintenance will restart a
// project's computes in the window from Start to End (or immediately when
// Urgent is set; ManualRestartRequired is true for >16 CU computes that
// require operator/user-scheduled restart).
type MaintenanceScheduled struct {
	ProjectID             string
	Start                 time.Time
	End                   time.Time
	EndpointIDs           []string
	Urgent                bool
	ManualRestartRequired bool
}

// MaintenanceHook is called in the transaction that schedules maintenance;
// an error rolls the schedule back.
type MaintenanceHook func(ctx context.Context, tx core.Tx, n MaintenanceScheduled) error

// MaintenanceCancelReason says why a maintenance schedule was withdrawn.
type MaintenanceCancelReason int

// Reasons of MaintenanceCancelled.
const (
	// MaintenanceNotNeeded: no compute is due any more.
	MaintenanceNotNeeded MaintenanceCancelReason = iota + 1
	// MaintenanceWindowChanged: the project's window changed, or no
	// longer contains the scheduled start.
	MaintenanceWindowChanged
	// MaintenanceWindowMissed: the window passed without a sweep in it.
	MaintenanceWindowMissed
)

// MaintenanceCancelled is the notice that the maintenance a project had
// scheduled for ScheduledFor was withdrawn before it ran.
type MaintenanceCancelled struct {
	ProjectID    string
	ScheduledFor time.Time
	Reason       MaintenanceCancelReason
}

// MaintenanceCancelHook is called in the transaction that withdraws a
// maintenance schedule; an error rolls the change back.
type MaintenanceCancelHook func(ctx context.Context, tx core.Tx, n MaintenanceCancelled) error

// cancelMaintenance clears p's schedule and reports it to hook, if set.
func cancelMaintenance(ctx context.Context, tx core.Tx, hook MaintenanceCancelHook, p *core.Project, reason MaintenanceCancelReason) error {
	start := p.MaintenanceScheduledFor
	if start == nil {
		return nil
	}
	if err := tx.SetMaintenanceScheduledFor(ctx, p.ID, nil); err != nil {
		return err
	}
	p.MaintenanceScheduledFor = nil
	if hook == nil {
		return nil
	}
	return hook(ctx, tx, MaintenanceCancelled{ProjectID: p.ID, ScheduledFor: *start, Reason: reason})
}

// Maintain runs the maintenance sweep over the projects that have
// maintenance scheduled or a compute that may need it, and returns how
// many schedules it set and restarts it scheduled. It does nothing without
// SweeperConfig.Image: there is no image to update to.
func (s *Sweeper) Maintain(ctx context.Context) (int, error) {
	if s.cfg.Image == "" {
		return 0, nil
	}
	at := s.cfg.Now()
	// A window starts at most a week after the notice period; computes
	// that will not have run long enough by then cannot be due.
	f := core.MaintenanceFilter{
		Image:         s.cfg.Image,
		MaxCU:         core.MaintenanceMaxCU,
		StartedBefore: at.Add(s.cfg.MaintenanceNotice + 8*24*time.Hour - s.cfg.MaintenanceAfter),
		Limit:         s.cfg.BatchSize,
	}
	var ids []string
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		ids, err = tx.ListMaintenanceCandidates(ctx, f)
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, id := range ids {
		k, err := s.maintainProject(ctx, id, at)
		n += k
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	k, err := s.notifyLargeComputes(ctx, at)
	n += k
	if err != nil {
		errs = append(errs, err)
	}
	return n, errors.Join(errs...)
}

// notifyLargeComputes emits one per-compute maintenance notice per
// (endpoint, compute, targetImage) for active computes above MaintenanceMaxCU
// (>16 CU) that have run on an older image for at least MaintenanceAfter.
func (s *Sweeper) notifyLargeComputes(ctx context.Context, at time.Time) (int, error) {
	if s.cfg.OnLargeMaintenanceNotice == nil {
		return 0, nil
	}
	f := core.MaintenanceFilter{
		Image:         s.cfg.Image,
		MaxCU:         core.MaintenanceMaxCU,
		StartedBefore: at.Add(-s.cfg.MaintenanceAfter),
		Limit:         s.cfg.BatchSize,
	}
	var eps []core.Endpoint
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		eps, err = tx.ListLargeMaintenanceEndpoints(ctx, f)
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, e := range eps {
		key := e.ComputeID + "@" + s.cfg.Image
		s.mu.Lock()
		if s.largeNoticed == nil {
			s.largeNoticed = map[string]string{}
		}
		already := s.largeNoticed[e.ID] == key
		s.mu.Unlock()
		if already {
			continue
		}
		err := s.svc.store.InTx(ctx, func(tx core.Tx) error {
			return s.cfg.OnLargeMaintenanceNotice(ctx, tx, MaintenanceScheduled{
				ProjectID:             e.ProjectID,
				Start:                 at,
				End:                   at,
				EndpointIDs:           []string{e.ID},
				ManualRestartRequired: true,
			})
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s.mu.Lock()
		s.largeNoticed[e.ID] = key
		s.mu.Unlock()
		n++
	}
	return n, errors.Join(errs...)
}

// UrgentMaintenance immediately schedules restart_compute outside any
// maintenance window for active computes on projects in projectIDs (or all
// projects with active outdated computes when projectIDs is empty) that are
// not running SweeperConfig.Image, emitting an urgent maintenance notice.
func (s *Sweeper) UrgentMaintenance(ctx context.Context, projectIDs []string) (int, error) {
	if s.cfg.Image == "" {
		return 0, nil
	}
	at := s.cfg.Now()
	if len(projectIDs) == 0 {
		seen := map[string]bool{}
		err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
			eps, err := tx.ListEndpointsByState(ctx, []core.ComputeState{core.ComputeActive}, s.cfg.BatchSize)
			if err != nil {
				return err
			}
			for _, e := range eps {
				if e.ImageVersion != s.cfg.Image && !seen[e.ProjectID] {
					seen[e.ProjectID] = true
					projectIDs = append(projectIDs, e.ProjectID)
				}
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	total := 0
	var errs []error
	for _, pid := range projectIDs {
		var restarted []string
		err := s.svc.store.InTx(ctx, func(tx core.Tx) error {
			p, err := lockLiveProject(ctx, tx, pid)
			if err != nil {
				return err
			}
			eps, err := tx.ListEndpoints(ctx, p.ID, "")
			if err != nil {
				return err
			}
			for _, e := range eps {
				if e.State != core.ComputeActive || e.ImageVersion == s.cfg.Image {
					continue
				}
				_, err := s.svc.schedule(ctx, tx, p.ID, newOp(at, p.ID, e.BranchID, e.ID, core.ActionRestartCompute))
				if errors.Is(err, ErrLocked) {
					continue
				}
				if err != nil {
					return err
				}
				restarted = append(restarted, e.ID)
			}
			if len(restarted) > 0 && s.cfg.OnMaintenanceScheduled != nil {
				return s.cfg.OnMaintenanceScheduled(ctx, tx, MaintenanceScheduled{
					ProjectID:   p.ID,
					Start:       at,
					End:         at,
					EndpointIDs: restarted,
					Urgent:      true,
				})
			}
			return nil
		})
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		total += len(restarted)
	}
	return total, errors.Join(errs...)
}

// maintenanceWindow is p's window, or the server's default.
func (s *Sweeper) maintenanceWindow(p *core.Project) core.MaintenanceWindow {
	if p.MaintenanceWindow != nil {
		return *p.MaintenanceWindow
	}
	return s.cfg.MaintenanceWindow
}

// dueForMaintenance returns the endpoints maintenance restarts in a window
// that starts at start: active, at most core.MaintenanceMaxCU, on an image
// other than the current one, started at least MaintenanceAfter before
// start, and with no unfinished restart_compute or suspend_compute (busy),
// which replaces or stops the compute anyway.
func (s *Sweeper) dueForMaintenance(eps []core.Endpoint, busy map[string]bool, start time.Time) []core.Endpoint {
	var due []core.Endpoint
	for _, e := range eps {
		if e.State == core.ComputeActive && !busy[e.ID] && e.Bounds.Max <= core.MaintenanceMaxCU && e.ImageVersion != s.cfg.Image &&
			!e.LastStartedAt.IsZero() && !e.LastStartedAt.Add(s.cfg.MaintenanceAfter).After(start) {
			due = append(due, e)
		}
	}
	return due
}

// maintainProject moves one project's maintenance along, under the project
// lock: it schedules it with notice, restarts the due computes inside the
// scheduled window, reschedules a window that passed (the worker was
// down) or no longer exists (the window changed), and clears a schedule
// nothing is due for any more. It returns how many schedules and restarts
// it made.
func (s *Sweeper) maintainProject(ctx context.Context, projectID string, at time.Time) (int, error) {
	n := 0
	err := s.svc.store.InTx(ctx, func(tx core.Tx) error {
		n = 0
		p, err := lockLiveProject(ctx, tx, projectID)
		if err != nil {
			return err
		}
		w := s.maintenanceWindow(&p)
		eps, err := tx.ListEndpoints(ctx, p.ID, "")
		if err != nil {
			return err
		}
		ops, err := tx.ListUnfinishedOperations(ctx, p.ID)
		if err != nil {
			return err
		}
		busy := map[string]bool{}
		for _, op := range ops {
			if op.Action == core.ActionRestartCompute || op.Action == core.ActionSuspendCompute {
				busy[op.EndpointID] = true
			}
		}
		if p.MaintenanceScheduledFor != nil {
			start := *p.MaintenanceScheduledFor
			end, ok := w.EndOf(start)
			due := s.dueForMaintenance(eps, busy, start)
			switch {
			case len(due) == 0:
				s.cfg.Log.Info("maintenance no longer needed", "project_id", p.ID, "scheduled_for", start)
				return cancelMaintenance(ctx, tx, s.cfg.OnMaintenanceCancelled, &p, MaintenanceNotNeeded)
			case at.Before(start) && ok:
				return nil
			case ok && at.Before(end):
				return s.restartForMaintenance(ctx, tx, &p, due, at, &n)
			}
			// The window passed without the sweep in it, or it changed:
			// schedule again, with new notice.
			reason := MaintenanceWindowMissed
			if !ok {
				reason = MaintenanceWindowChanged
			}
			s.cfg.Log.Warn("maintenance window missed or changed; rescheduling", "project_id", p.ID, "scheduled_for", start)
			if err := cancelMaintenance(ctx, tx, s.cfg.OnMaintenanceCancelled, &p, reason); err != nil {
				return err
			}
		}
		start := w.Next(at.Add(s.cfg.MaintenanceNotice))
		due := s.dueForMaintenance(eps, busy, start)
		if len(due) == 0 {
			return nil
		}
		end, _ := w.EndOf(start)
		if err := tx.SetMaintenanceScheduledFor(ctx, p.ID, &start); err != nil {
			return err
		}
		ids := make([]string, len(due))
		for i, e := range due {
			ids[i] = e.ID
		}
		if s.cfg.OnMaintenanceScheduled != nil {
			err := s.cfg.OnMaintenanceScheduled(ctx, tx, MaintenanceScheduled{ProjectID: p.ID, Start: start, End: end, EndpointIDs: ids})
			if err != nil {
				return err
			}
		}
		s.cfg.Log.Info("maintenance scheduled", "project_id", p.ID, "scheduled_for", start, "endpoints", len(ids))
		n = 1
		return nil
	})
	return n, err
}

// restartForMaintenance schedules restart_compute for each due endpoint,
// as RestartEndpoint does, and clears the schedule once all of them have
// one. An endpoint that another Operation holds (ErrLocked) is left for
// the next sweep inside the window.
func (s *Sweeper) restartForMaintenance(ctx context.Context, tx core.Tx, p *core.Project, due []core.Endpoint, at time.Time, n *int) error {
	all := true
	for _, e := range due {
		_, err := s.svc.schedule(ctx, tx, p.ID, newOp(at, p.ID, e.BranchID, e.ID, core.ActionRestartCompute))
		switch {
		case errors.Is(err, ErrLocked):
			all = false
			continue
		case err != nil:
			return err
		}
		*n++
		s.cfg.Log.Info("restarting compute for maintenance", "project_id", p.ID, "endpoint_id", e.ID,
			"image", e.ImageVersion, "started", e.LastStartedAt)
	}
	if !all {
		return nil
	}
	return tx.SetMaintenanceScheduledFor(ctx, p.ID, nil)
}
