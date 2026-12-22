package hook_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/neon/cplane"
	"github.com/caredai/pigeon/libs/neon/storcon"
)

const proxyToken = "proxy-secret"

var testTopology = hook.StaticTopology{
	Pageservers: []computespec.Shard{{Number: 0, Count: 0, PageserverID: 1, LibpqURL: "postgresql://pageserver:6400"}},
	Safekeepers: []string{"safekeeper-1:5454", "safekeeper-2:5454", "safekeeper-3:5454"},
}

type env struct {
	store  *controltest.Store
	rt     *controltest.Runtime
	svc    *control.Service
	cpu    *control.Computes
	signer *crypto.Signer
	mux    *http.ServeMux
	proj   control.CreateProjectResult
}

func newEnv(t *testing.T, computes hook.Computes, topo hook.Topology) *env {
	t.Helper()
	signer, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	st, rt := controltest.NewStore(), controltest.NewRuntime()
	e := &env{
		store: st, rt: rt, signer: signer,
		svc: control.New(st, &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()}),
		cpu: control.NewComputes(st, rt, control.ComputesConfig{
			SpecURL:      "http://pigeon:8080",
			SpecToken:    func(id string) (string, error) { return signer.SpecToken(id, time.Now(), time.Hour) },
			PollInterval: time.Millisecond,
		}),
	}
	if computes == nil {
		computes = e.cpu
	}
	if topo == nil {
		topo = testTopology
	}
	h, err := hook.New(hook.Config{
		Computes: computes, Topology: topo, JWKS: crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}},
		ProxyToken: proxyToken, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.mux = http.NewServeMux()
	h.Register(e.mux)

	e.proj, err = e.svc.CreateProject(context.Background(), control.Idempotency{}, control.CreateProjectInput{
		Name: "demo", Limits: core.ProjectLimits{MinCU: 0.25, MaxCU: 4, MaxBranches: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.FinishOperations()
	st.SetBranchAccess(e.proj.Branch.ID, []string{"owner"}, []string{"app"})
	return e
}

func (e *env) get(path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Request-ID", "req-1")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	return v
}

// stub is a hook.Computes that fails every call with err, or returns
// wake.
type stub struct {
	err  error
	wake control.Wake
	// target, if set, receives the last WakeTimeTravel target.
	target *control.TimeTravelTarget
}

func (s stub) AccessControl(context.Context, string, string) (control.AccessControl, error) {
	return control.AccessControl{}, s.err
}

func (s stub) WakeCompute(context.Context, string) (control.Wake, error) { return s.wake, s.err }

func (s stub) WakeTimeTravel(_ context.Context, _ string, target control.TimeTravelTarget) (control.Wake, error) {
	if s.target != nil {
		*s.target = target
	}
	return s.wake, s.err
}

func (s stub) ComputeConfig(context.Context, string) (control.ComputeConfig, error) {
	return control.ComputeConfig{}, s.err
}

func (s stub) EndpointJWKS(context.Context, string) (core.DataAPI, error) {
	return core.DataAPI{}, s.err
}

func TestNewChecksConfig(t *testing.T) {
	signer, _ := crypto.GenerateSigner()
	ok := hook.Config{Computes: stub{}, Topology: testTopology, JWKS: crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}, ProxyToken: "x"}
	if _, err := hook.New(ok); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*hook.Config){
		"no computes": func(c *hook.Config) { c.Computes = nil },
		"no topology": func(c *hook.Config) { c.Topology = nil },
		"no keys":     func(c *hook.Config) { c.JWKS = crypto.JWKS{} },
		"no token":    func(c *hook.Config) { c.ProxyToken = "" },
		"storcon without a token": func(c *hook.Config) {
			c.Storcon = &hook.StorconHook{Notifier: control.New(controltest.NewStore(), &controltest.Jobs{}, control.Config{}), Nodes: nodes{}}
		},
	} {
		c := ok
		mod(&c)
		if _, err := hook.New(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// errorReason returns the cplane error reason and retry delay of a
// response.
func errorReason(t *testing.T, rec *httptest.ResponseRecorder) (cplane.Reason, *cplane.RetryInfo) {
	t.Helper()
	e := decode[cplane.Error](t, rec)
	if e.Status == nil || e.Status.Details.ErrorInfo == nil {
		t.Fatalf("error body without reason: %s", rec.Body)
	}
	return e.Status.Details.ErrorInfo.Reason, e.Status.Details.RetryInfo
}

// Middleware wraps every route where it is registered: it sees the route
// pattern, never only the raw path, and also the requests the
// authentication rejects.
func TestMiddlewareWrapsEveryRoute(t *testing.T) {
	e := newEnv(t, nil, nil)
	var patterns []string
	h, err := hook.New(hook.Config{
		Computes: e.cpu, Topology: testTopology, JWKS: crypto.JWKS{Keys: []crypto.JWK{e.signer.JWK()}},
		ProxyToken: proxyToken, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Storcon: &hook.StorconHook{Notifier: e.svc, Nodes: nodes{}, Token: storconToken},
		Middleware: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				patterns = append(patterns, r.Pattern)
				next.ServeHTTP(w, r)
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Register(mux)
	ep := e.proj.Endpoint.ID
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/compute/api/v2/computes/compute-x/spec", nil),
		httptest.NewRequest(http.MethodGet, accessPath(ep, "owner"), nil),
		httptest.NewRequest(http.MethodGet, wakePath(ep), nil),
		httptest.NewRequest(http.MethodGet, hook.ProxyPrefix+"/endpoints/"+ep+"/jwks", nil),
		httptest.NewRequest(http.MethodPut, hook.StorconPrefix+storcon.NotifyAttachPath, strings.NewReader("{}")),
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req) // no token: rejected
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: %d", req.Method, req.URL.Path, rec.Code)
		}
	}
	want := []string{
		"GET /compute/api/v2/computes/{compute_id}/spec",
		"GET " + hook.ProxyPrefix + "/get_endpoint_access_control",
		"GET " + hook.ProxyPrefix + "/wake_compute",
		"GET " + hook.ProxyPrefix + "/endpoints/{endpoint_id}/jwks",
		"PUT " + hook.StorconPrefix + storcon.NotifyAttachPath,
	}
	if !slices.Equal(patterns, want) {
		t.Errorf("patterns %q, want %q", patterns, want)
	}
}
