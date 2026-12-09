// Package computespec builds the ComputeSpec that compute_ctl pulls from
// the control plane at /compute/api/v2/computes/{compute_id}/spec.
//
// The JSON shapes mirror ../neon libs/compute_api/src/spec.rs (ComputeSpec,
// Cluster, Role, Database, GenericOption, DeltaOp, ComputeMode,
// PageserverConnectionInfo) and responses.rs (ControlPlaneConfigResponse),
// checked against neon fa504217c on 2026-12-08. Only the fields Pigeon sets
// are modelled; compute_ctl fills serde defaults for the rest.
package computespec

import (
	"encoding/json"
	"fmt"

	"github.com/caredai/pigeon/libs/pgident"
)

// FormatVersion is the only ComputeSpec format compute_ctl accepts.
const FormatVersion = 1.0

// Spec is compute_api::spec::ComputeSpec.
type Spec struct {
	FormatVersion float32  `json:"format_version"`
	OperationUUID *string  `json:"operation_uuid"`
	Features      []string `json:"features"`

	SwapSizeBytes       *uint64 `json:"swap_size_bytes,omitempty"`
	DiskQuotaBytes      *uint64 `json:"disk_quota_bytes,omitempty"`
	DisableLFCResizing  *bool   `json:"disable_lfc_resizing,omitempty"`
	Cluster             Cluster `json:"cluster"`
	SkipPgCatalogUpdate bool    `json:"skip_pg_catalog_updates"`

	TenantID                 *pgident.TenantID         `json:"tenant_id"`
	TimelineID               *pgident.TimelineID       `json:"timeline_id"`
	PageserverConnectionInfo *PageserverConnectionInfo `json:"pageserver_connection_info"`

	ProjectID  *string `json:"project_id"`
	BranchID   *string `json:"branch_id"`
	EndpointID *string `json:"endpoint_id"`

	SafekeepersGeneration *uint32  `json:"safekeepers_generation,omitempty"`
	SafekeeperConnstrings []string `json:"safekeeper_connstrings"`
	Mode                  Mode     `json:"mode"`
	StorageAuthToken      *string  `json:"storage_auth_token"`

	PgbouncerSettings map[string]string `json:"pgbouncer_settings"`

	ReconfigureConcurrency       int  `json:"reconfigure_concurrency"`
	DropSubscriptionsBeforeStart bool `json:"drop_subscriptions_before_start"`

	SuspendTimeoutSeconds int64 `json:"suspend_timeout_seconds"`

	// endpoint_storage (LFC state offload and prewarm).
	EndpointStorageAddr       *string `json:"endpoint_storage_addr,omitempty"`
	EndpointStorageToken      *string `json:"endpoint_storage_token,omitempty"`
	Autoprewarm               bool    `json:"autoprewarm,omitempty"`
	OffloadLFCIntervalSeconds *uint64 `json:"offload_lfc_interval_seconds,omitempty"`

	// LogsExportHost is where compute_ctl's rsyslogd forwards Postgres
	// logs (spec.rs logs_export_host).
	LogsExportHost *string `json:"logs_export_host,omitempty"`

	// LocalProxyConfig is spec.rs LocalProxySpec. Pigeon runs no
	// local_proxy; it sets the JWKS entries only because compute_ctl
	// creates the roles they name as plain roles, outside neon_superuser
	// (compute_tools/src/spec_apply.rs, CreateAndAlterRoles): the Data
	// API's authenticator.
	LocalProxyConfig *LocalProxySpec `json:"local_proxy_config,omitempty"`

	// DeltaOperations drop roles and databases, which the declarative
	// Cluster cannot express.
	DeltaOperations []DeltaOp `json:"delta_operations,omitempty"`

	// RemoteExtensions are the extensions the compute may download on
	// demand (remoteext.go).
	RemoteExtensions *RemoteExtSpec `json:"remote_extensions,omitempty"`
}

// LocalProxySpec is compute_api::spec::LocalProxySpec, without TLS.
type LocalProxySpec struct {
	JWKS []JWKSSettings `json:"jwks,omitempty"`
}

// JWKSSettings is compute_api::spec::JwksSettings: an identity provider
// whose JWTs log in as RoleNames.
type JWKSSettings struct {
	ID           string   `json:"id"`
	RoleNames    []string `json:"role_names"`
	JWKSURL      string   `json:"jwks_url"`
	ProviderName string   `json:"provider_name"`
	JWTAudience  *string  `json:"jwt_audience,omitempty"`
}

// DeltaOp is compute_api::spec::DeltaOp. compute_ctl applies "delete_db"
// (DROP DATABASE IF EXISTS … WITH (FORCE)) and "delete_role" (reassigns
// and drops the role's objects in every database, then DROP ROLE IF
// EXISTS) on a primary, and both are safe to repeat
// (compute_tools/src/spec_apply.rs).
type DeltaOp struct {
	Action  string  `json:"action"`
	Name    string  `json:"name"`
	NewName *string `json:"new_name,omitempty"`
}

// Delta actions Pigeon sends.
const (
	DeltaDeleteDB   = "delete_db"
	DeltaDeleteRole = "delete_role"
)

