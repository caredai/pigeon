package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// The managed Data API (architecture §4.7): one PostgREST per branch,
// serving one database through the proxy as core.DataAPIAuthenticatorRole
// and switching to the role a request's JWT names. Service stores the
// configuration and schedules apply_data_api; Computes runs it.

// EnableDataAPIInput configures a branch's Data API. Empty fields take
// Neon's defaults: the branch's only database, the public schema and the
// anonymous role.
type EnableDataAPIInput struct {
	ProjectID string
	BranchID  string
	Database  string
	// ProviderName names the identity provider, for display.
	ProviderName string
	// JWKSURLs (https) and JWKS (an inline public key set) are where the
	// keys that sign the providers' JWTs come from; at least one.
	JWKSURLs []string
	JWKS     []byte
	// JWTAudience, if set, must be the JWT's aud claim.
	JWTAudience string
	// JWTAudiences lists all accepted JWT aud claims (superset of JWTAudience).
	JWTAudiences     []string
	Schemas          []string
	AnonRole         string
	MaxRows          int32
	SchemaAutoReload bool
}

// DataAPIResult is a branch's Data API without its secrets, its REST URL
// and the Operations a change scheduled.
type DataAPIResult struct {
	DataAPI core.DataAPI
	// EndpointID is the read_write endpoint it connects to, empty if the
	// branch has none.
	EndpointID string
	// URL is the REST base URL (…/rest/v1), empty without an endpoint.
	URL        string
	Operations []core.Operation
}

// DataAPIURL returns a Data API's REST base URL under the gateway's base
// URL: <base>/<endpoint_id>/<database>/rest/v1, like Neon's
// https://<endpoint>.apirest.<region>/<database>/rest/v1.
func DataAPIURL(base, endpointID, database string) string {
	if base == "" || endpointID == "" {
		return ""
	}
	return strings.TrimSuffix(base, "/") + "/" + endpointID + "/" + url.PathEscape(database) + "/rest/v1"
}

// errDataAPIUnavailable is returned when the server cannot run Data APIs.
var errDataAPIUnavailable = fmt.Errorf("%w: the Data API is not configured on this server", core.ErrFailedPrecondition)

// errDataAPIWithIPAllow says why the two features exclude each other.
const errDataAPIWithIPAllow = "the Data API and IP Allow are mutually exclusive: PostgREST reaches the database " +
	"through the proxy from Pigeon's network, not from the client's address"

// sealDataAPIPassword generates a role password and seals it to the
// branch and role.
func (s *Service) sealDataAPIPassword(branchID, role string) (verifier string, sealed []byte, err error) {
	pw, verifier, err := s.newSecret()
	if err != nil {
		return "", nil, err
	}
	sealed, err = s.cfg.Secrets.Seal([]byte(pw), core.DataAPISecretAAD(branchID, role))
	if err != nil {
		return "", nil, fmt.Errorf("control: seal data api password: %w", err)
	}
	return verifier, sealed, nil
}

