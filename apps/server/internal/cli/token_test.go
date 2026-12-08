package cli

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/crypto"
)

// tokenCmd runs `pigeon token …` and returns stdout.
func tokenCmd(t *testing.T, env map[string]string, args ...string) (string, error) {
	t.Helper()
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	var out, errOut bytes.Buffer
	root := newRoot(&out, &errOut, lookup, nil, nil)
	root.SetArgs(append([]string{"token"}, args...))
	err := root.Execute()
	return out.String(), err
}

func testKey(t *testing.T) (string, *crypto.Signer) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	p := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	s, err := crypto.ParseSignerPEM([]byte(p))
	if err != nil {
		t.Fatal(err)
	}
	return p, s
}

func claimsOf(t *testing.T, s *crypto.Signer, tok string) crypto.StorageClaims {
	t.Helper()
	var c crypto.StorageClaims
	if err := crypto.Verify(strings.TrimSpace(tok), crypto.JWKS{Keys: []crypto.JWK{s.JWK()}}, &c); err != nil {
		t.Fatalf("verify %q: %v", tok, err)
	}
	return c
}

func TestTokenPrint(t *testing.T) {
	keyPEM, signer := testKey(t)
	env := map[string]string{"PIGEON_SIGNING_KEY": keyPEM}
	const tenant = "0123456789abcdef0123456789abcdef"

	out, err := tokenCmd(t, env, "--scope", "tenant", "--tenant-id", tenant)
	if err != nil {
		t.Fatal(err)
	}
	if c := claimsOf(t, signer, out); c != (crypto.StorageClaims{TenantID: tenant, Scope: "tenant"}) {
		t.Errorf("tenant token: %+v", c)
	}

	before := time.Now()
	out, err = tokenCmd(t, env, "--scope", "admin", "--ttl", "1h")
	if err != nil {
		t.Fatal(err)
	}
	c := claimsOf(t, signer, out)
	if c.Scope != "admin" || c.TenantID != "" || c.ExpiresAt < before.Add(time.Hour).Unix() || c.ExpiresAt > time.Now().Add(time.Hour).Unix() {
		t.Errorf("admin token: %+v", c)
	}

	// The key file wins over PIGEON_SIGNING_KEY, and PIGEON_SIGNING_KEY_FILE
	// sets the flag.
	filePEM, fileSigner := testKey(t)
	keyFile := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(keyFile, []byte(filePEM), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = tokenCmd(t, map[string]string{"PIGEON_SIGNING_KEY": keyPEM, "PIGEON_SIGNING_KEY_FILE": keyFile}, "--scope", "pageserverapi")
	if err != nil {
		t.Fatal(err)
	}
	claimsOf(t, fileSigner, out)

	pub, err := tokenCmd(t, env, "public-key")
	if err != nil || pub != string(signer.PublicKeyPEM()) {
		t.Errorf("public key %q %v", pub, err)
	}
	pub, err = tokenCmd(t, nil, "public-key", "--signing-key-file", keyFile)
	if err != nil || pub != string(fileSigner.PublicKeyPEM()) {
		t.Errorf("public key from file %q %v", pub, err)
	}

	for name, args := range map[string][]string{
		"no scope":         {},
		"two scopes":       {"--scope", "admin", "--scope", "infra"},
		"unknown scope":    {"--scope", "tenantendpoint"},
		"tenant, no id":    {"--scope", "tenant"},
		"id on admin":      {"--scope", "admin", "--tenant-id", tenant},
		"negative ttl":     {"--scope", "admin", "--ttl", "-1s"},
		"positional arg":   {"--scope", "admin", "extra"},
		"bad tenant":       {"--scope", "tenant", "--tenant-id", "xyz"},
		"missing key file": {"--scope", "admin", "--signing-key-file", filepath.Join(t.TempDir(), "none")},
	} {
		if _, err := tokenCmd(t, env, args...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := tokenCmd(t, nil, "--scope", "admin"); err == nil || !strings.Contains(err.Error(), "signing key") {
		t.Errorf("no key: %v", err)
	}
}

func TestTokenOutDir(t *testing.T) {
	keyPEM, signer := testKey(t)
	dir := filepath.Join(t.TempDir(), "auth")
	_, err := tokenCmd(t, map[string]string{"PIGEON_SIGNING_KEY": keyPEM},
		"--out-dir", dir, "--scope", "pageserverapi,safekeeperdata", "--scope", "generations_api")
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"pageserverapi", "safekeeperdata", "generations_api"} {
		b, err := os.ReadFile(filepath.Join(dir, scope+".jwt"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(string(b), "\n") {
			t.Errorf("%s: trailing newline", scope)
		}
		if c := claimsOf(t, signer, string(b)); c != (crypto.StorageClaims{Scope: scope}) {
			t.Errorf("%s: %+v", scope, c)
		}
	}
	pub, err := os.ReadFile(filepath.Join(dir, "public.pem"))
	if err != nil || string(pub) != string(signer.PublicKeyPEM()) {
		t.Errorf("public.pem %q %v", pub, err)
	}
	fi, err := os.Stat(filepath.Join(dir, "admin.jwt"))
	if err == nil {
		t.Errorf("unexpected admin.jwt %v", fi.Mode())
	}
	if fi, err := os.Stat(filepath.Join(dir, "public.pem")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("public.pem mode: %v %v", fi, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 4 {
		t.Errorf("leftover files: %v", entries)
	}
}
