package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// ComputeActivity returns when a running compute was last in use:
// compute_ctl's /status last_active, or its start time if it has seen no
// activity yet (compute_tools/src/monitor.rs refreshes it every 500 ms,
// exempting idle connections only).
type ComputeActivity func(ctx context.Context, c core.ComputeInstance) (time.Time, error)

// SweeperConfig configures a Sweeper.
type SweeperConfig struct {
	// Activity reports compute activity; nil disables scale-to-zero.
	Activity ComputeActivity
	// StaleAfter is how long an endpoint may stay starting, restarting or
	// suspending before the reaper looks at it; default 5 min. It must
	// exceed the wake timeout, so a wake-up in flight is left alone.
	StaleAfter time.Duration
	// BatchSize caps the endpoints one sweep reads per state set, and the
	// projects, branches or timelines the other sweeps read; default 10000.
	BatchSize int
	// TimelineGrace is how old an orphaned timeline must be before the
	// orphan sweep deletes it; default 1 hour. It keeps the sweep away
	// from timelines whose Operations were scheduled moments ago.
	TimelineGrace time.Duration
	// TimeTravelIdle is how long a Time Travel compute may stay idle
	// before ReapTimeTravel stops it; default 30 s. Without Activity it
	// is stopped StaleAfter after it was created.
	TimeTravelIdle time.Duration
	// ArchiveAge is how old a branch must be before ArchiveBranches
	// archives it; default 14 days.
	ArchiveAge time.Duration
	// ArchiveIdle is how long neither a branch nor its endpoints may have
	// changed before ArchiveBranches archives it; default 24 hours.
	ArchiveIdle time.Duration
	// Image is the current compute image (ComputesConfig.Image), which
	// Maintain moves computes to; empty disables Maintain.
	Image string
	// MaintenanceWindow is the window of projects that set none; zero
	// means DefaultMaintenanceWindow.
	MaintenanceWindow core.MaintenanceWindow
	// MaintenanceAfter is how long a compute must have run on an older
	// image by the start of a window before Maintain restarts it in that
	// window; default DefaultMaintenanceAfter (28 days, as in Neon).
	MaintenanceAfter time.Duration
	// MaintenanceNotice is how far ahead Maintain schedules a window;
	// default DefaultMaintenanceNotice (24 hours).
	MaintenanceNotice time.Duration
	// OnMaintenanceScheduled, if set, is called in the transaction that
	// schedules maintenance for a project, to send the notice.
	OnMaintenanceScheduled MaintenanceHook
	// OnLargeMaintenanceNotice, if set, is called once per active compute
	// above MaintenanceMaxCU (>16 CU) on an older image to request a
	// manual/operator-scheduled restart.
	OnLargeMaintenanceNotice MaintenanceHook
	// OnMaintenanceCancelled, if set, is told in the same transaction
	// when the sweep withdraws a schedule.
	OnMaintenanceCancelled MaintenanceCancelHook
	// SlotCleaner drops inactive logical replication slots on active
	// primary computes during CleanInactiveSlots.
	SlotCleaner SlotCleaner
	// SlotIdleTimeout is how long an inactive logical replication slot may
	// sit unused before GC; defaults to DefaultSlotIdleTimeout (40 h).
	SlotIdleTimeout time.Duration
	// Log defaults to slog.Default().
	Log *slog.Logger
	// Now defaults to the wall clock; tests override it.
	Now func() time.Time
}

// Sweeper runs the lifecycle sweeps the worker schedules periodically:
// scale-to-zero (SuspendIdle), the reaper (Reap), the project purge
// (Purge), the branch expiry (ExpireBranches), the orphan sweep
// (ReapTimelines), the archiver (ArchiveBranches), inactive slot GC
// (CleanInactiveSlots) and compute maintenance (Maintain). They change
// state only through Operations scheduled with the conflict check, so
// they never race an Operation on the same resource.
type Sweeper struct {
	svc     *Service
	runtime core.ComputeRuntime
	cfg     SweeperConfig

	mu           sync.Mutex
	largeNoticed map[string]string // endpointID -> computeID + "@" + targetImage
}

