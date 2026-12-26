package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/crypto"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1/projectv1connect"
)

// fakeJWT accepts "jwt.<subject>.ok" and records the client certificate it
// saw.
type fakeJWT struct {
	mu    sync.Mutex
	certs []string
}

func (f *fakeJWT) Verify(_ context.Context, token string, cert *x509.Certificate) (crypto.PlatformClaims, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cn := ""
	if cert != nil {
		cn = cert.Subject.CommonName
	}
	f.certs = append(f.certs, cn)
	parts := strings.Split(token, ".")
	if parts[0] != "jwt" || parts[2] != "ok" {
		return crypto.PlatformClaims{}, crypto.ErrPlatformToken
	}
	return crypto.PlatformClaims{Issuer: "https://platform.example", Subject: parts[1]}, nil
}

func newAuthServer(t *testing.T, token string, jwt TokenVerifier) (*httptest.Server, *controltest.Store) {
	t.Helper()
	st := controltest.NewStore()
	svc := control.New(st, &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})
	h, err := New(Config{Service: svc, Token: token, JWT: jwt, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Register(mux)
	return httptest.NewUnstartedServer(mux), st
}

func projectClient(srv *httptest.Server, hc *http.Client, token string) projectv1connect.ProjectServiceClient {
	return projectv1connect.NewProjectServiceClient(connect.NewClient(
		connecthttp.NewTransport(&http.Client{Transport: bearer{token, hc.Transport}}, srv.URL),
	))
}

func TestNewNeedsACredential(t *testing.T) {
	svc := control.New(controltest.NewStore(), &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})
	if _, err := New(Config{Service: svc}); err == nil {
		t.Error("New without Token and JWT succeeded")
	}
}

func TestJWTAuthentication(t *testing.T) {
	ctx := context.Background()
	list := &projectv1.ListProjectsRequest{}
	for _, staticKey := range []string{"", testToken} {
		jwt := &fakeJWT{}
		srv, _ := newAuthServer(t, staticKey, jwt)
		srv.Start()
		defer srv.Close()
		hc := srv.Client()
		for _, tok := range []string{"", "jwt.org-1.bad", "not-a-jwt", "a.b", testToken + "x"} {
			_, err := projectClient(srv, hc, tok).ListProjects(ctx, list)
			wantCode(t, "token "+tok, err, connect.CodeUnauthenticated)
		}
		if _, err := projectClient(srv, hc, "jwt.org-1.ok").ListProjects(ctx, list); err != nil {
			t.Errorf("static key %q, JWT: %v", staticKey, err)
		}
		_, err := projectClient(srv, hc, testToken).ListProjects(ctx, list)
		if staticKey == "" {
			wantCode(t, "API key while off", err, connect.CodeUnauthenticated)
		} else if err != nil {
			t.Errorf("API key next to JWT: %v", err)
		}
	}
}

// Idempotency keys are scoped to the principal: the same key from two
// platform subjects, or from a subject and the API key, are separate.
func TestIdempotencyPerPrincipal(t *testing.T) {
	srv, st := newAuthServer(t, testToken, &fakeJWT{})
	srv.Start()
	defer srv.Close()
	ctx := withKey("same-key")
	for i, tok := range []string{"jwt.org-1.ok", "jwt.org-2.ok", testToken} {
		if _, err := projectClient(srv, srv.Client(), tok).CreateProject(ctx, createProjectRequest("p"+string(rune('a'+i)))); err != nil {
			t.Fatalf("%s: %v", tok, err)
		}
	}
	// A replay by the first subject returns its project without a new one.
	if _, err := projectClient(srv, srv.Client(), "jwt.org-1.ok").CreateProject(ctx, createProjectRequest("pa")); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := st.Counts(); n != 3 {
		t.Errorf("%d projects, want 3", n)
	}
}

func selfSigned(t *testing.T, cn string) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// The client certificate of a TLS connection reaches the JWT check for
// Connect, gRPC and REST requests.
func TestJWTSeesClientCertificate(t *testing.T) {
	jwt := &fakeJWT{}
	srv, _ := newAuthServer(t, "", jwt)
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.Certificates = []tls.Certificate{selfSigned(t, "platform-client")}
	hc := &http.Client{Transport: tr}
	ctx := context.Background()
	if _, err := projectClient(srv, hc, "jwt.org-1.ok").ListProjects(ctx, &projectv1.ListProjectsRequest{}); err != nil {
		t.Fatal(err)
	}
	g := projectv1connect.NewProjectServiceClient(connect.NewClient(
		connecthttp.NewTransport(&http.Client{Transport: bearer{"jwt.org-1.ok", tr}}, srv.URL, connecthttp.WithGRPC()),
	))
	if _, err := g.ListProjects(ctx, &projectv1.ListProjectsRequest{}); err != nil {
		t.Fatalf("grpc: %v", err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/projects", nil)
	req.Header.Set("Authorization", "Bearer jwt.org-1.ok")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("REST: %s", resp.Status)
	}
	jwt.mu.Lock()
	defer jwt.mu.Unlock()
	if len(jwt.certs) != 3 {
		t.Fatalf("verifier called %d times", len(jwt.certs))
	}
	for i, cn := range jwt.certs {
		if cn != "platform-client" {
			t.Errorf("call %d saw certificate %q", i, cn)
		}
	}
}

func TestPrincipalAuthorization(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStore()
	svc := control.New(st, &controltest.Jobs{}, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})
	h, err := New(Config{
		Service:              svc,
		Token:                testToken,
		JWT:                  &fakeJWT{},
		EnforcePrincipalAuth: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cOrg1 := projectClient(srv, srv.Client(), "jwt.org-1.ok")
	cOrg2 := projectClient(srv, srv.Client(), "jwt.org-2.ok")
	cAdmin := projectClient(srv, srv.Client(), testToken)

	p1, err := cOrg1.CreateProject(ctx, createProjectRequest("org1-proj"))
	if err != nil {
		t.Fatalf("org1 create: %v", err)
	}
	p2, err := cOrg2.CreateProject(ctx, createProjectRequest("org2-proj"))
	if err != nil {
		t.Fatalf("org2 create: %v", err)
	}

	getReq := func(id string) *projectv1.GetProjectRequest {
		r := &projectv1.GetProjectRequest{}
		r.SetProjectId(id)
		return r
	}
	// org1 can read its own project, not org2's.
	if _, err := cOrg1.GetProject(ctx, getReq(p1.GetProject().GetId())); err != nil {
		t.Errorf("org1 get own: %v", err)
	}
	_, err = cOrg1.GetProject(ctx, getReq(p2.GetProject().GetId()))
	wantCode(t, "org1 get org2 project", err, connect.CodePermissionDenied)

	// ListProjects is scoped to the caller's principal.
	l1, err := cOrg1.ListProjects(ctx, &projectv1.ListProjectsRequest{})
	if err != nil || len(l1.GetProjects()) != 1 || l1.GetProjects()[0].GetId() != p1.GetProject().GetId() {
		t.Errorf("org1 list: %v (%v)", l1.GetProjects(), err)
	}
	// Static API key sees all projects and can access org1's project.
	la, err := cAdmin.ListProjects(ctx, &projectv1.ListProjectsRequest{})
	if err != nil || len(la.GetProjects()) != 2 {
		t.Errorf("admin list: %d (%v)", len(la.GetProjects()), err)
	}
	if _, err := cAdmin.GetProject(ctx, getReq(p1.GetProject().GetId())); err != nil {
		t.Errorf("admin get org1: %v", err)
	}
}
