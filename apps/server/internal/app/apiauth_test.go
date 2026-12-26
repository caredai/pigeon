package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/caredai/pigeon/libs/crypto"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1/projectv1connect"
	"github.com/caredai/pigeon/libs/store"
)

// issueCert returns a certificate signed by parent (self-signed if nil)
// and its key, both PEM.
func issueCert(t *testing.T, cn string, parent *tls.Certificate, ca, server bool) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	switch {
	case ca:
		tmpl.IsCA, tmpl.BasicConstraintsValid, tmpl.KeyUsage = true, true, x509.KeyUsageCertSign
	case server:
		tmpl.ExtKeyUsage, tmpl.IPAddresses = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, []net.IP{net.ParseIP("127.0.0.1")}
	default:
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	signerCert, signerKey := tmpl, any(key)
	if parent != nil {
		signerCert, signerKey = parent.Leaf, parent.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signerCert, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func writePEM(t *testing.T, path string, c tls.Certificate, withKey bool) {
	t.Helper()
	b := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]})
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if withKey {
		kd, _ := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
		if err := os.WriteFile(path+".key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPublicAPIListener runs the api role with the public API on its own
// mTLS listener, accepting the static API key and platform JWTs bound to
// the client certificate.
func TestPublicAPIListener(t *testing.T) {
	ctx := context.Background()
	dbURL, riverSchema := testSchema(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool, err := openPool(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := store.ApplyMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	recordBaseline(t, pool)

	dir := t.TempDir()
	serverCA, clientCA := issueCert(t, "server CA", nil, true, false), issueCert(t, "client CA", nil, true, false)
	serverCert := issueCert(t, "pigeon", &serverCA, false, true)
	clientCert := issueCert(t, "platform", &clientCA, false, false)
	writePEM(t, filepath.Join(dir, "tls.crt"), serverCert, true)
	writePEM(t, filepath.Join(dir, "client-ca.crt"), clientCA, false)
	platform, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	jwks, _ := json.Marshal(crypto.JWKS{Keys: []crypto.JWK{platform.JWK()}})
	if err := os.WriteFile(filepath.Join(dir, "jwks.json"), jwks, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := validConfig(t, RoleAPI)
	cfg.DatabaseURL, cfg.RiverSchema, cfg.RegionID = dbURL, riverSchema, "eu-1"
	cfg.API = APIConfig{
		Addr:        "127.0.0.1:0",
		TLSCertFile: filepath.Join(dir, "tls.crt"), TLSKeyFile: filepath.Join(dir, "tls.crt.key"),
		ClientCAFile: filepath.Join(dir, "client-ca.crt"),
		JWT: JWTConfig{
			JWKSFile: filepath.Join(dir, "jwks.json"), Issuer: "https://platform.example", Audience: "pigeon",
			MaxTTL: time.Hour, RefreshInterval: time.Minute, RequireCertBinding: true,
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	p, err := assemble(ctx, cfg, log, assembly{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if p.api == nil || p.apiTLS == nil {
		t.Fatal("no API listener")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	if p.apiLn, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- serve(sctx, cfg, log, ln, nil, p) }()
	apiURL := "https://" + p.apiLn.Addr().String()

	// The hooks' listener no longer serves the API.
	resp, err := http.Get("http://" + ln.Addr().String() + "/v1/projects")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("API on --http-addr: %s", resp.Status)
	}

	roots := x509.NewCertPool()
	roots.AddCert(serverCA.Leaf)
	client := func(certs ...tls.Certificate) *http.Client {
		return &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, Certificates: certs}, ForceAttemptHTTP2: true,
		}}
	}
	get := func(hc *http.Client, token string) (int, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, apiURL+"/v1/projects", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := hc.Do(req)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	if _, err := get(client(), cfg.APIToken); err == nil {
		t.Error("a client without a certificate got through the handshake")
	}
	mtls := client(clientCert)
	if code, err := get(mtls, cfg.APIToken); err != nil || code != http.StatusOK {
		t.Errorf("API key over mTLS: %d %v", code, err)
	}
	now := time.Now()
	token := func(claims map[string]any) string {
		c := map[string]any{
			"iss": "https://platform.example", "sub": "org-1", "aud": "pigeon", "region_id": "eu-1",
			"iat": now.Unix(), "exp": now.Add(10 * time.Minute).Unix(),
			"cnf": map[string]string{"x5t#S256": crypto.CertThumbprint(clientCert.Leaf)},
		}
		for k, v := range claims {
			c[k] = v
		}
		s, err := platform.Sign(c)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for name, tc := range map[string]struct {
		tok  string
		want int
	}{
		"bound JWT":      {token(nil), http.StatusOK},
		"other region":   {token(map[string]any{"region_id": "us-1"}), http.StatusUnauthorized},
		"unbound JWT":    {token(map[string]any{"cnf": nil}), http.StatusUnauthorized},
		"other cert":     {token(map[string]any{"cnf": map[string]string{"x5t#S256": crypto.CertThumbprint(serverCert.Leaf)}}), http.StatusUnauthorized},
		"expired":        {token(map[string]any{"iat": now.Add(-time.Hour).Unix(), "exp": now.Add(-time.Minute).Unix()}), http.StatusUnauthorized},
		"wrong audience": {token(map[string]any{"aud": "other"}), http.StatusUnauthorized},
	} {
		if code, err := get(mtls, tc.tok); err != nil || code != tc.want {
			t.Errorf("%s: %d %v, want %d", name, code, err, tc.want)
		}
	}
	// gRPC over TLS (HTTP/2 by ALPN) with the platform token.
	g := projectv1connect.NewProjectServiceClient(connect.NewClient(connecthttp.NewTransport(mtls, apiURL, connecthttp.WithGRPC())))
	if _, err := g.ListProjects(ctx, &projectv1.ListProjectsRequest{}); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("gRPC without a token: %v", err)
	}
	gt := projectv1connect.NewProjectServiceClient(connect.NewClient(
		connecthttp.NewTransport(mtls, apiURL, connecthttp.WithGRPC()),
		func(next connect.ClientFunc) connect.ClientFunc {
			return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
				ci, ok := connect.CallInfoForClientContext(ctx)
				if !ok {
					ctx, ci = connect.NewClientContext(ctx)
				}
				ci.RequestHeader().Set("Authorization", "Bearer "+token(nil))
				return next(ctx, spec)
			}
		},
	))
	if _, err := gt.ListProjects(ctx, &projectv1.ListProjectsRequest{}); err != nil {
		t.Errorf("gRPC with a bound token: %v", err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
