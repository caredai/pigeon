package storcon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// Storage implements core.Storage over a storage_controller. Each method is
// safe to repeat, which is what Operation retries need:
//
//   - Tenant create is idempotent in the storage controller: a repeated
//     insert of the same tenant is treated as a retry
//     (storage_controller/src/service.rs do_tenant_create).
//   - Tenant delete is synchronous, and an unknown tenant answers 404
//     (http.rs handle_tenant_delete, service.rs tenant_delete), so 404
//     means "already gone".
//   - Timeline delete answers 404 once the timeline is gone and 409 while
//     the pageserver is still deleting it (http.rs deletion_wrapper).
//   - Timeline create returns the existing timeline when the request
//     matches its idempotency key, and 409 otherwise
//     (pageserver/src/tenant.rs CreateTimelineIdempotency). The Branch key
//     holds the resolved start LSN, so a retried branch-from-head create
//     conflicts once the ancestor has moved on; CreateTimeline then reads
//     the timeline and compares what the caller asked for.
//
// Verified against neon 9df141174 on 2026-12-07; the child-timeline refusal and
// get_lsn_by_timestamp against neon fa504217c on 2026-12-08.
type Storage struct {
	Client *Client
}

var _ core.Storage = (*Storage)(nil)

// NewStorage returns a core.Storage over c.
func NewStorage(c *Client) *Storage { return &Storage{Client: c} }

// mapErr wraps permanent statuses in core errors: 404 in core.ErrNotFound;
// 400 (malformed) and 406 (branch point outside the history window, or an
// archived ancestor: pageserver/src/http/routes.rs timeline_create_handler)
// in core.ErrStorageRejected. Everything else is left retryable.
func mapErr(err error) error {
	var e *Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Status {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %w", core.ErrNotFound, err)
	case http.StatusBadRequest, http.StatusNotAcceptable:
		return fmt.Errorf("%w: %w", core.ErrStorageRejected, err)
	}
	return err
}

func tenantConfig(cfg core.TenantConfig) TenantConfig {
	d := cfg.HistoryRetention
	return TenantConfig{PitrInterval: &d}
}

// CreateTenant implements core.Storage.
func (s *Storage) CreateTenant(ctx context.Context, tenant pgident.TenantID, cfg core.TenantConfig) error {
	_, err := s.Client.CreateTenant(ctx, tenant, tenantConfig(cfg))
	return mapErr(err)
}

// SetTenantConfig implements core.Storage.
func (s *Storage) SetTenantConfig(ctx context.Context, tenant pgident.TenantID, cfg core.TenantConfig) error {
	return mapErr(s.Client.PatchTenantConfig(ctx, tenant, tenantConfig(cfg)))
}

// DeleteTenant implements core.Storage.
func (s *Storage) DeleteTenant(ctx context.Context, tenant pgident.TenantID) error {
	if err := s.Client.DeleteTenant(ctx, tenant); err != nil && !IsNotFound(err) {
		return mapErr(err)
	}
	return nil
}