// Cluster is compute_api::spec::Cluster: the desired roles, databases and
// postgresql.conf settings.
type Cluster struct {
	ClusterID *string         `json:"cluster_id"`
	Name      *string         `json:"name"`
	Roles     []Role          `json:"roles"`
	Databases []Database      `json:"databases"`
	Settings  []GenericOption `json:"settings"`
}

// Role is compute_api::spec::Role. EncryptedPassword must be a SCRAM
// verifier: compute_ctl treats anything without the SCRAM-SHA-256 prefix as
// an MD5 hash.
type Role struct {
	Name              string          `json:"name"`
	EncryptedPassword *string         `json:"encrypted_password"`
	Options           []GenericOption `json:"options"`
}

// Database is compute_api::spec::Database.
type Database struct {
	Name    string          `json:"name"`
	Owner   string          `json:"owner"`
	Options []GenericOption `json:"options"`
}

// GenericOption is compute_api::spec::GenericOption. compute_ctl quotes and
// escapes Value only when Vartype is "string"; any other vartype is written
// to postgresql.conf verbatim.
type GenericOption struct {
	Name    string  `json:"name"`
	Value   *string `json:"value"`
	Vartype string  `json:"vartype"`
}

// ModeKind is the compute mode.
type ModeKind int

const (
	ModePrimary ModeKind = iota
	ModeReplica
	ModeStatic
)

// Mode is compute_api::spec::ComputeMode, an externally tagged serde enum:
// "Primary", "Replica", or {"Static": "X/Y"}.
type Mode struct {
	Kind ModeKind
	// Lsn is the pinned LSN of a static (time-travel) compute.
	Lsn pgident.Lsn
}

// MarshalJSON implements json.Marshaler.
func (m Mode) MarshalJSON() ([]byte, error) {
	switch m.Kind {
	case ModePrimary:
		return []byte(`"Primary"`), nil
	case ModeReplica:
		return []byte(`"Replica"`), nil
	case ModeStatic:
		return json.Marshal(map[string]pgident.Lsn{"Static": m.Lsn})
	}
	return nil, fmt.Errorf("computespec: unknown mode %d", m.Kind)
}

// UnmarshalJSON implements json.Unmarshaler.
func (m *Mode) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		switch s {
		case "Primary":
			*m = Mode{Kind: ModePrimary}
			return nil
		case "Replica":
			*m = Mode{Kind: ModeReplica}
			return nil
		}
		return fmt.Errorf("computespec: unknown mode %q", s)
	}
	var st struct {
		Static *pgident.Lsn `json:"Static"`
	}
	if err := json.Unmarshal(b, &st); err != nil || st.Static == nil {
		return fmt.Errorf("computespec: invalid mode %s", b)
	}
	*m = Mode{Kind: ModeStatic, Lsn: *st.Static}
	return nil
}

// PageserverConnectionInfo is compute_api::spec::PageserverConnectionInfo.
// Shards is keyed by the ShardIndex text form, shard number then shard
// count as two-digit hex ("0000" for an unsharded tenant).
type PageserverConnectionInfo struct {
	ShardCount     uint8                  `json:"shard_count"`
	StripeSize     *uint32                `json:"stripe_size"`
	Shards         map[string]ShardServer `json:"shards"`
	PreferProtocol string                 `json:"prefer_protocol"`
}

// ShardServer is compute_api::spec::PageserverShardInfo.
type ShardServer struct {
	Pageservers []PageserverConn `json:"pageservers"`
}

// PageserverConn is compute_api::spec::PageserverShardConnectionInfo.
type PageserverConn struct {
	ID       *uint64 `json:"id"`
	LibpqURL *string `json:"libpq_url"`
	GRPCURL  *string `json:"grpc_url"`
}

// ShardKey returns the ShardIndex text form used as a Shards key.
func ShardKey(number, count uint8) string { return fmt.Sprintf("%02x%02x", number, count) }

// Status is compute_api::responses::ControlPlaneComputeStatus.
type Status string

const (
	// StatusEmpty: the compute is known but not attached to an endpoint.
	StatusEmpty Status = "empty"
	// StatusAttached: the compute should start with the returned spec.
	StatusAttached Status = "attached"
)

// ConfigResponse is compute_api::responses::ControlPlaneConfigResponse, the
// body of the spec endpoint. Spec must be set when Status is attached.
type ConfigResponse struct {
	Spec             *Spec            `json:"spec"`
	Status           Status           `json:"status"`
	ComputeCtlConfig ComputeCtlConfig `json:"compute_ctl_config"`
}

// ComputeCtlConfig is compute_api::responses::ComputeCtlConfig. JWKS is the
// JSON Web Key Set ({"keys": [...]}) that compute_ctl uses to verify the
// control plane's bearer tokens; the caller renders it (libs/crypto).
type ComputeCtlConfig struct {
	JWKS json.RawMessage `json:"jwks"`
	TLS  *TLSConfig      `json:"tls"`
}

// TLSConfig is compute_api::responses::TlsConfig.
type TLSConfig struct {
	KeyPath  string `json:"key_path"`
	CertPath string `json:"cert_path"`
}
