// Package controltest provides in-memory fakes of the core Store and Jobs
// ports for tests of control and its callers.
//
// Store runs one transaction at a time over a copy of its state and swaps
// the copy in on commit, so a failed transaction leaves nothing behind and
// jobs enqueued in it vanish with it. It enforces the uniqueness rules the
// PostgreSQL schema does.
package controltest

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// Store is an in-memory core.Store.
type Store struct {
	mu    sync.Mutex
	state *state
	jobs  []core.OperationJob
}

var _ core.Store = (*Store)(nil)

// NewStore returns an empty Store.
func NewStore() *Store { return &Store{state: newState()} }

type idemKey struct{ principal, key string }

type access struct {
	roles     []core.Role
	databases []core.Database
	// Tombstones: names of deleted roles and databases.
	deletedRoles     []string
	deletedDatabases []string
}

// clone copies the slices, so a write never changes a value another
// transaction snapshot holds.
func (a access) clone() access {
	return access{
		roles: slices.Clone(a.roles), databases: slices.Clone(a.databases),
		deletedRoles: slices.Clone(a.deletedRoles), deletedDatabases: slices.Clone(a.deletedDatabases),
	}
}

type state struct {
	projects   map[string]core.Project
	timelines  map[string]core.Timeline
	branches   map[string]core.Branch
	branchDel  map[string]bool
	endpoints  map[string]core.Endpoint
	endpDel    map[string]bool
	operations map[string]core.Operation
	idem       map[idemKey]core.IdempotencyRecord
	access     map[string]access
	ipRules    map[string][]core.IPAllowRule
	shards     map[pgident.TenantID]core.TenantShards
	sks        map[pgident.TimelineID]core.TimelineSafekeepers
	restores   map[string]core.BranchRestore
	ttComputes map[string]core.TimeTravelCompute
	schemaCps  map[string]core.SchemaCopy
	anons      map[string]core.Anonymization
	snapshots  map[string]core.Snapshot
	schedules  map[string][]core.BackupSchedule
	usage      []usageRow
	usageID    int64
	webhooks   map[string]core.WebhookMessage
	telemetry  map[string]core.TelemetryExport
	dataAPIs   map[string]core.DataAPI
}

func newState() *state {
	return &state{
		projects:   map[string]core.Project{},
		timelines:  map[string]core.Timeline{},
		branches:   map[string]core.Branch{},
		branchDel:  map[string]bool{},
		endpoints:  map[string]core.Endpoint{},
		endpDel:    map[string]bool{},
		operations: map[string]core.Operation{},
		idem:       map[idemKey]core.IdempotencyRecord{},
		access:     map[string]access{},
		ipRules:    map[string][]core.IPAllowRule{},
		shards:     map[pgident.TenantID]core.TenantShards{},
		sks:        map[pgident.TimelineID]core.TimelineSafekeepers{},
		restores:   map[string]core.BranchRestore{},
		ttComputes: map[string]core.TimeTravelCompute{},
		schemaCps:  map[string]core.SchemaCopy{},
		anons:      map[string]core.Anonymization{},
		snapshots:  map[string]core.Snapshot{},
		schedules:  map[string][]core.BackupSchedule{},
		webhooks:   map[string]core.WebhookMessage{},
		telemetry:  map[string]core.TelemetryExport{},
		dataAPIs:   map[string]core.DataAPI{},
	}
}

// clone copies the maps. Values are copied by assignment; the fake never
// mutates a stored value in place.
func (s *state) clone() *state {
	return &state{
		projects:   maps.Clone(s.projects),
		timelines:  maps.Clone(s.timelines),
		branches:   maps.Clone(s.branches),
		branchDel:  maps.Clone(s.branchDel),
		endpoints:  maps.Clone(s.endpoints),
		endpDel:    maps.Clone(s.endpDel),
		operations: maps.Clone(s.operations),
		idem:       maps.Clone(s.idem),
		access:     maps.Clone(s.access),
		ipRules:    maps.Clone(s.ipRules),
		restores:   maps.Clone(s.restores),
		shards:     maps.Clone(s.shards),
		sks:        maps.Clone(s.sks),
		ttComputes: maps.Clone(s.ttComputes),
		schemaCps:  maps.Clone(s.schemaCps),
		anons:      maps.Clone(s.anons),
		snapshots:  maps.Clone(s.snapshots),
		schedules:  maps.Clone(s.schedules),
		usage:      slices.Clone(s.usage),
		usageID:    s.usageID,
		webhooks:   maps.Clone(s.webhooks),
		telemetry:  maps.Clone(s.telemetry),
		dataAPIs:   maps.Clone(s.dataAPIs),
	}
}

// Tx is a transaction of Store. Jobs enqueues into it.
type Tx struct {
	st       *state
	readOnly bool
	jobs     []core.OperationJob
}

var _ core.Tx = (*Tx)(nil)

// InTx implements core.Store.
func (s *Store) InTx(ctx context.Context, fn func(core.Tx) error) error {
	return s.run(ctx, false, fn)
}

// ReadTx implements core.Store.
func (s *Store) ReadTx(ctx context.Context, fn func(core.Tx) error) error {
	return s.run(ctx, true, fn)
}

func (s *Store) run(ctx context.Context, readOnly bool, fn func(core.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx := &Tx{st: s.state.clone(), readOnly: readOnly}
	if err := fn(tx); err != nil {
		return err
	}
	if !readOnly {
		s.state = tx.st
		s.jobs = append(s.jobs, tx.jobs...)
	}
	return nil
}

// Jobs returns the jobs of committed transactions, in enqueue order.
func (s *Store) Jobs() []core.OperationJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.jobs)
}

// Operations returns every committed Operation of a project in ID order.
func (s *Store) Operations(projectID string) []core.Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.Operation
	for _, op := range s.state.operations {
		if op.ProjectID == projectID {
			out = append(out, op)
		}
	}
	slices.SortFunc(out, func(a, b core.Operation) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// FinishOperations moves every unfinished Operation to finished, as if the
// job runner had executed them.
func (s *Store) FinishOperations() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, op := range s.state.operations {
		if !op.Status.IsTerminal() {
			op.Status = core.OperationFinished
			s.state.operations[id] = op
		}
	}
}

// Counts returns how many live projects, branches and endpoints exist.
func (s *Store) Counts() (projects, branches, endpoints int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.state.projects {
		if !p.IsDeleted() {
			projects++
		}
	}
	for id := range s.state.branches {
		if !s.state.branchDel[id] {
			branches++
		}
	}
	for id := range s.state.endpoints {
		if !s.state.endpDel[id] {
			endpoints++
		}
	}
	return projects, branches, endpoints
}

// FakeVerifier is the SCRAM verifier SetBranchAccess gives its roles.
const FakeVerifier = "SCRAM-SHA-256$4096:c2FsdA==$c3RvcmVk:c2VydmVy"

