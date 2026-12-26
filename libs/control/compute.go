package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// Errors of the data-plane hot path. The hook layer maps them, together
// with core.ErrNotFound and core.ErrLimitExceeded, onto the proxy's error
// reasons (architecture §5.1 item 3).
var (
	// ErrEndpointDisabled: the project is suspended or deleted, so its
	// computes refuse connections (architecture §5.2 item 3).
	ErrEndpointDisabled = errors.New("endpoint disabled")
	// ErrComputeBusy: the compute is suspending; retrying shortly will
	// start it again.
	ErrComputeBusy = errors.New("compute busy")
	// ErrComputeNotReady: the compute did not become ready in time or
	// failed while starting. Retrying may succeed.
	ErrComputeNotReady = errors.New("compute not ready")
	// ErrComputeBroken: a running compute cannot recover, for example
	// compute_ctl reports failed after a /configure. A ComputeConfigurer
	// wraps it; apply_config then marks the endpoint failed, so the reaper
	// replaces the compute and the next one starts with the current spec.
	ErrComputeBroken = errors.New("compute broken")
)

// ComputeProbe reports whether a running compute accepts connections, for
// example by polling compute_ctl's /status. A non-nil error means the
// compute failed and will not become ready.
type ComputeProbe func(ctx context.Context, c core.ComputeInstance) (ready bool, err error)

// ComputeTerminator shuts down a running compute's Postgres cleanly, so
// the last WAL reaches the safekeepers before the compute is deleted.
type ComputeTerminator func(ctx context.Context, c core.ComputeInstance) error

// ComputeConfigurer pushes a running compute's current configuration to
// it and waits until it is applied, for example with compute_ctl's
// /configure. It must not restart Postgres.
type ComputeConfigurer func(ctx context.Context, c core.ComputeInstance, cc ComputeConfig) error

// ComputesConfig configures Computes.
type ComputesConfig struct {
	// Invalidator, if set, is told when a compute stops or is replaced
	// (suspend, restart), so the proxies drop the address they cached for
	// it instead of dialing it until their connect timeout.
	Invalidator core.CacheInvalidator
	// ComputeLimits are the technical CU rules; zero means
	// computeplan.DefaultLimits.
	ComputeLimits computeplan.Limits
	// SpecURL is the control-plane base URL computes pull their spec from
	// (core.ComputeLaunch.SpecURL).
	SpecURL string
	// SpecToken returns the bearer token a compute presents when it pulls
	// its spec. It must bind the token to computeID.
	SpecToken func(computeID string) (string, error)
	// Image is the compute image every compute starts from, overriding
	// the runtime's default; a start records it as the endpoint's
	// ImageVersion, which compute maintenance compares with the current
	// image (SweeperConfig.Image). Empty uses the runtime's default and
	// records none.
	Image string
	// Probe decides readiness once the runtime reports a compute running;
	// nil treats a running compute with an address as ready.
	Probe ComputeProbe
	// Terminate shuts Postgres down cleanly before suspend_compute stops
	// the compute (compute_ctl /terminate); nil skips it.
	Terminate ComputeTerminator
	// Configure applies a changed configuration to a running compute for
	// apply_config; nil skips the Operation, and the change reaches the
	// compute when it next starts.
	Configure ComputeConfigurer
	// Log defaults to slog.Default().
	Log *slog.Logger
	// WakeTimeout bounds one wake-up, from the state change to a ready
	// compute; default 60 s.
	WakeTimeout time.Duration
	// PollInterval is how often a wake-up checks the compute; default
	// 100 ms. apply_config checks a resize as often.
	PollInterval time.Duration
	// ProbeInterval is how often a wake-up asks Probe again once the
	// runtime reports the compute running, between runtime checks every
	// PollInterval; default 20 ms. compute_ctl finishes its start about
	// then, so a short interval keeps the wait after it small (it was
	// half of PollInterval on average, 2026-12-12).
	ProbeInterval time.Duration
	// MaskingBounds is the fixed size of an anonymized branch's masking
	// compute; zero means TimeTravelBounds.
	MaskingBounds computeplan.Bounds
	// ResizeTimeout bounds how long apply_config waits for a compute to
	// scale into new bounds (core.ComputeInstance.Resizing). A compute
	// that is still outside them, for example because its vm-monitor
	// keeps denying a downscale, is restarted with the new bounds.
	// Default 2 min; negative does not wait.
	ResizeTimeout time.Duration
	// History checks and resolves the LSN or timestamp of a Time Travel
	// connection; nil refuses Time Travel (WakeTimeTravel).
	History core.HistoryReader
	// Archiver unarchives an archived branch before a compute starts on
	// it; nil fails such a start.
	Archiver core.TimelineArchiver
	// SchemaDump, SchemaLoad and RoleSecret copy the schema of a
	// schema-only branch (handleCreateSchemaBranch, which also needs
	// History); without all of them its Operation fails.
	SchemaDump SchemaDumpFunc
	SchemaLoad core.SchemaLoader
	RoleSecret RoleSecretFunc
	// Anonymizer runs the masking of anonymized branches (with
	// RoleSecret); without it their Operations fail.
	Anonymizer core.Anonymizer
	// LogsExportHost is the tenant log collector as computes reach it
	// (host:port); the computes of projects whose telemetry export has
	// logs on forward their Postgres logs there. Empty: never.
	LogsExportHost string
	// DataAPI runs the branches' Data APIs (apply_data_api).
	DataAPI DataAPIConfig
	// MaxTimeTravelPerProject caps concurrent Time Travel computes per
	// project (0 uses DefaultMaxTimeTravelPerProject; negative disables).
	MaxTimeTravelPerProject int
	// SlotCleaner drops logical replication slots on restored timelines
	// and cleans inactive slots on logical-replication computes.
	SlotCleaner SlotCleaner
}