// CreateTimeline implements core.Storage. It also reports the safekeepers
// storage_controller placed the timeline on.
//
// storage_controller creates the timeline on the pageservers first and
// then, only when it runs with --timelines-onto-safekeepers, on
// safekeepers (storage_controller/src/service.rs tenant_timeline_create).
// Its answer, models::TimelineCreateResponseStorcon
// (libs/pageserver_api/src/models.rs), then carries
// safekeepers: {tenant_id, timeline_id, generation, safekeepers: [{id,
// hostname}]}; without the flag it is null and Safekeepers stays nil.
// Pigeon does not take the list from that answer: on a repeated create,
// tenant_timeline_create_safekeepers
// (src/service/safekeeper_service.rs) keeps the membership it stored the
// first time (and its generation, which a migration may have raised) but
// returns a freshly picked list, which can differ. So when the answer
// names safekeepers, CreateTimeline reads the stored membership with
// LocateTimeline, takes sk_set together with new_sk_set during a migration
// (the joint configuration, as notify-safekeepers sends it), and looks up
// each member's libpq address.
//
// A branch-from-head retry that conflicts because the ancestor moved on
// is repeated with the branch point the timeline resolved to, which
// matches the pageserver's idempotency key
// (pageserver/src/tenant.rs branch_timeline_impl): storage_controller
// stops at a pageserver conflict before its safekeeper step, so only a
// successful create guarantees that step ran.
//
// Verified against neon b4ca0cb8a on 2026-12-08.
func (s *Storage) CreateTimeline(ctx context.Context, tenant pgident.TenantID, t core.TimelineSpec) (core.StorageTimeline, error) {
	req := CreateTimelineRequest{
		NewTimelineID: t.ID, AncestorTimelineID: t.AncestorTimelineID, AncestorStartLsn: t.AncestorLsn, PgVersion: t.PgVersion,
	}
	created, err := s.Client.CreateTimeline(ctx, tenant, req)
	if IsConflict(err) {
		existing, gerr := s.Client.GetTimeline(ctx, tenant, t.ID)
		if gerr != nil {
			// The timeline may be mid-deletion; ask again later.
			return core.StorageTimeline{}, fmt.Errorf("%w (reading the existing timeline: %w)", err, gerr)
		}
		if why := mismatch(t, existing); why != "" {
			return core.StorageTimeline{}, fmt.Errorf("%w: timeline %s exists with %s: %w", core.ErrStorageRejected, t.ID, why, err)
		}
		if req.AncestorTimelineID.IsZero() || req.AncestorStartLsn.IsValid() || existing.AncestorLsn == nil {
			// A matching create should not conflict; ask again later.
			return core.StorageTimeline{}, fmt.Errorf("storcon: timeline %s matches the request but its create conflicts: %w", t.ID, err)
		}
		req.AncestorStartLsn = *existing.AncestorLsn
		created, err = s.Client.CreateTimeline(ctx, tenant, req)
	}
	if err != nil {
		return core.StorageTimeline{}, mapErr(err)
	}
	st := core.StorageTimeline{ID: created.TimelineID, LastRecordLsn: created.LastRecordLsn}
	if created.AncestorLsn != nil {
		st.AncestorLsn = *created.AncestorLsn
	}
	if created.Safekeepers != nil && len(created.Safekeepers.Safekeepers) > 0 {
		ts, err := s.timelineSafekeepers(ctx, tenant, t.ID)
		if err != nil {
			return core.StorageTimeline{}, fmt.Errorf("storcon: timeline %s: %w", t.ID, err)
		}
		st.Safekeepers = ts
	}
	return st, nil
}

