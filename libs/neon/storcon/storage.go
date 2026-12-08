package storcon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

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
// Verified against neon 9df141174 on 2026-12-07.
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

// CreateTimeline implements core.Storage.
func (s *Storage) CreateTimeline(ctx context.Context, tenant pgident.TenantID, t core.TimelineSpec) (core.StorageTimeline, error) {
	info, err := s.Client.CreateTimeline(ctx, tenant, CreateTimelineRequest{
		NewTimelineID: t.ID, AncestorTimelineID: t.AncestorTimelineID, AncestorStartLsn: t.AncestorLsn, PgVersion: t.PgVersion,
	})
	if IsConflict(err) {
		existing, gerr := s.Client.GetTimeline(ctx, tenant, t.ID)
		if gerr != nil {
			// The timeline may be mid-deletion; ask again later.
			return core.StorageTimeline{}, fmt.Errorf("%w (reading the existing timeline: %w)", err, gerr)
		}
		if why := mismatch(t, existing); why != "" {
			return core.StorageTimeline{}, fmt.Errorf("%w: timeline %s exists with %s: %w", core.ErrStorageRejected, t.ID, why, err)
		}
		info, err = existing, nil
	}
	if err != nil {
		return core.StorageTimeline{}, mapErr(err)
	}
	st := core.StorageTimeline{ID: info.TimelineID, LastRecordLsn: info.LastRecordLsn}
	if info.AncestorLsn != nil {
		st.AncestorLsn = *info.AncestorLsn
	}
	return st, nil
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

// DeleteTimeline implements core.Storage.
func (s *Storage) DeleteTimeline(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error {
	if err := s.Client.DeleteTimeline(ctx, tenant, timeline); err != nil && !IsNotFound(err) {
		return mapErr(err)
	}
	return nil
}
