package controltest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// Storage is an in-memory core.Storage with the idempotency rules of the
// storage_controller adapter (libs/neon/storcon): creates and deletes may
// be repeated, a timeline with the same ID and other parameters is
// rejected. A branch from the head is taken at Head.
type Storage struct {
	mu        sync.Mutex
	tenants   map[pgident.TenantID]core.TenantConfig
	timelines map[pgident.TenantID]map[pgident.TimelineID]core.TimelineSpec
	branchLsn map[pgident.TimelineID]pgident.Lsn
	leases    map[pgident.TimelineID]pgident.Lsn
	archived  map[pgident.TimelineID]bool
	// Head is the LSN a branch from the head starts at.
	Head pgident.Lsn
	// Err, if set, is called before each call with the method name; a
	// non-nil result fails the call.
	Err func(method string) error
	// LsnAt, if set, answers LsnByTimestamp; by default every time is
	// present at Head.
	LsnAt func(timeline pgident.TimelineID, ts time.Time) core.LsnAtTime
	// Safekeepers, if set, answers the safekeepers a created timeline is
	// placed on, on every successful CreateTimeline (a repeat too), as
	// storage_controller with --timelines-onto-safekeepers does; nil
	// leaves core.StorageTimeline.Safekeepers nil.
	// MinReadable, if set, is the oldest LSN ReadableLsns reports; by
	// default it is the timeline's branch point, or 0/1 for a root.
	MinReadable pgident.Lsn
	Safekeepers func(tenant pgident.TenantID, timeline pgident.TimelineID) *core.TimelineSafekeepers
	// LogicalSize, if set, answers TimelineLogicalSize; by default every
	// timeline is DefaultLogicalSize bytes.
	LogicalSize func(timeline pgident.TimelineID) int64
	calls       []string
}

// DefaultLogicalSize is the logical size TimelineLogicalSize reports
// unless Storage.LogicalSize says otherwise.
const DefaultLogicalSize int64 = 8 << 20

// NewStorage returns an empty Storage with Head at 0/1000000.
func NewStorage() *Storage {
	return &Storage{
		tenants:   map[pgident.TenantID]core.TenantConfig{},
		timelines: map[pgident.TenantID]map[pgident.TimelineID]core.TimelineSpec{},
		branchLsn: map[pgident.TimelineID]pgident.Lsn{},
		Head:      0x1000000,
	}
}

var (
	_ core.Storage       = (*Storage)(nil)
	_ core.HistoryReader = (*Storage)(nil)
)

// LsnByTimestamp implements core.HistoryReader.
func (s *Storage) LsnByTimestamp(_ context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, ts time.Time) (core.LsnAtTime, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("LsnByTimestamp"); err != nil {
		return core.LsnAtTime{}, err
	}
	if _, ok := s.timelines[tenant][timeline]; !ok {
		return core.LsnAtTime{}, fmt.Errorf("%w: timeline %s", core.ErrNotFound, timeline)
	}
	if s.LsnAt != nil {
		return s.LsnAt(timeline, ts), nil
	}
	return core.LsnAtTime{Lsn: s.Head, Kind: core.LsnPresent}, nil
}

