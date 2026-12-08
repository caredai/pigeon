package crypto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Verifiers PostgreSQL 18 stored for these passwords (CREATE ROLE ...
// PASSWORD, scram_iterations 4096), recomputed here from the same salt.
func TestSCRAMVerifierMatchesPostgres(t *testing.T) {
	for _, c := range []struct{ password, want string }{
		{"pencil", "SCRAM-SHA-256$4096:fqUSAfV3+R83h6Nkzetkmw==$bQp8W4E7WTnTUjmoDmVVXpi9aWPj9wniezbcDJD4L1U=:gXqqdtDolw+sQMpHiV+PNTcGp6s+Ot/6Ow3697k9q3s="},
		{"Tr0ub4dour&3 x~", "SCRAM-SHA-256$4096:QD/83+bOd7E4lDG8aWlEeQ==$5BT5m35GMaG4oGD/NJKjRscOWT3/P0Y5Nf1W/1crfHE=:MBbvK8+cy2dyMX4gIj8xNNEjbHEQ6ZpbGpL7srLArqw="},
	} {
		saltB64 := strings.Split(strings.Split(c.want, "$")[1], ":")[1]
		salt, err := base64.StdEncoding.DecodeString(saltB64)
		if err != nil {
			t.Fatal(err)
		}
		got, err := scramVerifier(c.password, salt, 4096)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.password, got, c.want)
		}
		if err := ValidateSCRAMVerifier(got); err != nil {
			t.Error(err)
		}
	}
	if _, err := SCRAMVerifier("pässword"); err == nil {
		t.Error("non-ASCII password accepted")
	}
	for _, bad := range []string{"md5abc", "SCRAM-SHA-256$x:AA==$AA==:AA==", "SCRAM-SHA-256$4096:AA==$AA==:AA=="} {
		if ValidateSCRAMVerifier(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestGeneratePassword(t *testing.T) {
	a, b := GeneratePassword(), GeneratePassword()
	if len(a) != PasswordLength || a == b || !IsPrintableASCII(a) || strings.ContainsAny(a, " $:") {
		t.Fatalf("%q %q", a, b)
	}
}

func TestSignAndVerify(t *testing.T) {
	s, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	tok, err := s.ComputeToken("compute-1", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Header names the algorithm Neon expects and the key.
	var header map[string]string
	h, _ := b64url.DecodeString(strings.Split(tok, ".")[0])
	if err := json.Unmarshal(h, &header); err != nil || header["alg"] != "EdDSA" || header["kid"] != s.KeyID() {
		t.Fatalf("header %v", header)
	}
	var claims ComputeClaims
	jwks := JWKS{Keys: []JWK{s.JWK()}}
	if err := Verify(tok, jwks, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.ComputeID != "compute-1" || claims.Audience[0] != "compute" || claims.ExpiresAt != now.Add(time.Hour).Unix() {
		t.Fatalf("%+v", claims)
	}
	other, _ := GenerateSigner()
	if Verify(tok, JWKS{Keys: []JWK{other.JWK()}}, &claims) == nil {
		t.Fatal("verified with the wrong key")
	}
	if _, err := s.ComputeToken("", now, time.Hour); err == nil {
		t.Fatal("empty compute ID")
	}

	st, err := s.StorageToken("pageserverapi", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var sc map[string]any
	if err := Verify(st, jwks, &sc); err != nil || sc["scope"] != "pageserverapi" {
		t.Fatalf("%v %v", sc, err)
	}
	// The JWKS shape compute_ctl's jsonwebtoken::jwk::JwkSet parses.
	b, _ := json.Marshal(jwks)
	if !strings.Contains(string(b), `"kty":"OKP","crv":"Ed25519"`) {
		t.Fatal(string(b))
	}
}

func TestStorageClaims(t *testing.T) {
	s, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	jwks := JWKS{Keys: []JWK{s.JWK()}}
	now := time.Unix(1_800_000_000, 0)
	const tenant = "0123456789abcdef0123456789abcdef"

	// The payloads Neon's Claims deserializes: tenant_id only with the
	// tenant scope, exp only with a lifetime.
	for _, tc := range []struct {
		scope, tenant string
		ttl           time.Duration
		want          string
	}{
		{ScopeTenant, tenant, 0, `{"tenant_id":"` + tenant + `","scope":"tenant"}`},
		{ScopeTenant, tenant, time.Hour, `{"tenant_id":"` + tenant + `","scope":"tenant","exp":1800003600}`},
		{ScopePageserverAPI, "", 0, `{"scope":"pageserverapi"}`},
		{ScopeGenerationsAPI, "", 0, `{"scope":"generations_api"}`},
		{ScopeControllerPeer, "", time.Minute, `{"scope":"controller_peer","exp":1800000060}`},
	} {
		c, err := NewStorageClaims(tc.scope, tc.tenant, now, tc.ttl)
		if err != nil {
			t.Fatal(err)
		}
		tok, err := s.Sign(c)
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := b64url.DecodeString(strings.Split(tok, ".")[1])
		if string(payload) != tc.want {
			t.Errorf("%s: %s, want %s", tc.scope, payload, tc.want)
		}
	}

	// StorageToken, which storage_controller calls use, is unchanged.
	st, _ := s.StorageToken(ScopeAdmin, now, time.Minute)
	payload, _ := b64url.DecodeString(strings.Split(st, ".")[1])
	if string(payload) != `{"scope":"admin","exp":1800000060}` {
		t.Fatal(string(payload))
	}

	tt, err := s.TenantToken(tenant, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	var c StorageClaims
	if err := Verify(tt, jwks, &c); err != nil || c != (StorageClaims{TenantID: tenant, Scope: ScopeTenant}) {
		t.Fatalf("%+v %v", c, err)
	}

	for _, bad := range []struct {
		scope, tenant string
		ttl           time.Duration
	}{
		{"tenantendpoint", "", 0},
		{"Admin", "", 0},
		{ScopeTenant, "", 0},
		{ScopeAdmin, tenant, 0},
		{ScopeTenant, "0123", 0},
		{ScopeTenant, strings.ToUpper(tenant), 0},
		{ScopeAdmin, "", -time.Second},
	} {
		if _, err := NewStorageClaims(bad.scope, bad.tenant, now, bad.ttl); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestSignerPEM(t *testing.T) {
	// openssl genpkey -algorithm ed25519
	const keyPEM = `-----BEGIN PRIVATE KEY-----
MC4CAQAwBQYDK2VwBCIEIHnfu8zgJ48HW8+r0vh7RmqxZvaL6hCv/I8M6S6HZmOD
-----END PRIVATE KEY-----
`
	s, err := ParseSignerPEM([]byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(s.PublicKeyPEM()), "-----BEGIN PUBLIC KEY-----") {
		t.Fatal("public key PEM")
	}
	if len(s.key) != ed25519.PrivateKeySize {
		t.Fatal("key size")
	}
	if _, err := ParseSignerPEM([]byte("junk")); err == nil {
		t.Fatal("parsed junk")
	}
}

func TestSpecToken(t *testing.T) {
	s, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	other, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	jwks := JWKS{Keys: []JWK{s.JWK()}}
	tok, err := s.SpecToken("compute-1", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyComputeToken(tok, jwks, SpecAudience, "compute-1", now); err != nil {
		t.Errorf("valid token: %v", err)
	}
	ctlTok, err := s.ComputeToken("compute-1", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	otherTok, err := other.SpecToken("compute-1", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for name, check := range map[string]error{
		"other compute":   VerifyComputeToken(tok, jwks, SpecAudience, "compute-2", now),
		"expired":         VerifyComputeToken(tok, jwks, SpecAudience, "compute-1", now.Add(time.Hour)),
		"compute_ctl aud": VerifyComputeToken(ctlTok, jwks, SpecAudience, "compute-1", now),
		"unknown key":     VerifyComputeToken(otherTok, jwks, SpecAudience, "compute-1", now),
		"garbage":         VerifyComputeToken("a.b.c", jwks, SpecAudience, "compute-1", now),
	} {
		if check == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := s.SpecToken("", now, time.Hour); err == nil {
		t.Error("empty compute ID accepted")
	}
}

func TestEndpointStorageTokens(t *testing.T) {
	s, err := GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	jwks := JWKS{Keys: []JWK{s.JWK()}}
	const tenant, timeline = "3aa8fcc61f6d357410b7de754b1d9001", "de200bd42b49cc1814412c7e592dd6e9"
	tok, err := s.EndpointStorageToken(tenant, timeline, "ep-a", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := Verify(tok, jwks, &c); err != nil {
		t.Fatal(err)
	}
	// endpoint_storage compares the decoded claims with the route, so the
	// set of fields must be exactly EndpointStorageClaims'.
	if len(c) != 4 || c["tenant_id"] != tenant || c["timeline_id"] != timeline || c["endpoint_id"] != "ep-a" || c["exp"] != float64(now.Add(time.Hour).Unix()) {
		t.Errorf("claims %v", c)
	}
	for name, f := range map[string]func() (string, error){
		"bad tenant":  func() (string, error) { return s.EndpointStorageToken("x", timeline, "ep-a", now, time.Hour) },
		"no endpoint": func() (string, error) { return s.EndpointStorageToken(tenant, timeline, "", now, time.Hour) },
		"no ttl":      func() (string, error) { return s.EndpointStorageToken(tenant, timeline, "ep-a", now, 0) },
	} {
		if _, err := f(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	tok, err = s.EndpointStorageTenantToken(tenant, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	c = nil
	if err := Verify(tok, jwks, &c); err != nil {
		t.Fatal(err)
	}
	if len(c) != 4 || c["tenant_id"] != tenant || c["timeline_id"] != nil || c["endpoint_id"] != nil {
		t.Errorf("prefix claims %v", c)
	}
}
