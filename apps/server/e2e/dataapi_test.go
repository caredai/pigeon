package e2e

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/dockertest"
	accessv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1/branchv1connect"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

// withOperations is a mutation's response.
type withOperations interface {
	GetOperations() []*operationv1.Operation
}

// TestDataAPI enables the managed Data API on a project's root branch
// with an Ed25519 JWKS, puts a table behind a row-level security policy on
// auth.user_id(), and checks through the gateway that each of two users'
// JWTs sees only that user's rows, that requests without a valid token
// are refused, that the advisors flag an exposed table without RLS, that
// IP Allow is refused while the Data API is on, and that disabling it
// takes the gateway route away.
func TestDataAPI(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	if s.runtime == runtimeDocker {
		if missing, err := dockertest.MissingImages(ctx, "postgrest/postgrest:v16.7"); err != nil || len(missing) > 0 {
			t.Skipf("postgrest/postgrest:v16.7 is not present locally (%v)", err)
		}
	}
	hc := &http.Client{Timeout: time.Minute}
	token := env("PIGEON_API_TOKEN", "dev-api-token")
	dataAPI := branchv1connect.NewDataAPIServiceClient(connect.NewClient(
		connecthttp.NewTransport(hc, s.api),
		func(next connect.ClientFunc) connect.ClientFunc {
			return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
				ci, ok := connect.CallInfoForClientContext(ctx)
				if !ok {
					ctx, ci = connect.NewClientContext(ctx)
				}
				ci.RequestHeader().Set("Authorization", "Bearer "+token)
				return next(ctx, spec)
			}
		},
	))

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:      proto.String(fmt.Sprintf("e2e-data-api-%d", time.Now().Unix())),
		PgVersion: proto.Int32(int32(integer(t, "PIGEON_E2E_PG_VERSION", 19))),
		Limits:    projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2)}.Build(),
		Defaults: projectv1.ProjectDefaults_builder{
			MinCu: proto.Float64(0.25), MaxCu: proto.Float64(1),
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID, branchID := created.GetProject().GetId(), created.GetBranch().GetId()
	deleted := false
	t.Cleanup(func() {
		if deleted {
			return
		}
		_, err := s.projects.DeleteProject(context.Background(), projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build())
		if err != nil {
			t.Errorf("delete project %s: %v", projectID, err)
		}
	})
	wait := func(what string, res withOperations) {
		t.Helper()
		octx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if err := s.wait(octx, projectID, res.GetOperations(), 200*time.Millisecond); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	wait("project operations", created)
	var uri string
	for _, u := range created.GetConnectionUris() {
		if !u.GetPooled() {
			uri = u.GetUri()
		}
	}

	// An Ed25519 key in a JWKS, as an identity provider publishes it.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwks, _ := json.Marshal(map[string]any{"keys": []any{map[string]string{
		"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig", "kid": "e2e",
		"x": base64.RawURLEncoding.EncodeToString(pub),
	}}})
	en, err := dataAPI.EnableDataAPI(ctx, branchv1.EnableDataAPIRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID),
		ProviderName: proto.String("e2e"), Jwks: jwks, JwtAudience: proto.String("e2e-app"),
	}.Build())
	if err != nil {
		t.Fatalf("enable data api: %v", err)
	}
	wait("enable data api", en)
	got, err := dataAPI.GetDataAPI(ctx, branchv1.GetDataAPIRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID),
	}.Build())
	if err != nil {
		t.Fatal(err)
	}
	d := got.GetDataApi()
	if d.GetStatus() != branchv1.DataAPI_STATUS_READY || d.GetUrl() == "" {
		t.Fatalf("data api after enable: %v", d)
	}
	base := d.GetUrl()
	t.Logf("data api at %s", base)

	// IP Allow is refused while the Data API is on.
	_, err = s.access.SetIPAllowlist(ctx, accessv1.SetIPAllowlistRequest_builder{
		ProjectId: proto.String(projectID),
		Rules:     []*accessv1.IPAllowRule{accessv1.IPAllowRule_builder{Pattern: proto.String("203.0.113.0/24")}.Build()},
	}.Build())
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("IP allowlist with the Data API on: %v, want FailedPrecondition", err)
	}

	owner, _ := s.conn(ctx, t, uri)
	defer func() { _ = owner.Close(ctx) }()
	for _, q := range []string{
		`CREATE TABLE public.todos (
		   id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		   user_id text NOT NULL DEFAULT auth.user_id(),
		   title text NOT NULL)`,
		"ALTER TABLE public.todos ENABLE ROW LEVEL SECURITY",
		"CREATE POLICY own ON public.todos USING (user_id = auth.user_id()) WITH CHECK (user_id = auth.user_id())",
		"GRANT SELECT, INSERT ON public.todos TO authenticated",
		"INSERT INTO public.todos (user_id, title) VALUES ('alice', 'a1'), ('bob', 'b1'), ('bob', 'b2')",
		// An exposed table without RLS, for the advisors.
		"CREATE TABLE public.leaky (id int)",
		"GRANT SELECT ON public.leaky TO anonymous",
	} {
		exec(ctx, t, owner, q)
	}
	rf, err := dataAPI.RefreshDataAPI(ctx, branchv1.RefreshDataAPIRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID),
	}.Build())
	if err != nil {
		t.Fatalf("refresh data api: %v", err)
	}
	wait("refresh data api", rf)

	jwt := func(sub string, key ed25519.PrivateKey) string {
		enc := func(v any) string {
			b, _ := json.Marshal(v)
			return base64.RawURLEncoding.EncodeToString(b)
		}
		in := enc(map[string]string{"alg": "EdDSA", "typ": "JWT", "kid": "e2e"}) + "." + enc(map[string]any{
			"sub": sub, "role": "authenticated", "aud": "e2e-app", "exp": time.Now().Add(10 * time.Minute).Unix(),
		})
		return in + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(in)))
	}
	call := func(method, path, bearer, body string) (int, string) {
		t.Helper()
		// The schema cache reload is asynchronous: retry a missing
		// relation, and the gateway's 503 while PostgREST starts.
		deadline := time.Now().Add(time.Minute)
		for {
			req, _ := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
			if bearer != "" {
				req.Header.Set("Authorization", "Bearer "+bearer)
			}
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := hc.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			retry := resp.StatusCode == http.StatusServiceUnavailable ||
				(resp.StatusCode == http.StatusNotFound && strings.Contains(string(b), "PGRST205"))
			if !retry || time.Now().After(deadline) {
				return resp.StatusCode, string(b)
			}
			time.Sleep(time.Second)
		}
	}
	titles := func(sub string) []string {
		t.Helper()
		code, body := call(http.MethodGet, "/todos?select=title&order=title", jwt(sub, priv), "")
		if code != http.StatusOK {
			t.Fatalf("GET /todos as %s: %d %s", sub, code, body)
		}
		var rows []struct{ Title string }
		if err := json.Unmarshal([]byte(body), &rows); err != nil {
			t.Fatalf("GET /todos as %s: %v: %s", sub, err, body)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Title)
		}
		return out
	}
	if a, b := titles("alice"), titles("bob"); strings.Join(a, ",") != "a1" || strings.Join(b, ",") != "b1,b2" {
		t.Fatalf("rows: alice %v, bob %v", a, b)
	}
	// An insert takes user_id from the token, and the policy refuses
	// someone else's.
	if code, body := call(http.MethodPost, "/todos", jwt("alice", priv), `{"title":"a2"}`); code != http.StatusCreated {
		t.Fatalf("POST /todos as alice: %d %s", code, body)
	}
	if code, body := call(http.MethodPost, "/todos", jwt("alice", priv), `{"title":"x","user_id":"bob"}`); code != http.StatusForbidden {
		t.Fatalf("POST /todos for bob as alice: %d %s, want 403", code, body)
	}
	if a, b := titles("alice"), titles("bob"); strings.Join(a, ",") != "a1,a2" || strings.Join(b, ",") != "b1,b2" {
		t.Fatalf("rows after insert: alice %v, bob %v", a, b)
	}
	// No token: the anonymous role has no grant on todos. A token signed
	// with another key: refused.
	if code, body := call(http.MethodGet, "/todos", "", ""); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("GET /todos anonymously: %d %s", code, body)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	if code, body := call(http.MethodGet, "/todos", jwt("alice", other), ""); code != http.StatusUnauthorized {
		t.Fatalf("GET /todos with a foreign key: %d %s, want 401", code, body)
	}

	adv, err := dataAPI.GetDataAPIAdvisors(ctx, branchv1.GetDataAPIAdvisorsRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID),
	}.Build())
	if err != nil {
		t.Fatalf("advisors: %v", err)
	}
	var leaky, todos bool
	for _, f := range adv.GetFindings() {
		leaky = leaky || (f.GetLint() == "rls_disabled_in_public" && f.GetObject() == "leaky")
		todos = todos || (f.GetLint() == "rls_disabled_in_public" && f.GetObject() == "todos")
	}
	if !leaky || todos {
		t.Fatalf("advisors: %v", adv.GetFindings())
	}

	dis, err := dataAPI.DisableDataAPI(ctx, branchv1.DisableDataAPIRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID),
	}.Build())
	if err != nil {
		t.Fatalf("disable data api: %v", err)
	}
	wait("disable data api", dis)
	// The gateway caches a route for 5 s; a just-deleted Service may also
	// blackhole a pooled keep-alive connection until it times out.
	pollHC := &http.Client{Timeout: 10 * time.Second}
	deadline := time.Now().Add(time.Minute)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/todos", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+jwt("alice", priv))
		resp, err := pollHC.Do(req)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusNotFound && strings.Contains(string(b), "PGRST_GATEWAY") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("GET /todos after disable: %d %s, want 404", resp.StatusCode, string(b))
			}
		} else if time.Now().After(deadline) {
			t.Fatalf("GET /todos after disable: %v", err)
		}
		time.Sleep(time.Second)
	}
	if _, err := s.access.SetIPAllowlist(ctx, accessv1.SetIPAllowlistRequest_builder{
		ProjectId: proto.String(projectID),
		Rules:     []*accessv1.IPAllowRule{accessv1.IPAllowRule_builder{Pattern: proto.String("0.0.0.0/0")}.Build()},
	}.Build()); err != nil {
		t.Fatalf("IP allowlist after disable: %v", err)
	}

	// Deleting the project stops a running PostgREST.
	if _, err := s.access.SetIPAllowlist(ctx, accessv1.SetIPAllowlistRequest_builder{ProjectId: proto.String(projectID)}.Build()); err != nil {
		t.Fatal(err)
	}
	since := time.Now()
	if en, err = dataAPI.EnableDataAPI(ctx, branchv1.EnableDataAPIRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID), Jwks: jwks,
	}.Build()); err != nil {
		t.Fatalf("enable data api again: %v", err)
	}
	wait("enable data api again", en)
	del, err := s.projects.DeleteProject(ctx, projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build())
	if err != nil {
		t.Fatalf("delete project: %v", err)
	}
	deleted = true
	wait("delete project", del)
	if s.runtime == runtimeNeonVM {
		s.dataAPIGone(ctx, t, branchID, time.Minute)
		return
	}
	deadline = time.Now().Add(time.Minute)
	for {
		evs, err := dockertest.ContainerEvents(ctx, since, time.Now(), "pigeon.branch-id="+branchID)
		if err != nil {
			t.Fatalf("docker events: %v", err)
		}
		var started, destroyed bool
		for _, e := range evs {
			// The compute carries the branch label too.
			if !strings.HasPrefix(e.Attributes["name"], "pigeon-data-api-") {
				continue
			}
			started = started || e.Action == "start"
			destroyed = destroyed || e.Action == "destroy"
		}
		if started && destroyed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("PostgREST of branch %s after the project's deletion: events %+v, want start and destroy", branchID, evs)
		}
		time.Sleep(time.Second)
	}
}