// NewSweeper returns a Sweeper that schedules through svc and resolves
// suspend timeouts with svc's compute limits.
func NewSweeper(svc *Service, runtime core.ComputeRuntime, cfg SweeperConfig) *Sweeper {
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = 5 * time.Minute
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 10000
	}
	if cfg.TimelineGrace <= 0 {
		cfg.TimelineGrace = time.Hour
	}
	if cfg.TimeTravelIdle <= 0 {
		cfg.TimeTravelIdle = 30 * time.Second
	}
	if cfg.ArchiveAge <= 0 {
		cfg.ArchiveAge = 14 * 24 * time.Hour
	}
	if cfg.ArchiveIdle <= 0 {
		cfg.ArchiveIdle = 24 * time.Hour
	}
	if len(cfg.MaintenanceWindow.Weekdays) == 0 {
		cfg.MaintenanceWindow = DefaultMaintenanceWindow
	}
	if cfg.MaintenanceAfter <= 0 {
		cfg.MaintenanceAfter = DefaultMaintenanceAfter
	}
	if cfg.MaintenanceNotice <= 0 {
		cfg.MaintenanceNotice = DefaultMaintenanceNotice
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = now
	}
	return &Sweeper{svc: svc, runtime: runtime, cfg: cfg}
}

func (s *Sweeper) list(ctx context.Context, states ...core.ComputeState) ([]core.Endpoint, error) {
	var eps []core.Endpoint
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		eps, err = tx.ListEndpointsByState(ctx, states, s.cfg.BatchSize)
		return err
	})
	return eps, err
}

// SuspendIdle schedules suspend_compute for every active endpoint whose
// compute has been idle at least its suspend timeout (architecture §4.4:
// compute_ctl never suspends itself). It returns how many it scheduled.
func (s *Sweeper) SuspendIdle(ctx context.Context) (int, error) {
	if s.cfg.Activity == nil {
		return 0, nil
	}
	eps, err := s.list(ctx, core.ComputeActive)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, ep := range eps {
		policy, err := computeplan.ResolveSuspendTimeout(ep.SuspendTimeoutSeconds, ep.Bounds, s.svc.cfg.ComputeLimits)
		if err != nil || !policy.Enabled {
			continue
		}
		inst, err := s.runtime.InspectCompute(ctx, ep.ID)
		if err != nil || inst.ComputeID != ep.ComputeID || inst.Phase != core.ComputePhaseRunning {
			continue // the reaper's business
		}
		last, err := s.cfg.Activity(ctx, inst)
		if err != nil {
			s.cfg.Log.Debug("compute activity", "endpoint_id", ep.ID, "compute_id", ep.ComputeID, "err", err)
			continue
		}
		if s.cfg.Now().Sub(last) < policy.After {
			continue
		}
		ok, err := s.svc.scheduleSuspend(ctx, ep)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			n++
			s.cfg.Log.Info("suspending idle compute", "endpoint_id", ep.ID, "compute_id", ep.ComputeID, "last_active", last)
		}
	}
	return n, errors.Join(errs...)
}

// Reap cleans up after computes that died: it marks running endpoints whose
// compute is gone or exited failed, and schedules suspend_compute for failed
// endpoints and for ones stuck suspending, which takes them to idle so the
// next wake-up starts a fresh compute (architecture §4.4). Computes the
// runtime still runs for deleted endpoints are stopped. It returns how many
// Operations it scheduled.
func (s *Sweeper) Reap(ctx context.Context) (int, error) {
	eps, err := s.list(ctx, core.ComputeStarting, core.ComputeActive, core.ComputeRestarting, core.ComputeSuspending, core.ComputeFailed)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	at := s.cfg.Now()
	for _, ep := range eps {
		stale := at.Sub(ep.UpdatedAt) >= s.cfg.StaleAfter
		switch ep.State {
		case core.ComputeSuspending:
			// Its suspend_compute gave up; a new one resumes it.
			if !stale {
				continue
			}
		case core.ComputeStarting, core.ComputeRestarting, core.ComputeActive:
			if ep.State != core.ComputeActive && !stale {
				continue // a wake-up may still be in flight
			}
			gone, err := s.computeGone(ctx, ep)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !gone {
				continue
			}
			s.cfg.Log.Warn("compute gone; reaping", "endpoint_id", ep.ID, "compute_id", ep.ComputeID, "state", ep.State)
		}
		ok, err := s.svc.scheduleSuspend(ctx, ep)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			n++
		}
	}
	if err := s.stopOrphans(ctx); err != nil {
		errs = append(errs, err)
	}
	return n, errors.Join(errs...)
}

