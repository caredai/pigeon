package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	connect "connectrpc.com/connect/v2"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1/projectv1connect"
)

// restStatus is the google.rpc.Status JSON body Vanguard writes for a
// failed REST call.
type restStatus struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// rest sends a REST/JSON request over HTTP/1.1, as a plain HTTP client
// would. A nil body sends none; key, if set, is the Idempotency-Key.
func (c *clients) rest(t *testing.T, method, path, token, key string, body proto.Message) (int, []byte) {
	t.Helper()
	var raw string
	if body != nil {
		b, err := protojson.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	return c.raw(t, method, path, token, key, raw)
}

// raw is rest with the JSON body as written; "" sends none.
func (c *clients) raw(t *testing.T, method, path, token, key, body string) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, c.url+path, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set(IdempotencyKeyHeader, key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

func wantStatus(t *testing.T, what string, status int, body []byte, wantHTTP int, wantCode connect.Code) {
	t.Helper()
	var st restStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("%s: body %s: %v", what, body, err)
	}
	if status != wantHTTP || st.Code != int(wantCode) || st.Message == "" {
		t.Errorf("%s: %d %s, want %d with code %d", what, status, body, wantHTTP, wantCode)
	}
}

func TestREST(t *testing.T) {
	c := newClients(t, testToken)

	// POST with an Idempotency-Key, then the same request again: the
	// replay returns the stored response and creates nothing.
	status, body := c.rest(t, http.MethodPost, "/v1/projects", testToken, "rest-create-1", createProjectRequest("demo"))
	if status != http.StatusOK {
		t.Fatalf("create: %d %s", status, body)
	}
	var created projectv1.CreateProjectResponse
	if err := protojson.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	pid := created.GetProject().GetId()
	if pid == "" || created.GetProject().GetName() != "demo" || created.GetBranch().GetName() != "main" || len(created.GetOperations()) == 0 {
		t.Fatalf("create: %s", body)
	}
	status, again := c.rest(t, http.MethodPost, "/v1/projects", testToken, "rest-create-1", createProjectRequest("demo"))
	var replayed projectv1.CreateProjectResponse
	if err := protojson.Unmarshal(again, &replayed); status != http.StatusOK || err != nil ||
		replayed.GetProject().GetId() != pid || replayed.GetBranch().GetId() != created.GetBranch().GetId() {
		t.Fatalf("replay: %d %s %v", status, again, err)
	}
	if n, _, _ := c.store.Counts(); n != 1 {
		t.Fatalf("%d projects after the replay, want 1", n)
	}
	// The same key with another request is refused.
	status, body = c.rest(t, http.MethodPost, "/v1/projects", testToken, "rest-create-1", createProjectRequest("other"))
	wantStatus(t, "key reused", status, body, http.StatusBadRequest, connect.CodeInvalidArgument)

	// GET binds the path parameter; the Connect client sees the same.
	status, body = c.rest(t, http.MethodGet, "/v1/projects/"+pid, testToken, "", nil)
	var got projectv1.GetProjectResponse
	if err := protojson.Unmarshal(body, &got); status != http.StatusOK || err != nil || got.GetProject().GetId() != pid {
		t.Fatalf("get: %d %s %v", status, body, err)
	}
	status, body = c.rest(t, http.MethodGet, "/v1/projects?page_size=10", testToken, "", nil)
	var list projectv1.ListProjectsResponse
	if err := protojson.Unmarshal(body, &list); status != http.StatusOK || err != nil || len(list.GetProjects()) != 1 {
		t.Fatalf("list: %d %s %v", status, body, err)
	}

	// Errors carry Vanguard's HTTP status and a google.rpc.Status body.
	status, body = c.rest(t, http.MethodGet, "/v1/projects/0193f0a0-0000-7000-8000-000000000000", testToken, "", nil)
	wantStatus(t, "unknown project", status, body, http.StatusNotFound, connect.CodeNotFound)
	status, body = c.rest(t, http.MethodGet, "/v1/projects/not-a-uuid", testToken, "", nil)
	wantStatus(t, "bad project id", status, body, http.StatusBadRequest, connect.CodeInvalidArgument)
	status, body = c.rest(t, http.MethodGet, "/v1/projects?page_size=5000", testToken, "", nil)
	wantStatus(t, "page size", status, body, http.StatusBadRequest, connect.CodeInvalidArgument)

	// Authentication applies to REST as to every other protocol.
	for _, token := range []string{"", "wrong"} {
		status, body = c.rest(t, http.MethodGet, "/v1/projects/"+pid, token, "", nil)
		wantStatus(t, "token "+token, status, body, http.StatusUnauthorized, connect.CodeUnauthenticated)
		status, body = c.rest(t, http.MethodPost, "/v1/projects", token, "rest-create-2", createProjectRequest("x"))
		wantStatus(t, "create with token "+token, status, body, http.StatusUnauthorized, connect.CodeUnauthenticated)
	}
	if n, _, _ := c.store.Counts(); n != 1 {
		t.Fatalf("%d projects after rejected requests, want 1", n)
	}
}

// TestConnectHTTP1 sends a Connect unary call the way curl would: HTTP/1.1,
// JSON, no Connect-Protocol-Version header. It must reach the Connect
// handler, not the REST transcoder.
func TestConnectHTTP1(t *testing.T) {
	c := newClients(t, testToken)
	status, body := c.rest(t, http.MethodPost, "/"+projectv1connect.ProjectServiceName+"/ListProjects", testToken, "", &projectv1.ListProjectsRequest{})
	var list projectv1.ListProjectsResponse
	if err := protojson.Unmarshal(body, &list); status != http.StatusOK || err != nil {
		t.Fatalf("list: %d %s %v", status, body, err)
	}
	status, _ = c.rest(t, http.MethodPost, "/"+projectv1connect.ProjectServiceName+"/ListProjects", "", "", &projectv1.ListProjectsRequest{})
	if status != http.StatusUnauthorized {
		t.Fatalf("no token: %d, want 401", status)
	}
}
