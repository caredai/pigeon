package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

// Anonymized branches (architecture §4.1, Neon's data anonymization): a
// copy-on-write child of its parent whose personal data is overwritten in
// place by static masking with the PostgreSQL Anonymizer (anon)
// extension. The parent is never touched; only the child's own timeline
// is written. Its computes refuse to start until masking has succeeded.

// AnonymizationState is the masking state of an anonymized branch.
//
//	created ──initialize──▶ initialized ──start──▶ anonymizing ──▶ anonymized
//	   │                         ▲                    │   ▲            │
//	   ▼                         │                    ▼   └──start─────┤
//	initialization_error         └──────────────── error ◀─────────────┘ (start)
//
// initialization_error is final: delete the branch. error and anonymized
// may start again; masking then runs on the branch's already masked data.
type AnonymizationState string

const (
	AnonymizationCreated             AnonymizationState = "created"
	AnonymizationInitialized         AnonymizationState = "initialized"
	AnonymizationInitializationError AnonymizationState = "initialization_error"
	AnonymizationAnonymizing         AnonymizationState = "anonymizing"
	AnonymizationAnonymized          AnonymizationState = "anonymized"
	AnonymizationError               AnonymizationState = "error"
)

// CanStart reports whether masking may start from s.
func (s AnonymizationState) CanStart() bool {
	return s == AnonymizationInitialized || s == AnonymizationAnonymized || s == AnonymizationError
}

// MaxMaskingRules bounds the rules of one branch, MaxMaskingExpressionLen
// one rule's expression.
const (
	MaxMaskingRules         = 1000
	MaxMaskingExpressionLen = 4096
)

// MaskingRule masks one column with either an expression (Function, for
// example anon.dummy_free_email()) or a literal (Value, for example
// 'REDACTED' or NULL), as the anon security label
// "MASKED WITH FUNCTION <Function>" or "MASKED WITH VALUE <Value>". anon
// validates the expression when the label is set: with its default
// anon.restrict_to_trusted_schemas, every function must be in a TRUSTED
// schema (anon) or be one of the pg_catalog functions it trusts.
type MaskingRule struct {
	DatabaseName string `json:"database_name"`
	SchemaName   string `json:"schema_name"`
	TableName    string `json:"table_name"`
	ColumnName   string `json:"column_name"`
	Function     string `json:"masking_function,omitempty"`
	Value        string `json:"masking_value,omitempty"`
}

// Key identifies the column a rule masks.
func (r *MaskingRule) Key() string {
	return strings.Join([]string{r.DatabaseName, r.SchemaName, r.TableName, r.ColumnName}, "\x00")
}

// Label is the anon security label of the rule.
func (r *MaskingRule) Label() string {
	if r.Function != "" {
		return "MASKED WITH FUNCTION " + r.Function
	}
	return "MASKED WITH VALUE " + r.Value
}

// Validate checks the rule's names and that it has exactly one of
// Function and Value.
func (r *MaskingRule) Validate() error {
	for _, f := range []struct{ what, v string }{
		{"database_name", r.DatabaseName},
		{"schema_name", r.SchemaName},
		{"table_name", r.TableName},
		{"column_name", r.ColumnName},
	} {
		if f.v == "" || len(f.v) > 63 || strings.ContainsRune(f.v, 0) {
			return invalidf("masking rule: %s must be 1 to 63 bytes without NUL", f.what)
		}
	}
	switch {
	case (r.Function == "") == (r.Value == ""):
		return invalidf("masking rule for %s.%s.%s: exactly one of masking_function and masking_value is required", r.SchemaName, r.TableName, r.ColumnName)
	case len(r.Function)+len(r.Value) > MaxMaskingExpressionLen:
		return invalidf("masking rule for %s.%s.%s: the expression exceeds %d bytes", r.SchemaName, r.TableName, r.ColumnName, MaxMaskingExpressionLen)
	case strings.ContainsRune(r.Function+r.Value, 0):
		return invalidf("masking rule for %s.%s.%s: the expression contains NUL", r.SchemaName, r.TableName, r.ColumnName)
	}
	return nil
}

// ValidateMaskingRules checks every rule and that no column has two.
func ValidateMaskingRules(rules []MaskingRule) error {
	if len(rules) > MaxMaskingRules {
		return invalidf("at most %d masking rules", MaxMaskingRules)
	}
	seen := make(map[string]bool, len(rules))
	for i := range rules {
		if err := rules[i].Validate(); err != nil {
			return err
		}
		k := rules[i].Key()
		if seen[k] {
			r := &rules[i]
			return invalidf("two masking rules for %s.%s.%s.%s", r.DatabaseName, r.SchemaName, r.TableName, r.ColumnName)
		}
		seen[k] = true
	}
	return nil
}