// EnableDataAPI turns on or reconfigures a branch's Data API and
// schedules apply_data_api. The branch needs a read_write endpoint, and
// the project no IP allowlist (FAILED_PRECONDITION). Passwords of an
// enabled Data API are kept; enabling a disabled one makes new ones.
func (s *Service) EnableDataAPI(ctx context.Context, idem Idempotency, in EnableDataAPIInput) (DataAPIResult, error) {
	if s.cfg.DataAPIURL == "" || s.cfg.Secrets == nil || s.cfg.RoleSecret == nil {
		return DataAPIResult{}, errDataAPIUnavailable
	}
	if len(in.Schemas) == 0 {
		in.Schemas = []string{"public"}
	}
	if in.AnonRole == "" {
		in.AnonRole = core.DataAPIAnonymousRole
	}
	authVerifier, authSealed, err := s.sealDataAPIPassword(in.BranchID, core.DataAPIAuthenticatorRole)
	if err != nil {
		return DataAPIResult{}, err
	}
	adminVerifier, adminSealed, err := s.sealDataAPIPassword(in.BranchID, core.DataAPIAdminRole)
	if err != nil {
		return DataAPIResult{}, err
	}
	out, err := mutate(s, ctx, idem, "EnableDataAPI", in, func(tx core.Tx, at time.Time) (DataAPIResult, error) {
		p, b, err := branchForAccess(ctx, tx, in.ProjectID, in.BranchID)
		if err != nil {
			return DataAPIResult{}, err
		}
		rules, err := tx.ListIPAllowRules(ctx, p.ID)
		if err != nil {
			return DataAPIResult{}, err
		}
		if len(rules) > 0 {
			return DataAPIResult{}, fmt.Errorf("%w: %s; clear the project's IP allowlist first", core.ErrFailedPrecondition, errDataAPIWithIPAllow)
		}
		ep, err := readWriteEndpoint(ctx, tx, &b)
		if err != nil {
			return DataAPIResult{}, err
		}
		if ep == nil {
			return DataAPIResult{}, fmt.Errorf("%w: branch %s has no read_write endpoint for the Data API to connect to", core.ErrFailedPrecondition, b.ID)
		}
		dbs, err := tx.ListDatabases(ctx, b.ID)
		if err != nil {
			return DataAPIResult{}, err
		}
		database := in.Database
		if database == "" {
			if len(dbs) != 1 {
				return DataAPIResult{}, invalidf("branch %s has %d databases; name the one the Data API serves", b.ID, len(dbs))
			}
			database = dbs[0].Name
		} else if !slices.ContainsFunc(dbs, func(d core.Database) bool { return d.Name == database }) {
			return DataAPIResult{}, notFoundf("database %s on branch %s", database, b.ID)
		}
		aud := in.JWTAudience
		auds := slices.Clone(in.JWTAudiences)
		if aud == "" && len(auds) > 0 {
			aud = auds[0]
		}
		if aud != "" && !slices.Contains(auds, aud) {
			auds = append([]string{aud}, auds...)
		}
		d := core.DataAPI{
			BranchID: b.ID, ProjectID: p.ID, Database: database, ProviderName: in.ProviderName,
			JWKSURLs: slices.Clone(in.JWKSURLs), JWKS: slices.Clone(in.JWKS), JWTAudience: aud, JWTAudiences: auds,
			Schemas: slices.Clone(in.Schemas), AnonRole: in.AnonRole, MaxRows: in.MaxRows,
			SchemaAutoReload: in.SchemaAutoReload, Status: core.DataAPIProvisioning, Generation: 1,
			AuthenticatorVerifier: authVerifier, SealedAuthenticatorPassword: authSealed,
			AdminVerifier: adminVerifier, SealedAdminPassword: adminSealed, CreatedAt: at, UpdatedAt: at,
		}
		if err := core.ValidateDataAPI(&d); err != nil {
			return DataAPIResult{}, err
		}
		old, err := tx.GetDataAPI(ctx, b.ID)
		switch {
		case err == nil:
			d.Generation, d.CreatedAt = old.Generation+1, old.CreatedAt
			// The admin role lives as long as the row: it holds ADMIN on
			// the roles it created and owns the database setup.
			d.AdminVerifier, d.SealedAdminPassword = old.AdminVerifier, old.SealedAdminPassword
			if old.Enabled() {
				d.AuthenticatorVerifier, d.SealedAuthenticatorPassword = old.AuthenticatorVerifier, old.SealedAuthenticatorPassword
			}
		case !isNotFound(err):
			return DataAPIResult{}, err
		}
		if err := tx.PutDataAPI(ctx, &d); err != nil {
			return DataAPIResult{}, err
		}
		ops, err := s.schedule(ctx, tx, p.ID, newOp(at, p.ID, b.ID, ep.ID, core.ActionApplyDataAPI))
		if err != nil {
			return DataAPIResult{}, err
		}
		return s.dataAPIResult(d, ep, ops), nil
	})
	if err == nil {
		s.invalidate(ctx, core.ProjectChanged(in.ProjectID))
	}
	return out, err
}

// dataAPIResult strips the secrets.
func (s *Service) dataAPIResult(d core.DataAPI, ep *core.Endpoint, ops []core.Operation) DataAPIResult {
	d.AuthenticatorVerifier, d.SealedAuthenticatorPassword, d.AdminVerifier, d.SealedAdminPassword = "", nil, "", nil
	r := DataAPIResult{DataAPI: d, Operations: ops}
	if r.Operations == nil {
		r.Operations = []core.Operation{}
	}
	if ep != nil {
		r.EndpointID = ep.ID
		if d.Enabled() {
			r.URL = DataAPIURL(s.cfg.DataAPIURL, ep.ID, d.Database)
		}
	}
	return r
}

// readWriteEndpoint returns the branch's live read_write endpoint, or nil.
func readWriteEndpoint(ctx context.Context, tx core.Tx, b *core.Branch) (*core.Endpoint, error) {
	eps, err := tx.ListEndpoints(ctx, b.ProjectID, b.ID)
	if err != nil {
		return nil, err
	}
	for _, e := range eps {
		if e.Type == core.EndpointReadWrite {
			return &e, nil
		}
	}
	return nil, nil
}

// GetDataAPI returns a branch's Data API, also a disabled one.
func (s *Service) GetDataAPI(ctx context.Context, projectID, branchID string) (DataAPIResult, error) {
	return read(s, ctx, func(tx core.Tx) (DataAPIResult, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return DataAPIResult{}, err
		}
		b, err := projectBranch(ctx, tx, projectID, branchID)
		if err != nil {
			return DataAPIResult{}, err
		}
		d, err := tx.GetDataAPI(ctx, b.ID)
		if err != nil {
			return DataAPIResult{}, err
		}
		ep, err := readWriteEndpoint(ctx, tx, &b)
		if err != nil {
			return DataAPIResult{}, err
		}
		return s.dataAPIResult(d, ep, nil), nil
	})
}

