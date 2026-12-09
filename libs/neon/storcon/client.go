// Package storcon is a client for the Neon storage_controller HTTP API
// (storage_controller/src/http.rs). Pigeon reaches pageservers only through
// it: tenant and timeline management, plus the tenant passthrough for
// per-timeline reads such as get_lsn_by_timestamp.
package storcon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

// Scope is a JWT scope (libs/utils/src/auth.rs Scope).
type Scope string

const (
	ScopePageServerAPI Scope = "pageserverapi"
	ScopeAdmin         Scope = "admin"
	// ScopeInfra reads the node registry (/control/v1/node).
	ScopeInfra Scope = "infra"
)

// TokenSource returns a bearer token for scope. Pigeon signs EdDSA JWTs
// whose claims are {"scope": scope}; the implementation lives in the crypto
// module and is wired in by apps/server.
type TokenSource interface {
	Token(ctx context.Context, scope Scope) (string, error)
}

// Client talks to one storage_controller.
type Client struct {
	BaseURL string
	HTTP    *http.Client
	Tokens  TokenSource // nil when auth is disabled
}

// Error is a non-2xx response. Neon error bodies are {"msg": "..."}.
type Error struct {
	Method string
	Path   string
	Status int
	Msg    string
}

func (e *Error) Error() string {
	return fmt.Sprintf("storcon: %s %s: %d %s", e.Method, e.Path, e.Status, e.Msg)
}

// IsNotFound reports whether err is a 404 from the storage controller.
func IsNotFound(err error) bool { return statusIs(err, http.StatusNotFound) }

// IsConflict reports whether err is a 409, e.g. a timeline that already
// exists with different parameters.
func IsConflict(err error) bool { return statusIs(err, http.StatusConflict) }