// SetBranchAccess sets the roles and databases of a branch by name, to
// check that CopyBranchAccess copies them. Roles get FakeVerifier; every
// database is owned by the first role.
func (s *Store) SetBranchAccess(branchID string, roles, databases []string) {
	a := access{}
	for _, r := range roles {
		a.roles = append(a.roles, core.Role{Name: r, SCRAMVerifier: FakeVerifier})
	}
	for _, d := range databases {
		owner := ""
		if len(roles) > 0 {
			owner = roles[0]
		}
		a.databases = append(a.databases, core.Database{Name: d, Owner: owner})
	}
	s.SetBranchRoles(branchID, a.roles, a.databases)
}

// SetBranchRoles sets the roles and databases of a branch.
func (s *Store) SetBranchRoles(branchID string, roles []core.Role, databases []core.Database) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.access[branchID] = access{roles: slices.Clone(roles), databases: slices.Clone(databases)}
}

// BranchAccess returns the role and database names of a branch.
func (s *Store) BranchAccess(branchID string) (roles, databases []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.state.access[branchID]
	for _, r := range a.roles {
		roles = append(roles, r.Name)
	}
	for _, d := range a.databases {
		databases = append(databases, d.Name)
	}
	return roles, databases
}

// SetIPAllowRules sets a project's IP allowlist.
func (s *Store) SetIPAllowRules(projectID string, rules []core.IPAllowRule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.ipRules[projectID] = slices.Clone(rules)
}

// Timeline returns a timeline as stored, including a deleted one.
func (s *Store) Timeline(id pgident.TimelineID) (core.Timeline, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.state.timelines[id.String()]
	return t, ok
}

// Endpoint returns an endpoint as stored, including a deleted one.
func (s *Store) Endpoint(id string) (core.Endpoint, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.state.endpoints[id]
	return e, ok
}

var errReadOnly = errors.New("controltest: write in a read-only transaction")

func (tx *Tx) write() error {
	if tx.readOnly {
		return errReadOnly
	}
	return nil
}

func notFound(kind, id string) error { return fmt.Errorf("%w: %s %s", core.ErrNotFound, kind, id) }

func exists(format string, args ...any) error {
	return fmt.Errorf("%w: %s", core.ErrAlreadyExists, fmt.Sprintf(format, args...))
}

func sortedByID[T any](m map[string]T, keep func(T) bool, id func(T) string) []T {
	out := []T{}
	for _, v := range m {
		if keep(v) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b T) int { return cmp.Compare(id(a), id(b)) })
	return out
}

// CreateProject implements core.Tx.
func (tx *Tx) CreateProject(_ context.Context, p *core.Project) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.projects[p.ID]; ok {
		return exists("project %s", p.ID)
	}
	for _, o := range tx.st.projects {
		if o.TenantID == p.TenantID {
			return exists("tenant %s", p.TenantID)
		}
	}
	tx.st.projects[p.ID] = *p
	return nil
}

// GetProject implements core.Tx.
func (tx *Tx) GetProject(_ context.Context, id string) (core.Project, error) {
	p, ok := tx.st.projects[id]
	if !ok {
		return core.Project{}, notFound("project", id)
	}
	return p, nil
}

// GetProjectByTenant implements core.Tx.
func (tx *Tx) GetProjectByTenant(_ context.Context, tenant pgident.TenantID) (core.Project, error) {
	for _, p := range tx.st.projects {
		if p.TenantID == tenant {
			return p, nil
		}
	}
	return core.Project{}, notFound("tenant", tenant.String())
}

// GetTenantShards implements core.Tx.
func (tx *Tx) GetTenantShards(_ context.Context, tenant pgident.TenantID) (core.TenantShards, error) {
	ts, ok := tx.st.shards[tenant]
	if !ok {
		return core.TenantShards{}, notFound("shards of tenant", tenant.String())
	}
	ts.Shards = slices.Clone(ts.Shards)
	return ts, nil
}

// PutTenantShards implements core.Tx.
func (tx *Tx) PutTenantShards(_ context.Context, ts *core.TenantShards) error {
	if err := tx.write(); err != nil {
		return err
	}
	if err := ts.Validate(); err != nil {
		return err
	}
	v := *ts
	v.Shards = slices.Clone(ts.Shards)
	tx.st.shards[ts.TenantID] = v
	return nil
}

// GetTimelineSafekeepers implements core.Tx.
func (tx *Tx) GetTimelineSafekeepers(_ context.Context, timeline pgident.TimelineID) (core.TimelineSafekeepers, error) {
	ts, ok := tx.st.sks[timeline]
	if !ok {
		return core.TimelineSafekeepers{}, notFound("safekeepers of timeline", timeline.String())
	}
	ts.Safekeepers = slices.Clone(ts.Safekeepers)
	return ts, nil
}

// PutTimelineSafekeepers implements core.Tx.
func (tx *Tx) PutTimelineSafekeepers(_ context.Context, ts *core.TimelineSafekeepers) error {
	if err := tx.write(); err != nil {
		return err
	}
	if err := ts.Validate(); err != nil {
		return err
	}
	v := *ts
	v.Safekeepers = slices.Clone(ts.Safekeepers)
	tx.st.sks[ts.TimelineID] = v
	return nil
}

// SetTenantShards stores ts as if storage_controller had reported it.
func (s *Store) SetTenantShards(ts core.TenantShards) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state.clone()
	st.shards[ts.TenantID] = ts
	s.state = st
}

// LockProject implements core.Tx. Transactions are serial, so it is
// GetProject.
func (tx *Tx) LockProject(ctx context.Context, id string) (core.Project, error) {
	if err := tx.write(); err != nil {
		return core.Project{}, err
	}
	return tx.GetProject(ctx, id)
}

// ListProjects implements core.Tx.
func (tx *Tx) ListProjects(_ context.Context, p core.ListProjectsParams) ([]core.Project, error) {
	out := sortedByID(tx.st.projects,
		func(v core.Project) bool {
			return v.ID > p.AfterID &&
				(p.ShowDeleted || !v.IsDeleted()) &&
				(p.OwnerPrincipal == "" || v.OwnerPrincipal == p.OwnerPrincipal)
		},
		func(v core.Project) string { return v.ID })
	if p.Limit > 0 && len(out) > p.Limit {
		out = out[:p.Limit]
	}
	return out, nil
}

// UpdateProject implements core.Tx.
func (tx *Tx) UpdateProject(_ context.Context, p *core.Project) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.projects[p.ID]
	if !ok || cur.IsDeleted() {
		return notFound("project", p.ID)
	}
	cur.Name, cur.HistoryRetention, cur.Limits, cur.Defaults, cur.UpdatedAt = p.Name, p.HistoryRetention, p.Limits, p.Defaults, p.UpdatedAt
	cur.LogicalReplication = cur.LogicalReplication || p.LogicalReplication
	cur.ProtectedChildPasswords = p.ProtectedChildPasswords
	cur.MaintenanceWindow = p.MaintenanceWindow
	cur.PreloadLibraries = slices.Clone(p.PreloadLibraries)
	cur.CronDatabaseName = p.CronDatabaseName
	tx.st.projects[p.ID] = cur
	return nil
}

