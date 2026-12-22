package core

import (
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

// MaxBranchTTL is how far in the future a branch may expire.
const MaxBranchTTL = 30 * 24 * time.Hour

// BranchKind distinguishes branches whose data is not a copy-on-write child
// of their parent.
type BranchKind string

const (
	// BranchStandard is a copy-on-write child of its parent, or a root.
	BranchStandard BranchKind = "standard"
	// BranchSchemaOnly has an independent root timeline holding only the
	// parent's schema. It has no parent and cannot be reset.
	BranchSchemaOnly BranchKind = "schema_only"
	// BranchBackup holds the old data after a restore. It has no compute
	// by default.
	BranchBackup BranchKind = "backup"
	// BranchAnonymized is a copy-on-write child whose data static masking
	// overwrites (Anonymization). It cannot be reset or restored, and
	// its computes start only once it is anonymized.
	BranchAnonymized BranchKind = "anonymized"
)

// Branch is the stable, user-visible handle: its ID, name and connection
// string survive restores, which swap CurrentTimelineID (architecture §4.1).
type Branch struct {
	ID                string
	ProjectID         string
	Name              string
	Kind              BranchKind
	ParentID          string // empty for a root branch
	CurrentTimelineID pgident.TimelineID
	Default           bool
	Protected         bool
	Archived          bool
	// ExpiresAt and TTL are set together on an expiring branch. TTL is
	// read-only and recomputes ExpiresAt after a reset.
	ExpiresAt *time.Time
	TTL       time.Duration
	CreatedAt time.Time
	UpdatedAt time.Time
	// SnapshotRestoredAt is when the branch last got a snapshot's data: a
	// restore from a snapshot created it or swapped it onto that data.
	// Its children cannot be reset from it during the snapshot restore
	// cooldown (ResetFromSnapshotCooldown).
	SnapshotRestoredAt *time.Time
	// SourceBranchID is set on schema-only branches (read from
	// schema_branch_copies) so the API can report which branch was copied.
	SourceBranchID string
}

// DefaultSnapshotRestoreCooldown is how long after a restore from a
// snapshot the children of the restored branch cannot be reset from it
// (Neon: "up to 24 hours").
const DefaultSnapshotRestoreCooldown = 24 * time.Hour

// ResetFromSnapshotCooldown reports whether a child of b may be reset from
// b (Reset from Parent, at the head, an LSN or a timestamp) at now: not
// within cooldown of b's last restore from a snapshot. A cooldown of zero
// or less turns the rule off.
func (b *Branch) ResetFromSnapshotCooldown(now time.Time, cooldown time.Duration) error {
	if b.SnapshotRestoredAt == nil || cooldown <= 0 {
		return nil
	}
	if until := b.SnapshotRestoredAt.Add(cooldown); now.Before(until) {
		return fmt.Errorf("%w: branch %s was restored from a snapshot at %s; its child branches cannot be reset from it until %s (snapshot restore cooldown %v)",
			ErrFailedPrecondition, b.ID, b.SnapshotRestoredAt.UTC().Format(time.RFC3339), until.UTC().Format(time.RFC3339), cooldown)
	}
	return nil
}

// IsRoot reports whether the branch has no parent.
func (b *Branch) IsRoot() bool { return b.ParentID == "" }

// IsExpiring reports whether the branch has an expiry.
func (b *Branch) IsExpiring() bool { return b.ExpiresAt != nil }

// CanBeParent reports whether a child branch may be created from b.
func (b *Branch) CanBeParent() error {
	if b.IsExpiring() {
		return invalidf("branch %s expires and cannot have children", b.ID)
	}
	return nil
}

// CanDelete reports whether the branch may be deleted: not the default
// branch, not protected, and without children.
func (b *Branch) CanDelete(hasChildren bool) error {
	switch {
	case b.Default:
		return invalidf("the default branch cannot be deleted")
	case b.Protected:
		return invalidf("protected branches cannot be deleted")
	case hasChildren:
		return invalidf("branch %s has children and cannot be deleted", b.ID)
	}
	return nil
}

// SetExpiry sets or clears (ttl == 0) the branch's expiry at now.
// hasChildren must say whether the branch is a parent.
func (b *Branch) SetExpiry(ttl time.Duration, now time.Time, hasChildren bool) error {
	if ttl == 0 {
		b.ExpiresAt, b.TTL = nil, 0
		return nil
	}
	switch {
	case ttl < 0 || ttl > MaxBranchTTL:
		return invalidf("expiry must be within %v", MaxBranchTTL)
	case b.Protected:
		return invalidf("protected branches cannot expire")
	case b.Default:
		return invalidf("the default branch cannot expire")
	case hasChildren:
		return invalidf("branches with children cannot expire")
	}
	at := now.Add(ttl)
	b.ExpiresAt, b.TTL = &at, ttl
	return nil
}

// RenewExpiry recomputes ExpiresAt from TTL after a reset or restore.
func (b *Branch) RenewExpiry(now time.Time) {
	if b.ExpiresAt != nil {
		at := now.Add(b.TTL)
		b.ExpiresAt = &at
	}
}

// CanResetFromParent reports whether Reset from Parent is allowed.
func (b *Branch) CanResetFromParent() error {
	if b.IsRoot() || b.Kind == BranchSchemaOnly {
		return invalidf("branch %s has no parent to reset from", b.ID)
	}
	if b.Kind == BranchAnonymized {
		return invalidf("anonymized branch %s cannot be reset from its parent; create a new anonymized branch", b.ID)
	}
	return nil
}

// RestoreNeedsPreserveName reports whether a restore must keep the old data
// under a backup branch: restoring to the branch's own history, or any
// restore of a branch with children.
func RestoreNeedsPreserveName(target *Branch, sourceBranchID string, hasChildren bool) bool {
	return sourceBranchID == target.ID || hasChildren
}

// BranchRestore is one restore of a branch, recorded with its
// restore_branch Operation: the timeline it creates and the one it
// replaces. The Operation swaps the branch onto NewTimelineID once storage
// has created it. With a backup branch (BackupBranchID set), that branch
// keeps OldTimelineID; without one, the branch's delete_timeline Operation
// deletes it after the swap.
type BranchRestore struct {
	OperationID string
	ProjectID   string
	BranchID    string
	// SourceBranchID is the branch the new timeline branches from, or,
	// for a restore from a snapshot, empty and SourceSnapshotID set: the
	// new timeline then branches from the snapshot's timeline and is
	// detached from it, so the branch becomes a root.
	SourceBranchID   string
	SourceSnapshotID string
	OldTimelineID    pgident.TimelineID
	NewTimelineID    pgident.TimelineID
	// BackupBranchID is reserved when the request asks to keep the old
	// data; the Operation creates the branch with BackupBranchName.
	BackupBranchID   string
	BackupBranchName string
	CreatedAt        time.Time
}

// MaxBranchNameLen is the longest branch name, in characters.
const MaxBranchNameLen = 256

// BackupBranchName is the default name of the branch that keeps a restored
// branch's old data: "{name}_old_{head time}". name is cut at a character
// boundary so the result stays within MaxBranchNameLen.
func BackupBranchName(name string, head time.Time) string {
	suffix := "_old_" + head.UTC().Format(time.RFC3339)
	if r := []rune(name); len(r) > MaxBranchNameLen-len(suffix) {
		name = string(r[:MaxBranchNameLen-len(suffix)])
	}
	return name + suffix
}

// Timeline is an immutable storage object. Branch mode timelines have an
// ancestor; bootstrap timelines (roots, schema-only branches) do not.
type Timeline struct {
	ID                 pgident.TimelineID
	ProjectID          string
	AncestorTimelineID pgident.TimelineID // zero for a root timeline
	// AncestorLsn is the branch point. Zero on a branch-mode timeline
	// means the parent's head; create_timeline records the LSN the
	// pageserver chose.
	AncestorLsn pgident.Lsn
	State       TimelineState
	// Archived is set while storage holds the timeline archived
	// (archival_config); the pageserver then offloads it.
	Archived bool
	// SourceSnapshotID is the snapshot whose data a restore from a
	// snapshot created the timeline with; it stays set after the timeline
	// is detached from the snapshot's.
	SourceSnapshotID string
	// DropSlotsPending requests that the next primary compute on this
	// timeline drop inherited or stale logical replication slots.
	DropSlotsPending bool
	CreatedAt        time.Time
	// DeletedAt is set once delete_timeline (or delete_tenant) removed
	// the timeline from storage.
	DeletedAt *time.Time
}

// OrphanedTimeline is a timeline nothing uses any more that may still
// exist in storage: not deleted, of a live project, no live branch is on
// it, no timeline that is not deleted branches from it, and no unfinished
// restore is creating it. BranchID is a branch that owns it, whose
// delete_timeline Operation deletes it: a deleted branch it was current
// on, a branch a restore replaced it on or created it for, or the source
// branch of a deleted snapshot whose timeline it is (architecture §4.1).
// A live snapshot's timeline has no owner, so it is never an orphan.
type OrphanedTimeline struct {
	Timeline
	BranchID string
}

// TimelineState says whether a timeline exists in storage.
type TimelineState string

const (
	// TimelineCreating: recorded in the metadata store; create_timeline
	// has not created it in storage yet.
	TimelineCreating TimelineState = "creating"
	// TimelineReady: created in storage, AncestorLsn resolved.
	TimelineReady TimelineState = "ready"
)
