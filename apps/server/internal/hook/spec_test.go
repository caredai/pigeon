package hook_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/pgident"
)

func specPath(computeID string) string { return "/compute/api/v2/computes/" + computeID + "/spec" }

func TestSpecPull(t *testing.T) {
	e := newEnv(t, nil, nil)
	w, err := e.cpu.WakeCompute(context.Background(), e.proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := w.Compute.ComputeID
	launches := e.rt.Launches()
	if len(launches) != 1 || launches[0].SpecToken == "" {
		t.Fatalf("launches: %+v", launches)
	}

	// The token the runtime handed the compute is accepted.
	rec := e.get(specPath(id), launches[0].SpecToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	resp := decode[computespec.ConfigResponse](t, rec)
	s := resp.Spec
	if resp.Status != computespec.StatusAttached || s == nil {
		t.Fatalf("response: %+v", resp)
	}
	if *s.EndpointID != e.proj.Endpoint.ID || *s.ProjectID != e.proj.Project.ID || *s.BranchID != e.proj.Branch.ID ||
		*s.TenantID != e.proj.Project.TenantID || *s.TimelineID != e.proj.Branch.CurrentTimelineID {
		t.Errorf("identity: %+v", s)
	}
	if s.Mode.Kind != computespec.ModePrimary || len(s.SafekeeperConnstrings) != 3 || s.PageserverConnectionInfo == nil {
		t.Errorf("storage: mode %v safekeepers %v pageservers %+v", s.Mode, s.SafekeeperConnstrings, s.PageserverConnectionInfo)
	}
	if len(s.Cluster.Roles) != 1 || s.Cluster.Roles[0].Name != "owner" || s.Cluster.Roles[0].EncryptedPassword == nil ||
		len(s.Cluster.Databases) != 1 || s.Cluster.Databases[0].Owner != "owner" {
		t.Errorf("cluster: %+v", s.Cluster)
	}
	if s.PgbouncerSettings["pool_mode"] != "transaction" || s.SuspendTimeoutSeconds != 300 {
		t.Errorf("settings: pgbouncer %v suspend %d", s.PgbouncerSettings, s.SuspendTimeoutSeconds)
	}
	var jwks crypto.JWKS
	if err := json.Unmarshal(resp.ComputeCtlConfig.JWKS, &jwks); err != nil || len(jwks.Keys) != 1 || jwks.Keys[0].Kid != e.signer.KeyID() {
		t.Errorf("jwks: %s %v", resp.ComputeCtlConfig.JWKS, err)
	}

	now := time.Now()
	other, _ := e.signer.SpecToken("compute-other", now, time.Hour)
	ctlTok, _ := e.signer.ComputeToken(id, now, time.Hour)
	expired, _ := e.signer.SpecToken(id, now.Add(-2*time.Hour), time.Hour)
	for name, tok := range map[string]string{
		"no token": "", "other compute": other, "compute_ctl audience": ctlTok, "expired": expired, "garbage": "x.y.z",
	} {
		if rec := e.get(specPath(id), tok); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d", name, rec.Code)
		}
	}

	// A compute that is not the endpoint's current one gets 404, which
	// compute_ctl does not retry.
	stale, _ := e.signer.SpecToken("compute-stale", now, time.Hour)
	if rec := e.get(specPath("compute-stale"), stale); rec.Code != http.StatusNotFound {
		t.Errorf("stale compute: %d", rec.Code)
	}
}

func TestSpecPullFailures(t *testing.T) {
	tok := func(e *env, id string) string {
		s, _ := e.signer.SpecToken(id, time.Now(), time.Hour)
		return s
	}

	// Transient store failures are 503, which compute_ctl retries.
	e := newEnv(t, stub{err: errors.New("connection reset")}, nil)
	if rec := e.get(specPath("compute-1"), tok(e, "compute-1")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("store failure: %d", rec.Code)
	}

	e = newEnv(t, nil, topoFunc(func() (hook.Storage, error) { return hook.Storage{}, errors.New("storcon down") }))
	w, err := e.cpu.WakeCompute(context.Background(), e.proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.get(specPath(w.Compute.ComputeID), tok(e, w.Compute.ComputeID)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("topology failure: %d", rec.Code)
	}

	// A primary without safekeepers cannot get a valid spec.
	e = newEnv(t, nil, hook.StaticTopology{Pageservers: testTopology.Pageservers})
	w, err = e.cpu.WakeCompute(context.Background(), e.proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.get(specPath(w.Compute.ComputeID), tok(e, w.Compute.ComputeID)); rec.Code != http.StatusInternalServerError {
		t.Errorf("invalid spec: %d", rec.Code)
	}
}

type topoFunc func() (hook.Storage, error)

func (f topoFunc) Storage(context.Context, pgident.TenantID, pgident.TimelineID) (hook.Storage, error) {
	return f()
}

// With TenantTokens, every spec carries a "tenant" scope token for the
// project's tenant; a minting failure is transient (503).
func TestSpecPullStorageToken(t *testing.T) {
	var e *env
	mint := func(tenant pgident.TenantID) (string, error) {
		return e.signer.TenantToken(tenant.String(), time.Now(), 0)
	}
	e = newEnv(t, nil, hook.TenantTokens{Topology: testTopology, Mint: func(tenant pgident.TenantID) (string, error) { return mint(tenant) }})
	w, err := e.cpu.WakeCompute(context.Background(), e.proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := w.Compute.ComputeID
	tok, _ := e.signer.SpecToken(id, time.Now(), time.Hour)
	rec := e.get(specPath(id), tok)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	s := decode[computespec.ConfigResponse](t, rec).Spec
	if s == nil || s.StorageAuthToken == nil {
		t.Fatalf("no storage token: %+v", s)
	}
	var c crypto.StorageClaims
	if err := crypto.Verify(*s.StorageAuthToken, crypto.JWKS{Keys: []crypto.JWK{e.signer.JWK()}}, &c); err != nil {
		t.Fatal(err)
	}
	if c != (crypto.StorageClaims{TenantID: e.proj.Project.TenantID.String(), Scope: crypto.ScopeTenant}) {
		t.Errorf("claims %+v", c)
	}

	mint = func(pgident.TenantID) (string, error) { return "", errors.New("no key") }
	if rec := e.get(specPath(id), tok); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("mint failure: %d", rec.Code)
	}
}

func TestSpecInputPrewarm(t *testing.T) {
	e := newEnv(t, nil, nil)
	ctx := context.Background()
	w, err := e.cpu.WakeCompute(ctx, e.proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := testTopology.Storage(ctx, cc.Project.TenantID, cc.Branch.CurrentTimelineID)
	pw := &hook.Prewarm{
		Addr: "endpoint-storage:9993", OffloadInterval: 5 * time.Minute,
		Mint: func(tenant pgident.TenantID, timeline pgident.TimelineID, endpointID string) (string, error) {
			return e.signer.EndpointStorageToken(tenant.String(), timeline.String(), endpointID, time.Now(), time.Hour)
		},
	}

	in, err := hook.SpecInput(&cc, &st, nil)
	if err != nil || in.EndpointStorageAddr != "" || in.Autoprewarm {
		t.Fatalf("without prewarm: %+v %v", in, err)
	}
	if in.DropSubscriptions {
		t.Fatal("root branch drops subscriptions")
	}
	cc.InheritedData = true
	if in, _ := hook.SpecInput(&cc, &st, nil); !in.DropSubscriptions {
		t.Fatal("inherited data keeps subscriptions")
	}
	cc.InheritedData = false
	in, err = hook.SpecInput(&cc, &st, pw)
	if err != nil {
		t.Fatal(err)
	}
	s, err := computespec.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if *s.EndpointStorageAddr != "endpoint-storage:9993" || !s.Autoprewarm || *s.OffloadLFCIntervalSeconds != 300 {
		t.Fatalf("spec: addr %v prewarm %v offload %v", s.EndpointStorageAddr, s.Autoprewarm, s.OffloadLFCIntervalSeconds)
	}
	var c crypto.EndpointStorageClaims
	if err := crypto.Verify(*s.EndpointStorageToken, crypto.JWKS{Keys: []crypto.JWK{e.signer.JWK()}}, &c); err != nil {
		t.Fatal(err)
	}
	if c.TenantID != cc.Project.TenantID.String() || c.TimelineID != cc.Branch.CurrentTimelineID.String() || c.EndpointID != cc.Endpoint.ID || c.ExpiresAt == 0 {
		t.Errorf("claims %+v", c)
	}

	// Replicas neither offload nor prewarm.
	cc.Endpoint.Type = core.EndpointReadOnly
	if in, err = hook.SpecInput(&cc, &st, pw); err != nil || in.EndpointStorageAddr != "" || in.Autoprewarm || in.OffloadLFCIntervalSeconds != 0 {
		t.Fatalf("replica: %+v %v", in, err)
	}

	// A token that cannot be minted fails the spec, so the pull answers 503.
	cc.Endpoint.Type = core.EndpointReadWrite
	pw.Mint = func(pgident.TenantID, pgident.TimelineID, string) (string, error) { return "", errors.New("no key") }
	if _, err := hook.SpecInput(&cc, &st, pw); err == nil {
		t.Fatal("mint failure accepted")
	}

	// The target compute of a schema copy gets the restore role as a
	// superuser, first, and does not prewarm.
	cc.RestoreRole = &core.Role{Name: core.SchemaRestoreRole, SCRAMVerifier: cc.Roles[0].SCRAMVerifier}
	in, err = hook.SpecInput(&cc, &st, pw)
	if err != nil || in.Autoprewarm || in.EndpointStorageAddr != "" {
		t.Fatalf("restore: %+v %v", in, err)
	}
	if s, err = computespec.Build(in); err != nil {
		t.Fatal(err)
	}
	r := s.Cluster.Roles[0]
	if r.Name != core.SchemaRestoreRole || len(r.Options) != 1 || r.Options[0].Name != "SUPERUSER" || r.Options[0].Value != nil ||
		len(s.Cluster.Roles) != len(cc.Roles)+1 {
		t.Fatalf("roles %+v", s.Cluster.Roles)
	}
}

func TestSpecInputStatic(t *testing.T) {
	e := newEnv(t, nil, nil)
	ctx := context.Background()
	w, err := e.cpu.WakeCompute(ctx, e.proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := testTopology.Storage(ctx, cc.Project.TenantID, cc.Branch.CurrentTimelineID)
	pw := &hook.Prewarm{
		Addr: "endpoint-storage:9993",
		Mint: func(pgident.TenantID, pgident.TimelineID, string) (string, error) { return "tok", nil },
	}
	cc.StaticLsn, cc.InheritedData = 0x16B5A50, true
	in, err := hook.SpecInput(&cc, &st, pw)
	if err != nil {
		t.Fatal(err)
	}
	if in.Mode != (computespec.Mode{Kind: computespec.ModeStatic, Lsn: 0x16B5A50}) || in.DropSubscriptions || in.Autoprewarm {
		t.Fatalf("static: %+v", in)
	}
	if _, err := computespec.Build(in); err != nil {
		t.Fatal(err)
	}
}

func TestSpecInputDataAPI(t *testing.T) {
	e := newEnv(t, nil, nil)
	ctx := context.Background()
	w, err := e.cpu.WakeCompute(ctx, e.proj.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := testTopology.Storage(ctx, cc.Project.TenantID, cc.Branch.CurrentTimelineID)
	cc.DataAPI = &control.DataAPIRoles{
		Admin:         core.Role{Name: core.DataAPIAdminRole, SCRAMVerifier: controltest.FakeVerifier},
		Authenticator: &core.Role{Name: core.DataAPIAuthenticatorRole, SCRAMVerifier: controltest.FakeVerifier},
		ProviderName:  "idp", JWKSURL: "https://idp.example/jwks.json", JWTAudience: "app",
	}
	in, err := hook.SpecInput(&cc, &st, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := computespec.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	var admin, auth *computespec.Role
	for i, r := range spec.Cluster.Roles {
		switch r.Name {
		case core.DataAPIAdminRole:
			admin = &spec.Cluster.Roles[i]
		case core.DataAPIAuthenticatorRole:
			auth = &spec.Cluster.Roles[i]
		}
	}
	if admin == nil || len(admin.Options) != 1 || admin.Options[0].Name != "SUPERUSER" || auth == nil || len(auth.Options) != 0 {
		t.Fatalf("roles: %+v", spec.Cluster.Roles)
	}
	lp := spec.LocalProxyConfig
	if lp == nil || len(lp.JWKS) != 1 || lp.JWKS[0].RoleNames[0] != core.DataAPIAuthenticatorRole ||
		lp.JWKS[0].JWKSURL != "https://idp.example/jwks.json" || lp.JWKS[0].JWTAudience == nil || *lp.JWKS[0].JWTAudience != "app" {
		t.Fatalf("local_proxy_config: %+v", lp)
	}

	// Disabled: only the admin stays, and nothing is plain.
	cc.DataAPI.Authenticator = nil
	in, err = hook.SpecInput(&cc, &st, nil)
	if err != nil || len(in.PlainRoles) != 0 || in.JWKS != nil {
		t.Fatalf("disabled: %+v %v", in, err)
	}
}

func TestExtras(t *testing.T) {
	rx := &computespec.RemoteExtSpec{PublicExtensions: []string{"vector"}}
	e := &hook.Extras{RemoteExtensions: rx, PreloadLibraries: []string{"pg_cron"}}
	in := computespec.Input{PgVersion: core.PgVersionGA}
	e.Apply(&in)
	if in.RemoteExtensions != rx || !slices.Equal(in.DefaultPreloadLibraries, []string{"pg_cron"}) {
		t.Errorf("v19 compute: %+v", in)
	}
	in = computespec.Input{PgVersion: core.PgVersionBaseline}
	e.Apply(&in)
	if in.RemoteExtensions != nil || len(in.DefaultPreloadLibraries) != 1 {
		t.Errorf("baseline compute: %+v", in)
	}
	in = computespec.Input{PgVersion: core.PgVersionGA}
	(*hook.Extras)(nil).Apply(&in)
	if in.RemoteExtensions != nil {
		t.Error("nil extras set")
	}
}

func TestWarmPoolSpecPull(t *testing.T) {
	e := newEnv(t, nil, nil)
	warmID := core.WarmComputePrefix + "a1b2c3d4e5f6"
	tok, err := e.signer.SpecToken(warmID, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	rec := e.get(specPath(warmID), tok)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	resp := decode[computespec.ConfigResponse](t, rec)
	if resp.Status != computespec.StatusEmpty || resp.Spec != nil {
		t.Fatalf("warm response = %+v, want StatusEmpty with nil spec", resp)
	}
	var jwks crypto.JWKS
	if err := json.Unmarshal(resp.ComputeCtlConfig.JWKS, &jwks); err != nil || len(jwks.Keys) != 1 {
		t.Errorf("warm JWKS = %s (err=%v)", resp.ComputeCtlConfig.JWKS, err)
	}
}
