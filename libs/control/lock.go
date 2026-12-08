package control

import (
	"errors"
	"fmt"
	"strings"

	"github.com/caredai/pigeon/libs/core"
)

// ErrLocked means a conflicting Operation on the same project, branch or
// endpoint is still unfinished. The API layer maps it to ABORTED (REST
// 409 Conflict); the client retries with exponential backoff. Errors
// carrying it are *LockedError.
var ErrLocked = errors.New("locked by a running operation")

// LockedError lists the unfinished Operations that block a request.
type LockedError struct {
	Blocking []core.Operation
}

func (e *LockedError) Error() string {
	parts := make([]string, len(e.Blocking))
	for i, op := range e.Blocking {
		parts[i] = fmt.Sprintf("%s (%s)", op.ID, op.Action)
	}
	return fmt.Sprintf("%v: %s", ErrLocked, strings.Join(parts, ", "))
}

// Is makes errors.Is(err, ErrLocked) true.
func (e *LockedError) Is(target error) bool { return target == ErrLocked }

// LockMode is how an Operation holds a resource.
type LockMode uint8

const (
	// Shared means the resource must not be replaced or deleted while the
	// Operation runs.
	Shared LockMode = iota + 1
	// Exclusive means the Operation changes the resource.
	Exclusive
)

// Lock is a lock on one node of the resource tree of a project: the
// project itself (BranchID and EndpointID empty), a branch, or an
// endpoint of a branch.
type Lock struct {
	BranchID   string
	EndpointID string
	Mode       LockMode
}

func (l Lock) depth() int {
	switch {
	case l.BranchID == "":
		return 0
	case l.EndpointID == "":
		return 1
	}
	return 2
}

// related reports whether one lock's node is the other's node or an
// ancestor of it.
func related(a, b Lock) bool {
	if a.BranchID == "" || b.BranchID == "" {
		return true
	}
	if a.BranchID != b.BranchID {
		return false
	}
	return a.EndpointID == "" || b.EndpointID == "" || a.EndpointID == b.EndpointID
}

// Conflicts reports whether two locks in the same project conflict. An
// exclusive lock covers its whole subtree, so it conflicts with every lock
// on its node or below. A shared lock only protects its node from being
// replaced: it conflicts with an exclusive lock on the same node or on an
// ancestor, but not with exclusive locks below it (creating a child of a
// branch does not block starting that branch's compute).
func (l Lock) Conflicts(o Lock) bool {
	if !related(l, o) {
		return false
	}
	switch dl, do := l.depth(), o.depth(); {
	case dl == do:
		return l.Mode == Exclusive || o.Mode == Exclusive
	case dl < do:
		return l.Mode == Exclusive
	default:
		return o.Mode == Exclusive
	}
}

// LocksFor is the conflict matrix: the locks an Operation holds while
// unfinished. parentID is the parent of the branch a create_timeline
// Operation creates (empty for a root branch), or the source branch of a
// restore_branch or create_schema_only_branch Operation when it is not the
// branch itself; other actions ignore it.
//
//	create_timeline, restore_branch,
//	create_schema_only_branch              X branch, S parent/source branch
//	import_pgdata,
//	delete_timeline, detach_ancestor,
//	archive_timeline, unarchive_timeline,
//	initialize_anonymized_branch,
//	anonymize_branch                       X branch
//	create_snapshot, delete_snapshot       S branch (the snapshot's source)
//	start/suspend/restart_compute,
//	apply_config                           X endpoint
//	apply_data_api                         X read_write endpoint, or
//	                                       S branch without one
//	tenant_config                         S project
//	delete_tenant, suspend_project         X project
//
// Unknown actions lock the whole project exclusively.
func LocksFor(op core.Operation, parentID string) []Lock {
	branch := Lock{BranchID: op.BranchID, Mode: Exclusive}
	switch op.Action {
	case core.ActionCreateTimeline, core.ActionRestoreBranch, core.ActionCreateSchemaBranch:
		if parentID != "" && parentID != op.BranchID {
			return []Lock{branch, {BranchID: parentID, Mode: Shared}}
		}
		return []Lock{branch}
	case core.ActionImportPgdata, core.ActionDeleteTimeline,
		core.ActionDetachAncestor, core.ActionArchiveTimeline,
		core.ActionUnarchiveTimeline, core.ActionInitAnonymization, core.ActionAnonymizeBranch:
		if op.BranchID != "" {
			return []Lock{branch}
		}
	case core.ActionStartCompute, core.ActionSuspendCompute, core.ActionRestartCompute, core.ActionApplyConfig:
		if op.BranchID != "" && op.EndpointID != "" {
			return []Lock{{BranchID: op.BranchID, EndpointID: op.EndpointID, Mode: Exclusive}}
		}
	case core.ActionCreateSnapshot, core.ActionDeleteSnapshot:
		if op.BranchID != "" {
			return []Lock{{BranchID: op.BranchID, Mode: Shared}}
		}
	case core.ActionTenantConfig:
		return []Lock{{Mode: Shared}}
	case core.ActionApplyDataAPI:
		// It wakes and reconfigures the read_write endpoint's compute.
		switch {
		case op.BranchID != "" && op.EndpointID != "":
			return []Lock{{BranchID: op.BranchID, EndpointID: op.EndpointID, Mode: Exclusive}}
		case op.BranchID != "":
			return []Lock{{BranchID: op.BranchID, Mode: Shared}}
		}
	}
	return []Lock{{Mode: Exclusive}}
}

// pendingOp is an Operation about to be created, with the parent branch
// its locks need.
type pendingOp struct {
	op       core.Operation
	parentID string
}