// SetMaintenanceScheduledFor implements core.Tx.
func (tx *Tx) SetMaintenanceScheduledFor(_ context.Context, projectID string, at *time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.projects[projectID]
	if !ok || cur.IsDeleted() {
		return notFound("project", projectID)
	}
	cur.MaintenanceScheduledFor = at
	tx.st.projects[projectID] = cur
	return nil
}

// SetProjectStorageUsed implements core.Tx.
func (tx *Tx) SetProjectStorageUsed(_ context.Context, projectID string, usedBytes int64) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.projects[projectID]
	if !ok {
		return nil
	}
	cur.StorageUsedBytes = usedBytes
	tx.st.projects[projectID] = cur
	return nil
}

// ListLargeMaintenanceEndpoints implements core.Tx.
func (tx *Tx) ListLargeMaintenanceEndpoints(_ context.Context, f core.MaintenanceFilter) ([]core.Endpoint, error) {
	var out []core.Endpoint
	for id, e := range tx.st.endpoints {
		if tx.st.endpDel[id] {
			continue
		}
		p, ok := tx.st.projects[e.ProjectID]
		if !ok || p.IsDeleted() {
			continue
		}
		if e.State == core.ComputeActive && e.Bounds.Max > f.MaxCU && e.ImageVersion != f.Image &&
			!e.LastStartedAt.IsZero() && !e.LastStartedAt.After(f.StartedBefore) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b core.Endpoint) int {
		if c := cmp.Compare(a.ProjectID, b.ProjectID); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// ListMaintenanceCandidates implements core.Tx.
func (tx *Tx) ListMaintenanceCandidates(_ context.Context, f core.MaintenanceFilter) ([]string, error) {
	eligible := map[string]bool{}
	for id, e := range tx.st.endpoints {
		if !tx.st.endpDel[id] && e.State == core.ComputeActive && e.Bounds.Max <= f.MaxCU &&
			e.ImageVersion != f.Image && !e.LastStartedAt.IsZero() && !e.LastStartedAt.After(f.StartedBefore) {
			eligible[e.ProjectID] = true
		}
	}
	ps := sortedByID(tx.st.projects,
		func(p core.Project) bool {
			return !p.IsDeleted() && (p.MaintenanceScheduledFor != nil || eligible[p.ID])
		},
		func(p core.Project) string { return p.ID })
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.ID)
	}
	if len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// SoftDeleteProject implements core.Tx.
func (tx *Tx) SoftDeleteProject(_ context.Context, id string, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.projects[id]
	if !ok || cur.IsDeleted() {
		return notFound("project", id)
	}
	cur.DeletedAt, cur.UpdatedAt = &at, at
	tx.st.projects[id] = cur
	return nil
}

// RecoverProject implements core.Tx.
func (tx *Tx) RecoverProject(_ context.Context, id string, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.projects[id]
	if !ok || !cur.IsDeleted() || cur.IsPurged() {
		return notFound("deleted project", id)
	}
	cur.DeletedAt, cur.UpdatedAt = nil, at
	tx.st.projects[id] = cur
	return nil
}

// CreateTimeline implements core.Tx.
func (tx *Tx) CreateTimeline(_ context.Context, t *core.Timeline) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.timelines[t.ID.String()]; ok {
		return exists("timeline %s", t.ID)
	}
	if _, ok := tx.st.projects[t.ProjectID]; !ok {
		return notFound("project", t.ProjectID)
	}
	c := *t
	c.State, c.DeletedAt = core.TimelineCreating, nil
	if c.AncestorTimelineID.IsZero() {
		c.AncestorLsn = 0
	}
	tx.st.timelines[t.ID.String()] = c
	return nil
}

// GetTimeline implements core.Tx.
func (tx *Tx) GetTimeline(_ context.Context, id pgident.TimelineID) (core.Timeline, error) {
	t, ok := tx.st.timelines[id.String()]
	if !ok {
		return core.Timeline{}, notFound("timeline", id.String())
	}
	return t, nil
}

// MarkTimelineReady implements core.Tx.
func (tx *Tx) MarkTimelineReady(_ context.Context, id pgident.TimelineID, ancestorLsn pgident.Lsn) error {
	if err := tx.write(); err != nil {
		return err
	}
	t, ok := tx.st.timelines[id.String()]
	if !ok {
		return notFound("timeline", id.String())
	}
	t.State = core.TimelineReady
	if !t.AncestorTimelineID.IsZero() {
		t.AncestorLsn = ancestorLsn
	}
	tx.st.timelines[id.String()] = t
	return nil
}

// MarkTimelineDeleted implements core.Tx.
func (tx *Tx) MarkTimelineDeleted(_ context.Context, id pgident.TimelineID, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	if t, ok := tx.st.timelines[id.String()]; ok && t.DeletedAt == nil {
		t.DeletedAt = &at
		tx.st.timelines[id.String()] = t
	}
	return nil
}

// SetTimelineArchived implements core.Tx.
func (tx *Tx) SetTimelineArchived(_ context.Context, id pgident.TimelineID, archived bool) error {
	if err := tx.write(); err != nil {
		return err
	}
	t, ok := tx.st.timelines[id.String()]
	if !ok {
		return notFound("timeline", id.String())
	}
	t.Archived = archived
	tx.st.timelines[id.String()] = t
	for bid, b := range tx.st.branches {
		if b.CurrentTimelineID == id && !tx.st.branchDel[bid] {
			b.Archived = archived
			tx.st.branches[bid] = b
		}
	}
	return nil
}

