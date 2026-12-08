package computectl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

func serve(t *testing.T, status int, body string, check func(*http.Request, []byte)) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if check != nil {
			check(r, b)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &Client{
		BaseURL: srv.URL, ComputeID: "compute-1",
		Token: func(_ context.Context, id string) (string, error) { return "tok-" + id, nil },
	}
}

func TestStatus(t *testing.T) {
	c := serve(t, 200, `{"start_time":"2026-12-07T12:00:00Z","tenant":"t","timeline":"tl","status":"running",
		"last_active":"2026-12-07T12:04:00.000000Z","error":null}`, func(r *http.Request, _ []byte) {
		if r.URL.Path != "/status" || r.Header.Get("Authorization") != "Bearer tok-compute-1" {
			t.Errorf("%s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
	})
	s, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 12, 10, 0, 0, time.UTC)
	if s.Status != StatusRunning || s.IdleFor(now) != 6*time.Minute {
		t.Fatalf("%+v idle %v", s, s.IdleFor(now))
	}
	s.LastActive = nil
	if s.IdleFor(now) != 10*time.Minute {
		t.Fatal("idle since start")
	}
}

func TestTerminate(t *testing.T) {
	c := serve(t, 201, `{"lsn":"0/3000060"}`, func(r *http.Request, _ []byte) {
		if r.Method != "POST" || r.URL.Path != "/terminate" || r.URL.Query().Get("mode") != "fast" {
			t.Errorf("%s %s", r.Method, r.URL)
		}
	})
	lsn, err := c.Terminate(context.Background(), TerminateFast)
	if err != nil || lsn != 0x3000060 {
		t.Fatal(lsn, err)
	}
	c = serve(t, 200, ``, nil) // empty compute: no body
	if lsn, err := c.Terminate(context.Background(), TerminateImmediate); err != nil || lsn.IsValid() {
		t.Fatal(lsn, err)
	}
}

func TestConfigure(t *testing.T) {
	c := serve(t, 412, `{"error":"invalid compute status: init"}`, func(_ *http.Request, b []byte) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil || string(m["spec"]) != `{"format_version":1}` || m["compute_ctl_config"] == nil {
			t.Errorf("body %s", b)
		}
	})
	err := c.Configure(context.Background(), json.RawMessage(`{"format_version":1}`), json.RawMessage(`{"jwks":{"keys":[]}}`))
	if !IsInvalidStatus(err) {
		t.Fatal(err)
	}
}

func TestDatabaseSchema(t *testing.T) {
	c := serve(t, 200, "--\n-- PostgreSQL database dump\n--\n", func(r *http.Request, _ []byte) {
		if r.Method != "GET" || r.URL.Path != "/database_schema" || r.URL.Query().Get("database") != "my db&x" ||
			r.Header.Get("Authorization") != "Bearer tok-compute-1" {
			t.Errorf("%s %s", r.Method, r.URL)
		}
	})
	rc, err := c.DatabaseSchema(context.Background(), "my db&x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !strings.HasPrefix(string(b), "--\n-- PostgreSQL") {
		t.Fatalf("%q", b)
	}

	c = serve(t, 404, `{"error":"database does not exist"}`, nil)
	if _, err := c.DatabaseSchema(context.Background(), "gone"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing database: %v", err)
	}
	c = serve(t, 500, `{"error":"failed to start pg_dump"}`, nil)
	_, err = c.DatabaseSchema(context.Background(), "db")
	var e *Error
	if !errors.As(err, &e) || e.Status != 500 || e.Msg != "failed to start pg_dump" || errors.Is(err, core.ErrNotFound) {
		t.Fatalf("server error: %v", err)
	}
}
