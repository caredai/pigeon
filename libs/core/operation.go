// Package core holds Pigeon's domain entities, their state machines, and the
// port interfaces that infrastructure modules implement. It imports nothing
// outside the standard library and Pigeon's pure libraries (computeplan,
// pgident); depguard enforces this.
package core

import (
	"fmt"
	"time"
)

// OperationStatus is the state of an Operation (architecture §4.3).
type OperationStatus string

const (
	OperationScheduling OperationStatus = "scheduling"
	OperationRunning    OperationStatus = "running"
	OperationFinished   OperationStatus = "finished"
	OperationSkipped    OperationStatus = "skipped"
	OperationFailed     OperationStatus = "failed"
	OperationError      OperationStatus = "error"
	OperationCancelling OperationStatus = "cancelling"
	OperationCancelled  OperationStatus = "cancelled"
)

// IsTerminal reports whether s is final: finished and skipped are success,
// failed and cancelled are failure. error is not final: an attempt failed
// and the job runner will retry it (error → running) or give up
// (error → failed). Unfinished Operations (scheduling, running, error,
// cancelling) hold their locks.
func (s OperationStatus) IsTerminal() bool {
	switch s {
	case OperationFinished, OperationSkipped, OperationFailed, OperationCancelled:
		return true
	}
	return false
}

// IsSuccess reports whether s is a successful terminal state.
func (s OperationStatus) IsSuccess() bool {
	return s == OperationFinished || s == OperationSkipped
}

// operationTransitions lists the allowed status changes. Running Operations
// may be retried (error → running) by the job runner, and a handler may find
// mid-run that there is nothing to do (running → skipped); terminal success
// and failure are final. Every unfinished status may go to failed: the
// stuck-operation sweep fails an Operation whose job is gone.
var operationTransitions = map[OperationStatus][]OperationStatus{
	OperationScheduling: {OperationRunning, OperationSkipped, OperationFailed, OperationCancelling, OperationCancelled},
	OperationRunning:    {OperationFinished, OperationSkipped, OperationFailed, OperationError, OperationCancelling},
	OperationError:      {OperationRunning, OperationFailed, OperationCancelled},
	OperationCancelling: {OperationCancelled, OperationFinished, OperationFailed},
}

// CanTransition reports whether an Operation may move from s to next.
func (s OperationStatus) CanTransition(next OperationStatus) bool {
	for _, t := range operationTransitions[s] {
		if t == next {
			return true
		}
	}
	return false
}

// OperationAction is what an Operation does.
type OperationAction string

const (
	ActionCreateTimeline     OperationAction = "create_timeline"
	ActionDeleteTimeline     OperationAction = "delete_timeline"
	ActionStartCompute       OperationAction = "start_compute"
	ActionSuspendCompute     OperationAction = "suspend_compute"
	ActionRestartCompute     OperationAction = "restart_compute"
	ActionApplyConfig        OperationAction = "apply_config"
	ActionRestoreBranch      OperationAction = "restore_branch"
	ActionDetachAncestor     OperationAction = "detach_ancestor"
	ActionArchiveTimeline    OperationAction = "archive_timeline"
	ActionUnarchiveTimeline  OperationAction = "unarchive_timeline"
	ActionTenantConfig       OperationAction = "tenant_config"
	ActionDeleteTenant       OperationAction = "delete_tenant"
	ActionSuspendProject     OperationAction = "suspend_project"
	ActionImportPgdata       OperationAction = "import_pgdata"
	ActionCreateSchemaBranch OperationAction = "create_schema_only_branch"
	ActionCreateSnapshot     OperationAction = "create_snapshot"
	ActionDeleteSnapshot     OperationAction = "delete_snapshot"
	ActionInitAnonymization  OperationAction = "initialize_anonymized_branch"
	ActionAnonymizeBranch    OperationAction = "anonymize_branch"
	// ActionApplyDataAPI converges a branch's Data API to its stored
	// configuration: runs, reconfigures or stops its PostgREST.
	ActionApplyDataAPI OperationAction = "apply_data_api"
)

// Operation is one asynchronous mutation of data-plane state. It doubles as
// the audit log. IDs are UUIDv7 strings; BranchID and EndpointID are empty
// when the Operation does not target one.
type Operation struct {
	ID         string
	ProjectID  string
	BranchID   string
	EndpointID string
	Action     OperationAction
	Status     OperationStatus
	// Error is set on failure, and says why when a failed dependency
	// skipped the Operation.
	Error string
	// DependsOn is an earlier Operation of the same request that this one
	// is pointless without: the job runner skips this Operation if that one
	// failed or was cancelled, and waits while it is unfinished. Empty
	// means none.
	DependsOn string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Transition moves op to next at time now, or returns an error if the
// state machine does not allow it.
func (op *Operation) Transition(next OperationStatus, now time.Time) error {
	if !op.Status.CanTransition(next) {
		return fmt.Errorf("core: operation %s: cannot go from %s to %s", op.ID, op.Status, next)
	}
	op.Status = next
	op.UpdatedAt = now
	return nil
}
