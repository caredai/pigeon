// Package cplane is the wire contract of the Neon proxy's control-plane API
// ("cplane-v1"), which Pigeon serves. The proxy calls, relative to its
// configured control-plane URL, with "Authorization: Bearer <token>" and an
// X-Request-ID header:
//
//	GET get_endpoint_access_control?session_id=&application_name=&endpointish=&role=
//	GET wake_compute?session_id=&application_name=&endpointish=[&options[k]=v...]
//	GET endpoints/{endpoint_id}/jwks?session_id=
//
// Shapes mirror ../neon proxy/src/control_plane/messages.rs and
// client/cplane_proxy_v1.rs, checked against neon fa504217c on 2026-12-07.
package cplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// AccessControlRequest is the query of get_endpoint_access_control.
type AccessControlRequest struct {
	SessionID       string
	ApplicationName string
	// Endpointish is the endpoint ID the client named, possibly with the
	// "-pooler" suffix (pgident.SplitEndpointish).
	Endpointish string
	Role        string
}

// WakeComputeRequest is the query of wake_compute.
type WakeComputeRequest struct {
	SessionID       string
	ApplicationName string
	Endpointish     string
	// Options are the client's neon_* startup options, sent as
	// options[<key>]=<value> with the "neon_" prefix stripped
	// (proxy/src/proxy/mod.rs, NeonOptions::to_deep_object).
	Options map[string]string
}

// ParseAccessControlRequest reads the get_endpoint_access_control query.
func ParseAccessControlRequest(q url.Values) (AccessControlRequest, error) {
	r := AccessControlRequest{
		SessionID:       q.Get("session_id"),
		ApplicationName: q.Get("application_name"),
		Endpointish:     q.Get("endpointish"),
		Role:            q.Get("role"),
	}
	if r.Endpointish == "" || r.Role == "" {
		return r, errors.New("cplane: endpointish and role are required")
	}
	return r, nil
}

// ParseWakeComputeRequest reads the wake_compute query.
func ParseWakeComputeRequest(q url.Values) (WakeComputeRequest, error) {
	r := WakeComputeRequest{
		SessionID:       q.Get("session_id"),
		ApplicationName: q.Get("application_name"),
		Endpointish:     q.Get("endpointish"),
	}
	for k, v := range q {
		key, ok := strings.CutPrefix(k, "options[")
		if !ok {
			continue
		}
		key, ok = strings.CutSuffix(key, "]")
		if !ok || key == "" || len(v) == 0 {
			return r, fmt.Errorf("cplane: malformed option parameter %q", k)
		}
		if r.Options == nil {
			r.Options = map[string]string{}
		}
		r.Options[key] = v[len(v)-1]
	}
	if r.Endpointish == "" {
		return r, errors.New("cplane: endpointish is required")
	}
	return r, nil
}

// AccessControl is the get_endpoint_access_control response
// (GetEndpointAccessControl).
type AccessControl struct {
	// RoleSecret is the role's SCRAM-SHA-256 verifier. An empty secret makes
	// the proxy fail password authentication for the role.
	RoleSecret string `json:"role_secret"`
	// ProjectID labels the proxy's metrics and caches.
	ProjectID string `json:"project_id,omitempty"`
	// AllowedIPs are IP patterns (single address, a-b range, or CIDR). An
	// empty or absent list allows every address. The proxy turns a pattern
	// it cannot parse into one that matches nothing, so validate patterns
	// with ParseIPPattern before storing them.
	AllowedIPs             []string    `json:"allowed_ips,omitempty"`
	BlockPublicConnections *bool       `json:"block_public_connections,omitempty"`
	RateLimits             *RateLimits `json:"rate_limits,omitempty"`
}

// RateLimits is EndpointRateLimitConfig.
type RateLimits struct {
	ConnectionAttempts ConnectionAttempts `json:"connection_attempts"`
}

// ConnectionAttempts is ConnectionAttemptsLimit, one leaky bucket per
// protocol; a nil bucket means the proxy's default.
type ConnectionAttempts struct {
	TCP  *LeakyBucket `json:"tcp,omitempty"`
	WS   *LeakyBucket `json:"ws,omitempty"`
	HTTP *LeakyBucket `json:"http,omitempty"`
}