// DisableDataAPI turns a branch's Data API off: apply_data_api stops its
// PostgREST, and later specs drop the authenticator. NOT_FOUND when it is
// not enabled.
func (s *Service) DisableDataAPI(ctx context.Context, idem Idempotency, projectID, branchID string) (DataAPIResult, error) {
	in := struct{ ProjectID, BranchID string }{projectID, branchID}
	out, err := mutate(s, ctx, idem, "DisableDataAPI", in, func(tx core.Tx, at time.Time) (DataAPIResult, error) {
		return s.changeDataAPI(ctx, tx, projectID, branchID, at, true)
	})
	if err == nil {
		s.invalidate(ctx, core.ProjectChanged(projectID))
	}
	return out, err
}

// RefreshDataAPI schedules apply_data_api for an enabled Data API: it
// fetches the JWKS URLs again and reloads PostgREST's schema cache, for
// example after DDL. NOT_FOUND when it is not enabled.
func (s *Service) RefreshDataAPI(ctx context.Context, idem Idempotency, projectID, branchID string) (DataAPIResult, error) {
	in := struct{ ProjectID, BranchID string }{projectID, branchID}
	return mutate(s, ctx, idem, "RefreshDataAPI", in, func(tx core.Tx, at time.Time) (DataAPIResult, error) {
		return s.changeDataAPI(ctx, tx, projectID, branchID, at, false)
	})
}

func (s *Service) changeDataAPI(ctx context.Context, tx core.Tx, projectID, branchID string, at time.Time, disable bool) (DataAPIResult, error) {
	p, b, err := branchForAccess(ctx, tx, projectID, branchID)
	if err != nil {
		return DataAPIResult{}, err
	}
	d, err := tx.GetDataAPI(ctx, b.ID)
	if err != nil {
		return DataAPIResult{}, err
	}
	if !d.Enabled() {
		return DataAPIResult{}, notFoundf("data api of branch %s is disabled", b.ID)
	}
	if disable {
		d.Status, d.Error, d.Generation, d.UpdatedAt = core.DataAPIDisabled, "", d.Generation+1, at
		if err := tx.PutDataAPI(ctx, &d); err != nil {
			return DataAPIResult{}, err
		}
	}
	ep, err := readWriteEndpoint(ctx, tx, &b)
	if err != nil {
		return DataAPIResult{}, err
	}
	epID := ""
	if ep != nil {
		epID = ep.ID
	}
	ops, err := s.schedule(ctx, tx, p.ID, newOp(at, p.ID, b.ID, epID, core.ActionApplyDataAPI))
	if err != nil {
		return DataAPIResult{}, err
	}
	return s.dataAPIResult(d, ep, ops), nil
}

// dataAPIOps is an apply_data_api per enabled Data API of the project,
// which converges each branch's PostgREST after the project was deleted
// or recovered.
func dataAPIOps(ctx context.Context, tx core.Tx, projectID string, at time.Time) ([]pendingOp, error) {
	apis, err := tx.ListDataAPIs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var ops []pendingOp
	for _, d := range apis {
		if d.Enabled() {
			ops = append(ops, newOp(at, projectID, d.BranchID, "", core.ActionApplyDataAPI))
		}
	}
	return ops, nil
}

// checkNoDataAPI refuses an IP allowlist while a branch of the project has
// an enabled Data API.
func checkNoDataAPI(ctx context.Context, tx core.Tx, projectID string) error {
	apis, err := tx.ListDataAPIs(ctx, projectID)
	if err != nil {
		return err
	}
	for _, d := range apis {
		if d.Enabled() {
			return fmt.Errorf("%w: %s; disable the Data API of branch %s first", core.ErrFailedPrecondition, errDataAPIWithIPAllow, d.BranchID)
		}
	}
	return nil
}

// DataAPIConfig configures how Computes runs Data APIs. Without Runtime
// and Admin, apply_data_api fails.
type DataAPIConfig struct {
	Runtime core.DataAPIRuntime
	Admin   core.DataAPIAdmin
	// Secrets opens the sealed role passwords.
	Secrets core.SecretBox
	// Image is the PostgREST image; empty uses the runtime's default.
	Image string
	// ProxyAddr is the proxy (host:port) as PostgREST instances reach it.
	// PostgREST connects through it, so a request wakes a suspended
	// compute, and picks the endpoint with options=endpoint=<id>.
	ProxyAddr string
	// ProxySSLMode is libpq's sslmode towards the proxy; default
	// "require".
	ProxySSLMode string
	// PublicURL is the gateway's base URL, for PostgREST's OpenAPI
	// output; empty leaves it out.
	PublicURL string
	// FetchJWKS reads a JWKS URL; nil uses a plain HTTPS client.
	FetchJWKS func(ctx context.Context, url string) ([]byte, error)
	// ReadyTimeout bounds the wait for a new PostgREST to be ready;
	// default 90 s.
	ReadyTimeout time.Duration
	// HTTP probes PostgREST's admin server; nil uses a 5 s client.
	HTTP *http.Client
}

