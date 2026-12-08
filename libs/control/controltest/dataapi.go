package controltest

import (
	"context"
	"slices"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// GetDataAPI implements core.Tx.
func (tx *Tx) GetDataAPI(_ context.Context, branchID string) (core.DataAPI, error) {
	d, ok := tx.st.dataAPIs[branchID]
	if !ok {
		return core.DataAPI{}, notFound("data api of branch", branchID)
	}
	return d, nil
}

// PutDataAPI implements core.Tx.
func (tx *Tx) PutDataAPI(_ context.Context, d *core.DataAPI) error {
	if err := tx.write(); err != nil {
		return err
	}
	if _, ok := tx.st.branches[d.BranchID]; !ok {
		return notFound("branch", d.BranchID)
	}
	v := *d
	v.JWKSURLs = slices.Clone(d.JWKSURLs)
	v.JWKS = slices.Clone(d.JWKS)
	v.Schemas = slices.Clone(d.Schemas)
	if old, ok := tx.st.dataAPIs[d.BranchID]; ok {
		v.CreatedAt = old.CreatedAt
	}
	tx.st.dataAPIs[d.BranchID] = v
	return nil
}

// SetDataAPIStatus implements core.Tx.
func (tx *Tx) SetDataAPIStatus(_ context.Context, branchID string, generation int64, status core.DataAPIStatus, errMsg string, at time.Time) (bool, error) {
	if err := tx.write(); err != nil {
		return false, err
	}
	d, ok := tx.st.dataAPIs[branchID]
	if !ok || d.Generation != generation {
		return false, nil
	}
	d.Status, d.Error, d.UpdatedAt = status, errMsg, at
	tx.st.dataAPIs[branchID] = d
	return true, nil
}

// DeleteDataAPI implements core.Tx.
func (tx *Tx) DeleteDataAPI(_ context.Context, branchID string) error {
	if err := tx.write(); err != nil {
		return err
	}
	delete(tx.st.dataAPIs, branchID)
	return nil
}

// ListDataAPIs implements core.Tx.
func (tx *Tx) ListDataAPIs(_ context.Context, projectID string) ([]core.DataAPI, error) {
	return sortedByID(tx.st.dataAPIs, func(d core.DataAPI) bool { return d.ProjectID == projectID },
		func(d core.DataAPI) string { return d.BranchID }), nil
}