// LeakyBucket is LeakyBucketSetting.
type LeakyBucket struct {
	RPS   float64 `json:"rps"`
	Burst float64 `json:"burst"`
}

// WakeCompute is the wake_compute response.
type WakeCompute struct {
	// Address is host:port of the compute (or its pgbouncer); IPv6 hosts in
	// brackets.
	Address string `json:"address"`
	// ServerName, when set, makes the proxy connect with TLS
	// (sslmode=require) and use it as the host name.
	ServerName *string `json:"server_name,omitempty"`
	Aux        Aux     `json:"aux"`
}

// Aux is MetricsAuxInfo: labels the proxy attaches to its metrics and
// to the per-connection consumption events.
type Aux struct {
	EndpointID    string        `json:"endpoint_id"`
	ProjectID     string        `json:"project_id"`
	BranchID      string        `json:"branch_id"`
	ComputeID     string        `json:"compute_id"`
	ColdStartInfo ColdStartInfo `json:"cold_start_info"`
}

// ColdStartInfo says how the compute was obtained.
type ColdStartInfo string

const (
	ColdStartUnknown  ColdStartInfo = "unknown"
	ColdStartWarm     ColdStartInfo = "warm"
	ColdStartPoolHit  ColdStartInfo = "pool_hit"
	ColdStartPoolMiss ColdStartInfo = "pool_miss"
)

// Address joins a host and port the way the proxy parses it back.
func Address(host string, port int) string {
	return net.JoinHostPort(host, fmt.Sprint(port))
}

// JWKSResponse is EndpointJwksResponse: the JWKS providers whose tokens the
// proxy accepts for an endpoint (Neon RLS / pg_session_jwt).
type JWKSResponse struct {
	JWKS []JWKSSettings `json:"jwks"`
}

// JWKSSettings is JwksSettings.
type JWKSSettings struct {
	ID           string   `json:"id"`
	JWKSURL      string   `json:"jwks_url"`
	ProviderName string   `json:"provider_name"`
	JWTAudience  *string  `json:"jwt_audience"`
	RoleNames    []string `json:"role_names"`
}

// Reason is the error reason the proxy acts on (messages.rs, Reason).
type Reason string

const (
	ReasonRoleProtected           Reason = "ROLE_PROTECTED"
	ReasonResourceNotFound        Reason = "RESOURCE_NOT_FOUND"
	ReasonProjectNotFound         Reason = "PROJECT_NOT_FOUND"
	ReasonEndpointNotFound        Reason = "ENDPOINT_NOT_FOUND"
	ReasonEndpointDisabled        Reason = "ENDPOINT_DISABLED"
	ReasonBranchNotFound          Reason = "BRANCH_NOT_FOUND"
	ReasonWrongLsnOrTimestamp     Reason = "WRONG_LSN_OR_TIMESTAMP"
	ReasonRateLimitExceeded       Reason = "RATE_LIMIT_EXCEEDED"
	ReasonComputeTimeQuota        Reason = "COMPUTE_TIME_QUOTA_EXCEEDED"
	ReasonLogicalSizeQuota        Reason = "LOGICAL_SIZE_QUOTA_EXCEEDED"
	ReasonActiveEndpointsLimit    Reason = "ACTIVE_ENDPOINTS_LIMIT_EXCEEDED"
	ReasonRunningOperations       Reason = "RUNNING_OPERATIONS"
	ReasonConcurrencyLimit        Reason = "CONCURRENCY_LIMIT_REACHED"
	ReasonLockAlreadyTaken        Reason = "LOCK_ALREADY_TAKEN"
	ReasonEndpointIdle            Reason = "ENDPOINT_IDLE"
	ReasonProjectUnderMaintenance Reason = "PROJECT_UNDER_MAINTENANCE"
)

// Retryable reports whether the proxy retries a request that failed with r
// (messages.rs, Reason::can_retry).
func (r Reason) Retryable() bool {
	switch r {
	case ReasonRunningOperations, ReasonConcurrencyLimit, ReasonLockAlreadyTaken,
		ReasonEndpointIdle, ReasonProjectUnderMaintenance:
		return true
	}
	return false
}