// Purge schedules the deletion of the tenant of every project soft-deleted
// more than core.SoftDeleteRetention ago and not purged yet: a
// suspend_project, which stops the project's computes, then a delete_tenant,
// which deletes the tenant and purges the metadata (Tx.PurgeProject). Both
// are project-wide, so the job runner runs them in that order. A project
// with an unfinished Operation is left for the next sweep, and so is one
// whose delete_tenant failed: the next sweep schedules it again. It returns
// how many projects it scheduled.
func (s *Sweeper) Purge(ctx context.Context) (int, error) {
	var ps []core.Project
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		ps, err = tx.ListProjectsToPurge(ctx, s.cfg.Now().Add(-core.SoftDeleteRetention), s.cfg.BatchSize)
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, p := range ps {
		ok, err := s.svc.schedulePurge(ctx, p.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			n++
			s.cfg.Log.Info("purging deleted project", "project_id", p.ID, "deleted_at", p.DeletedAt)
		}
	}
	return n, errors.Join(errs...)
}

// ExpireBranches deletes every branch whose expiry has passed, through the
// DeleteBranch path: suspend_compute for its endpoints, delete_timeline, and
// the soft deletion of the endpoints and the branch (architecture §4.1).
// Branches of deleted projects wait: if the project is recovered, the next
// sweep deletes them, so a branch that expired while its project was deleted
// does not come back; if it is purged, the purge removes them. A branch that
// is default, protected or a parent is never deleted, a project with a
// conflicting unfinished Operation is left for the next sweep, and so is a
// branch whose expiry moved or that changed in between. It returns how many
// branches it deleted.
func (s *Sweeper) ExpireBranches(ctx context.Context) (int, error) {
	var bs []core.Branch
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		bs, err = tx.ListExpiredBranches(ctx, s.cfg.Now(), s.cfg.BatchSize)
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, b := range bs {
		ok, err := s.svc.expireBranch(ctx, b.ProjectID, b.ID, s.cfg.Now())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			n++
			s.cfg.Log.Info("deleted expired branch", "project_id", b.ProjectID, "branch_id", b.ID, "expires_at", b.ExpiresAt)
		}
	}
	return n, errors.Join(errs...)
}

// expireBranch deletes a branch of a live project if, under the project
// lock, it still expires no later than cutoff and may be deleted. It reports
// false, without error, when there is nothing to do: the project or branch
// is gone or deleted, the expiry was cleared or moved, the branch may not be
// deleted, or a conflicting Operation is unfinished.
func (s *Service) expireBranch(ctx context.Context, projectID, branchID string, cutoff time.Time) (bool, error) {
	ok := false
	err := s.store.InTx(ctx, func(tx core.Tx) error {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return err
		}
		b, err := projectBranch(ctx, tx, projectID, branchID)
		if err != nil {
			return err
		}
		if b.ExpiresAt == nil || b.ExpiresAt.After(cutoff) {
			return nil
		}
		if _, err := s.deleteBranch(ctx, tx, b, now()); err != nil {
			return err
		}
		ok = true
		return nil
	})
	switch {
	case errors.Is(err, ErrLocked), errors.Is(err, core.ErrNotFound), errors.Is(err, core.ErrInvalidArgument):
		return false, nil
	case err != nil:
		return false, err
	}
	if ok {
		s.invalidate(ctx, core.ProjectChanged(projectID))
	}
	return ok, nil
}

// ReapTimelines is the orphan sweep: it schedules delete_timeline for the
// owner branch of every orphaned timeline (core.OrphanedTimeline) older
// than TimelineGrace, which then deletes every orphan of that branch. It
// catches what the Operations that should have deleted them left behind: a
// restore that failed after storage created its timeline, a
// delete_timeline that ran out of attempts, and a replaced timeline whose
// child timeline was deleted later. Deleting is idempotent, a timeline
// storage never created included. A branch with an unfinished Operation
// that conflicts (on the branch, or a restore reading from it) is left for
// the next sweep, and so is a project that is deleted: the purge deletes
// its tenant. It returns how many Operations it scheduled.
//
// It reconciles only the timelines the metadata store knows: it does not
// list storage for timelines without a row (architecture §4.1).
func (s *Sweeper) ReapTimelines(ctx context.Context) (int, error) {
	cutoff := s.cfg.Now().Add(-s.cfg.TimelineGrace)
	var orphans []core.OrphanedTimeline
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		orphans, err = tx.ListOrphanedTimelines(ctx, cutoff, s.cfg.BatchSize)
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	seen := map[string]bool{}
	for _, o := range orphans {
		if seen[o.BranchID] {
			continue
		}
		seen[o.BranchID] = true
		ok, err := s.svc.scheduleTimelineDeletion(ctx, o.ProjectID, o.BranchID, cutoff)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			n++
			s.cfg.Log.Warn("deleting orphaned timelines", "project_id", o.ProjectID, "branch_id", o.BranchID,
				"timeline_id", o.ID.String(), "state", o.State, "created_at", o.CreatedAt)
		}
	}
	return n, errors.Join(errs...)
}