// PostgREST's ports in its container or pod.
const (
	PostgRESTPort      = 3000
	PostgRESTAdminPort = 3001
)

// EndpointJWKS returns the enabled Data API of endpointID's branch for the
// proxy's GET endpoints/{endpoint_id}/jwks hook.
func (c *Computes) EndpointJWKS(ctx context.Context, endpointID string) (core.DataAPI, error) {
	var out core.DataAPI
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(ctx, endpointID)
		if err != nil {
			return err
		}
		p, err := tx.GetProject(ctx, ep.ProjectID)
		if err != nil {
			return err
		}
		if err := checkProject(&p); err != nil {
			return err
		}
		d, err := tx.GetDataAPI(ctx, ep.BranchID)
		if err != nil {
			return err
		}
		out = d
		return nil
	})
	return out, err
}

// DataAPIRoles are the Data API's login roles on a branch's computes.
type DataAPIRoles struct {
	// Authenticator is set while the Data API is enabled; the spec lists
	// it in local_proxy_config, so compute_ctl creates it as a plain
	// role.
	Authenticator *core.Role
	// Admin is core.DataAPIAdminRole, a superuser for as long as the
	// branch has a Data API row.
	Admin core.Role
	// ProviderName, JWKSURL and JWTAudience describe the provider in
	// local_proxy_config, which compute_ctl writes but no local_proxy
	// reads; JWKSURL is a placeholder for an inline key set.
	ProviderName string
	JWKSURL      string
	JWTAudience  string
}

// applyDataAPI adds the branch's Data API roles to the compute's
// configuration, and the authenticator to the deleted roles when the Data
// API is disabled.
func applyDataAPI(ctx context.Context, tx core.Tx, out *ComputeConfig) error {
	d, err := tx.GetDataAPI(ctx, out.Branch.ID)
	switch {
	case isNotFound(err):
		return nil
	case err != nil:
		return err
	}
	r := &DataAPIRoles{
		Admin:        core.Role{Name: core.DataAPIAdminRole, SCRAMVerifier: d.AdminVerifier},
		ProviderName: d.ProviderName, JWTAudience: d.JWTAudience,
		JWKSURL: "https://localhost/.well-known/jwks.json",
	}
	if r.ProviderName == "" {
		r.ProviderName = "external"
	}
	if len(d.JWKSURLs) > 0 {
		r.JWKSURL = d.JWKSURLs[0]
	}
	if d.Enabled() {
		r.Authenticator = &core.Role{Name: core.DataAPIAuthenticatorRole, SCRAMVerifier: d.AuthenticatorVerifier}
	} else {
		out.DeletedRoles = append(out.DeletedRoles, core.DataAPIAuthenticatorRole)
	}
	out.DataAPI = r
	return nil
}

// dataAPIState is what apply_data_api reads.
type dataAPIState struct {
	api      core.DataAPI
	project  core.Project
	branch   core.Branch
	endpoint *core.Endpoint
	// gone is set when the Data API, its branch or its project is gone.
	gone bool
}

func (c *Computes) dataAPIState(ctx context.Context, branchID string) (dataAPIState, error) {
	var st dataAPIState
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		st.api, err = tx.GetDataAPI(ctx, branchID)
		if isNotFound(err) {
			st.gone = true
			return nil
		}
		if err != nil {
			return err
		}
		if st.project, err = tx.GetProject(ctx, st.api.ProjectID); err != nil {
			return err
		}
		st.branch, err = tx.GetBranch(ctx, branchID)
		if isNotFound(err) || st.project.IsDeleted() {
			st.gone = true
			return nil
		}
		if err != nil {
			return err
		}
		st.endpoint, err = readWriteEndpoint(ctx, tx, &st.branch)
		return err
	})
	return st, err
}

// setDataAPIStatus records the outcome of an apply of generation gen.
func (c *Computes) setDataAPIStatus(ctx context.Context, branchID string, gen int64, status core.DataAPIStatus, msg string) error {
	return c.store.InTx(ctx, func(tx core.Tx) error {
		_, err := tx.SetDataAPIStatus(ctx, branchID, gen, status, msg, time.Now().UTC())
		return err
	})
}

