package controltest

import (
	"context"
	"fmt"
	"slices"

	"github.com/caredai/pigeon/libs/core"
)

// CreateAnonymization implements core.Tx.
func (tx *Tx) CreateAnonymization(_ context.Context, a *core.Anonymization) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.anons[a.BranchID]; ok {
		return fmt.Errorf("%w: anonymization of branch %s", core.ErrAlreadyExists, a.BranchID)
	}
	for _, id := range []string{a.BranchID, a.SourceBranchID} {
		if _, ok := tx.st.branches[id]; !ok {
			return fmt.Errorf("%w: branch %s", core.ErrNotFound, id)
		}
	}
	for _, id := range []string{a.InitOperationID, a.OperationID} {
		if _, ok := tx.st.operations[id]; id != "" && !ok { // the store's foreign keys
			return fmt.Errorf("%w: operation %s", core.ErrNotFound, id)
		}
	}
	tx.st.anons[a.BranchID] = cloneAnonymization(*a)
	return nil
}

// GetAnonymization implements core.Tx.
func (tx *Tx) GetAnonymization(_ context.Context, branchID string) (core.Anonymization, error) {
	a, ok := tx.st.anons[branchID]
	if !ok {
		return core.Anonymization{}, fmt.Errorf("%w: anonymization of branch %s", core.ErrNotFound, branchID)
	}
	return cloneAnonymization(a), nil
}

// GetAnonymizationByCompute implements core.Tx.
func (tx *Tx) GetAnonymizationByCompute(_ context.Context, computeID string) (core.Anonymization, error) {
	for _, a := range tx.st.anons {
		if computeID != "" && a.ComputeID == computeID {
			return cloneAnonymization(a), nil
		}
	}
	return core.Anonymization{}, fmt.Errorf("%w: anonymization of compute %s", core.ErrNotFound, computeID)
}

// UpdateAnonymization implements core.Tx.
func (tx *Tx) UpdateAnonymization(_ context.Context, a *core.Anonymization) error {
	if err := tx.write(); err != nil {
		return err
	}
	cur, ok := tx.st.anons[a.BranchID]
	if !ok {
		return fmt.Errorf("%w: anonymization of branch %s", core.ErrNotFound, a.BranchID)
	}
	if (a.FailedAt != nil) != (a.State == core.AnonymizationInitializationError || a.State == core.AnonymizationError) {
		return fmt.Errorf("controltest: anonymization of branch %s: failed_at does not match state %s", a.BranchID, a.State)
	}
	if _, ok := tx.st.operations[a.OperationID]; a.OperationID != "" && !ok {
		return fmt.Errorf("%w: operation %s", core.ErrNotFound, a.OperationID)
	}
	next := cloneAnonymization(*a)
	next.ProjectID, next.SourceBranchID, next.InitOperationID, next.CreatedAt = cur.ProjectID, cur.SourceBranchID, cur.InitOperationID, cur.CreatedAt
	tx.st.anons[a.BranchID] = next
	return nil
}

// cloneAnonymization copies the rules, so a stored value never shares them
// with a caller (the store's JSON column does the same).
func cloneAnonymization(a core.Anonymization) core.Anonymization {
	a.Rules = slices.Clone(a.Rules)
	if a.Rules == nil {
		a.Rules = []core.MaskingRule{}
	}
	return a
}
