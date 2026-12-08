package core

import "context"

// InvalidationKind says which cached access-control answers an
// Invalidation covers. The kinds mirror the proxy's invalidation topics
// (architecture §5.1): the proxy caches get_endpoint_access_control answers
// per endpoint and role secrets per project and role.
type InvalidationKind string

const (
	// InvalidateProject covers every endpoint and role of a project: its
	// suspension, deletion or IP allowlist changed.
	InvalidateProject InvalidationKind = "project"
	// InvalidateEndpoint covers one endpoint, for example a deleted one.
	InvalidateEndpoint InvalidationKind = "endpoint"
	// InvalidateRole covers one role name of a project: its password
	// changed or it was dropped.
	InvalidateRole InvalidationKind = "role"
)

// Invalidation names access-control state that changed. ProjectID is set
// for InvalidateProject and InvalidateRole, EndpointID for
// InvalidateEndpoint, RoleName for InvalidateRole.
type Invalidation struct {
	Kind       InvalidationKind
	ProjectID  string
	EndpointID string
	RoleName   string
}

// ProjectChanged, EndpointChanged and RoleChanged build Invalidations.
func ProjectChanged(projectID string) Invalidation {
	return Invalidation{Kind: InvalidateProject, ProjectID: projectID}
}

func EndpointChanged(endpointID string) Invalidation {
	return Invalidation{Kind: InvalidateEndpoint, EndpointID: endpointID}
}

func RoleChanged(projectID, roleName string) Invalidation {
	return Invalidation{Kind: InvalidateRole, ProjectID: projectID, RoleName: roleName}
}

// CacheInvalidator tells the proxies and every Pigeon replica to drop
// cached access-control answers. Callers invoke it after the change has
// committed, never inside the transaction: a cache refilled before the
// commit would keep the old answer. It is best effort and does not fail
// the caller; the caches' TTLs bound what a lost message costs.
type CacheInvalidator interface {
	Invalidate(ctx context.Context, invs ...Invalidation)
}
