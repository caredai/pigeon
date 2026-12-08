package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

type fakeTargets struct {
	addr  string
	calls atomic.Int32
}

func (f *fakeTargets) DataAPITarget(_ context.Context, ep, db string) (string, error) {
	f.calls.Add(1)
	switch {
	case ep == "ep-off":
		return "", fmt.Errorf("%w: suspended", control.ErrEndpointDisabled)
	case ep == "ep-starting":
		return "", fmt.Errorf("%w: pending", control.ErrDataAPIUnavailable)
	case ep != "ep-a" || db != "my db":
		return "", fmt.Errorf("%w: data api", core.ErrNotFound)
	}
	return f.addr, nil
}

func TestGateway(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"path": r.URL.Path, "query": r.URL.RawQuery, "auth": r.Header.Get("Authorization"),
			"cookie": r.Header.Get("Cookie"), "body": string(body), "method": r.Method,
		})
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	ft := &fakeTargets{addr: u.Host}
	g, err := New(Config{Targets: ft, Prefix: "/data-api/"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	g.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	do := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer jwt")
		req.Header.Set("Cookie", "session=x")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	code, out := do(http.MethodGet, "/data-api/ep-a/my%20db/rest/v1/todos?select=id&done=eq.false", "")
	if code != http.StatusOK || out["path"] != "/todos" || out["query"] != "select=id&done=eq.false" || out["auth"] != "Bearer jwt" || out["cookie"] != "" {
		t.Fatalf("get: %d %v", code, out)
	}
	code, out = do(http.MethodPost, "/data-api/ep-a/my%20db/rest/v1/rpc/f", `{"a":1}`)
	if code != http.StatusOK || out["path"] != "/rpc/f" || out["body"] != `{"a":1}` || out["method"] != "POST" {
		t.Fatalf("post: %d %v", code, out)
	}
	code, out = do(http.MethodGet, "/data-api/ep-a/my%20db/rest/v1", "")
	if code != http.StatusOK || out["path"] != "/" {
		t.Fatalf("root: %d %v", code, out)
	}
	if n := ft.calls.Load(); n != 1 {
		t.Fatalf("targets resolved %d times, want 1 (cached)", n)
	}

	for path, want := range map[string]int{
		"/data-api/ep-a/other/rest/v1/t":    http.StatusNotFound,
		"/data-api/ep-a/my%20db/rest/v2/t":  http.StatusNotFound,
		"/data-api/ep-a":                    http.StatusNotFound,
		"/data-api/ep-off/db/rest/v1/t":     http.StatusForbidden,
		"/data-api/ep-starting/db/rest/v1/": http.StatusServiceUnavailable,
	} {
		if code, out := do(http.MethodGet, path, ""); code != want || out["code"] != "PGRST_GATEWAY" {
			t.Errorf("%s: %d %v, want %d", path, code, out, want)
		}
	}

	upstream.Close()
	if code, _ := do(http.MethodGet, "/data-api/ep-a/my%20db/rest/v1/t", ""); code != http.StatusBadGateway {
		t.Fatalf("upstream down: %d", code)
	}
	// A failed upstream drops the cached route.
	before := ft.calls.Load()
	do(http.MethodGet, "/data-api/ep-a/my%20db/rest/v1/t", "")
	if n := ft.calls.Load(); n != before+1 {
		t.Fatalf("targets resolved %d times after an upstream failure, want %d", n, before+1)
	}
}
