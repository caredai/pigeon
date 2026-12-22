package hook_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/cache"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/cplane"
)

func accessPath(endpointish, role string) string {
	return hook.ProxyPrefix + "/get_endpoint_access_control?" + url.Values{
		"session_id": {"s-1"}, "application_name": {"psql"}, "endpointish": {endpointish}, "role": {role},
	}.Encode()
}

func wakePath(endpointish string, opts ...string) string {
	q := url.Values{"session_id": {"s-1"}, "application_name": {"psql"}, "endpointish": {endpointish}}
	for i := 0; i+1 < len(opts); i += 2 {
		q.Set(fmt.Sprintf("options[%s]", opts[i]), opts[i+1])
	}
	return hook.ProxyPrefix + "/wake_compute?" + q.Encode()
}

func TestProxyAuth(t *testing.T) {
	e := newEnv(t, nil, nil)
	ep := e.proj.Endpoint.ID
	for _, path := range []string{accessPath(ep, "owner"), wakePath(ep), hook.ProxyPrefix + "/endpoints/" + ep + "/jwks"} {
		for _, tok := range []string{"", "wrong"} {
			if rec := e.get(path, tok); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s with %q: %d", path, tok, rec.Code)
			}
		}
		if rec := e.get(path, proxyToken); rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestGetEndpointAccessControl(t *testing.T) {
	e := newEnv(t, nil, nil)
	ep := e.proj.Endpoint.ID
	e.store.SetIPAllowRules(e.proj.Project.ID, []core.IPAllowRule{{Pattern: "10.0.0.0/8"}})

	for _, endpointish := range []string{ep, ep + "-pooler"} {
		rec := e.get(accessPath(endpointish, "owner"), proxyToken)
		ac := decode[cplane.AccessControl](t, rec)
		if rec.Code != http.StatusOK || ac.RoleSecret == "" || ac.ProjectID != e.proj.Project.ID ||
			len(ac.AllowedIPs) != 1 || ac.AllowedIPs[0] != "10.0.0.0/8" {
			t.Errorf("%s: %d %+v", endpointish, rec.Code, ac)
		}
	}
	// An unknown role gets an empty secret, which fails authentication.
	if ac := decode[cplane.AccessControl](t, e.get(accessPath(ep, "nobody"), proxyToken)); ac.RoleSecret != "" {
		t.Errorf("unknown role: %+v", ac)
	}
	// Unknown and malformed endpoints are a not-found reason, which the
	// proxy also reads as "no secret".
	for _, endpointish := range []string{"ep-missing-endpoint", "Not_An-Endpoint"} {
		rec := e.get(accessPath(endpointish, "owner"), proxyToken)
		if reason, _ := errorReason(t, rec); rec.Code != http.StatusNotFound || !reason.NotFound() {
			t.Errorf("%s: %d %s", endpointish, rec.Code, reason)
		}
	}
	if rec := e.get(hook.ProxyPrefix+"/get_endpoint_access_control?endpointish="+ep, proxyToken); rec.Code != http.StatusBadRequest {
		t.Errorf("missing role: %d", rec.Code)
	}
}

func TestWakeTimeTravel(t *testing.T) {
	var target control.TimeTravelTarget
	wake := control.Wake{
		Endpoint: core.Endpoint{ID: "ep-demo-123", ProjectID: "p", BranchID: "b"},
		Compute:  core.ComputeInstance{EndpointID: "ep-demo-123-tt-0123456789ab", ComputeID: "compute-tt", PostgresAddr: "10.0.0.9:5432"},
		Cold:     true,
	}
	e := newEnv(t, stub{wake: wake, target: &target}, nil)
	rec := e.get(wakePath("ep-demo-123", "lsn", "0/16B5A50"), proxyToken)
	w := decode[cplane.WakeCompute](t, rec)
	if rec.Code != http.StatusOK || w.Address != "10.0.0.9:5432" || w.Aux.ComputeID != "compute-tt" || target.Lsn != 0x16B5A50 {
		t.Errorf("lsn: %d %+v %+v", rec.Code, w, target)
	}
	rec = e.get(wakePath("ep-demo-123", "timestamp", "2026-12-08T09:00:00Z"), proxyToken)
	if want := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC); rec.Code != http.StatusOK || !target.Timestamp.Equal(want) || target.Lsn != 0 {
		t.Errorf("timestamp: %d %+v", rec.Code, target)
	}
	for name, opts := range map[string][]string{
		"bad lsn":       {"lsn", "nope"},
		"zero lsn":      {"lsn", "0/0"},
		"bad timestamp": {"timestamp", "yesterday"},
		"both":          {"lsn", "0/16B5A50", "timestamp", "2026-12-08T09:00:00Z"},
	} {
		rec := e.get(wakePath("ep-demo-123", opts...), proxyToken)
		if reason, _ := errorReason(t, rec); rec.Code != http.StatusBadRequest || reason != cplane.ReasonWrongLsnOrTimestamp {
			t.Errorf("%s: %d %s", name, rec.Code, reason)
		}
	}
	// The control plane's verdict maps onto the same reason.
	e = newEnv(t, stub{err: fmt.Errorf("%w: too old", control.ErrWrongLsnOrTimestamp)}, nil)
	rec = e.get(wakePath("ep-demo-123", "lsn", "0/1"), proxyToken)
	if reason, _ := errorReason(t, rec); rec.Code != http.StatusBadRequest || reason != cplane.ReasonWrongLsnOrTimestamp {
		t.Errorf("rejected: %d %s", rec.Code, reason)
	}
}