// timelineSafekeepers reads the safekeeper membership storage_controller
// stored for a timeline and resolves each member's libpq address. Every
// failure is retryable: storage_controller has just reported the
// timeline on safekeepers.
func (s *Storage) timelineSafekeepers(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (*core.TimelineSafekeepers, error) {
	loc, err := s.Client.LocateTimeline(ctx, tenant, timeline)
	if err != nil {
		return nil, fmt.Errorf("locate safekeepers: %w", err)
	}
	ts := &core.TimelineSafekeepers{TenantID: tenant, TimelineID: timeline, Generation: loc.Generation}
	seen := map[uint64]bool{}
	for _, id := range append(slices.Clone(loc.SkSet), loc.NewSkSet...) {
		if seen[id] {
			continue
		}
		seen[id] = true
		sk, err := s.Client.GetSafekeeper(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("look up safekeeper %d: %w", id, err)
		}
		addr, err := SafekeeperAddr(sk)
		if err != nil {
			return nil, err
		}
		ts.Safekeepers = append(ts.Safekeepers, core.TimelineSafekeeper{NodeID: id, Addr: addr})
	}
	if err := ts.Validate(); err != nil {
		return nil, fmt.Errorf("located safekeepers: %s", err.Error()) // not core.ErrInvalidArgument: stays retryable
	}
	return ts, nil
}

// mismatch says how an existing timeline differs from the requested one, or
// returns "" if it is the one asked for. A zero AncestorLsn asked for the
// ancestor's head, which any branch point satisfies.
func mismatch(want core.TimelineSpec, got *TimelineInfo) string {
	var anc pgident.TimelineID
	if got.AncestorTimelineID != nil {
		anc = *got.AncestorTimelineID
	}
	if anc != want.AncestorTimelineID {
		return fmt.Sprintf("ancestor %s", anc)
	}
	if want.AncestorTimelineID.IsZero() {
		if got.PgVersion != want.PgVersion {
			return fmt.Sprintf("pg_version %d", got.PgVersion)
		}
		return ""
	}
	if want.AncestorLsn.IsValid() && (got.AncestorLsn == nil || *got.AncestorLsn != want.AncestorLsn) {
		return "a different ancestor LSN"
	}
	return ""
}

// DeleteTimeline implements core.Storage. The pageserver refuses to delete
// a timeline that still has child timelines with 412
// (pageserver/src/http/routes.rs From<DeleteTimelineError>, HasChildren),
// before it changes anything (tenant/timeline/delete.rs). storcon's
// tenant_timeline_delete (storage_controller/src/service.rs) passes only
// 409, 503 and a migrating tenant's 412 through and turns that 412 into a
// 500 carrying the pageserver's message. Either way the error stays
// retryable: Pigeon deletes a timeline only when metadata says it has no
// live children, so the refusal means a child's deletion is still under
// way in storage.
func (s *Storage) DeleteTimeline(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error {
	err := s.Client.DeleteTimeline(ctx, tenant, timeline)
	switch {
	case err == nil || IsNotFound(err):
		return nil
	case hasChildTimelines(err):
		return fmt.Errorf("storcon: timeline %s still has child timelines in storage: %w", timeline, err)
	}
	return mapErr(err)
}

// hasChildTimelines reports whether err is the pageserver's refusal to
// delete a timeline with children, directly or wrapped by storcon.
func hasChildTimelines(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusPreconditionFailed || e.Status == http.StatusInternalServerError) &&
		strings.Contains(e.Msg, "has child timelines")
}

// LeaseLsn implements core.Storage. storcon fans the lease out to every
// shard (service.rs tenant_timeline_lsn_lease) and passes a pageserver
// refusal through as 409, or 500 when it cannot classify it
// (passthrough_api_error); the refusal below the GC cutoff wraps
// core.ErrStorageRejected whatever the status, 404 core.ErrNotFound, and
// everything else stays retryable.
func (s *Storage) LeaseLsn(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, lsn pgident.Lsn) error {
	err := s.Client.LeaseLsn(ctx, tenant, timeline, lsn)
	var e *Error
	if errors.As(err, &e) && strings.Contains(e.Msg, "lsn lease for an lsn below") {
		return fmt.Errorf("%w: LSN %s of timeline %s is below the GC cutoff: %w", core.ErrStorageRejected, lsn, timeline, err)
	}
	if IsNotFound(err) {
		return mapErr(err)
	}
	return err
}

// DetachAncestor implements core.Storage. The pageserver answers a repeat
// on a detached timeline with success, 409 for a timeline that never had
// an ancestor, and 400 when the ancestor's history cannot be flattened
// (pageserver/src/tenant/timeline/detach_ancestor.rs prepare); storcon
// passes both through (service.rs tenant_timeline_detach_ancestor), and
// both wrap core.ErrStorageRejected. 500 and everything else stay
// retryable: the pageserver resumes an interrupted detach on the next
// call.
func (s *Storage) DetachAncestor(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error {
	err := s.Client.DetachAncestor(ctx, tenant, timeline)
	if statusIs(err, http.StatusConflict) {
		return fmt.Errorf("%w: timeline %s has no ancestor: %w", core.ErrStorageRejected, timeline, err)
	}
	return mapErr(err)
}

// TimelineLogicalSize implements core.Storage with the pageserver's
// timeline detail and include-non-incremental-logical-size=true (GET
// /v1/tenant/:t/timeline/:tl through storcon). The tenant is unsharded, so
// shard zero holds every relation. 404 wraps core.ErrNotFound; everything
// else is left retryable.
func (s *Storage) TimelineLogicalSize(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (int64, error) {
	n, err := s.Client.GetTimelineLogicalSize(ctx, tenant, timeline)
	if err != nil {
		return 0, mapErr(err)
	}
	if n > math.MaxInt64 {
		return 0, fmt.Errorf("storcon: timeline %s: logical size %d out of range", timeline, n)
	}
	return int64(n), nil
}

// SetTimelineArchived implements core.TimelineArchiver with PUT
// .../archival_config. The pageserver answers 412 when a timeline to
// archive has an unarchived child or one to unarchive an archived ancestor
// (TimelineArchivalError, pageserver/src/http/routes.rs).
func (s *Storage) SetTimelineArchived(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, archived bool) error {
	err := s.Client.SetArchived(ctx, tenant, timeline, archived)
	if statusIs(err, http.StatusPreconditionFailed) {
		return fmt.Errorf("%w: archival_config of timeline %s: %w", core.ErrStorageRejected, timeline, err)
	}
	return mapErr(err)
}

var _ core.HistoryReader = (*Storage)(nil)

// ReadableLsns implements core.HistoryReader with the pageserver's
// timeline info (GET /v1/tenant/:t/timeline/:tl through storcon):
// min_readable_lsn is the later of the GC cutoff and the oldest lease,
// last_record_lsn the end of the WAL the pageserver has ingested. Errors
// map as for LsnByTimestamp.
func (s *Storage) ReadableLsns(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (pgident.Lsn, pgident.Lsn, error) {
	info, err := s.Client.GetTimeline(ctx, tenant, timeline)
	if err != nil {
		var e *Error
		switch {
		case IsNotFound(err), errors.As(err, &e) && e.Status == http.StatusBadRequest:
			return 0, 0, mapErr(err)
		}
		return 0, 0, fmt.Errorf("%w: %w", core.ErrStorageUnavailable, err)
	}
	return info.MinReadableLsn, info.LastRecordLsn, nil
}

// LsnByTimestamp implements core.HistoryReader through storcon's tenant
// passthrough (GET /v1/tenant/:tenant_id/*, storage_controller/src/http.rs
// handle_tenant_timeline_passthrough), which routes to the pageserver of
// shard zero, the only shard that can answer
// (pageserver/src/http/routes.rs get_lsn_by_timestamp_handler). It asks
// for a lease, which holds the LSN against GC for lsn_lease_length_for_ts
// (default 1 minute, LsnLease::DEFAULT_LENGTH_FOR_TS). 404 wraps
// core.ErrNotFound, 400 core.ErrStorageRejected, and every other failure
// core.ErrStorageUnavailable.
func (s *Storage) LsnByTimestamp(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, ts time.Time) (core.LsnAtTime, error) {
	r, err := s.Client.GetLsnByTimestamp(ctx, tenant, timeline, ts, true)
	if err != nil {
		var e *Error
		switch {
		case IsNotFound(err), errors.As(err, &e) && e.Status == http.StatusBadRequest:
			return core.LsnAtTime{}, mapErr(err)
		}
		return core.LsnAtTime{}, fmt.Errorf("%w: %w", core.ErrStorageUnavailable, err)
	}
	switch k := core.LsnKind(r.Kind); k {
	case core.LsnPresent, core.LsnFuture, core.LsnPast, core.LsnNoData:
		return core.LsnAtTime{Lsn: r.Lsn, Kind: k}, nil
	}
	return core.LsnAtTime{}, fmt.Errorf("%w: get_lsn_by_timestamp: unknown kind %q", core.ErrStorageUnavailable, r.Kind)
}