// ReadableLsns implements core.HistoryReader: from MinReadable (or the
// branch point) to Head.
func (s *Storage) ReadableLsns(_ context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (pgident.Lsn, pgident.Lsn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("ReadableLsns"); err != nil {
		return 0, 0, err
	}
	if _, ok := s.timelines[tenant][timeline]; !ok {
		return 0, 0, fmt.Errorf("%w: timeline %s", core.ErrNotFound, timeline)
	}
	low := max(s.MinReadable, s.branchLsn[timeline], 1)
	return low, s.Head, nil
}

func (s *Storage) begin(method string) error {
	s.calls = append(s.calls, method)
	if s.Err != nil {
		return s.Err(method)
	}
	return nil
}

// Calls returns the methods called so far, in order.
func (s *Storage) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// Tenant returns a tenant's config and whether it exists.
func (s *Storage) Tenant(id pgident.TenantID) (core.TenantConfig, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.tenants[id]
	return c, ok
}

// Timeline returns a timeline and whether it exists.
func (s *Storage) Timeline(tenant pgident.TenantID, id pgident.TimelineID) (core.TimelineSpec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.timelines[tenant][id]
	return t, ok
}

// CreateTenant implements core.Storage.
func (s *Storage) CreateTenant(_ context.Context, tenant pgident.TenantID, cfg core.TenantConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("CreateTenant"); err != nil {
		return err
	}
	if _, ok := s.tenants[tenant]; !ok {
		s.tenants[tenant] = cfg
		s.timelines[tenant] = map[pgident.TimelineID]core.TimelineSpec{}
	}
	return nil
}

// SetTenantConfig implements core.Storage.
func (s *Storage) SetTenantConfig(_ context.Context, tenant pgident.TenantID, cfg core.TenantConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("SetTenantConfig"); err != nil {
		return err
	}
	if _, ok := s.tenants[tenant]; !ok {
		return notFound("tenant", tenant.String())
	}
	s.tenants[tenant] = cfg
	return nil
}

// DeleteTenant implements core.Storage.
func (s *Storage) DeleteTenant(_ context.Context, tenant pgident.TenantID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("DeleteTenant"); err != nil {
		return err
	}
	delete(s.tenants, tenant)
	delete(s.timelines, tenant)
	return nil
}

// CreateTimeline implements core.Storage.
func (s *Storage) CreateTimeline(_ context.Context, tenant pgident.TenantID, t core.TimelineSpec) (core.StorageTimeline, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("CreateTimeline"); err != nil {
		return core.StorageTimeline{}, err
	}
	tls, ok := s.timelines[tenant]
	if !ok {
		return core.StorageTimeline{}, notFound("tenant", tenant.String())
	}
	if got, ok := tls[t.ID]; ok {
		same := got.AncestorTimelineID == t.AncestorTimelineID &&
			(!t.AncestorLsn.IsValid() || s.branchLsn[t.ID] == t.AncestorLsn) &&
			(!t.AncestorTimelineID.IsZero() || got.PgVersion == t.PgVersion)
		if !same {
			return core.StorageTimeline{}, fmt.Errorf("%w: timeline %s exists", core.ErrStorageRejected, t.ID)
		}
		return s.created(tenant, t.ID, s.branchLsn[t.ID]), nil
	}
	var lsn pgident.Lsn
	if !t.AncestorTimelineID.IsZero() {
		if _, ok := tls[t.AncestorTimelineID]; !ok {
			return core.StorageTimeline{}, notFound("timeline", t.AncestorTimelineID.String())
		}
		if s.archived[t.AncestorTimelineID] {
			return core.StorageTimeline{}, fmt.Errorf("%w: ancestor %s is archived", core.ErrStorageRejected, t.AncestorTimelineID)
		}
		lsn = t.AncestorLsn
		if !lsn.IsValid() {
			lsn = s.Head
		}
		if lsn > s.Head {
			return core.StorageTimeline{}, fmt.Errorf("%w: LSN %s is in the future", core.ErrStorageRejected, lsn)
		}
	}
	tls[t.ID], s.branchLsn[t.ID] = t, lsn
	return s.created(tenant, t.ID, lsn), nil
}

func (s *Storage) created(tenant pgident.TenantID, id pgident.TimelineID, lsn pgident.Lsn) core.StorageTimeline {
	st := core.StorageTimeline{ID: id, AncestorLsn: lsn, LastRecordLsn: s.Head}
	if s.Safekeepers != nil {
		st.Safekeepers = s.Safekeepers(tenant, id)
	}
	return st
}

// DeleteTimeline implements core.Storage.
func (s *Storage) DeleteTimeline(_ context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("DeleteTimeline"); err != nil {
		return err
	}
	delete(s.timelines[tenant], timeline)
	return nil
}

// LeaseLsn implements core.Storage: it checks the timeline exists and
// records the lease.
func (s *Storage) LeaseLsn(_ context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, lsn pgident.Lsn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("LeaseLsn"); err != nil {
		return err
	}
	if _, ok := s.timelines[tenant][timeline]; !ok {
		return fmt.Errorf("%w: timeline %s", core.ErrNotFound, timeline)
	}
	if s.leases == nil {
		s.leases = map[pgident.TimelineID]pgident.Lsn{}
	}
	s.leases[timeline] = lsn
	return nil
}

// DetachAncestor implements core.Storage: it clears the timeline's
// ancestor; a repeat succeeds.
func (s *Storage) DetachAncestor(_ context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("DetachAncestor"); err != nil {
		return err
	}
	t, ok := s.timelines[tenant][timeline]
	if !ok {
		return fmt.Errorf("%w: timeline %s", core.ErrNotFound, timeline)
	}
	t.AncestorTimelineID, t.AncestorLsn = pgident.TimelineID{}, 0
	s.timelines[tenant][timeline] = t
	return nil
}

// TimelineLogicalSize implements core.Storage. An archived timeline
// answers ErrNotFound, as one the pageserver has offloaded does.
func (s *Storage) TimelineLogicalSize(_ context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("TimelineLogicalSize"); err != nil {
		return 0, err
	}
	if _, ok := s.timelines[tenant][timeline]; !ok || s.archived[timeline] {
		return 0, notFound("timeline", timeline.String())
	}
	if s.LogicalSize != nil {
		return s.LogicalSize(timeline), nil
	}
	return DefaultLogicalSize, nil
}

// SetTimelineArchived implements core.TimelineArchiver with the
// pageserver's rules: a timeline with an unarchived child cannot be
// archived, nor one with an archived ancestor unarchived.
func (s *Storage) SetTimelineArchived(_ context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, archived bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.begin("SetTimelineArchived"); err != nil {
		return err
	}
	t, ok := s.timelines[tenant][timeline]
	if !ok {
		return notFound("timeline", timeline.String())
	}
	if archived {
		for id, c := range s.timelines[tenant] {
			if c.AncestorTimelineID == timeline && !s.archived[id] {
				return fmt.Errorf("%w: timeline %s has unarchived child %s", core.ErrStorageRejected, timeline, id)
			}
		}
	} else if !t.AncestorTimelineID.IsZero() && s.archived[t.AncestorTimelineID] {
		return fmt.Errorf("%w: ancestor of %s is archived", core.ErrStorageRejected, timeline)
	}
	if s.archived == nil {
		s.archived = map[pgident.TimelineID]bool{}
	}
	s.archived[timeline] = archived
	return nil
}

// Archived reports whether a timeline is archived.
func (s *Storage) Archived(timeline pgident.TimelineID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.archived[timeline]
}

// Lease returns the LSN last leased on a timeline and whether there is one.
func (s *Storage) Lease(timeline pgident.TimelineID) (pgident.Lsn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lsn, ok := s.leases[timeline]
	return lsn, ok
}
