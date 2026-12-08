package crypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// testCA issues certificates for tests.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// issue returns a leaf certificate and key PEM; server certificates are
// for 127.0.0.1.
func (ca *testCA) issue(t *testing.T, cn string, server bool) (certPEM, keyPEM []byte, cert tls.Certificate) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	if server {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	} else {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalPKCS8PrivateKey(key)
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd})
	cert, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return certPEM, keyPEM, cert
}

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServerTLSMutualAndReload(t *testing.T) {
	dir := t.TempDir()
	ca, clientCA := newTestCA(t, "server CA"), newTestCA(t, "client CA")
	certPEM, keyPEM, _ := ca.issue(t, "pigeon", true)
	certFile, keyFile, caFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), filepath.Join(dir, "ca.crt")
	write(t, certFile, certPEM)
	write(t, keyFile, keyPEM)
	write(t, caFile, clientCA.pem)

	now := time.Now()
	st := &ServerTLS{CertFile: certFile, KeyFile: keyFile, ClientCAFile: caFile, Now: func() time.Time { return now }}
	cfg, err := st.Config()
	if err != nil {
		t.Fatal(err)
	}
	var peer string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer = r.TLS.PeerCertificates[0].Subject.CommonName
	}))
	srv.TLS = cfg
	srv.StartTLS()
	defer srv.Close()

	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	client := func(certs ...tls.Certificate) *http.Client {
		return &http.Client{Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: roots, Certificates: certs},
			DisableKeepAlives: true,
		}}
	}
	if _, err := client().Get(srv.URL); err == nil {
		t.Error("client without a certificate was accepted")
	}
	_, _, stranger := newTestCA(t, "other CA").issue(t, "stranger", false)
	if _, err := client(stranger).Get(srv.URL); err == nil {
		t.Error("client with a certificate of another CA was accepted")
	}
	_, _, platform := clientCA.issue(t, "platform", false)
	resp, err := client(platform).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if peer != "platform" {
		t.Errorf("peer %q", peer)
	}

	// A renewed server certificate is served once the check interval has
	// passed; a broken one is ignored.
	certPEM2, keyPEM2, _ := ca.issue(t, "pigeon-renewed", true)
	write(t, certFile, certPEM2)
	write(t, keyFile, keyPEM2)
	served := func() string {
		t.Helper()
		resp, err := client(platform).Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.TLS.PeerCertificates[0].Subject.CommonName
	}
	if cn := served(); cn != "pigeon" {
		t.Errorf("before the check interval: %q", cn)
	}
	now = now.Add(DefaultTLSCheckInterval)
	if cn := served(); cn != "pigeon-renewed" {
		t.Errorf("after reload: %q", cn)
	}
	var reloadErr error
	st.OnReloadError = func(err error) { reloadErr = err }
	write(t, certFile, []byte("garbage"))
	now = now.Add(DefaultTLSCheckInterval)
	if cn := served(); cn != "pigeon-renewed" || reloadErr == nil {
		t.Errorf("after a broken file: %q, %v", cn, reloadErr)
	}
}

func TestServerTLSOptionalClientCert(t *testing.T) {
	dir := t.TempDir()
	ca, clientCA := newTestCA(t, "server CA"), newTestCA(t, "client CA")
	certPEM, keyPEM, _ := ca.issue(t, "pigeon", true)
	certFile, keyFile, caFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), filepath.Join(dir, "ca.crt")
	write(t, certFile, certPEM)
	write(t, keyFile, keyPEM)
	write(t, caFile, clientCA.pem)
	st := &ServerTLS{CertFile: certFile, KeyFile: keyFile, ClientCAFile: caFile, ClientAuth: tls.VerifyClientCertIfGiven}
	cfg, err := st.Config()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = cfg
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatalf("without a certificate: %v", err)
	}
	resp.Body.Close()

	// Missing or invalid files fail at start.
	for _, bad := range []*ServerTLS{
		{CertFile: certFile, KeyFile: filepath.Join(dir, "missing")},
		{CertFile: certFile, KeyFile: keyFile, ClientCAFile: certFile + ".nope"},
		{CertFile: keyFile, KeyFile: keyFile},
	} {
		if _, err := bad.Config(); err == nil {
			t.Errorf("%+v: loaded", bad)
		}
	}
	write(t, filepath.Join(dir, "empty.pem"), []byte("nothing"))
	if _, err := (&ServerTLS{CertFile: certFile, KeyFile: keyFile, ClientCAFile: filepath.Join(dir, "empty.pem")}).Config(); err == nil {
		t.Error("CA bundle without certificates loaded")
	}
}