// DefaultMaxTimeTravelPerProject is the default concurrent Time Travel
// compute cap per project.
const DefaultMaxTimeTravelPerProject = 4

// SlotCleaner drops logical replication slots on a running primary compute.
type SlotCleaner interface {
	DropAllSlots(ctx context.Context, inst core.ComputeInstance) error
	DropInactiveSlots(ctx context.Context, inst core.ComputeInstance, idleFor time.Duration) error
}

// Computes serves the synchronous data-plane paths: the proxy's
// access-control lookup and wake-up, and compute_ctl's spec pull
// (architecture §4.4, §5.1). Wake-up is the one mutation that bypasses
// Operations and River: it calls core.ComputeRuntime directly, merges
// concurrent wake-ups of an endpoint (singleflight), and moves the endpoint
// with the generation compare-and-set, so a racing suspend or Operation
// wins or loses cleanly.
type Computes struct {
	store   core.Store
	runtime core.ComputeRuntime
	cfg     ComputesConfig

	mu      sync.Mutex
	flights map[string]*wakeFlight
	// ttFlights merges concurrent Time Travel wake-ups, by runtime key.
	ttFlights map[string]*wakeFlight
}

// NewComputes returns Computes over store and runtime.
func NewComputes(store core.Store, runtime core.ComputeRuntime, cfg ComputesConfig) *Computes {
	if cfg.ComputeLimits == (computeplan.Limits{}) {
		cfg.ComputeLimits = computeplan.DefaultLimits
	}
	if cfg.WakeTimeout <= 0 {
		cfg.WakeTimeout = 60 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 100 * time.Millisecond
	}
	if cfg.ProbeInterval <= 0 || cfg.ProbeInterval > cfg.PollInterval {
		cfg.ProbeInterval = min(20*time.Millisecond, cfg.PollInterval)
	}
	if cfg.ResizeTimeout == 0 {
		cfg.ResizeTimeout = 2 * time.Minute
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Computes{store: store, runtime: runtime, cfg: cfg, flights: map[string]*wakeFlight{}, ttFlights: map[string]*wakeFlight{}}
}

// checkProject refuses connections to a deleted or suspended project.
func checkProject(p *core.Project) error {
	if p.IsDeleted() {
		return fmt.Errorf("%w: project %s is deleted", ErrEndpointDisabled, p.ID)
	}
	if p.Limits.Suspended {
		return fmt.Errorf("%w: project %s is suspended", ErrEndpointDisabled, p.ID)
	}
	return nil
}

// AccessControl is what the proxy needs to authenticate a role on an
// endpoint.
type AccessControl struct {
	ProjectID string
	// RoleSecret is the role's SCRAM verifier, empty if the branch has no
	// such role (the proxy then fails authentication).
	RoleSecret string
	// AllowedIPs is the effective allowlist for the endpoint's branch;
	// empty allows every address.
	AllowedIPs []string
}

// AccessControl looks up role on endpointID. An unknown endpoint returns
// core.ErrNotFound; a suspended or deleted project ErrEndpointDisabled.
func (c *Computes) AccessControl(ctx context.Context, endpointID, role string) (AccessControl, error) {
	var out AccessControl
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(ctx, endpointID)
		if err != nil {
			return err
		}
		p, err := tx.GetProject(ctx, ep.ProjectID)
		if err != nil {
			return err
		}
		if err := checkProject(&p); err != nil {
			return err
		}
		b, err := tx.GetBranch(ctx, ep.BranchID)
		if err != nil {
			return err
		}
		rules, err := tx.ListIPAllowRules(ctx, p.ID)
		if err != nil {
			return err
		}
		out = AccessControl{ProjectID: p.ID, AllowedIPs: core.AllowedIPs(rules, &b)}
		r, err := tx.GetRole(ctx, b.ID, role)
		switch {
		case err == nil:
			out.RoleSecret = r.SCRAMVerifier
		case !errors.Is(err, core.ErrNotFound):
			return err
		case role == core.DataAPIAuthenticatorRole:
			// The PostgREST of the branch's Data API; no user role has
			// this name (it is reserved).
			d, err := tx.GetDataAPI(ctx, b.ID)
			switch {
			case err == nil && d.Enabled():
				out.RoleSecret = d.AuthenticatorVerifier
			case err != nil && !errors.Is(err, core.ErrNotFound):
				return err
			}
		}
		return nil
	})
	return out, err
}