func TestWakeCompute(t *testing.T) {
	e := newEnv(t, nil, nil)
	ep := e.proj.Endpoint.ID

	rec := e.get(wakePath(ep), proxyToken)
	w := decode[cplane.WakeCompute](t, rec)
	if rec.Code != http.StatusOK || w.Address != "10.0.0.1:5432" || w.ServerName != nil ||
		w.Aux.EndpointID != ep || w.Aux.ProjectID != e.proj.Project.ID || w.Aux.BranchID != e.proj.Branch.ID ||
		w.Aux.ComputeID == "" || w.Aux.ColdStartInfo != cplane.ColdStartPoolMiss {
		t.Errorf("cold wake: %d %+v", rec.Code, w)
	}
	rec = e.get(wakePath(ep+"-pooler"), proxyToken)
	pw := decode[cplane.WakeCompute](t, rec)
	if rec.Code != http.StatusOK || pw.Address != "10.0.0.1:6432" || pw.Aux.ColdStartInfo != cplane.ColdStartWarm ||
		pw.Aux.ComputeID != w.Aux.ComputeID {
		t.Errorf("pooled warm wake: %d %+v", rec.Code, pw)
	}
	// Unknown neon_* options are ignored; time travel without a history
	// reader is refused.
	if rec := e.get(wakePath(ep, "application_type", "x"), proxyToken); rec.Code != http.StatusOK {
		t.Errorf("unknown option: %d", rec.Code)
	}
	rec = e.get(wakePath(ep, "lsn", "0/16B5A50"), proxyToken)
	if reason, _ := errorReason(t, rec); rec.Code != http.StatusBadRequest || reason != cplane.ReasonWrongLsnOrTimestamp {
		t.Errorf("time travel: %d %s", rec.Code, reason)
	}
	rec = e.get(wakePath("ep-missing-endpoint"), proxyToken)
	if reason, _ := errorReason(t, rec); rec.Code != http.StatusNotFound || reason != cplane.ReasonEndpointNotFound {
		t.Errorf("unknown endpoint: %d %s", rec.Code, reason)
	}
	if rec := e.get(hook.ProxyPrefix+"/wake_compute?session_id=s", proxyToken); rec.Code != http.StatusBadRequest {
		t.Errorf("missing endpointish: %d", rec.Code)
	}

	// A suspended project is disabled.
	err := e.store.InTx(context.Background(), func(tx core.Tx) error {
		p := e.proj.Project
		p.Limits.Suspended = true
		return tx.UpdateProject(context.Background(), &p)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{wakePath(ep), accessPath(ep, "owner")} {
		rec := e.get(path, proxyToken)
		if reason, retry := errorReason(t, rec); rec.Code != http.StatusNotAcceptable || reason != cplane.ReasonEndpointDisabled || retry != nil {
			t.Errorf("%s suspended: %d %s %v", path, rec.Code, reason, retry)
		}
	}
}

func TestWakeComputeErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		err    error
		code   int
		reason cplane.Reason
		retry  bool
	}{
		{fmt.Errorf("x: %w", control.ErrComputeBusy), http.StatusConflict, cplane.ReasonRunningOperations, true},
		{fmt.Errorf("x: %w", control.ErrComputeNotReady), http.StatusServiceUnavailable, cplane.ReasonUnknown, true},
		{fmt.Errorf("x: %w", core.ErrLimitExceeded), http.StatusLocked, cplane.ReasonActiveEndpointsLimit, false},
		{context.DeadlineExceeded, http.StatusServiceUnavailable, cplane.ReasonUnknown, true},
		{errors.New("database is down"), http.StatusServiceUnavailable, cplane.ReasonUnknown, true},
	} {
		e := newEnv(t, stub{err: tc.err}, nil)
		rec := e.get(wakePath(e.proj.Endpoint.ID), proxyToken)
		reason, retry := errorReason(t, rec)
		if rec.Code != tc.code || reason != tc.reason || (retry != nil) != tc.retry {
			t.Errorf("%v: %d %s retry %v", tc.err, rec.Code, reason, retry)
		}
		// The proxy retries exactly these.
		if got := reason.Retryable() || retry != nil; got != tc.retry {
			t.Errorf("%v: proxy would retry = %v", tc.err, got)
		}
	}

	// A pooled connection to a compute without PgBouncer.
	e := newEnv(t, stub{wake: control.Wake{Compute: core.ComputeInstance{PostgresAddr: "10.0.0.1:5432"}}}, nil)
	if rec := e.get(wakePath(e.proj.Endpoint.ID+"-pooler"), proxyToken); rec.Code != http.StatusBadRequest {
		t.Errorf("no pooler: %d", rec.Code)
	}
}

