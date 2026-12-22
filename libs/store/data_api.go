package store

import (
	"context"
	"slices"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/store/db"
)

func toDataAPI(r db.DataApi) core.DataAPI {
	d := core.DataAPI{
		BranchID:                    r.BranchID.String(),
		ProjectID:                   r.ProjectID.String(),
		Database:                    r.Database,
		ProviderName:                r.ProviderName,
		JWKSURLs:                    slices.Clone(r.JwksUrls),
		JWKS:                        r.Jwks,
		JWTAudience:                 r.JwtAudience,
		JWTAudiences:                slices.Clone(r.JwtAudiences),
		Schemas:                     slices.Clone(r.Schemas),
		AnonRole:                    r.AnonRole,
		MaxRows:                     r.MaxRows,
		SchemaAutoReload:            r.SchemaAutoReload,
		Status:                      core.DataAPIStatus(r.Status),
		Error:                       r.Error,
		Generation:                  r.Generation,
		AuthenticatorVerifier:       r.AuthenticatorVerifier,
		SealedAuthenticatorPassword: r.SealedAuthenticatorPassword,
		AdminVerifier:               r.AdminVerifier,
		SealedAdminPassword:         r.SealedAdminPassword,
		CreatedAt:                   utc(r.CreatedAt),
		UpdatedAt:                   utc(r.UpdatedAt),
	}
	if len(d.JWKSURLs) == 0 {
		d.JWKSURLs = nil
	}
	if len(d.JWTAudiences) == 0 {
		d.JWTAudiences = nil
	}
	return d
}

// GetDataAPI implements core.Tx.
func (t *Tx) GetDataAPI(ctx context.Context, branchID string) (core.DataAPI, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return core.DataAPI{}, err
	}
	r, err := t.q.GetDataAPI(ctx, bid)
	if err != nil {
		return core.DataAPI{}, mapErr(err, "data api of branch %s", branchID)
	}
	return toDataAPI(r), nil
}

// PutDataAPI implements core.Tx.
func (t *Tx) PutDataAPI(ctx context.Context, d *core.DataAPI) error {
	bid, err := parseID("branch", d.BranchID)
	if err != nil {
		return err
	}
	pid, err := parseID("project", d.ProjectID)
	if err != nil {
		return err
	}
	urls := d.JWKSURLs
	if urls == nil {
		urls = []string{}
	}
	auds := d.JWTAudiences
	if auds == nil {
		auds = []string{}
	}
	return mapErr(t.q.PutDataAPI(ctx, db.PutDataAPIParams{
		BranchID: bid, ProjectID: pid, Database: d.Database, ProviderName: d.ProviderName, JwksUrls: urls,
		Jwks: d.JWKS, JwtAudience: d.JWTAudience, JwtAudiences: auds, Schemas: d.Schemas, AnonRole: d.AnonRole, MaxRows: d.MaxRows,
		SchemaAutoReload: d.SchemaAutoReload, Status: string(d.Status), Error: d.Error, Generation: d.Generation,
		AuthenticatorVerifier: d.AuthenticatorVerifier, SealedAuthenticatorPassword: d.SealedAuthenticatorPassword,
		AdminVerifier: d.AdminVerifier, SealedAdminPassword: d.SealedAdminPassword,
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}), "put data api of branch %s", d.BranchID)
}

// SetDataAPIStatus implements core.Tx.
func (t *Tx) SetDataAPIStatus(ctx context.Context, branchID string, generation int64, status core.DataAPIStatus, errMsg string, at time.Time) (bool, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return false, err
	}
	n, err := t.q.SetDataAPIStatus(ctx, db.SetDataAPIStatusParams{
		BranchID: bid, Generation: generation, Status: string(status), Error: errMsg, UpdatedAt: at,
	})
	if err != nil {
		return false, mapErr(err, "set data api status of branch %s", branchID)
	}
	return n == 1, nil
}

// DeleteDataAPI implements core.Tx.
func (t *Tx) DeleteDataAPI(ctx context.Context, branchID string) error {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return err
	}
	return mapErr(t.q.DeleteDataAPI(ctx, bid), "delete data api of branch %s", branchID)
}

// ListDataAPIs implements core.Tx.
func (t *Tx) ListDataAPIs(ctx context.Context, projectID string) ([]core.DataAPI, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListDataAPIs(ctx, pid)
	if err != nil {
		return nil, mapErr(err, "list data apis of project %s", projectID)
	}
	out := make([]core.DataAPI, 0, len(rows))
	for _, r := range rows {
		out = append(out, toDataAPI(r))
	}
	return out, nil
}