// IsRetryable reports whether the request may succeed if repeated: 423 (the
// tenant is busy, e.g. migrating), 429, 503 and 504, and timeouts.
func IsRetryable(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		switch e.Status {
		case http.StatusLocked, http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	return errors.Is(err, context.DeadlineExceeded)
}

func statusIs(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

func (c *Client) do(ctx context.Context, method, path string, scope Scope, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.BaseURL, "/")+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Tokens != nil {
		tok, err := c.Tokens.Token(ctx, scope)
		if err != nil {
			return fmt.Errorf("storcon: token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		e := &Error{Method: method, Path: req.URL.Path, Status: resp.StatusCode}
		var eb struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal(data, &eb) == nil && eb.Msg != "" {
			e.Msg = eb.Msg
		} else {
			e.Msg = strings.TrimSpace(string(data))
		}
		return e
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("storcon: %s %s: decode: %w", method, path, err)
		}
	}
	return nil
}

// Humantime formats d the way humantime_serde parses it ("604800s").
func Humantime(d time.Duration) string {
	return fmt.Sprintf("%ds", int64(d/time.Second))
}

// TenantConfig is the subset of pageserver_api::models::TenantConfig that
// Pigeon sets. Unset fields keep the pageserver defaults.
type TenantConfig struct {
	// PitrInterval is the history window. Always set it: the pageserver
	// default is 7 days (architecture §4.1).
	PitrInterval *time.Duration
}

func (tc TenantConfig) fields() map[string]any {
	m := map[string]any{}
	if tc.PitrInterval != nil {
		m["pitr_interval"] = Humantime(*tc.PitrInterval)
	}
	return m
}

// TenantCreateResponse mirrors controller_api::TenantCreateResponse.
type TenantCreateResponse struct {
	Shards []struct {
		ShardID    string `json:"shard_id"`
		NodeID     uint64 `json:"node_id"`
		Generation uint32 `json:"generation"`
	} `json:"shards"`
}

// CreateTenant creates an unsharded tenant (POST /v1/tenant). The request
// is controller_api::TenantCreateRequest with the config flattened in.
// Creating a tenant that exists with the same config succeeds.
func (c *Client) CreateTenant(ctx context.Context, id pgident.TenantID, cfg TenantConfig) (*TenantCreateResponse, error) {
	req := cfg.fields()
	req["new_tenant_id"] = id.String()
	var resp TenantCreateResponse
	if err := c.do(ctx, http.MethodPost, "/v1/tenant", ScopePageServerAPI, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// DeleteTenant deletes a tenant and all its timelines.
func (c *Client) DeleteTenant(ctx context.Context, id pgident.TenantID) error {
	return c.do(ctx, http.MethodDelete, "/v1/tenant/"+id.String(), ScopePageServerAPI, nil, nil)
}

// PatchTenantConfig changes only the fields set in cfg (PATCH
// /v1/tenant/config, models::TenantConfigPatchRequest).
func (c *Client) PatchTenantConfig(ctx context.Context, id pgident.TenantID, cfg TenantConfig) error {
	req := cfg.fields()
	req["tenant_id"] = id.String()
	return c.do(ctx, http.MethodPatch, "/v1/tenant/config", ScopePageServerAPI, req, nil)
}

// CreateTimelineRequest mirrors models::TimelineCreateRequest. Set
// AncestorTimelineID for Branch mode; leave it zero for Bootstrap mode.
type CreateTimelineRequest struct {
	NewTimelineID      pgident.TimelineID
	AncestorTimelineID pgident.TimelineID
	// AncestorStartLsn is optional in Branch mode; zero means the
	// ancestor's last record LSN.
	AncestorStartLsn pgident.Lsn
	// PgVersion is required in Bootstrap mode and ignored when branching
	// (the child inherits the ancestor's version).
	PgVersion int
	ReadOnly  bool
}

// TimelineInfo is the subset of models::TimelineInfo Pigeon reads.
type TimelineInfo struct {
	TenantID           string              `json:"tenant_id"`
	TimelineID         pgident.TimelineID  `json:"timeline_id"`
	AncestorTimelineID *pgident.TimelineID `json:"ancestor_timeline_id"`
	AncestorLsn        *pgident.Lsn        `json:"ancestor_lsn"`
	LastRecordLsn      pgident.Lsn         `json:"last_record_lsn"`
	MinReadableLsn     pgident.Lsn         `json:"min_readable_lsn"`
	PgVersion          int                 `json:"pg_version"`
	// CurrentLogicalSizeNonIncremental is set only when the request asked
	// for include-non-incremental-logical-size.
	CurrentLogicalSizeNonIncremental *uint64 `json:"current_logical_size_non_incremental"`
}

// CreatedTimeline is models::TimelineCreateResponseStorcon
// (libs/pageserver_api/src/models.rs): the pageserver's TimelineInfo,
// flattened, plus the safekeepers storage_controller placed the timeline
// on.
type CreatedTimeline struct {
	TimelineInfo
	// Safekeepers is null unless storage_controller runs with
	// --timelines-onto-safekeepers (or the create was read-only or an
	// import): storage_controller/src/service.rs tenant_timeline_create.
	Safekeepers *SafekeepersInfo `json:"safekeepers"`
}

// SafekeepersInfo is models::SafekeepersInfo.
type SafekeepersInfo struct {
	TenantID    string               `json:"tenant_id"`
	TimelineID  string               `json:"timeline_id"`
	Generation  uint32               `json:"generation"`
	Safekeepers []SafekeeperHostname `json:"safekeepers"`
}

// SafekeeperHostname is models::SafekeeperInfo: a member's node ID and a
// hostname for debugging (not an address computes can use).
type SafekeeperHostname struct {
	ID       uint64 `json:"id"`
	Hostname string `json:"hostname"`
}

// CreateTimeline creates a timeline (POST /v1/tenant/:tenant_id/timeline).
// Repeating a create with the same parameters returns the existing
// timeline, so the call is safe to retry.
func (c *Client) CreateTimeline(ctx context.Context, tenant pgident.TenantID, r CreateTimelineRequest) (*CreatedTimeline, error) {
	req := map[string]any{"new_timeline_id": r.NewTimelineID.String()}
	if !r.AncestorTimelineID.IsZero() {
		req["ancestor_timeline_id"] = r.AncestorTimelineID.String()
		if r.AncestorStartLsn.IsValid() {
			req["ancestor_start_lsn"] = r.AncestorStartLsn.String()
		}
		if r.ReadOnly {
			req["read_only"] = true
		}
	} else {
		if r.PgVersion == 0 {
			return nil, errors.New("storcon: bootstrap timeline needs a pg_version")
		}
		req["pg_version"] = r.PgVersion
	}
	var created CreatedTimeline
	if err := c.do(ctx, http.MethodPost, "/v1/tenant/"+tenant.String()+"/timeline", ScopePageServerAPI, req, &created); err != nil {
		return nil, err
	}
	return &created, nil
}

func timelinePath(tenant pgident.TenantID, timeline pgident.TimelineID) string {
	return "/v1/tenant/" + tenant.String() + "/timeline/" + timeline.String()
}

// GetTimeline reads a timeline through the tenant passthrough (GET
// /v1/tenant/:tenant_id/timeline/:timeline_id, served by shard zero).
func (c *Client) GetTimeline(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (*TimelineInfo, error) {
	var info TimelineInfo
	if err := c.do(ctx, http.MethodGet, timelinePath(tenant, timeline), ScopePageServerAPI, nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// GetTimelineLogicalSize reads a timeline with
// include-non-incremental-logical-size=true, which makes the pageserver
// compute the logical size at last_record_lsn from scratch
// (pageserver/src/http/routes.rs timeline_detail_handler and
// build_timeline_info; Timeline::get_current_logical_size_non_incremental
// in pageserver/src/pgdatadir_mapping.rs). The query passes through
// storcon unchanged to shard zero.
func (c *Client) GetTimelineLogicalSize(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (uint64, error) {
	var info TimelineInfo
	if err := c.do(ctx, http.MethodGet, timelinePath(tenant, timeline)+"?include-non-incremental-logical-size=true",
		ScopePageServerAPI, nil, &info); err != nil {
		return 0, err
	}
	if info.CurrentLogicalSizeNonIncremental == nil {
		return 0, fmt.Errorf("storcon: timeline %s: no current_logical_size_non_incremental in the answer", timeline)
	}
	return *info.CurrentLogicalSizeNonIncremental, nil
}

// DeleteTimeline deletes a timeline. It fails while the timeline has
// children. The storage controller waits up to about 25 seconds for the
// pageserver to finish and then answers 409, which means "still deleting,
// ask again" (storage_controller/src/http.rs deletion_wrapper); a deleted
// timeline answers 404.
func (c *Client) DeleteTimeline(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error {
	return c.do(ctx, http.MethodDelete, timelinePath(tenant, timeline), ScopePageServerAPI, nil, nil)
}

// SetArchived archives or unarchives a timeline
// (models::TimelineArchivalConfigRequest).
func (c *Client) SetArchived(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, archived bool) error {
	state := "Unarchived"
	if archived {
		state = "Archived"
	}
	return c.do(ctx, http.MethodPut, timelinePath(tenant, timeline)+"/archival_config", ScopePageServerAPI,
		map[string]string{"state": state}, nil)
}

// LeaseLsn leases lsn on every shard of a timeline (POST
// /v1/tenant/:tenant_id/timeline/:timeline_id/lsn_lease,
// storage_controller/src/http.rs handle_tenant_timeline_lsn_lease), so GC
// keeps the history a branch at lsn needs for lsn_lease_length (default 10
// minutes, LsnLease::DEFAULT_LENGTH). An existing lease is extended; a new
// one is refused below the applied or planned GC cutoff
// (pageserver/src/tenant/timeline.rs make_lsn_lease).
func (c *Client) LeaseLsn(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, lsn pgident.Lsn) error {
	return c.do(ctx, http.MethodPost, timelinePath(tenant, timeline)+"/lsn_lease", ScopePageServerAPI,
		map[string]string{"lsn": lsn.String()}, nil)
}

// DetachAncestor detaches a timeline from its ancestor with behavior v2
// (multi_level_and_no_reparent): the ancestor's other children are not
// reparented onto it. storcon runs it on every shard
// (storage_controller/src/service.rs tenant_timeline_detach_ancestor). It
// is expensive and may time out; callers retry it as a re-entrant step.
func (c *Client) DetachAncestor(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error {
	return c.do(ctx, http.MethodPut, timelinePath(tenant, timeline)+"/detach_ancestor?detach_behavior=v2", ScopePageServerAPI, nil, nil)
}

// LsnKind classifies the result of an LSN-by-timestamp lookup.
type LsnKind string

const (
	LsnPresent LsnKind = "present"
	LsnFuture  LsnKind = "future"
	LsnPast    LsnKind = "past"
	LsnNoData  LsnKind = "nodata"
)

// LsnByTimestamp is the pageserver's get_lsn_by_timestamp result
// (pageserver/src/http/routes.rs get_lsn_by_timestamp_handler).
type LsnByTimestamp struct {
	Lsn  pgident.Lsn `json:"lsn"`
	Kind LsnKind     `json:"kind"`
	// ValidUntil is set when a lease was requested and granted.
	ValidUntil *time.Time `json:"valid_until,omitempty"`
}

// InHistory reports whether the timestamp lies inside the history window.
// past and nodata map to an "outside history window" error.
func (r *LsnByTimestamp) InHistory() bool { return r.Kind == LsnPresent || r.Kind == LsnFuture }

// GetLsnByTimestamp finds the LSN for ts through the tenant passthrough,
// which routes to shard zero. withLease also leases the LSN so GC keeps it
// until the timeline that needs it is created.
func (c *Client) GetLsnByTimestamp(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, ts time.Time, withLease bool) (*LsnByTimestamp, error) {
	q := url.Values{"timestamp": {ts.UTC().Format(time.RFC3339Nano)}}
	if withLease {
		q.Set("with_lease", "true")
	}
	var r LsnByTimestamp
	if err := c.do(ctx, http.MethodGet, timelinePath(tenant, timeline)+"/get_lsn_by_timestamp?"+q.Encode(), ScopePageServerAPI, nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Node is the subset of controller_api::NodeDescribeResponse Pigeon reads.
type Node struct {
	ID                 uint64 `json:"id"`
	AvailabilityZoneID string `json:"availability_zone_id"`
	ListenPgAddr       string `json:"listen_pg_addr"`
	ListenPgPort       uint16 `json:"listen_pg_port"`
	ListenHTTPAddr     string `json:"listen_http_addr"`
	ListenHTTPPort     uint16 `json:"listen_http_port"`
}

// Safekeeper is SafekeeperDescribeResponse
// (libs/pageserver_api/src/controller_api.rs), the fields Pigeon reads.
// Port is the libpq port computes connect to: storage_controller hands
// host:port to computes as the member's pg_port
// (storage_controller/src/safekeeper.rs get_safekeeper_id).
type Safekeeper struct {
	ID                 uint64 `json:"id"`
	Host               string `json:"host"`
	Port               int32  `json:"port"`
	HTTPPort           int32  `json:"http_port"`
	AvailabilityZoneID string `json:"availability_zone_id"`
}

// GetSafekeeper describes a safekeeper (GET /control/v1/safekeeper/:id,
// Infra scope).
func (c *Client) GetSafekeeper(ctx context.Context, id uint64) (*Safekeeper, error) {
	var sk Safekeeper
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/control/v1/safekeeper/%d", id), ScopeInfra, nil, &sk); err != nil {
		return nil, err
	}
	return &sk, nil
}

// SafekeeperAddr returns the libpq address (host:port) computes use to
// reach sk.
func SafekeeperAddr(sk *Safekeeper) (string, error) {
	if sk.Host == "" || sk.Port <= 0 || sk.Port > 65535 {
		return "", fmt.Errorf("safekeeper %d has no libpq address", sk.ID)
	}
	return net.JoinHostPort(sk.Host, strconv.Itoa(int(sk.Port))), nil
}

// TimelineLocation is safekeeper_api::models::TimelineLocateResponse
// (libs/safekeeper_api/src/models.rs): the membership storage_controller
// has stored for a timeline. NewSkSet is set while a migration is under
// way; the generation is a u32 (membership.rs SafekeeperGeneration).
type TimelineLocation struct {
	Generation uint32   `json:"generation"`
	SkSet      []uint64 `json:"sk_set"`
	NewSkSet   []uint64 `json:"new_sk_set"`
}

// LocateTimeline reads a timeline's safekeeper membership
// (GET /debug/v1/tenant/:tenant_id/timeline/:timeline_id/locate, Admin
// scope: storage_controller/src/http.rs handle_tenant_timeline_locate,
// service/safekeeper_service.rs tenant_timeline_locate). A timeline
// storage_controller does not manage on safekeepers answers 404.
func (c *Client) LocateTimeline(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (*TimelineLocation, error) {
	var loc TimelineLocation
	if err := c.do(ctx, http.MethodGet, "/debug"+timelinePath(tenant, timeline)+"/locate", ScopeAdmin, nil, &loc); err != nil {
		return nil, err
	}
	return &loc, nil
}

// GetNode describes a pageserver (GET /control/v1/node/:node_id, Infra
// scope).
func (c *Client) GetNode(ctx context.Context, id uint64) (*Node, error) {
	var n Node
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/control/v1/node/%d", id), ScopeInfra, nil, &n); err != nil {
		return nil, err
	}
	return &n, nil
}
