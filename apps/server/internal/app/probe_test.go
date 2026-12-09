package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/pgident"
)

func TestComputeCtlProbe(t *testing.T) {
	signer, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	var status atomic.Value
	status.Store(`{"status":"init"}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var c crypto.ComputeClaims
		if r.URL.Path != "/status" || crypto.Verify(tok, crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}, &c) != nil || c.ComputeID != "compute-1" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(status.Load().(string)))
	}))
	defer srv.Close()

	probe := ComputeCtlProbe(signer, srv.Client())
	inst := core.ComputeInstance{ComputeID: "compute-1", HTTPAddr: strings.TrimPrefix(srv.URL, "http://")}
	ctx := context.Background()
	for _, tc := range []struct {
		body    string
		ready   bool
		failure bool
	}{
		{`{"status":"init"}`, false, false},
		{`{"status":"configuration_pending"}`, false, false},
		{`{"status":"running"}`, true, false},
		{`{"status":"failed","error":"bad spec"}`, false, true},
		{`{"status":"terminated"}`, false, true},
	} {
		status.Store(tc.body)
		ready, err := probe(ctx, inst)
		if ready != tc.ready || (err != nil) != tc.failure {
			t.Errorf("%s: ready %v err %v", tc.body, ready, err)
		}
	}
	// Not reachable yet, or no address: not ready, not failed.
	for _, c := range []core.ComputeInstance{{ComputeID: "compute-1"}, {ComputeID: "compute-1", HTTPAddr: "127.0.0.1:1"}} {
		if ready, err := probe(ctx, c); ready || err != nil {
			t.Errorf("%+v: ready %v err %v", c, ready, err)
		}
	}
	// A token for another compute is refused, which is not readiness.
	if ready, err := probe(ctx, core.ComputeInstance{ComputeID: "compute-2", HTTPAddr: inst.HTTPAddr}); ready || err != nil {
		t.Errorf("other compute: ready %v err %v", ready, err)
	}
}

func TestComputeCtlTerminator(t *testing.T) {
	signer, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var c crypto.ComputeClaims
		if r.Method != http.MethodPost || r.URL.Path != "/terminate" || r.URL.Query().Get("mode") != "fast" ||
			crypto.Verify(tok, crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}, &c) != nil || c.ComputeID != "compute-1" {
			http.Error(w, `{"error":"bad request"}`, http.StatusBadRequest)
			return
		}
		calls.Add(1)
		_, _ = w.Write([]byte(`{"lsn":"0/169AD58"}`))
	}))
	defer srv.Close()

	term := ComputeCtlTerminator(signer, srv.Client())
	addr := strings.TrimPrefix(srv.URL, "http://")
	ctx := context.Background()
	if err := term(ctx, core.ComputeInstance{ComputeID: "compute-1", HTTPAddr: addr}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d", calls.Load())
	}
	if err := term(ctx, core.ComputeInstance{ComputeID: "compute-2", HTTPAddr: addr}); err == nil {
		t.Error("terminate with a refused token succeeded")
	}
	if err := term(ctx, core.ComputeInstance{ComputeID: "compute-1"}); err == nil {
		t.Error("terminate without an address succeeded")
	}
}

func TestComputeCtlActivity(t *testing.T) {
	signer, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	var status atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var c crypto.ComputeClaims
		if r.URL.Path != "/status" || crypto.Verify(tok, crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}, &c) != nil || c.ComputeID != "compute-1" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(status.Load().(string)))
	}))
	defer srv.Close()

	activity := ComputeCtlActivity(signer, srv.Client())
	inst := core.ComputeInstance{ComputeID: "compute-1", HTTPAddr: strings.TrimPrefix(srv.URL, "http://")}
	ctx := context.Background()
	for _, tc := range []struct {
		body string
		want string
	}{
		{`{"status":"running","start_time":"2026-12-07T10:00:00Z","last_active":"2026-12-07T11:00:00Z"}`, "2026-12-07T11:00:00Z"},
		{`{"status":"running","start_time":"2026-12-07T10:00:00Z","last_active":null}`, "2026-12-07T10:00:00Z"},
		{`{"status":"running"}`, ""},
		{`{"status":"terminated","start_time":"2026-12-07T10:00:00Z"}`, ""},
	} {
		status.Store(tc.body)
		got, err := activity(ctx, inst)
		if tc.want == "" {
			if err == nil {
				t.Errorf("%s: no error", tc.body)
			}
			continue
		}
		if err != nil || got.Format(time.RFC3339) != tc.want {
			t.Errorf("%s: %s %v", tc.body, got, err)
		}
	}
	if _, err := activity(ctx, core.ComputeInstance{ComputeID: "compute-1"}); err == nil {
		t.Error("no address")
	}
}

func TestComputeCtlConfigurer(t *testing.T) {
	signer, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	jwks := crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}
	var (
		reply  atomic.Value // "ok", "500", "412" or "412-failed"
		posted atomic.Value
	)
	reply.Store("ok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var c crypto.ComputeClaims
		if crypto.Verify(tok, jwks, &c) != nil || c.ComputeID != "compute-1" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		mode := reply.Load().(string)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/status":
			st := "configuration"
			if mode == "412-failed" {
				st = "failed"
			}
			_, _ = w.Write([]byte(`{"status":"` + st + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/configure":
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
				return
			}
			posted.Store(body)
			switch mode {
			case "500":
				http.Error(w, `{"error":"compute configuration failed"}`, http.StatusInternalServerError)
			case "412", "412-failed":
				http.Error(w, `{"error":"invalid compute status"}`, http.StatusPreconditionFailed)
			default:
				_, _ = w.Write([]byte(`{"status":"running"}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	topo := hook.StaticTopology{
		Pageservers: []computespec.Shard{{PageserverID: 1, LibpqURL: "postgresql://ps:6400"}},
		Safekeepers: []string{"sk:5454"},
	}
	configure, err := ComputeCtlConfigurer(signer, srv.Client(), topo, nil, nil, jwks)
	if err != nil {
		t.Fatal(err)
	}
	verifier := "SCRAM-SHA-256$4096:c2FsdA==$c3RvcmVk:c2VydmVy"
	cc := control.ComputeConfig{
		Project:          core.Project{ID: "proj-1", TenantID: pgident.NewTenantID(), PgVersion: core.PgVersionGA},
		Branch:           core.Branch{ID: "br-1", CurrentTimelineID: pgident.NewTimelineID()},
		Endpoint:         core.Endpoint{ID: "ep-cool-darkness-123456", Type: core.EndpointReadWrite, ComputeID: "compute-1"},
		Roles:            []core.Role{{Name: "alice", SCRAMVerifier: verifier}},
		Databases:        []core.Database{{Name: "app", Owner: "alice"}},
		DeletedRoles:     []string{"bob"},
		DeletedDatabases: []string{"old"},
	}
	inst := core.ComputeInstance{ComputeID: "compute-1", HTTPAddr: strings.TrimPrefix(srv.URL, "http://")}
	ctx := context.Background()
	if err := configure(ctx, inst, cc); err != nil {
		t.Fatal(err)
	}
	body := posted.Load().(map[string]json.RawMessage)
	var spec computespec.Spec
	if err := json.Unmarshal(body["spec"], &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Cluster.Roles) != 1 || *spec.Cluster.Roles[0].EncryptedPassword != verifier ||
		len(spec.DeltaOperations) != 2 || spec.DeltaOperations[1].Name != "bob" {
		t.Errorf("spec: %+v", spec)
	}
	var ctl computespec.ComputeCtlConfig
	if err := json.Unmarshal(body["compute_ctl_config"], &ctl); err != nil || !strings.Contains(string(ctl.JWKS), `"keys"`) {
		t.Errorf("compute_ctl_config: %s %v", body["compute_ctl_config"], err)
	}

	for mode, broken := range map[string]bool{"500": true, "412-failed": true, "412": false} {
		reply.Store(mode)
		err := configure(ctx, inst, cc)
		if err == nil || errors.Is(err, control.ErrComputeBroken) != broken {
			t.Errorf("%s: %v", mode, err)
		}
	}
	if err := configure(ctx, core.ComputeInstance{ComputeID: "compute-1"}, cc); err == nil {
		t.Error("configure without an address succeeded")
	}
}
