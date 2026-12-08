package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

// SchemaRestoreRole is the internal role a schema-only branch's restore
// compute creates first, as a superuser, to load the source's schema
// (architecture §4.1). It exists only on that branch's timeline: the load
// demotes it to NOLOGIN, and every later compute of the branch drops it
// (ComputeConfig lists it among the deleted roles). Users cannot create a
// role of this name (ValidateRoleName).
const SchemaRestoreRole = "pigeon_schema_restore"

// SchemaCopy is the state of a schema-only branch's
// create_schema_only_branch Operation: which branch it copies, at which
// LSN, through which temporary computes, and how far it got. There is one
// per schema-only branch.
type SchemaCopy struct {
	BranchID       string
	OperationID    string
	ProjectID      string
	SourceBranchID string
	// SourceTimelineID and SourceLsn are the point the schema is read at,
	// the source's head when the Operation first ran; zero until then.
	SourceTimelineID pgident.TimelineID
	SourceLsn        pgident.Lsn
	// SourceComputeID is the read-only compute at SourceLsn the schema is
	// dumped from, TargetComputeID the primary on the branch's own
	// timeline it is loaded into. Each attempt starts fresh ones.
	SourceComputeID string
	TargetComputeID string
	// RoleVerifier is the SCRAM verifier of SchemaRestoreRole on the
	// target compute; the password is never stored. Cleared once the
	// copy finished.
	RoleVerifier string
	// LoadStartedAt is set before the first statement reaches the
	// target, LoadedAt once every database is loaded, FinishedAt once the
	// temporary computes are stopped (also after a failure).
	LoadStartedAt *time.Time
	LoadedAt      *time.Time
	FinishedAt    *time.Time
	CreatedAt     time.Time
}

// Initialized reports whether the branch holds its schema.
func (c *SchemaCopy) Initialized() bool { return c.LoadedAt != nil }

// SchemaCopyRuntimeKey names the runtime instance of one of a schema
// copy's temporary computes: "ep-schema-", 12 hex digits of a hash of the
// branch ID, and "-src" or "-dst". It is a valid endpoint ID that no
// endpoint has, so the proxy never routes to it.
func SchemaCopyRuntimeKey(branchID string, target bool) string {
	sum := sha256.Sum256([]byte(branchID))
	side := "-src"
	if target {
		side = "-dst"
	}
	return "ep-schema-" + hex.EncodeToString(sum[:6]) + side
}

// SchemaCopyComputeBounds are the fixed CU of a schema copy's temporary
// computes, the same as Time Travel computes: settings such as
// max_connections that a hot standby must match are derived from them,
// and later read-only computes of the branch never get less.
const SchemaCopyComputeBounds = TimeTravelComputeBounds

// SchemaLoadTarget is a database on a schema copy's target compute and
// the credentials of SchemaRestoreRole there.
type SchemaLoadTarget struct {
	// Addr is the compute's PostgreSQL host:port.
	Addr     string
	Database string
	User     string
	Password string
	// DatabaseOwner receives the objects the load leaves owned by User,
	// such as extensions (pg_dump records no owner for them).
	DatabaseOwner string
}

// SchemaLoadStats counts what a load did with the dump's entries.
type SchemaLoadStats struct {
	// Applied entries ran; Skipped ones were left out on purpose
	// (subscriptions, statistics, objects of compute_ctl's own roles);
	// Tolerated ones failed in a way the load accepts (an ACL naming a
	// role the branch does not have).
	Applied, Skipped, Tolerated int
}

// SchemaLoader applies plain-format pg_dump --schema-only output to a
// target database (libs/neon/schemaload).
type SchemaLoader interface {
	// LoadSchema applies dump to t.Database. It is not idempotent: a
	// failure may leave part of the schema behind.
	LoadSchema(ctx context.Context, t SchemaLoadTarget, dump io.Reader) (SchemaLoadStats, error)
	// SealRole makes t.User a NOLOGIN role without SUPERUSER or password,
	// as the last statement of its own session.
	SealRole(ctx context.Context, t SchemaLoadTarget) error
}