// ListProjectArchivableBranches implements core.Tx.
func (tx *Tx) ListProjectArchivableBranches(_ context.Context, projectID string, limit int) ([]core.Branch, error) {
	var out []core.Branch
	for id, b := range tx.st.branches {
		if tx.st.branchDel[id] || b.ProjectID != projectID || b.Archived || b.Default || b.Protected {
			continue
		}
		hasChild := false
		for cid, cb := range tx.st.branches {
			if !tx.st.branchDel[cid] && cb.ParentID == b.ID {
				hasChild = true
				break
			}
		}
		if hasChild {
			continue
		}
		running := false
		for eid, e := range tx.st.endpoints {
			if !tx.st.endpDel[eid] && e.BranchID == b.ID && e.State.IsRunning() {
				running = true
				break
			}
		}
		if running {
			continue
		}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b core.Branch) int {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.Before(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListArchivableBranches implements core.Tx.
func (tx *Tx) ListArchivableBranches(_ context.Context, f core.ArchivableFilter) ([]core.Branch, error) {
	var out []core.Branch
	for id, b := range tx.st.branches {
		p, ok := tx.st.projects[b.ProjectID]
		tl := tx.st.timelines[b.CurrentTimelineID.String()]
		if tx.st.branchDel[id] || !ok || p.DeletedAt != nil || b.Archived || b.Protected ||
			tl.State != core.TimelineReady || tl.Archived ||
			!b.CreatedAt.Before(f.CreatedBefore) || !b.UpdatedAt.Before(f.IdleSince) ||
			(f.BranchID != "" && id != f.BranchID) || !tx.archivable(b, f.IdleSince) {
			continue
		}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b core.Branch) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// archivable checks what ListArchivableBranches needs beyond the branch
// row: no unarchived live child timeline, idle endpoints, no Time Travel
// compute.
func (tx *Tx) archivable(b core.Branch, idleSince time.Time) bool {
	for _, t := range tx.st.timelines {
		if t.AncestorTimelineID == b.CurrentTimelineID && t.DeletedAt == nil && !t.Archived {
			return false
		}
	}
	for id, e := range tx.st.endpoints {
		if e.BranchID != b.ID || tx.st.endpDel[id] {
			continue
		}
		switch e.State {
		case core.ComputeInit, core.ComputeIdle, core.ComputeFailed:
		default:
			return false
		}
		if !e.UpdatedAt.Before(idleSince) {
			return false
		}
	}
	for _, c := range tx.st.ttComputes {
		if c.BranchID == b.ID {
			return false
		}
	}
	return true
}

// CreateTimeTravelCompute implements core.Tx.
func (tx *Tx) CreateTimeTravelCompute(_ context.Context, c *core.TimeTravelCompute) error {
	if err := tx.write(); err != nil {
		return err
	}
	for _, o := range tx.st.ttComputes {
		if o.ComputeID == c.ComputeID || o.RuntimeKey == c.RuntimeKey ||
			o.EndpointID == c.EndpointID && o.TimelineID == c.TimelineID && o.Lsn == c.Lsn {
			return fmt.Errorf("%w: time travel compute %s", core.ErrAlreadyExists, c.ComputeID)
		}
	}
	if _, ok := tx.st.endpoints[c.EndpointID]; !ok {
		return fmt.Errorf("%w: endpoint %s", core.ErrNotFound, c.EndpointID)
	}
	tx.st.ttComputes[c.ComputeID] = *c
	return nil
}

// GetTimeTravelCompute implements core.Tx.
func (tx *Tx) GetTimeTravelCompute(_ context.Context, computeID string) (core.TimeTravelCompute, error) {
	c, ok := tx.st.ttComputes[computeID]
	if !ok {
		return core.TimeTravelCompute{}, fmt.Errorf("%w: time travel compute %s", core.ErrNotFound, computeID)
	}
	return c, nil
}

// GetTimeTravelComputeAt implements core.Tx.
func (tx *Tx) GetTimeTravelComputeAt(_ context.Context, endpointID string, timeline pgident.TimelineID, lsn pgident.Lsn) (core.TimeTravelCompute, error) {
	for _, c := range tx.st.ttComputes {
		if c.EndpointID == endpointID && c.TimelineID == timeline && c.Lsn == lsn {
			return c, nil
		}
	}
	return core.TimeTravelCompute{}, fmt.Errorf("%w: time travel compute of %s at %s", core.ErrNotFound, endpointID, lsn)
}

// ListTimeTravelComputes implements core.Tx.
func (tx *Tx) ListTimeTravelComputes(_ context.Context, limit int) ([]core.TimeTravelCompute, error) {
	out := slices.Collect(maps.Values(tx.st.ttComputes))
	slices.SortFunc(out, func(a, b core.TimeTravelCompute) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ComputeID, b.ComputeID))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// CountProjectTimeTravelComputes implements core.Tx.
func (tx *Tx) CountProjectTimeTravelComputes(_ context.Context, projectID string) (int, error) {
	n := 0
	for _, c := range tx.st.ttComputes {
		if c.ProjectID == projectID {
			n++
		}
	}
	return n, nil
}

// DeleteTimeTravelCompute implements core.Tx.
func (tx *Tx) DeleteTimeTravelCompute(_ context.Context, computeID string) error {
	if err := tx.write(); err != nil {
		return err
	}
	delete(tx.st.ttComputes, computeID)
	return nil
}

// CreateSchemaCopy implements core.Tx.
func (tx *Tx) CreateSchemaCopy(_ context.Context, c *core.SchemaCopy) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.schemaCps[c.BranchID]; ok {
		return fmt.Errorf("%w: schema copy of branch %s", core.ErrAlreadyExists, c.BranchID)
	}
	if _, ok := tx.st.branches[c.BranchID]; !ok {
		return fmt.Errorf("%w: branch %s", core.ErrNotFound, c.BranchID)
	}
	if _, ok := tx.st.branches[c.SourceBranchID]; !ok {
		return fmt.Errorf("%w: branch %s", core.ErrNotFound, c.SourceBranchID)
	}
	if _, ok := tx.st.operations[c.OperationID]; !ok { // the store's foreign key
		return fmt.Errorf("%w: operation %s", core.ErrNotFound, c.OperationID)
	}
	tx.st.schemaCps[c.BranchID] = *c
	return nil
}

// GetSchemaCopy implements core.Tx.
func (tx *Tx) GetSchemaCopy(_ context.Context, branchID string) (core.SchemaCopy, error) {
	c, ok := tx.st.schemaCps[branchID]
	if !ok {
		return core.SchemaCopy{}, fmt.Errorf("%w: schema copy of branch %s", core.ErrNotFound, branchID)
	}
	return c, nil
}

// GetSchemaCopyByCompute implements core.Tx.
func (tx *Tx) GetSchemaCopyByCompute(_ context.Context, computeID string) (core.SchemaCopy, error) {
	for _, c := range tx.st.schemaCps {
		if computeID != "" && (c.SourceComputeID == computeID || c.TargetComputeID == computeID) {
			return c, nil
		}
	}
	return core.SchemaCopy{}, fmt.Errorf("%w: schema copy of compute %s", core.ErrNotFound, computeID)
}

// UpdateSchemaCopy implements core.Tx.
func (tx *Tx) UpdateSchemaCopy(_ context.Context, c *core.SchemaCopy) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.schemaCps[c.BranchID]; !ok {
		return fmt.Errorf("%w: schema copy of branch %s", core.ErrNotFound, c.BranchID)
	}
	tx.st.schemaCps[c.BranchID] = *c
	return nil
}

// IsRestoredTimeline implements core.Tx.
func (tx *Tx) IsRestoredTimeline(_ context.Context, id pgident.TimelineID) (bool, error) {
	for _, r := range tx.st.restores {
		if r.NewTimelineID == id {
			return true, nil
		}
	}
	return tx.st.timelines[id.String()].SourceSnapshotID != "", nil
}

// SetTimelineDropSlotsPending implements core.Tx.
func (tx *Tx) SetTimelineDropSlotsPending(_ context.Context, id pgident.TimelineID, pending bool) error {
	if err := tx.write(); err != nil {
		return err
	}
	tl, ok := tx.st.timelines[id.String()]
	if !ok {
		return notFound("timeline", id.String())
	}
	tl.DropSlotsPending = pending
	tx.st.timelines[id.String()] = tl
	return nil
}

// DetachTimeline implements core.Tx.
func (tx *Tx) DetachTimeline(_ context.Context, id pgident.TimelineID) error {
	if err := tx.write(); err != nil {
		return err
	}
	t, ok := tx.st.timelines[id.String()]
	if !ok {
		return fmt.Errorf("%w: timeline %s", core.ErrNotFound, id)
	}
	t.AncestorTimelineID, t.AncestorLsn = pgident.TimelineID{}, 0
	tx.st.timelines[id.String()] = t
	return nil
}

// ListProjectsToPurge implements core.Tx.
func (tx *Tx) ListProjectsToPurge(_ context.Context, before time.Time, limit int) ([]core.Project, error) {
	out := sortedByID(tx.st.projects,
		func(p core.Project) bool {
			return p.DeletedAt != nil && p.PurgedAt == nil && p.DeletedAt.Before(before)
		},
		func(p core.Project) string { return p.ID })
	slices.SortStableFunc(out, func(a, b core.Project) int { return a.DeletedAt.Compare(*b.DeletedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// PurgeProject implements core.Tx.
func (tx *Tx) PurgeProject(_ context.Context, id string, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	p, ok := tx.st.projects[id]
	switch {
	case !ok:
		return notFound("project", id)
	case p.PurgedAt != nil:
		return nil
	case p.DeletedAt == nil:
		return fmt.Errorf("controltest: purge project %s: %w: it is not deleted", id, core.ErrFailedPrecondition)
	}
	for tid, t := range tx.st.timelines {
		if t.ProjectID == id && t.DeletedAt == nil {
			t.DeletedAt = &at
			tx.st.timelines[tid] = t
		}
	}
	for bid, b := range tx.st.branches {
		if b.ProjectID == id {
			tx.st.branchDel[bid] = true
			delete(tx.st.access, bid)
		}
	}
	for eid, e := range tx.st.endpoints {
		if e.ProjectID == id {
			tx.st.endpDel[eid] = true
		}
	}
	delete(tx.st.ipRules, id)
	for sid, sn := range tx.st.snapshots {
		if sn.ProjectID == id && sn.DeletedAt == nil {
			sn.DeletedAt, sn.UpdatedAt = &at, at
			tx.st.snapshots[sid] = sn
		}
	}
	for bid, ss := range tx.st.schedules {
		if len(ss) > 0 && ss[0].ProjectID == id {
			delete(tx.st.schedules, bid)
		}
	}
	delete(tx.st.telemetry, id)
	for bid, d := range tx.st.dataAPIs {
		if d.ProjectID == id {
			delete(tx.st.dataAPIs, bid)
		}
	}
	delete(tx.st.shards, p.TenantID)
	for tl, sk := range tx.st.sks {
		if sk.TenantID == p.TenantID {
			delete(tx.st.sks, tl)
		}
	}
	p.PurgedAt, p.UpdatedAt = &at, at
	tx.st.projects[id] = p
	return nil
}

func (tx *Tx) liveBranches(projectID string) []core.Branch {
	return sortedByID(tx.st.branches,
		func(b core.Branch) bool { return b.ProjectID == projectID && !tx.st.branchDel[b.ID] },
		func(b core.Branch) string { return b.ID })
}

// CreateBranch implements core.Tx.
func (tx *Tx) CreateBranch(_ context.Context, b *core.Branch) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.branches[b.ID]; ok {
		return exists("branch %s", b.ID)
	}
	if _, ok := tx.st.timelines[b.CurrentTimelineID.String()]; !ok {
		return notFound("timeline", b.CurrentTimelineID.String())
	}
	for _, o := range tx.liveBranches(b.ProjectID) {
		if o.Name == b.Name {
			return exists("branch name %q", b.Name)
		}
		if o.Default && b.Default {
			return exists("default branch")
		}
	}
	tx.st.branches[b.ID] = *b
	return nil
}

// GetBranch implements core.Tx.
func (tx *Tx) GetBranch(_ context.Context, id string) (core.Branch, error) {
	b, ok := tx.st.branches[id]
	if !ok || tx.st.branchDel[id] {
		return core.Branch{}, notFound("branch", id)
	}
	return b, nil
}

// GetBranchWithDeleted implements core.Tx.
func (tx *Tx) GetBranchWithDeleted(_ context.Context, id string) (core.Branch, bool, error) {
	b, ok := tx.st.branches[id]
	if !ok {
		return core.Branch{}, false, notFound("branch", id)
	}
	return b, tx.st.branchDel[id], nil
}

// ListBranches implements core.Tx.
func (tx *Tx) ListBranches(_ context.Context, projectID string) ([]core.Branch, error) {
	return tx.liveBranches(projectID), nil
}

// CountBranches implements core.Tx.
func (tx *Tx) CountBranches(_ context.Context, projectID string) (core.BranchCounts, error) {
	var c core.BranchCounts
	for _, b := range tx.liveBranches(projectID) {
		c.Total++
		if !b.Archived {
			c.Unarchived++
		}
		if b.IsRoot() {
			c.Roots++
		}
	}
	return c, nil
}

// ListExpiredBranches implements core.Tx.
func (tx *Tx) ListExpiredBranches(ctx context.Context, now time.Time, limit int) ([]core.Branch, error) {
	var out []core.Branch
	for id, b := range tx.st.branches {
		p, ok := tx.st.projects[b.ProjectID]
		if tx.st.branchDel[id] || !ok || p.DeletedAt != nil || b.Default || b.Protected ||
			b.ExpiresAt == nil || b.ExpiresAt.After(now) {
			continue
		}
		if has, _ := tx.HasChildBranches(ctx, id); has {
			continue
		}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b core.Branch) int {
		if c := a.ExpiresAt.Compare(*b.ExpiresAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// HasChildBranches implements core.Tx.
func (tx *Tx) HasChildBranches(_ context.Context, id string) (bool, error) {
	for bid, b := range tx.st.branches {
		if b.ParentID == id && !tx.st.branchDel[bid] {
			return true, nil
		}
	}
	return false, nil
}

// UpdateBranch implements core.Tx.
func (tx *Tx) UpdateBranch(_ context.Context, b *core.Branch) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.branches[b.ID]
	if !ok || tx.st.branchDel[b.ID] {
		return notFound("branch", b.ID)
	}
	for _, o := range tx.liveBranches(cur.ProjectID) {
		if o.ID != b.ID && o.Name == b.Name {
			return exists("branch name %q", b.Name)
		}
	}
	cur.Name, cur.Protected, cur.ExpiresAt, cur.TTL, cur.UpdatedAt = b.Name, b.Protected, b.ExpiresAt, b.TTL, b.UpdatedAt
	tx.st.branches[b.ID] = cur
	return nil
}

// SwapBranchTimeline implements core.Tx.
func (tx *Tx) SwapBranchTimeline(_ context.Context, b *core.Branch, oldTimeline pgident.TimelineID) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.branches[b.ID]
	if !ok || tx.st.branchDel[b.ID] || cur.CurrentTimelineID != oldTimeline {
		return notFound("branch on timeline", b.ID+" "+oldTimeline.String())
	}
	if _, ok := tx.st.timelines[b.CurrentTimelineID.String()]; !ok {
		return notFound("timeline", b.CurrentTimelineID.String())
	}
	cur.CurrentTimelineID, cur.ParentID, cur.ExpiresAt, cur.UpdatedAt = b.CurrentTimelineID, b.ParentID, b.ExpiresAt, b.UpdatedAt
	cur.SnapshotRestoredAt = b.SnapshotRestoredAt
	cur.Archived = tx.st.timelines[b.CurrentTimelineID.String()].Archived
	tx.st.branches[b.ID] = cur
	return nil
}

// MoveChildBranches implements core.Tx.
func (tx *Tx) MoveChildBranches(_ context.Context, fromID, toID string, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	for id, b := range tx.st.branches {
		if b.ParentID == fromID && !tx.st.branchDel[id] {
			b.ParentID, b.UpdatedAt = toID, at
			tx.st.branches[id] = b
		}
	}
	return nil
}

// CreateBranchRestore implements core.Tx.
func (tx *Tx) CreateBranchRestore(_ context.Context, r *core.BranchRestore) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.operations[r.OperationID]; !ok {
		return notFound("operation", r.OperationID)
	}
	if _, ok := tx.st.restores[r.OperationID]; ok {
		return exists("restore %s", r.OperationID)
	}
	if (r.SourceBranchID == "") == (r.SourceSnapshotID == "") { // the store's CHECK
		return fmt.Errorf("controltest: restore %s: want exactly one of a source branch and a snapshot", r.OperationID)
	}
	for _, tl := range []pgident.TimelineID{r.OldTimelineID, r.NewTimelineID} {
		if _, ok := tx.st.timelines[tl.String()]; !ok {
			return notFound("timeline", tl.String())
		}
	}
	tx.st.restores[r.OperationID] = *r
	return nil
}

// GetBranchRestore implements core.Tx.
func (tx *Tx) GetBranchRestore(_ context.Context, operationID string) (core.BranchRestore, error) {
	r, ok := tx.st.restores[operationID]
	if !ok {
		return core.BranchRestore{}, notFound("restore", operationID)
	}
	return r, nil
}

// orphaned reports whether a timeline is orphaned (core.OrphanedTimeline)
// and returns its owner branches, smallest first.
func (tx *Tx) orphaned(tl core.Timeline) ([]string, bool) {
	p, ok := tx.st.projects[tl.ProjectID]
	if tl.DeletedAt != nil || !ok || p.DeletedAt != nil {
		return nil, false
	}
	var owners []string
	for id, b := range tx.st.branches {
		if b.CurrentTimelineID != tl.ID {
			continue
		}
		if !tx.st.branchDel[id] {
			return nil, false
		}
		owners = append(owners, id)
	}
	for _, c := range tx.st.timelines {
		if c.AncestorTimelineID == tl.ID && c.DeletedAt == nil {
			return nil, false
		}
	}
	for _, r := range tx.st.restores {
		switch tl.ID {
		case r.NewTimelineID:
			if !tx.st.operations[r.OperationID].Status.IsTerminal() {
				return nil, false
			}
			owners = append(owners, r.BranchID)
		case r.OldTimelineID:
			owners = append(owners, r.BranchID)
		}
	}
	for _, sn := range tx.st.snapshots {
		if sn.TimelineID == tl.ID && sn.DeletedAt != nil {
			owners = append(owners, sn.SourceBranchID)
		}
	}
	slices.Sort(owners)
	return slices.Compact(owners), len(owners) > 0
}

func sortTimelines[T any](s []T, tl func(T) core.Timeline) {
	slices.SortFunc(s, func(a, b T) int {
		x, y := tl(a), tl(b)
		return cmp.Or(x.CreatedAt.Compare(y.CreatedAt), cmp.Compare(x.ID.String(), y.ID.String()))
	})
}

// ListBranchOrphanedTimelines implements core.Tx.
func (tx *Tx) ListBranchOrphanedTimelines(_ context.Context, branchID string) ([]core.Timeline, error) {
	var out []core.Timeline
	for _, tl := range tx.st.timelines {
		if owners, ok := tx.orphaned(tl); ok && slices.Contains(owners, branchID) {
			out = append(out, tl)
		}
	}
	sortTimelines(out, func(t core.Timeline) core.Timeline { return t })
	return out, nil
}

// ListOrphanedTimelines implements core.Tx.
func (tx *Tx) ListOrphanedTimelines(_ context.Context, before time.Time, limit int) ([]core.OrphanedTimeline, error) {
	var out []core.OrphanedTimeline
	for _, tl := range tx.st.timelines {
		if owners, ok := tx.orphaned(tl); ok && tl.CreatedAt.Before(before) {
			out = append(out, core.OrphanedTimeline{Timeline: tl, BranchID: owners[0]})
		}
	}
	sortTimelines(out, func(o core.OrphanedTimeline) core.Timeline { return o.Timeline })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// SoftDeleteBranch implements core.Tx.
func (tx *Tx) SoftDeleteBranch(_ context.Context, id string, _ time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.branches[id]; !ok || tx.st.branchDel[id] {
		return notFound("branch", id)
	}
	tx.st.branchDel[id] = true
	return nil
}

// CopyBranchAccess implements core.Tx.
func (tx *Tx) CopyBranchAccess(_ context.Context, parentID, childID string, _ time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	tx.st.access[childID] = tx.st.access[parentID].clone()
	return nil
}

// CreateEndpoint implements core.Tx.
func (tx *Tx) CreateEndpoint(_ context.Context, e *core.Endpoint) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.endpoints[e.ID]; ok {
		return exists("endpoint %s", e.ID)
	}
	if _, ok := tx.st.branches[e.BranchID]; !ok {
		return notFound("branch", e.BranchID)
	}
	if e.Type == core.EndpointReadWrite {
		for id, o := range tx.st.endpoints {
			if o.BranchID == e.BranchID && o.Type == core.EndpointReadWrite && !tx.st.endpDel[id] {
				return exists("read_write endpoint on branch %s", e.BranchID)
			}
		}
	}
	stored := *e
	stored.PgSettings = maps.Clone(e.PgSettings)
	tx.st.endpoints[e.ID] = stored
	return nil
}

// GetEndpoint implements core.Tx.
func (tx *Tx) GetEndpoint(_ context.Context, id string) (core.Endpoint, error) {
	e, ok := tx.st.endpoints[id]
	if !ok || tx.st.endpDel[id] {
		return core.Endpoint{}, notFound("endpoint", id)
	}
	return e, nil
}

// ListEndpoints implements core.Tx.
func (tx *Tx) ListEndpoints(_ context.Context, projectID, branchID string) ([]core.Endpoint, error) {
	return sortedByID(tx.st.endpoints,
		func(e core.Endpoint) bool {
			return e.ProjectID == projectID && (branchID == "" || e.BranchID == branchID) && !tx.st.endpDel[e.ID]
		},
		func(e core.Endpoint) string { return e.ID }), nil
}

// ListEndpointsByState implements core.Tx.
func (tx *Tx) ListEndpointsByState(_ context.Context, states []core.ComputeState, limit int) ([]core.Endpoint, error) {
	out := sortedByID(tx.st.endpoints,
		func(e core.Endpoint) bool { return slices.Contains(states, e.State) && !tx.st.endpDel[e.ID] },
		func(e core.Endpoint) string { return e.ID })
	slices.SortStableFunc(out, func(a, b core.Endpoint) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// UpdateEndpointSettings implements core.Tx.
func (tx *Tx) UpdateEndpointSettings(_ context.Context, e *core.Endpoint) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.endpoints[e.ID]
	if !ok || tx.st.endpDel[e.ID] {
		return notFound("endpoint", e.ID)
	}
	cur.Bounds, cur.SuspendTimeoutSeconds, cur.UpdatedAt = e.Bounds, e.SuspendTimeoutSeconds, e.UpdatedAt
	cur.PgSettings = maps.Clone(e.PgSettings)
	if len(cur.PgSettings) == 0 {
		cur.PgSettings = nil
	}
	tx.st.endpoints[e.ID] = cur
	return nil
}

// SoftDeleteEndpoint implements core.Tx.
func (tx *Tx) SoftDeleteEndpoint(_ context.Context, id string, _ time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.endpoints[id]; !ok || tx.st.endpDel[id] {
		return notFound("endpoint", id)
	}
	tx.st.endpDel[id] = true
	return nil
}

// GetEndpointByComputeID implements core.Tx.
func (tx *Tx) GetEndpointByComputeID(_ context.Context, computeID string) (core.Endpoint, error) {
	for id, e := range tx.st.endpoints {
		if computeID != "" && e.ComputeID == computeID && !tx.st.endpDel[id] {
			return e, nil
		}
	}
	return core.Endpoint{}, notFound("endpoint of compute", computeID)
}

// TransitionEndpoint implements core.Tx.
func (tx *Tx) TransitionEndpoint(_ context.Context, e *core.Endpoint, from uint64) (bool, error) {
	if err := tx.write(); err != nil {
		return false, err
	}
	cur, ok := tx.st.endpoints[e.ID]
	if !ok || cur.Generation != from {
		return false, nil
	}
	if e.ComputeID != "" {
		for id, o := range tx.st.endpoints {
			if id != e.ID && o.ComputeID == e.ComputeID {
				return false, exists("compute %s", e.ComputeID)
			}
		}
	}
	cur.State, cur.ComputeID, cur.ImageVersion, cur.UpdatedAt = e.State, e.ComputeID, e.ImageVersion, e.UpdatedAt
	if !e.LastStartedAt.IsZero() {
		cur.LastStartedAt = e.LastStartedAt
	}
	cur.Generation = from + 1
	tx.st.endpoints[e.ID] = cur
	return true, nil
}

// CountActiveComputes implements core.Tx.
func (tx *Tx) CountActiveComputes(_ context.Context, projectID string) (int, error) {
	n := 0
	for id, e := range tx.st.endpoints {
		if e.ProjectID != projectID || tx.st.endpDel[id] || !e.State.IsRunning() {
			continue
		}
		if b, ok := tx.st.branches[e.BranchID]; ok && !b.Default {
			n++
		}
	}
	return n, nil
}

// ListRoles implements core.Tx.
func (tx *Tx) ListRoles(_ context.Context, branchID string) ([]core.Role, error) {
	out := slices.Clone(tx.st.access[branchID].roles)
	slices.SortFunc(out, func(a, b core.Role) int { return cmp.Compare(a.Name, b.Name) })
	return append([]core.Role{}, out...), nil
}

// GetRole implements core.Tx.
func (tx *Tx) GetRole(_ context.Context, branchID, name string) (core.Role, error) {
	for _, r := range tx.st.access[branchID].roles {
		if r.Name == name {
			return r, nil
		}
	}
	return core.Role{}, notFound("role", name)
}

// ListDatabases implements core.Tx.
func (tx *Tx) ListDatabases(_ context.Context, branchID string) ([]core.Database, error) {
	out := slices.Clone(tx.st.access[branchID].databases)
	slices.SortFunc(out, func(a, b core.Database) int { return cmp.Compare(a.Name, b.Name) })
	return append([]core.Database{}, out...), nil
}

// ListIPAllowRules implements core.Tx.
func (tx *Tx) ListIPAllowRules(_ context.Context, projectID string) ([]core.IPAllowRule, error) {
	out := slices.Clone(tx.st.ipRules[projectID])
	slices.SortFunc(out, func(a, b core.IPAllowRule) int { return cmp.Compare(a.Pattern, b.Pattern) })
	return append([]core.IPAllowRule{}, out...), nil
}

// ReplaceIPAllowRules implements core.Tx.
func (tx *Tx) ReplaceIPAllowRules(_ context.Context, projectID string, rules []core.IPAllowRule, _ time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, r := range rules {
		if seen[r.Pattern] {
			return exists("IP allow rule %s", r.Pattern)
		}
		seen[r.Pattern] = true
	}
	tx.st.ipRules[projectID] = slices.Clone(rules)
	return nil
}

// CountRoles implements core.Tx.
func (tx *Tx) CountRoles(_ context.Context, branchID string) (int, error) {
	return len(tx.st.access[branchID].roles), nil
}

// PutRole implements core.Tx.
func (tx *Tx) PutRole(_ context.Context, branchID, name, verifier string, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	a := tx.st.access[branchID].clone()
	a.deletedRoles = slices.DeleteFunc(a.deletedRoles, func(n string) bool { return n == name })
	i := slices.IndexFunc(a.roles, func(r core.Role) bool { return r.Name == name })
	if i < 0 {
		a.roles = append(a.roles, core.Role{Name: name, SCRAMVerifier: verifier, CreatedAt: at, UpdatedAt: at})
	} else {
		a.roles[i].SCRAMVerifier, a.roles[i].UpdatedAt = verifier, at
	}
	tx.st.access[branchID] = a
	return nil
}

// DeleteRole implements core.Tx.
func (tx *Tx) DeleteRole(_ context.Context, branchID, name string, _ time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	a := tx.st.access[branchID].clone()
	i := slices.IndexFunc(a.roles, func(r core.Role) bool { return r.Name == name })
	if i < 0 {
		return notFound("role", name)
	}
	if slices.ContainsFunc(a.databases, func(d core.Database) bool { return d.Owner == name }) {
		return fmt.Errorf("controltest: role %s owns a database (foreign key)", name)
	}
	a.roles = slices.Delete(a.roles, i, i+1)
	a.deletedRoles = append(a.deletedRoles, name)
	tx.st.access[branchID] = a
	return nil
}

// ListDeletedRoles implements core.Tx.
func (tx *Tx) ListDeletedRoles(_ context.Context, branchID string) ([]string, error) {
	out := append([]string{}, tx.st.access[branchID].deletedRoles...)
	slices.Sort(out)
	return out, nil
}

// GetDatabase implements core.Tx.
func (tx *Tx) GetDatabase(_ context.Context, branchID, name string) (core.Database, error) {
	for _, d := range tx.st.access[branchID].databases {
		if d.Name == name {
			return d, nil
		}
	}
	return core.Database{}, notFound("database", name)
}

// CreateDatabase implements core.Tx.
func (tx *Tx) CreateDatabase(_ context.Context, branchID string, d *core.Database) error {
	if err := tx.write(); err != nil {
		return err
	}
	a := tx.st.access[branchID].clone()
	if slices.ContainsFunc(a.databases, func(x core.Database) bool { return x.Name == d.Name }) {
		return exists("database %s", d.Name)
	}
	if !slices.ContainsFunc(a.roles, func(r core.Role) bool { return r.Name == d.Owner }) &&
		!slices.Contains(a.deletedRoles, d.Owner) {
		return fmt.Errorf("controltest: owner %s of database %s is not a role (foreign key)", d.Owner, d.Name)
	}
	a.deletedDatabases = slices.DeleteFunc(a.deletedDatabases, func(n string) bool { return n == d.Name })
	a.databases = append(a.databases, *d)
	tx.st.access[branchID] = a
	return nil
}

// DeleteDatabase implements core.Tx.
func (tx *Tx) DeleteDatabase(_ context.Context, branchID, name string, _ time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	a := tx.st.access[branchID].clone()
	i := slices.IndexFunc(a.databases, func(d core.Database) bool { return d.Name == name })
	if i < 0 {
		return notFound("database", name)
	}
	a.databases = slices.Delete(a.databases, i, i+1)
	a.deletedDatabases = append(a.deletedDatabases, name)
	tx.st.access[branchID] = a
	return nil
}

// ListDeletedDatabases implements core.Tx.
func (tx *Tx) ListDeletedDatabases(_ context.Context, branchID string) ([]string, error) {
	out := append([]string{}, tx.st.access[branchID].deletedDatabases...)
	slices.Sort(out)
	return out, nil
}

// CreateOperation implements core.Tx.
func (tx *Tx) CreateOperation(_ context.Context, op *core.Operation) error {
	if err := tx.write(); err != nil {
		return err
	}
	if op.Status != core.OperationScheduling {
		return fmt.Errorf("controltest: new operation in status %s", op.Status)
	}
	if _, ok := tx.st.operations[op.ID]; ok {
		return exists("operation %s", op.ID)
	}
	if _, ok := tx.st.projects[op.ProjectID]; !ok {
		return notFound("project", op.ProjectID)
	}
	tx.st.operations[op.ID] = *op
	return nil
}

// GetOperation implements core.Tx.
func (tx *Tx) GetOperation(_ context.Context, projectID, id string) (core.Operation, error) {
	op, ok := tx.st.operations[id]
	if !ok || op.ProjectID != projectID {
		return core.Operation{}, notFound("operation", id)
	}
	return op, nil
}

// ListOperations implements core.Tx.
func (tx *Tx) ListOperations(_ context.Context, projectID, beforeID string, limit int) ([]core.Operation, error) {
	out := sortedByID(tx.st.operations,
		func(op core.Operation) bool { return op.ProjectID == projectID && (beforeID == "" || op.ID < beforeID) },
		func(op core.Operation) string { return op.ID })
	slices.Reverse(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListUnfinishedOperations implements core.Tx.
func (tx *Tx) ListUnfinishedOperations(_ context.Context, projectID string) ([]core.Operation, error) {
	return sortedByID(tx.st.operations,
		func(op core.Operation) bool { return op.ProjectID == projectID && !op.Status.IsTerminal() },
		func(op core.Operation) string { return op.ID }), nil
}

// ListStaleOperations implements core.Tx.
func (tx *Tx) ListStaleOperations(_ context.Context, before time.Time, limit int) ([]core.Operation, error) {
	out := sortedByID(tx.st.operations,
		func(op core.Operation) bool { return !op.Status.IsTerminal() && op.UpdatedAt.Before(before) },
		func(op core.Operation) string { return op.ID })
	slices.SortStableFunc(out, func(a, b core.Operation) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// UpdateOperationStatus implements core.Tx.
func (tx *Tx) UpdateOperationStatus(_ context.Context, op *core.Operation, from core.OperationStatus) (bool, error) {
	if err := tx.write(); err != nil {
		return false, err
	}
	if from != op.Status && !from.CanTransition(op.Status) {
		return false, fmt.Errorf("controltest: operation %s: cannot go from %s to %s", op.ID, from, op.Status)
	}
	cur, ok := tx.st.operations[op.ID]
	if !ok || cur.Status != from {
		return false, nil
	}
	cur.Status, cur.Error, cur.UpdatedAt = op.Status, op.Error, op.UpdatedAt
	tx.st.operations[op.ID] = cur
	return true, nil
}

// HasEarlierUnfinishedOperation implements core.Tx.
func (tx *Tx) HasEarlierUnfinishedOperation(_ context.Context, op *core.Operation) (bool, error) {
	for _, o := range tx.st.operations {
		if o.ProjectID == op.ProjectID && o.ID < op.ID && !o.Status.IsTerminal() &&
			(o.BranchID == "" || op.BranchID == "" || o.BranchID == op.BranchID) {
			return true, nil
		}
	}
	return false, nil
}

// GetIdempotencyRecord implements core.Tx.
func (tx *Tx) GetIdempotencyRecord(_ context.Context, principal, key string, now time.Time) (core.IdempotencyRecord, error) {
	r, ok := tx.st.idem[idemKey{principal, key}]
	if !ok || !r.ExpiresAt.After(now) {
		return core.IdempotencyRecord{}, notFound("idempotency key", key)
	}
	r.RequestHash, r.Response = bytes.Clone(r.RequestHash), bytes.Clone(r.Response)
	return r, nil
}

// PutIdempotencyRecord implements core.Tx.
func (tx *Tx) PutIdempotencyRecord(_ context.Context, r *core.IdempotencyRecord) (bool, error) {
	if err := tx.write(); err != nil {
		return false, err
	}
	k := idemKey{r.Principal, r.Key}
	if cur, ok := tx.st.idem[k]; ok && cur.ExpiresAt.After(r.CreatedAt) {
		return false, nil
	}
	c := *r
	c.RequestHash, c.Response = bytes.Clone(r.RequestHash), bytes.Clone(r.Response)
	tx.st.idem[k] = c
	return true, nil
}

// RoleSecret returns a control.RoleSecretFunc for tests: passwords pw-1,
// pw-2, … with a verifier that names the same number.
func RoleSecret() func() (password, verifier string, err error) {
	var n atomic.Int64
	return func() (string, string, error) {
		i := n.Add(1)
		return fmt.Sprintf("pw-%d", i), fmt.Sprintf("SCRAM-SHA-256$4096:c2FsdA==$%d:x", i), nil
	}
}