// scheduleTimelineDeletion schedules delete_timeline for a branch of a
// live project, deleted or not, if under the project lock it still owns an
// orphaned timeline created before cutoff. It reports false, without
// error, when there is nothing to do: the project is gone or deleted, the
// branch is gone, or a conflicting Operation is unfinished.
func (s *Service) scheduleTimelineDeletion(ctx context.Context, projectID, branchID string, cutoff time.Time) (bool, error) {
	ok := false
	err := s.store.InTx(ctx, func(tx core.Tx) error {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return err
		}
		b, _, err := tx.GetBranchWithDeleted(ctx, branchID)
		if err != nil {
			return err
		}
		if b.ProjectID != projectID {
			return notFoundf("branch %s", branchID)
		}
		tls, err := tx.ListBranchOrphanedTimelines(ctx, branchID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(tls, func(tl core.Timeline) bool { return tl.CreatedAt.Before(cutoff) }) {
			return nil
		}
		if _, err := s.schedule(ctx, tx, projectID, newOp(now(), projectID, branchID, "", core.ActionDeleteTimeline)); err != nil {
			return err
		}
		ok = true
		return nil
	})
	switch {
	case errors.Is(err, ErrLocked), errors.Is(err, core.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return ok, nil
}

// schedulePurge schedules suspend_project and delete_tenant for a deleted
// project that is not purged. It reports false, without error, when the
// project is live or purged, or an Operation of it is unfinished.
func (s *Service) schedulePurge(ctx context.Context, projectID string) (bool, error) {
	ok := false
	err := s.store.InTx(ctx, func(tx core.Tx) error {
		p, err := tx.LockProject(ctx, projectID)
		if err != nil {
			return err
		}
		if !p.IsDeleted() || p.IsPurged() {
			return nil
		}
		at := now()
		if _, err := s.schedule(ctx, tx, p.ID,
			newOp(at, p.ID, "", "", core.ActionSuspendProject),
			newOp(at, p.ID, "", "", core.ActionDeleteTenant)); err != nil {
			return err
		}
		ok = true
		return nil
	})
	switch {
	case errors.Is(err, ErrLocked), errors.Is(err, core.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return ok, nil
}

// ReapTimeTravel stops Time Travel computes that are idle for
// TimeTravelIdle, that exited or never came up within StaleAfter, or
// whose endpoint or project no longer serves connections, and deletes
// their rows (architecture §4.4). It returns how many it removed.
func (s *Sweeper) ReapTimeTravel(ctx context.Context) (int, error) {
	var tts []core.TimeTravelCompute
	if err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		tts, err = tx.ListTimeTravelComputes(ctx, s.cfg.BatchSize)
		return err
	}); err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, tt := range tts {
		why, err := s.timeTravelDone(ctx, tt)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if why == "" {
			continue
		}
		s.cfg.Log.Info("stopping time travel compute", "endpoint_id", tt.EndpointID, "compute_id", tt.ComputeID, "lsn", tt.Lsn, "reason", why)
		if err := s.runtime.StopCompute(ctx, tt.RuntimeKey); err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		if err := s.svc.store.InTx(ctx, func(tx core.Tx) error { return tx.DeleteTimeTravelCompute(ctx, tt.ComputeID) }); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// timeTravelDone returns why tt's compute should go, or "" to keep it.
func (s *Sweeper) timeTravelDone(ctx context.Context, tt core.TimeTravelCompute) (string, error) {
	age := s.cfg.Now().Sub(tt.CreatedAt)
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(ctx, tt.EndpointID)
		if err != nil {
			return err
		}
		p, err := tx.GetProject(ctx, ep.ProjectID)
		if err != nil {
			return err
		}
		return checkProject(&p)
	})
	switch {
	case errors.Is(err, core.ErrNotFound), errors.Is(err, ErrEndpointDisabled):
		return "endpoint gone or disabled", nil
	case err != nil:
		return "", err
	}
	inst, err := s.runtime.InspectCompute(ctx, tt.RuntimeKey)
	switch {
	case errors.Is(err, core.ErrNotFound) || err == nil && inst.ComputeID != tt.ComputeID:
		if age < s.cfg.StaleAfter {
			return "", nil // a wake-up may be starting it
		}
		return "not running", nil
	case err != nil:
		return "", fmt.Errorf("control: inspect %s: %w", tt.RuntimeKey, err)
	case inst.Phase == core.ComputePhaseFailed || inst.Phase == core.ComputePhaseSucceeded:
		return "exited", nil
	case inst.Phase != core.ComputePhaseRunning:
		if age < s.cfg.StaleAfter {
			return "", nil
		}
		return "never became ready", nil
	case s.cfg.Activity == nil:
		if age < s.cfg.StaleAfter {
			return "", nil
		}
		return "no activity reporting", nil
	}
	last, err := s.cfg.Activity(ctx, inst)
	if err != nil {
		s.cfg.Log.Debug("time travel compute activity", "compute_id", tt.ComputeID, "err", err)
		return "", nil
	}
	if s.cfg.Now().Sub(last) < s.cfg.TimeTravelIdle {
		return "", nil
	}
	return "idle", nil
}

// computeGone reports whether ep's compute no longer runs: the runtime has
// none, another compute ID, or one that exited.
func (s *Sweeper) computeGone(ctx context.Context, ep core.Endpoint) (bool, error) {
	inst, err := s.runtime.InspectCompute(ctx, ep.ID)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("control: inspect %s: %w", ep.ID, err)
	}
	return inst.ComputeID != ep.ComputeID || inst.Phase == core.ComputePhaseFailed || inst.Phase == core.ComputePhaseSucceeded, nil
}

// stopOrphans stops computes whose endpoint is deleted or unknown. Live
// endpoints are left alone: a wake-up may be replacing their compute, and
// so are Time Travel computes and the temporary computes of an unfinished
// schema copy or anonymization step.
func (s *Sweeper) stopOrphans(ctx context.Context) error {
	insts, err := s.runtime.ListComputes(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, inst := range insts {
		err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
			_, err := tx.GetEndpoint(ctx, inst.EndpointID)
			if errors.Is(err, core.ErrNotFound) {
				// A Time Travel compute: ReapTimeTravel owns it while
				// its row exists.
				if tt, err2 := tx.GetTimeTravelCompute(ctx, inst.ComputeID); err2 == nil && tt.RuntimeKey == inst.EndpointID {
					return nil
				} else if !errors.Is(err2, core.ErrNotFound) {
					return err2
				}
				// A schema copy's temporary compute: its Operation owns
				// it until it ends.
				if active, err2 := schemaCopyActive(ctx, tx, inst.ComputeID); err2 != nil || active {
					return err2
				}
				// An anonymization step's internal compute, likewise.
				if active, err2 := anonymizationActive(ctx, tx, inst.ComputeID); err2 != nil || active {
					return err2
				}
			}
			return err
		})
		switch {
		case errors.Is(err, core.ErrNotFound):
			s.cfg.Log.Info("stopping orphaned compute", "endpoint_id", inst.EndpointID, "compute_id", inst.ComputeID)
			if err := s.runtime.StopCompute(ctx, inst.EndpointID); err != nil {
				errs = append(errs, err)
			}
		case err != nil:
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// scheduleSuspend schedules suspend_compute for ep if it is unchanged since
// the caller read it, and moves it to suspending in the same transaction,
// so a wake-up cannot restart it in between (it answers "busy" until the
// Operation brings it to idle). It reports false, without error, when the
// endpoint changed or a conflicting Operation is unfinished; the next sweep
// looks again.
func (s *Service) scheduleSuspend(ctx context.Context, ep core.Endpoint) (bool, error) {
	ok := false
	err := s.store.InTx(ctx, func(tx core.Tx) error {
		if _, err := tx.LockProject(ctx, ep.ProjectID); err != nil {
			return err
		}
		cur, err := tx.GetEndpoint(ctx, ep.ID)
		if err != nil {
			return err
		}
		if cur.Generation != ep.Generation {
			return nil
		}
		at := now()
		if _, err := s.schedule(ctx, tx, cur.ProjectID, newOp(at, cur.ProjectID, cur.BranchID, cur.ID, core.ActionSuspendCompute)); err != nil {
			return err
		}
		if cur.State != core.ComputeSuspending {
			from := cur.Generation
			if _, err := cur.Transition(core.ComputeSuspending, cur.ComputeID, at); err != nil {
				return err
			}
			moved, err := tx.TransitionEndpoint(ctx, &cur, from)
			if err != nil {
				return err
			}
			if !moved {
				return errLostRace
			}
		}
		ok = true
		return nil
	})
	switch {
	case errors.Is(err, ErrLocked), errors.Is(err, core.ErrNotFound), errors.Is(err, errLostRace):
		return false, nil
	case err != nil:
		return false, err
	}
	return ok, nil
}

// errLostRace rolls back a transaction whose compare-and-set lost.
var errLostRace = errors.New("endpoint changed concurrently")