// ComputeConfig is the state a compute's spec is built from.
type ComputeConfig struct {
	Project   core.Project
	Branch    core.Branch
	Endpoint  core.Endpoint
	Roles     []core.Role
	Databases []core.Database
	// DeletedRoles and DeletedDatabases are the branch's tombstones;
	// every spec drops them again, which compute_ctl does idempotently.
	DeletedRoles     []string
	DeletedDatabases []string
	// Settings are the CU-derived postgresql.conf settings and PgBouncer
	// the pgbouncer.ini overrides (computeplan).
	Settings  map[string]string
	PgBouncer map[string]string
	// SuspendTimeoutSeconds is the resolved timeout, -1 for never.
	SuspendTimeoutSeconds int64
	// InheritedData is set when the branch's timeline holds data copied
	// from another timeline: a branch, or a restore (also of a root
	// detached afterwards). A primary then drops the subscriptions it
	// inherited before it starts, so it does not compete with the source
	// for the same publisher (compute_ctl records this per timeline, so
	// it happens once).
	InheritedData bool
	// StaticLsn is set for a Time Travel compute: it reads
	// Branch.CurrentTimelineID (the timeline it was started on) as of
	// this LSN, read-only.
	StaticLsn pgident.Lsn
	// RestoreRole is set only on the target compute of a schema copy:
	// core.SchemaRestoreRole with the verifier of this attempt's
	// password, which the spec creates as a superuser.
	RestoreRole *core.Role
	// LogsExportHost, if set, is where compute_ctl forwards the
	// compute's Postgres logs (ComputeSpec logs_export_host).
	LogsExportHost string
	// PreloadLibraries are added to shared_preload_libraries: anon on
	// the computes of an anonymized branch.
	PreloadLibraries []string
	// DataAPI is set while the branch has a Data API: the login roles the
	// spec creates for it.
	DataAPI *DataAPIRoles
}