// Anonymization is the masking state of an anonymized branch. There is
// one per anonymized branch.
type Anonymization struct {
	BranchID  string
	ProjectID string
	// SourceBranchID is the parent the branch was created from.
	SourceBranchID string
	State          AnonymizationState
	// StatusMessage says what the last step did or why it failed.
	StatusMessage string
	// FailedAt is set in initialization_error and error.
	FailedAt *time.Time
	// Rules are the masking rules: as last replaced through the API while
	// RulesPending, otherwise as last read back from the branch's
	// databases (which includes rules set with SECURITY LABEL in SQL).
	Rules []MaskingRule
	// RulesPending is set when the API replaced Rules after the last
	// masking run: the next run makes the databases' anon labels exactly
	// Rules. Without it, the next run keeps the labels as they are.
	RulesPending bool
	// InitOperationID is the initialize_anonymized_branch Operation,
	// OperationID the latest anonymize_branch one (empty before the
	// first).
	InitOperationID string
	OperationID     string
	// ComputeID is the temporary compute of the running step, and
	// RoleVerifier the SCRAM verifier of SchemaRestoreRole on it (the
	// password is never stored). Both are cleared when the step ends.
	ComputeID    string
	RoleVerifier string
	// StartedAt is when masking last started, AnonymizedAt when it last
	// succeeded.
	StartedAt    *time.Time
	AnonymizedAt *time.Time
	// MaskedLsn is where the last successful masking run ended (the WAL
	// flush LSN of its compute): the branch's history from there on holds
	// only masked data, so children, restores and Time Travel may read it
	// at MaskedLsn or later. Invalid before the first run.
	MaskedLsn pgident.Lsn
	CreatedAt time.Time
	UpdatedAt time.Time
}

// PendingOperation returns the Operation the current state waits for:
// initialization in created, masking in anonymizing, none otherwise.
func (a *Anonymization) PendingOperation() string {
	switch a.State {
	case AnonymizationCreated:
		return a.InitOperationID
	case AnonymizationAnonymizing:
		return a.OperationID
	}
	return ""
}

// Settle moves a state whose Operation (op, PendingOperation) ended
// without leaving it, because it was cancelled, skipped after a failed
// dependency or given up by the job runner, to its failure state. It
// reports whether a changed.
func (a *Anonymization) Settle(op *Operation, now time.Time) bool {
	if op == nil || op.ID != a.PendingOperation() || !op.Status.IsTerminal() {
		return false
	}
	msg := op.Error
	if msg == "" {
		msg = fmt.Sprintf("operation %s (%s) ended %s", op.ID, op.Action, op.Status)
	}
	next := AnonymizationError
	if a.State == AnonymizationCreated {
		next = AnonymizationInitializationError
	}
	a.Fail(next, msg, now)
	return true
}

// Fail moves a to state (initialization_error or error) with msg.
func (a *Anonymization) Fail(state AnonymizationState, msg string, now time.Time) {
	a.State, a.StatusMessage, a.FailedAt, a.UpdatedAt = state, msg, &now, now
	a.ComputeID, a.RoleVerifier = "", ""
}

// AnonymizationRuntimeKey names the runtime instance of an anonymized
// branch's temporary compute: "ep-anon-" and 12 hex digits of a hash of
// the branch ID. It is a valid endpoint ID no endpoint has, so the proxy
// never routes to it.
func AnonymizationRuntimeKey(branchID string) string {
	sum := sha256.Sum256([]byte(branchID))
	return "ep-anon-" + hex.EncodeToString(sum[:6])
}

// AnonymizeStats counts what masking did in one database.
type AnonymizeStats struct {
	Tables, Columns int
	// ForeignKeys is the number of foreign keys switched to ON UPDATE
	// CASCADE for the run and restored afterwards.
	ForeignKeys int
	Rows        int64
}

// Anonymizer runs the anon steps of an anonymized branch on its
// temporary compute, as SchemaRestoreRole (libs/neon/anonymize). The
// target is a SchemaLoadTarget: DatabaseOwner owns what the steps create.
type Anonymizer interface {
	// Initialize creates the anon extension in t.Database if it is
	// missing and loads its fake data (anon.init()).
	Initialize(ctx context.Context, t SchemaLoadTarget) error
	// Anonymize masks t.Database in one transaction. With replace, the
	// database's anon column labels become exactly rules (those of
	// t.Database); otherwise the labels stay as they are. It returns the
	// rules in effect, read back from the labels.
	Anonymize(ctx context.Context, t SchemaLoadTarget, rules []MaskingRule, replace bool) ([]MaskingRule, AnonymizeStats, error)
	// SealRole makes t.User a NOLOGIN role without SUPERUSER or
	// password, as the last statement of its own session.
	SealRole(ctx context.Context, t SchemaLoadTarget) error
	// FlushLsn returns the WAL flush LSN of the compute t points at.
	FlushLsn(ctx context.Context, t SchemaLoadTarget) (pgident.Lsn, error)
}