// handleApplyDataAPI converges a branch's PostgREST to its stored Data
// API (apply_data_api). An enabled one: wake the read_write endpoint, push
// the configuration with the Data API's roles to a compute that was
// already running, prepare the database (libs/neon/dataapi), fetch the
// JWKS URLs, run PostgREST with the result, wait until it is ready and
// reload its schema cache. A disabled or deleted one: stop PostgREST.
// Every step is idempotent, so a retry starts over.
func (c *Computes) handleApplyDataAPI(ctx context.Context, op core.Operation) error {
	rt := c.cfg.DataAPI.Runtime
	if rt == nil || c.cfg.DataAPI.Admin == nil || c.cfg.DataAPI.Secrets == nil {
		return core.FailOperation(fmt.Errorf("control: apply_data_api %s: %w", op.ID, errDataAPIUnavailable))
	}
	st, err := c.dataAPIState(ctx, op.BranchID)
	if err != nil {
		return err
	}
	if st.gone || !st.api.Enabled() {
		if err := rt.StopDataAPI(ctx, op.BranchID); err != nil {
			return fmt.Errorf("control: stop data api of branch %s: %w", op.BranchID, err)
		}
		if !st.gone && st.endpoint != nil {
			// Drop the authenticator now rather than at the next start.
			c.reconfigureActive(ctx, st.endpoint.ID)
		}
		return nil
	}
	err = c.applyDataAPIInstance(ctx, &st)
	if errors.Is(err, core.ErrFailedPrecondition) || errors.Is(err, ErrEndpointDisabled) || errors.Is(err, core.ErrInvalidArgument) {
		err = core.FailOperation(err)
	}
	if err != nil {
		if serr := c.setDataAPIStatus(ctx, st.api.BranchID, st.api.Generation, core.DataAPIFailed, err.Error()); serr != nil {
			c.cfg.Log.WarnContext(ctx, "record data api status", "branch_id", st.api.BranchID, "err", serr)
		}
		return err
	}
	return c.setDataAPIStatus(ctx, st.api.BranchID, st.api.Generation, core.DataAPIReady, "")
}

// reconfigureActive pushes the current configuration to the endpoint's
// compute if it is active; failures only delay the change to the next
// start.
func (c *Computes) reconfigureActive(ctx context.Context, endpointID string) {
	ep, err := c.endpoint(ctx, endpointID)
	if err != nil || ep.State != core.ComputeActive || c.cfg.Configure == nil {
		return
	}
	inst, err := c.runtime.InspectCompute(ctx, ep.ID)
	if err != nil || inst.ComputeID != ep.ComputeID || inst.Phase != core.ComputePhaseRunning {
		return
	}
	cc, err := c.ComputeConfig(ctx, ep.ComputeID)
	if err == nil {
		err = c.cfg.Configure(ctx, inst, cc)
	}
	if err != nil {
		c.cfg.Log.WarnContext(ctx, "reconfigure compute for the data api", "endpoint_id", ep.ID, "err", err)
	}
}

// openDataAPIPassword opens a sealed role password.
func (c *Computes) openDataAPIPassword(d *core.DataAPI, role string, sealed []byte) (string, error) {
	pt, err := c.cfg.DataAPI.Secrets.Open(sealed, core.DataAPISecretAAD(d.BranchID, role))
	if err != nil {
		return "", fmt.Errorf("%w: data api of branch %s: open the %s password: %w", core.ErrFailedPrecondition, d.BranchID, role, err)
	}
	return string(pt), nil
}

// dataAPIDatabase wakes the Data API's endpoint, makes sure its compute
// has the Data API's roles, and returns the admin role's target.
func (c *Computes) dataAPIDatabase(ctx context.Context, st *dataAPIState, configure bool) (core.DataAPIDatabase, error) {
	if st.endpoint == nil {
		return core.DataAPIDatabase{}, fmt.Errorf("%w: branch %s has no read_write endpoint", core.ErrFailedPrecondition, st.branch.ID)
	}
	adminPw, err := c.openDataAPIPassword(&st.api, core.DataAPIAdminRole, st.api.SealedAdminPassword)
	if err != nil {
		return core.DataAPIDatabase{}, err
	}
	w, err := c.WakeCompute(ctx, st.endpoint.ID)
	if err != nil {
		return core.DataAPIDatabase{}, fmt.Errorf("control: wake endpoint %s: %w", st.endpoint.ID, err)
	}
	if configure && !w.Cold && c.cfg.Configure != nil {
		// A compute that started earlier may lack the roles; a cold
		// start pulled the current spec.
		cc, err := c.ComputeConfig(ctx, w.Compute.ComputeID)
		if err != nil {
			return core.DataAPIDatabase{}, err
		}
		if err := c.cfg.Configure(ctx, w.Compute, cc); err != nil {
			return core.DataAPIDatabase{}, fmt.Errorf("control: configure compute %s: %w", w.Compute.ComputeID, err)
		}
	}
	return core.DataAPIDatabase{
		Addr: w.Compute.PostgresAddr, Database: st.api.Database, User: core.DataAPIAdminRole, Password: adminPw,
	}, nil
}

