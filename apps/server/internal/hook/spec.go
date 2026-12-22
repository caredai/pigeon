package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/pgident"
)

func marshalJWKS(jwks crypto.JWKS) ([]byte, error) { return json.Marshal(jwks) }

// spec serves compute_ctl's spec pull:
//
//	GET /compute/api/v2/computes/{compute_id}/spec
//	Authorization: Bearer <NEON_CONTROL_PLANE_TOKEN>
//
// Contract: ../neon compute_tools/src/spec.rs (get_spec_from_control_plane,
// do_control_plane_request), checked at neon 9df141174 on 2026-12-07.
// compute_ctl makes 3 attempts 100 ms apart and retries only 502 and 503;
// any other non-200 status is fatal, and so is a 200 whose status is
// "attached" without a spec. So: a bad token is 401, a compute that is not
// the endpoint's current one is 404 (the stale compute exits), and
// transient failures are 503.
//
// The token is a crypto.SpecToken bound to the compute ID; the runtime
// puts it in the compute's environment (core.ComputeLaunch.SpecToken).
func (h *Handler) spec(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	computeID := r.PathValue("compute_id")
	log := h.cfg.Log.With("compute_id", computeID)

	tok, ok := bearer(r)
	if !ok {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	if err := crypto.VerifyComputeToken(tok, h.cfg.JWKS, crypto.SpecAudience, computeID, h.cfg.Now()); err != nil {
		log.WarnContext(ctx, "spec pull: bad token", "err", err)
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	if strings.HasPrefix(computeID, core.WarmComputePrefix) {
		resp := computespec.ConfigResponse{
			Status:           computespec.StatusEmpty,
			ComputeCtlConfig: computespec.ComputeCtlConfig{JWKS: h.jwks},
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			log.WarnContext(ctx, "spec pull: write empty response", "err", err)
			return
		}
		log.InfoContext(ctx, "warm pool compute entered empty state")
		return
	}

	cc, err := h.cfg.Computes.ComputeConfig(ctx, computeID)
	switch {
	case errors.Is(err, core.ErrNotFound):
		log.InfoContext(ctx, "spec pull: not the current compute", "err", err)
		http.Error(w, "unknown compute", http.StatusNotFound)
		return
	case err != nil:
		log.ErrorContext(ctx, "spec pull: compute config", "err", err)
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	st, err := h.cfg.Topology.Storage(ctx, cc.Project.TenantID, cc.Branch.CurrentTimelineID)
	if err != nil {
		log.ErrorContext(ctx, "spec pull: storage topology", "err", err)
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	var spec *computespec.Spec
	in, err := SpecInput(&cc, &st, h.cfg.Prewarm)
	h.cfg.Extras.Apply(&in)
	if err == nil {
		spec, err = computespec.Build(in)
	}
	if err != nil {
		// Bad stored state; retrying will not fix it.
		log.ErrorContext(ctx, "spec pull: build spec", "endpoint_id", cc.Endpoint.ID, "err", err)
		http.Error(w, "cannot build spec", http.StatusInternalServerError)
		return
	}
	resp := computespec.ConfigResponse{
		Spec:             spec,
		Status:           computespec.StatusAttached,
		ComputeCtlConfig: computespec.ComputeCtlConfig{JWKS: h.jwks},
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		log.WarnContext(ctx, "spec pull: write response", "err", err)
		return
	}
	log.InfoContext(ctx, "spec pulled", "endpoint_id", cc.Endpoint.ID)
}

// Extras are the deployment's additions to every compute's spec.
type Extras struct {
	// RemoteExtensions, if set, are offered to the computes of PostgreSQL
	// 19 projects for download on demand.
	RemoteExtensions *computespec.RemoteExtSpec
	// PreloadLibraries are preloaded by every compute whose PostgreSQL
	// version has them (computespec.Input.DefaultPreloadLibraries).
	PreloadLibraries []string
}

// Apply adds e to in. Remote extensions go only to the PostgreSQL version
// the bundles are built for (core.PgVersionGA): the published index is per
// major version, and the v17 baseline has none.
func (e *Extras) Apply(in *computespec.Input) {
	if e == nil {
		return
	}
	if e.RemoteExtensions != nil && in.PgVersion == core.PgVersionGA {
		in.RemoteExtensions = e.RemoteExtensions
	}
	if in.DefaultPreloadLibraries == nil {
		in.DefaultPreloadLibraries = e.PreloadLibraries
	}
}

// SpecInput maps the control-plane state onto computespec.Input. The spec
// pull and apply_config (compute_ctl /configure) send the same spec.
// Deleted roles and databases become delete_role and delete_db delta
// operations on every spec, which compute_ctl applies idempotently.
//
// With pw, a primary offloads its LFC state to endpoint_storage and prewarms
// from it on start (architecture §5.1 item 4). Replicas and static computes
// do neither: a replica's cache follows the primary's, and endpoint_storage
// keys the state by endpoint, so there is nothing of their own to load.
func SpecInput(cc *control.ComputeConfig, st *Storage, pw *Prewarm) (computespec.Input, error) {
	mode := computespec.Mode{Kind: computespec.ModePrimary}
	switch {
	case cc.StaticLsn.IsValid():
		mode = computespec.Mode{Kind: computespec.ModeStatic, Lsn: cc.StaticLsn}
	case cc.Endpoint.Type == core.EndpointReadOnly:
		mode.Kind = computespec.ModeReplica
	}
	roles := make([]computespec.Role, 0, len(cc.Roles)+1)
	if r := cc.RestoreRole; r != nil {
		// compute_ctl creates spec roles as its own superuser and splices
		// options into CREATE ROLE unquoted (compute_tools/src/spec_apply.rs
		// CreateRole, pg_helpers.rs to_pg_option), so this role is a real
		// superuser: the schema load needs one to assign every object to
		// its owner (architecture §4.1).
		roles = append(roles, computespec.Role{
			Name: r.Name, EncryptedPassword: &r.SCRAMVerifier,
			Options: []computespec.GenericOption{{Name: "SUPERUSER"}},
		})
	}
	var plain []string
	var jwks *computespec.JWKSSettings
	if d := cc.DataAPI; d != nil {
		// The Data API's admin prepares the database (libs/neon/dataapi)
		// as a superuser, for the same reason; Pigeon reaches it on the
		// compute directly, never through the proxy. The authenticator,
		// PostgREST's login role, must not bypass RLS: listed in
		// local_proxy_config, compute_ctl creates it as a plain role.
		roles = append(roles, computespec.Role{
			Name: d.Admin.Name, EncryptedPassword: &d.Admin.SCRAMVerifier,
			Options: []computespec.GenericOption{{Name: "SUPERUSER"}},
		})
		if a := d.Authenticator; a != nil {
			roles = append(roles, computespec.Role{Name: a.Name, EncryptedPassword: &a.SCRAMVerifier})
			plain = []string{a.Name}
			jwks = &computespec.JWKSSettings{ID: "pigeon-data-api", ProviderName: d.ProviderName, JWKSURL: d.JWKSURL}
			if d.JWTAudience != "" {
				jwks.JWTAudience = &d.JWTAudience
			}
		}
	}
	for _, r := range cc.Roles {
		roles = append(roles, computespec.Role{Name: r.Name, EncryptedPassword: &r.SCRAMVerifier})
	}
	dbs := make([]computespec.Database, 0, len(cc.Databases))
	for _, d := range cc.Databases {
		dbs = append(dbs, computespec.Database{Name: d.Name, Owner: d.Owner})
	}
	in := computespec.Input{
		ProjectID:               cc.Project.ID,
		BranchID:                cc.Branch.ID,
		EndpointID:              cc.Endpoint.ID,
		TenantID:                cc.Project.TenantID,
		TimelineID:              cc.Branch.CurrentTimelineID,
		Mode:                    mode,
		PgVersion:               cc.Project.PgVersion,
		Pageservers:             st.Pageservers,
		StripeSize:              st.StripeSize,
		Safekeepers:             st.Safekeepers,
		SafekeepersGeneration:   st.SafekeepersGeneration,
		StorageAuthToken:        st.StorageAuthToken,
		Roles:                   roles,
		Databases:               dbs,
		DeleteRoles:             cc.DeletedRoles,
		DeleteDatabases:         cc.DeletedDatabases,
		Settings:                cc.Settings,
		PgBouncer:               cc.PgBouncer,
		SuspendTimeoutSeconds:   cc.SuspendTimeoutSeconds,
		DropSubscriptions:       cc.InheritedData && mode.Kind == computespec.ModePrimary,
		LogsExportHost:          cc.LogsExportHost,
		DefaultPreloadLibraries: cc.Project.PreloadLibraries,
		ExtraPreloadLibraries:   cc.PreloadLibraries,
		PlainRoles:              plain,
		JWKS:                    jwks,
	}
	if pw == nil || pw.Addr == "" || mode.Kind != computespec.ModePrimary || cc.RestoreRole != nil {
		return in, nil
	}
	tok, err := pw.Mint(cc.Project.TenantID, cc.Branch.CurrentTimelineID, cc.Endpoint.ID)
	if err != nil {
		return computespec.Input{}, fmt.Errorf("endpoint_storage token for %s: %w", cc.Endpoint.ID, err)
	}
	in.EndpointStorageAddr, in.EndpointStorageToken = pw.Addr, tok
	in.Autoprewarm = true
	in.OffloadLFCIntervalSeconds = uint64(pw.OffloadInterval / time.Second)
	return in, nil
}

// Prewarm configures LFC state offload and prewarm through endpoint_storage
// (../neon compute_tools/src/compute_prewarm.rs).
type Prewarm struct {
	// Addr is endpoint_storage's host:port as computes reach it.
	Addr string
	// OffloadInterval is how often a primary saves its LFC state; under
	// a second never.
	OffloadInterval time.Duration
	// Mint signs the compute's endpoint_storage token
	// (crypto.Signer.EndpointStorageToken).
	Mint func(tenant pgident.TenantID, timeline pgident.TimelineID, endpointID string) (string, error)
}