func TestEndpointJWKS(t *testing.T) {
	e := newEnv(t, nil, nil)
	rec := e.get(hook.ProxyPrefix+"/endpoints/"+e.proj.Endpoint.ID+"/jwks", proxyToken)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"jwks\":[]}\n" {
		t.Errorf("jwks empty: %d %q", rec.Code, rec.Body)
	}

	// Configure a Data API with 2 JWKS URLs and 2 audiences -> 4 proxy entries.
	box, err := crypto.NewEnvelope(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	svc := control.New(e.store, &controltest.Jobs{}, control.Config{
		RegionID: "local", RoleSecret: controltest.RoleSecret(), Secrets: box, DataAPIURL: "https://data.test",
	})
	jwksBytes, _ := json.Marshal(crypto.JWKS{Keys: []crypto.JWK{e.signer.JWK()}})
	if _, err := svc.EnableDataAPI(context.Background(), control.Idempotency{}, control.EnableDataAPIInput{
		ProjectID:    e.proj.Project.ID,
		BranchID:     e.proj.Branch.ID,
		ProviderName: "idp",
		JWKSURLs:     []string{"https://a.example/jwks", "https://b.example/jwks"},
		JWKS:         jwksBytes,
		JWTAudiences: []string{"aud-1", "aud-2"},
		Schemas:      []string{"public"},
		AnonRole:     core.DataAPIAnonymousRole,
		MaxRows:      100,
	}); err != nil {
		t.Fatal(err)
	}
	rec = e.get(hook.ProxyPrefix+"/endpoints/"+e.proj.Endpoint.ID+"/jwks", proxyToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("jwks populated: %d %q", rec.Code, rec.Body)
	}
	var resp cplane.JWKSResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode jwks: %v", err)
	}
	if len(resp.JWKS) != 4 {
		t.Fatalf("got %d jwks entries, want 4: %+v", len(resp.JWKS), resp.JWKS)
	}
	if resp.JWKS[0].JWKSURL != "https://a.example/jwks" || resp.JWKS[0].JWTAudience == nil || *resp.JWKS[0].JWTAudience != "aud-1" {
		t.Errorf("first entry = %+v", resp.JWKS[0])
	}
	if resp.JWKS[3].JWKSURL != "https://b.example/jwks" || resp.JWKS[3].JWTAudience == nil || *resp.JWKS[3].JWTAudience != "aud-2" {
		t.Errorf("last entry = %+v", resp.JWKS[3])
	}
}

// countingComputes counts AccessControl calls.
type countingComputes struct {
	hook.Computes
	calls atomic.Int32
}

func (c *countingComputes) AccessControl(ctx context.Context, endpointID, role string) (control.AccessControl, error) {
	c.calls.Add(1)
	return c.Computes.AccessControl(ctx, endpointID, role)
}

func TestAccessControlCache(t *testing.T) {
	e := newEnv(t, nil, nil)
	counting := &countingComputes{Computes: e.cpu}
	ac := cache.NewAccessCache[control.AccessControl](100, time.Hour, nil)
	h, err := hook.New(hook.Config{
		Computes: counting, Topology: testTopology, JWKS: crypto.JWKS{Keys: []crypto.JWK{e.signer.JWK()}},
		ProxyToken: proxyToken, AccessCache: ac, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.mux = http.NewServeMux()
	h.Register(e.mux)
	svc := control.New(e.store, &controltest.Jobs{}, control.Config{
		RegionID:    "local",
		Invalidator: cache.NewInvalidator(cache.InvalidatorConfig{Targets: []cache.Target{ac}}),
	})
	ep, pid := e.proj.Endpoint.ID, e.proj.Project.ID

	for _, endpointish := range []string{ep, ep + "-pooler", ep} {
		if rec := e.get(accessPath(endpointish, "owner"), proxyToken); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", endpointish, rec.Code)
		}
	}
	if n := counting.calls.Load(); n != 1 {
		t.Fatalf("%d lookups, want 1", n)
	}
	// Suspending the project drops the entry after commit, and the refusal
	// itself is not cached.
	l := e.proj.Project.Limits
	l.Suspended = true
	if _, err := svc.UpdateProject(context.Background(), control.Idempotency{}, control.UpdateProjectInput{ProjectID: pid, Limits: &l}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if rec := e.get(accessPath(ep, "owner"), proxyToken); rec.Code != http.StatusNotAcceptable {
			t.Fatalf("suspended: %d", rec.Code)
		}
	}
	if n := counting.calls.Load(); n != 3 {
		t.Fatalf("%d lookups, want 3", n)
	}
}