// dataAPISetup is the database setup of d.
func dataAPISetup(d *core.DataAPI) core.DataAPISetup {
	roles := []string{core.DataAPIAnonymousRole, core.DataAPIAuthenticatedRole}
	if !slices.Contains(roles, d.AnonRole) {
		roles = append(roles, d.AnonRole)
	}
	return core.DataAPISetup{Roles: roles, Schemas: slices.Clone(d.Schemas), AutoReload: d.SchemaAutoReload}
}

func (c *Computes) applyDataAPIInstance(ctx context.Context, st *dataAPIState) error {
	d := &st.api
	authPw, err := c.openDataAPIPassword(d, core.DataAPIAuthenticatorRole, d.SealedAuthenticatorPassword)
	if err != nil {
		return err
	}
	target, err := c.dataAPIDatabase(ctx, st, true)
	if err != nil {
		return err
	}
	if err := c.cfg.DataAPI.Admin.SetupDataAPI(ctx, target, dataAPISetup(d)); err != nil {
		return fmt.Errorf("control: set up database %s of branch %s: %w", d.Database, d.BranchID, err)
	}
	jwks, err := c.dataAPIJWKS(ctx, d)
	if err != nil {
		return err
	}
	l := c.postgrestLaunch(d, st.endpoint.ID, authPw, jwks)
	inst, err := c.cfg.DataAPI.Runtime.ApplyDataAPI(ctx, l)
	if err != nil {
		return fmt.Errorf("control: run postgrest for branch %s: %w", d.BranchID, err)
	}
	if err := c.awaitPostgREST(ctx, d.BranchID, inst); err != nil {
		return err
	}
	if err := c.cfg.DataAPI.Runtime.ReloadDataAPISchema(ctx, d.BranchID); err != nil {
		return fmt.Errorf("control: reload postgrest schema cache of branch %s: %w", d.BranchID, err)
	}
	return nil
}

// maxJWKSResponse caps a fetched JWKS.
const maxJWKSResponse = core.MaxDataAPIJWKSBytes

// dataAPIJWKS merges the keys of the JWKS URLs and the inline key set
// into one JSON Web Key Set, PostgREST's jwt-secret.
func (c *Computes) dataAPIJWKS(ctx context.Context, d *core.DataAPI) ([]byte, error) {
	var keys []json.RawMessage
	if len(d.JWKS) > 0 {
		k, err := core.ParsePublicJWKS(d.JWKS)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k...)
	}
	fetch := c.cfg.DataAPI.FetchJWKS
	if fetch == nil {
		fetch = fetchJWKS
	}
	for _, u := range d.JWKSURLs {
		b, err := fetch(ctx, u)
		if err != nil {
			return nil, fmt.Errorf("control: fetch jwks %s: %w", u, err)
		}
		k, err := core.ParsePublicJWKS(b)
		if err != nil {
			return nil, fmt.Errorf("control: jwks %s: %w", u, err)
		}
		keys = append(keys, k...)
	}
	return json.Marshal(map[string][]json.RawMessage{"keys": keys})
}