// ComputeConfig returns the configuration of the compute with computeID.
// Only the endpoint's current compute, while starting, active or
// restarting, gets one; anything else returns core.ErrNotFound, which
// makes compute_ctl exit instead of running a stale compute.
func (c *Computes) ComputeConfig(ctx context.Context, computeID string) (ComputeConfig, error) {
	var out ComputeConfig
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		ep, err := tx.GetEndpointByComputeID(ctx, computeID)
		if errors.Is(err, core.ErrNotFound) {
			out, err = c.timeTravelConfig(ctx, tx, computeID, err)
			if errors.Is(err, core.ErrNotFound) {
				out, err = c.schemaCopyConfig(ctx, tx, computeID, err)
			}
			if errors.Is(err, core.ErrNotFound) {
				out, err = c.anonymizationConfig(ctx, tx, computeID, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		switch ep.State {
		case core.ComputeStarting, core.ComputeActive, core.ComputeRestarting:
		default:
			return notFoundf("compute %s of endpoint %s is %s", computeID, ep.ID, ep.State)
		}
		out, err = c.loadConfig(ctx, tx, ep)
		return err
	})
	return out, err
}

// loadConfig reads the configuration of ep's compute.
func (c *Computes) loadConfig(ctx context.Context, tx core.Tx, ep core.Endpoint) (ComputeConfig, error) {
	p, err := tx.GetProject(ctx, ep.ProjectID)
	if err != nil {
		return ComputeConfig{}, err
	}
	if err := checkProject(&p); err != nil {
		return ComputeConfig{}, fmt.Errorf("%w: %w", core.ErrNotFound, err)
	}
	b, err := tx.GetBranch(ctx, ep.BranchID)
	if err != nil {
		return ComputeConfig{}, err
	}
	out := ComputeConfig{Project: p, Branch: b, Endpoint: ep}
	tl, err := tx.GetTimeline(ctx, b.CurrentTimelineID)
	if err != nil {
		return ComputeConfig{}, err
	}
	out.InheritedData = !tl.AncestorTimelineID.IsZero()
	if !out.InheritedData {
		if out.InheritedData, err = tx.IsRestoredTimeline(ctx, tl.ID); err != nil {
			return ComputeConfig{}, err
		}
	}
	if out.Roles, err = tx.ListRoles(ctx, b.ID); err != nil {
		return ComputeConfig{}, err
	}
	if out.Databases, err = tx.ListDatabases(ctx, b.ID); err != nil {
		return ComputeConfig{}, err
	}
	if out.DeletedRoles, err = tx.ListDeletedRoles(ctx, b.ID); err != nil {
		return ComputeConfig{}, err
	}
	if out.DeletedDatabases, err = tx.ListDeletedDatabases(ctx, b.ID); err != nil {
		return ComputeConfig{}, err
	}
	policy, err := computeplan.ResolveSuspendTimeout(ep.SuspendTimeoutSeconds, ep.Bounds, c.cfg.ComputeLimits)
	if err != nil {
		return ComputeConfig{}, fmt.Errorf("control: endpoint %s: %w", ep.ID, err)
	}
	out.SuspendTimeoutSeconds = int64(computeplan.SuspendDisabled)
	if policy.Enabled {
		out.SuspendTimeoutSeconds = int64(policy.After / time.Second)
	}
	out.Settings = computeplan.PostgresSettings(ep.Bounds, c.cfg.ComputeLimits)
	out.PgBouncer = computeplan.PgBouncerSettings(ep.Bounds)
	if limit := p.Limits.StorageQuotaBytes; limit > 0 {
		const mib = 1 << 20
		out.Settings["neon.max_cluster_size"] = strconv.FormatInt((limit+mib-1)/mib, 10)
	}
	if p.LogicalReplication {
		out.Settings["wal_level"] = "logical"
	}
	if p.CronDatabaseName != "" {
		out.Settings["cron.database_name"] = p.CronDatabaseName
	}
	if err := c.applyTelemetry(ctx, tx, &out); err != nil {
		return ComputeConfig{}, err
	}
	if ep.Type == core.EndpointReadOnly {
		// A replica must not have lower limits than its primary, or it
		// stops replaying WAL; UpdateEndpoint restarts replicas when the
		// primary's change.
		eps, err := tx.ListEndpoints(ctx, p.ID, b.ID)
		if err != nil {
			return ComputeConfig{}, err
		}
		for _, rw := range eps {
			if rw.Type == core.EndpointReadWrite {
				computeplan.ApplyReplicaFloor(out.Settings, computeplan.PostgresSettings(rw.Bounds, c.cfg.ComputeLimits))
			}
		}
	}
	if err := applySchemaOnly(ctx, tx, &out); err != nil {
		return ComputeConfig{}, err
	}
	if err := applyAnonymized(ctx, tx, &out); err != nil {
		return ComputeConfig{}, err
	}
	if err := applyDataAPI(ctx, tx, &out); err != nil {
		return ComputeConfig{}, err
	}
	return out, nil
}

// Wake is the result of a wake-up.
type Wake struct {
	Endpoint core.Endpoint
	Compute  core.ComputeInstance
	// Cold is set when this wake-up (or one it joined) started the
	// compute.
	Cold bool
}

type wakeFlight struct {
	done chan struct{}
	res  Wake
	err  error
}

// WakeCompute returns a ready compute for endpointID, starting it if it is
// idle. Concurrent calls for one endpoint share a single wake-up, which
// runs under WakeTimeout and is not cancelled when one caller goes away.
// It blocks until the compute accepts connections rather than returning an
// address early (architecture §4.4).
func (c *Computes) WakeCompute(ctx context.Context, endpointID string) (Wake, error) {
	c.mu.Lock()
	f, ok := c.flights[endpointID]
	if !ok {
		f = &wakeFlight{done: make(chan struct{})}
		c.flights[endpointID] = f
		go func() {
			wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.cfg.WakeTimeout)
			defer cancel()
			f.res, f.err = c.wake(wctx, endpointID)
			c.mu.Lock()
			delete(c.flights, endpointID)
			c.mu.Unlock()
			close(f.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.res, f.err
	case <-ctx.Done():
		return Wake{}, ctx.Err()
	}
}

// maxWakeRounds bounds how often a wake-up re-reads the endpoint after
// losing a compare-and-set or finding its compute gone.
const maxWakeRounds = 4

func (c *Computes) wake(ctx context.Context, endpointID string) (Wake, error) {
	var lastErr error
	for range maxWakeRounds {
		var (
			ep core.Endpoint
			p  core.Project
			b  core.Branch
		)
		err := c.store.ReadTx(ctx, func(tx core.Tx) error {
			var err error
			if ep, err = tx.GetEndpoint(ctx, endpointID); err != nil {
				return err
			}
			if p, err = tx.GetProject(ctx, ep.ProjectID); err != nil {
				return err
			}
			b, err = tx.GetBranch(ctx, ep.BranchID)
			return err
		})
		if err != nil {
			return Wake{}, err
		}
		if err := checkProject(&p); err != nil {
			return Wake{}, err
		}

		switch ep.State {
		case core.ComputeActive:
			inst, err := c.runtime.InspectCompute(ctx, ep.ID)
			if err == nil && inst.ComputeID == ep.ComputeID && inst.Phase == core.ComputePhaseRunning && inst.PostgresAddr != "" {
				return Wake{Endpoint: ep, Compute: inst}, nil
			}
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				return Wake{}, fmt.Errorf("%w: inspect %s: %w", ErrComputeNotReady, ep.ID, err)
			}
			// The compute is gone or exited: record the failure so the
			// next round starts a new one.
			lastErr = fmt.Errorf("%w: compute %s of endpoint %s is gone", ErrComputeNotReady, ep.ComputeID, ep.ID)
			if _, err := c.transition(ctx, ep, core.ComputeFailed, ep.ComputeID); err != nil {
				return Wake{}, err
			}
			continue

		case core.ComputeStarting:
			// Someone else won claim() and is starting (or claiming a warm
			// VM for) this ComputeID. Wait briefly for its compute to appear
			// in the runtime before falling back to StartCompute (without
			// warm-pool claiming) in case the winner crashed mid-start.
			if b.Archived {
				if err := c.unarchiveBranch(ctx, &p, &b); err != nil {
					return Wake{}, err
				}
			}
			if inst, ok := c.awaitStarted(ctx, ep); ok {
				return c.finishWait(ctx, ep, inst, false)
			}
			return c.startAndWait(ctx, ep, false)

		case core.ComputeRestarting:
			// restart_compute shuts the old compute down cleanly before
			// it starts the new one. Starting the new one here would
			// replace the old one first, so wait while it still runs;
			// once it is gone, joining the start is safe again.
			if err := c.awaitReplaced(ctx, ep); err != nil {
				return Wake{}, err
			}
			return c.startAndWait(ctx, ep, false)

		case core.ComputeInit, core.ComputeIdle, core.ComputeFailed:
			if err := c.settleSchemaCopy(ctx, &b); err != nil {
				return Wake{}, err
			}
			if err := c.settleAnonymization(ctx, &b); err != nil {
				return Wake{}, err
			}
			next, ok, err := c.claim(ctx, ep, &p, &b)
			if err != nil {
				return Wake{}, err
			}
			if !ok {
				lastErr = fmt.Errorf("%w: endpoint %s changed during wake-up", ErrComputeBusy, ep.ID)
				continue
			}
			if b.Archived {
				if err := c.unarchiveBranch(ctx, &p, &b); err != nil {
					_, _ = c.transition(ctx, next, core.ComputeFailed, next.ComputeID)
					return Wake{}, err
				}
			}
			return c.startAndWait(ctx, next, true)

		case core.ComputeSuspending:
			return Wake{}, fmt.Errorf("%w: endpoint %s is suspending", ErrComputeBusy, ep.ID)

		default:
			return Wake{}, fmt.Errorf("control: endpoint %s in unknown state %q", ep.ID, ep.State)
		}
	}
	return Wake{}, lastErr
}

// claim moves an idle endpoint to starting with a fresh compute ID, after
// admission control, in one transaction under the project lock. It
// reports false if the endpoint changed since ep was read. It re-reads b
// under the lock, so b.Archived is not older than an archive_timeline
// Operation that held the lock before.
func (c *Computes) claim(ctx context.Context, ep core.Endpoint, p *core.Project, b *core.Branch) (core.Endpoint, bool, error) {
	var ok bool
	err := c.store.InTx(ctx, func(tx core.Tx) error {
		if _, err := tx.LockProject(ctx, p.ID); err != nil {
			return err
		}
		cur, err := tx.GetBranch(ctx, b.ID)
		if err != nil {
			return err
		}
		*b = cur
		if err := checkSchemaCopy(ctx, tx, b); err != nil {
			return err
		}
		if err := checkAnonymization(ctx, tx, b); err != nil {
			return err
		}
		if !b.Default && p.Limits.MaxActiveComputes > 0 {
			n, err := tx.CountActiveComputes(ctx, p.ID)
			if err != nil {
				return err
			}
			if n >= p.Limits.MaxActiveComputes {
				return limitf("project %s already runs %d computes on non-default branches", p.ID, n)
			}
		}
		from := ep.Generation
		if _, err := ep.Transition(core.ComputeStarting, newComputeID(), now()); err != nil {
			return err
		}
		ep.ImageVersion = c.cfg.Image
		ok, err = tx.TransitionEndpoint(ctx, &ep, from)
		return err
	})
	return ep, ok, err
}

// transition moves ep to next with the generation compare-and-set. Losing
// the race is not an error: the caller re-reads.
func (c *Computes) transition(ctx context.Context, ep core.Endpoint, next core.ComputeState, computeID string) (bool, error) {
	var ok bool
	err := c.store.InTx(ctx, func(tx core.Tx) error {
		from := ep.Generation
		if _, err := ep.Transition(next, computeID, now()); err != nil {
			return err
		}
		var err error
		ok, err = tx.TransitionEndpoint(ctx, &ep, from)
		return err
	})
	if ok && err == nil && next == core.ComputeFailed {
		// The reaper replaces it; until then wake-ups must not get its address.
		c.computeGone(ctx, ep.ID)
	}
	return ok, err
}

// startAndWait asks the runtime for ep's compute and waits until it is
// ready, then marks the endpoint active.
func (c *Computes) startAndWait(ctx context.Context, ep core.Endpoint, cold bool) (Wake, error) {
	launch := core.ComputeLaunch{
		EndpointID: ep.ID, ProjectID: ep.ProjectID, BranchID: ep.BranchID, ComputeID: ep.ComputeID,
		Bounds: ep.Bounds, SpecURL: c.cfg.SpecURL, Image: c.cfg.Image,
		SkipWarmPool: !cold,
	}
	if c.cfg.SpecToken != nil {
		tok, err := c.cfg.SpecToken(ep.ComputeID)
		if err != nil {
			return Wake{}, fmt.Errorf("control: spec token for %s: %w", ep.ComputeID, err)
		}
		launch.SpecToken = tok
	}
	inst, err := c.runtime.StartCompute(ctx, launch)
	if err != nil {
		if errors.Is(err, core.ErrComputeUnavailable) {
			_, _ = c.transition(ctx, ep, core.ComputeFailed, ep.ComputeID)
		}
		return Wake{}, fmt.Errorf("%w: start %s: %w", ErrComputeNotReady, ep.ID, err)
	}
	if inst.WarmClaimed && c.cfg.Configure != nil {
		cc, err := c.ComputeConfig(ctx, ep.ComputeID)
		if err != nil {
			_, _ = c.transition(ctx, ep, core.ComputeFailed, ep.ComputeID)
			return Wake{}, fmt.Errorf("%w: warm config %s: %w", ErrComputeNotReady, ep.ID, err)
		}
		if err := c.cfg.Configure(ctx, inst, cc); err != nil {
			_, _ = c.transition(ctx, ep, core.ComputeFailed, ep.ComputeID)
			return Wake{}, fmt.Errorf("%w: configure warm %s: %w", ErrComputeNotReady, ep.ID, err)
		}
	}
	return c.finishWait(ctx, ep, inst, cold)
}

func (c *Computes) finishWait(ctx context.Context, ep core.Endpoint, inst core.ComputeInstance, cold bool) (Wake, error) {
	var err error
	inst, err = c.waitReady(ctx, ep, inst)
	if err != nil {
		return Wake{}, err
	}
	if ep.Type == core.EndpointReadWrite && c.cfg.SlotCleaner != nil {
		c.dropPendingSlots(ctx, ep, inst)
	}
	// Losing the compare-and-set is fine: someone else marked it active,
	// or a suspend that started since then will close the connection.
	ok, err := c.transition(ctx, ep, core.ComputeActive, ep.ComputeID)
	if err != nil {
		return Wake{}, err
	}
	if ok {
		ep.State, ep.Generation = core.ComputeActive, ep.Generation+1
	}
	return Wake{Endpoint: ep, Compute: inst, Cold: cold}, nil
}

// awaitStarted waits briefly after another caller transitioned ep to
// ComputeStarting so its StartCompute / warm-pool claim becomes visible in
// the runtime before a joining waiter falls back to StartCompute.
func (c *Computes) awaitStarted(ctx context.Context, ep core.Endpoint) (core.ComputeInstance, bool) {
	const startGrace = 1500 * time.Millisecond
	deadline := ep.UpdatedAt.Add(startGrace)
	for {
		if inst, err := c.runtime.InspectCompute(ctx, ep.ID); err == nil && inst.ComputeID == ep.ComputeID {
			return inst, true
		}
		if !now().Before(deadline) {
			return core.ComputeInstance{}, false
		}
		wait := c.cfg.PollInterval
		if wait <= 0 {
			wait = 100 * time.Millisecond
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return core.ComputeInstance{}, false
		case <-t.C:
		}
	}
}

// awaitReplaced polls the runtime until it no longer runs a compute of ep
// other than ep.ComputeID.
func (c *Computes) awaitReplaced(ctx context.Context, ep core.Endpoint) error {
	tick := time.NewTicker(c.cfg.PollInterval)
	defer tick.Stop()
	for {
		inst, err := c.runtime.InspectCompute(ctx, ep.ID)
		switch {
		case errors.Is(err, core.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("%w: inspect %s: %w", ErrComputeNotReady, ep.ID, err)
		case inst.ComputeID == ep.ComputeID || inst.Phase != core.ComputePhaseRunning:
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: endpoint %s is restarting: %w", ErrComputeNotReady, ep.ID, ctx.Err())
		case <-tick.C:
		}
	}
}

func (c *Computes) waitReady(ctx context.Context, ep core.Endpoint, inst core.ComputeInstance) (core.ComputeInstance, error) {
	inst, failed, err := c.pollReady(ctx, ep.ID, ep.ComputeID, inst)
	if failed {
		_, _ = c.transition(ctx, ep, core.ComputeFailed, ep.ComputeID)
	}
	return inst, err
}

// pollReady polls the runtime's instance key until compute computeID
// accepts connections. failed reports that the compute exited or its
// probe failed, so it will not become ready.
func (c *Computes) pollReady(ctx context.Context, key, computeID string, inst core.ComputeInstance) (_ core.ComputeInstance, failed bool, _ error) {
	inspected := time.Now()
	for {
		wait := c.cfg.PollInterval
		switch inst.Phase {
		case core.ComputePhaseFailed, core.ComputePhaseSucceeded:
			if inst.ComputeID == computeID {
				return inst, true, fmt.Errorf("%w: compute %s exited: %s", ErrComputeNotReady, computeID, inst.Error)
			}
		case core.ComputePhaseRunning:
			if inst.ComputeID == computeID && inst.PostgresAddr != "" {
				ready := true
				if c.cfg.Probe != nil {
					var err error
					if ready, err = c.cfg.Probe(ctx, inst); err != nil {
						return inst, true, fmt.Errorf("%w: compute %s failed: %w", ErrComputeNotReady, computeID, err)
					}
				}
				if ready {
					return inst, false, nil
				}
				// Running but not ready: ask the probe again soon, and the
				// runtime only every PollInterval.
				wait = c.cfg.ProbeInterval
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return inst, false, fmt.Errorf("%w: compute %s: %w", ErrComputeNotReady, computeID, ctx.Err())
		case <-t.C:
		}
		if time.Since(inspected) < c.cfg.PollInterval && wait < c.cfg.PollInterval {
			continue
		}
		var err error
		inst, err = c.runtime.InspectCompute(ctx, key)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return inst, false, fmt.Errorf("%w: inspect %s: %w", ErrComputeNotReady, key, err)
		}
		inspected = time.Now()
	}
}

// newComputeID returns a fresh compute ID: "compute-" and a UUIDv7.
func newComputeID() string { return "compute-" + newID() }
