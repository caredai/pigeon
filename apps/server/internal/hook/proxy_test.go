package hook_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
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
	// Unknown neon_* options are ignored; time travel is refused.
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
		t.Errorf("jwks: %d %q", rec.Code, rec.Body)
	}
}