// NotFound reports whether the proxy treats r as "no such resource"; for
// get_endpoint_access_control that means an empty secret, not an error.
func (r Reason) NotFound() bool {
	switch r {
	case ReasonResourceNotFound, ReasonProjectNotFound, ReasonEndpointNotFound, ReasonBranchNotFound:
		return true
	}
	return false
}

// Error is ControlPlaneErrorMessage, the body of every non-2xx response.
type Error struct {
	HTTPStatus int          `json:"-"`
	Message    string       `json:"error"`
	Status     *ErrorStatus `json:"status,omitempty"`
}

// ErrorStatus is messages.rs Status (google.rpc.Status shaped).
type ErrorStatus struct {
	Code    string       `json:"code"`
	Message string       `json:"message"`
	Details ErrorDetails `json:"details"`
}

// ErrorDetails is messages.rs Details.
type ErrorDetails struct {
	ErrorInfo         *ErrorInfo         `json:"error_info,omitempty"`
	RetryInfo         *RetryInfo         `json:"retry_info,omitempty"`
	UserFacingMessage *UserFacingMessage `json:"user_facing_message,omitempty"`
}

// ErrorInfo carries the Reason.
type ErrorInfo struct {
	Reason Reason `json:"reason"`
}

// RetryInfo asks the proxy to retry after a delay.
type RetryInfo struct {
	RetryDelayMs uint64 `json:"retry_delay_ms"`
}

// UserFacingMessage is shown to the client verbatim.
type UserFacingMessage struct {
	Message string `json:"message"`
}

// NewError returns an error body. userMessage, when set, is what the
// PostgreSQL client sees; message is for the proxy's logs.
func NewError(httpStatus int, reason Reason, message, userMessage string) *Error {
	e := &Error{
		HTTPStatus: httpStatus,
		Message:    message,
		Status: &ErrorStatus{
			Code:    grpcCode(httpStatus),
			Message: message,
			Details: ErrorDetails{ErrorInfo: &ErrorInfo{Reason: reason}},
		},
	}
	if userMessage != "" {
		e.Status.Details.UserFacingMessage = &UserFacingMessage{Message: userMessage}
	}
	return e
}

func (e *Error) Error() string { return fmt.Sprintf("cplane: %d %s", e.HTTPStatus, e.Message) }

// Write sends e as the response.
func (e *Error) Write(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.HTTPStatus)
	_ = json.NewEncoder(w).Encode(e)
}

func grpcCode(httpStatus int) string {
	switch httpStatus {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusConflict, http.StatusLocked:
		return "ABORTED"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	}
	return "INTERNAL"
}

// IPPattern is one allowed_ips entry, parsed the way the proxy parses it
// (proxy/src/auth/credentials.rs, parse_ip_pattern).
type IPPattern struct {
	Prefix     netip.Prefix // set for a CIDR
	Start, End netip.Addr   // set for a range or a single address
}

// ParseIPPattern accepts "a.b.c.d", "a.b.c.d-e.f.g.h" or a CIDR (v4 or v6).
func ParseIPPattern(s string) (IPPattern, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return IPPattern{}, err
		}
		return IPPattern{Prefix: p}, nil
	}
	if a, b, ok := strings.Cut(s, "-"); ok {
		start, err := netip.ParseAddr(a)
		if err != nil {
			return IPPattern{}, err
		}
		end, err := netip.ParseAddr(b)
		if err != nil {
			return IPPattern{}, err
		}
		if start.Is4() != end.Is4() || end.Less(start) {
			return IPPattern{}, fmt.Errorf("cplane: invalid range %q", s)
		}
		return IPPattern{Start: start, End: end}, nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return IPPattern{}, err
	}
	if a.Zone() != "" {
		return IPPattern{}, fmt.Errorf("cplane: zoned address %q", s)
	}
	return IPPattern{Start: a, End: a}, nil
}

// Contains reports whether ip matches p.
func (p IPPattern) Contains(ip netip.Addr) bool {
	if p.Prefix.IsValid() {
		return p.Prefix.Contains(ip)
	}
	return p.Start.IsValid() && !ip.Less(p.Start) && !p.End.Less(ip)
}