// fetchJWKS is the default FetchJWKS.
func fetchJWKS(ctx context.Context, u string) ([]byte, error) {
	if !strings.HasPrefix(u, "https://") {
		return nil, errors.New("not an https URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxJWKSResponse+1))
}

// postgrestLaunch is the PostgREST configuration of d
// (https://docs.postgrest.org/en/stable/references/configuration.html).
// The schema cache listener (db-channel) is on only with auto reload: its
// connection never idles, so the compute never suspends. Pool
// connections close after 30 s idle, letting the compute suspend;
// reloads otherwise come from apply_data_api (SIGUSR1).
func (c *Computes) postgrestLaunch(d *core.DataAPI, endpointID, authPw string, jwks []byte) core.DataAPILaunch {
	sslmode := c.cfg.DataAPI.ProxySSLMode
	if sslmode == "" {
		sslmode = "require"
	}
	q := url.Values{}
	q.Set("sslmode", sslmode)
	q.Set("options", "endpoint="+endpointID)
	q.Set("application_name", "pigeon_data_api")
	dbURI := (&url.URL{
		Scheme: "postgres", User: url.UserPassword(core.DataAPIAuthenticatorRole, authPw),
		Host: c.cfg.DataAPI.ProxyAddr, Path: "/" + d.Database, RawQuery: q.Encode(),
	}).String()
	cfg := map[string]string{
		"db-schemas":           strings.Join(d.Schemas, ","),
		"db-anon-role":         d.AnonRole,
		"db-channel-enabled":   strconv.FormatBool(d.SchemaAutoReload),
		"db-config":            "false",
		"db-pool":              "10",
		"db-pool-max-idletime": "30",
		"jwt-role-claim-key":   ".role",
		"server-port":          strconv.Itoa(PostgRESTPort),
		"admin-server-port":    strconv.Itoa(PostgRESTAdminPort),
		"log-level":            "warn",
	}
	if d.MaxRows > 0 {
		cfg["db-max-rows"] = strconv.Itoa(int(d.MaxRows))
	}
	if d.JWTAudience != "" {
		cfg["jwt-aud"] = d.JWTAudience
	}
	if auds := d.EffectiveAudiences(); len(auds) > 1 {
		cfg["jwt-aud"] = strings.Join(auds, ",")
	}
	if u := DataAPIURL(c.cfg.DataAPI.PublicURL, endpointID, d.Database); u != "" {
		cfg["openapi-server-proxy-uri"] = u
	}
	return core.DataAPILaunch{
		ProjectID: d.ProjectID, BranchID: d.BranchID, Image: c.cfg.DataAPI.Image, Config: cfg,
		Secrets: map[string]string{"db-uri": dbURI, "jwt-secret": string(jwks)},
	}
}

// awaitPostgREST waits until the branch's PostgREST answers /ready on its
// admin server: it has connected and loaded its schema cache.
func (c *Computes) awaitPostgREST(ctx context.Context, branchID string, inst core.DataAPIInstance) error {
	timeout := c.cfg.DataAPI.ReadyTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	hc := c.cfg.DataAPI.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(c.cfg.PollInterval * 5)
	defer tick.Stop()
	last := "not started"
	for {
		if inst.Phase == core.ComputePhaseFailed {
			return fmt.Errorf("control: postgrest of branch %s failed: %s", branchID, inst.Error)
		}
		if inst.AdminAddr != "" {
			ok, msg := probeReady(ctx, hc, inst.AdminAddr)
			if ok {
				return nil
			}
			last = msg
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("control: postgrest of branch %s is not ready after %s: %s", branchID, timeout, last)
		case <-tick.C:
		}
		var err error
		if inst, err = c.cfg.DataAPI.Runtime.InspectDataAPI(ctx, branchID); err != nil && !isNotFound(err) {
			last = err.Error()
		}
	}
}

func probeReady(ctx context.Context, hc *http.Client, addr string) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/ready", nil)
	if err != nil {
		return false, err.Error()
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return false, "/ready: " + resp.Status
	}
	return true, ""
}

// DataAPIAdvisors runs the security advisor lints over the exposed
// schemas of a branch's Data API, waking its endpoint. NOT_FOUND without
// a Data API, FAILED_PRECONDITION while it is first provisioning.
func (c *Computes) DataAPIAdvisors(ctx context.Context, projectID, branchID string) ([]core.AdvisorFinding, error) {
	if c.cfg.DataAPI.Admin == nil || c.cfg.DataAPI.Secrets == nil {
		return nil, errDataAPIUnavailable
	}
	st, err := c.dataAPIState(ctx, branchID)
	if err != nil {
		return nil, err
	}
	if st.gone || st.api.ProjectID != projectID {
		return nil, notFoundf("data api of branch %s", branchID)
	}
	if st.api.Status == core.DataAPIProvisioning {
		return nil, fmt.Errorf("%w: the Data API of branch %s is still provisioning", core.ErrFailedPrecondition, branchID)
	}
	if err := checkProject(&st.project); err != nil {
		return nil, fmt.Errorf("%w: %w", core.ErrFailedPrecondition, err)
	}
	target, err := c.dataAPIDatabase(ctx, &st, false)
	if err != nil {
		return nil, err
	}
	return c.cfg.DataAPI.Admin.LintDataAPI(ctx, target, dataAPISetup(&st.api))
}

// ErrDataAPIUnavailable is returned by DataAPITarget when the Data API
// exists but its PostgREST is not running.
var ErrDataAPIUnavailable = errors.New("data api unavailable")

// DataAPITarget resolves a gateway request for database on endpointID to
// its PostgREST (host:port). NOT_FOUND unless the endpoint's branch has an
// enabled Data API for that database; ErrEndpointDisabled for a deleted
// or suspended project.
func (c *Computes) DataAPITarget(ctx context.Context, endpointID, database string) (string, error) {
	addr, _, err := c.DataAPITargetInfo(ctx, endpointID, database)
	return addr, err
}

// DataAPITargetInfo resolves a gateway request for database on endpointID to
// its PostgREST address (host:port) and owning project ID.
func (c *Computes) DataAPITargetInfo(ctx context.Context, endpointID, database string) (addr, projectID string, err error) {
	var branchID string
	err = c.store.ReadTx(ctx, func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(ctx, endpointID)
		if err != nil {
			return err
		}
		if ep.Type != core.EndpointReadWrite {
			return notFoundf("data api on endpoint %s", endpointID)
		}
		p, err := tx.GetProject(ctx, ep.ProjectID)
		if err != nil {
			return err
		}
		if err := checkProject(&p); err != nil {
			return err
		}
		d, err := tx.GetDataAPI(ctx, ep.BranchID)
		if err != nil {
			return err
		}
		if !d.Enabled() || d.Database != database {
			return notFoundf("data api for database %s on endpoint %s", database, endpointID)
		}
		branchID = d.BranchID
		projectID = p.ID
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if c.cfg.DataAPI.Runtime == nil {
		return "", "", ErrDataAPIUnavailable
	}
	inst, err := c.cfg.DataAPI.Runtime.InspectDataAPI(ctx, branchID)
	switch {
	case isNotFound(err):
		return "", "", fmt.Errorf("%w: postgrest of branch %s is not running", ErrDataAPIUnavailable, branchID)
	case err != nil:
		return "", "", err
	case inst.Addr == "":
		// A rolling update keeps Addr while the old pod serves.
		return "", "", fmt.Errorf("%w: postgrest of branch %s is %s", ErrDataAPIUnavailable, branchID, inst.Phase)
	}
	return inst.Addr, projectID, nil
}

// ReapDataAPIs stops PostgREST instances whose Data API is disabled or
// whose branch or project is gone (apply_data_api normally does, but a
// deleted branch schedules none), and reports how many it stopped.
func (c *Computes) ReapDataAPIs(ctx context.Context) (int, error) {
	rt := c.cfg.DataAPI.Runtime
	if rt == nil {
		return 0, nil
	}
	insts, err := rt.ListDataAPIs(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, inst := range insts {
		st, err := c.dataAPIState(ctx, inst.BranchID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !st.gone && st.api.Enabled() {
			continue
		}
		if err := rt.StopDataAPI(ctx, inst.BranchID); err != nil {
			errs = append(errs, fmt.Errorf("stop data api of branch %s: %w", inst.BranchID, err))
			continue
		}
		c.cfg.Log.InfoContext(ctx, "stopped orphaned data api", "branch_id", inst.BranchID, "project_id", inst.ProjectID)
		n++
	}
	return n, errors.Join(errs...)
}

// RefreshDataAPIKeys fetches the JWKS URLs of every ready Data API whose
// PostgREST runs, and schedules apply_data_api (as RefreshDataAPI does)
// for each one whose running configuration no longer matches: the
// identity provider rotated its keys, or the PostgREST configuration
// changed otherwise. A Data API with only an inline key set is left
// alone. A failed fetch keeps the running keys, and a branch another
// Operation holds waits for the next run. It returns how many it
// scheduled.
func (c *Computes) RefreshDataAPIKeys(ctx context.Context, svc *Service) (int, error) {
	rt := c.cfg.DataAPI.Runtime
	if rt == nil || c.cfg.DataAPI.Secrets == nil {
		return 0, nil
	}
	insts, err := rt.ListDataAPIs(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, inst := range insts {
		stale, st, err := c.dataAPIKeysStale(ctx, inst)
		if err != nil {
			c.cfg.Log.WarnContext(ctx, "data api keys not checked", "branch_id", inst.BranchID, "err", err)
			continue
		}
		if !stale {
			continue
		}
		_, err = svc.RefreshDataAPI(ctx, Idempotency{}, st.api.ProjectID, st.api.BranchID)
		switch {
		case errors.Is(err, ErrLocked), isNotFound(err):
			continue
		case err != nil:
			errs = append(errs, fmt.Errorf("refresh data api of branch %s: %w", inst.BranchID, err))
			continue
		}
		c.cfg.Log.InfoContext(ctx, "data api keys changed; refreshing", "branch_id", inst.BranchID, "project_id", st.api.ProjectID)
		n++
	}
	return n, errors.Join(errs...)
}

// dataAPIKeysStale reports whether inst runs another configuration than
// its ready Data API would get now.
func (c *Computes) dataAPIKeysStale(ctx context.Context, inst core.DataAPIInstance) (bool, dataAPIState, error) {
	st, err := c.dataAPIState(ctx, inst.BranchID)
	if err != nil || st.gone || st.api.Status != core.DataAPIReady || len(st.api.JWKSURLs) == 0 || st.endpoint == nil {
		return false, st, err
	}
	authPw, err := c.openDataAPIPassword(&st.api, core.DataAPIAuthenticatorRole, st.api.SealedAuthenticatorPassword)
	if err != nil {
		return false, st, err
	}
	jwks, err := c.dataAPIJWKS(ctx, &st.api)
	if err != nil {
		return false, st, err
	}
	l := c.postgrestLaunch(&st.api, st.endpoint.ID, authPw, jwks)
	return l.Hash() != inst.ConfigHash, st, nil
}
