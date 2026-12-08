package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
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
