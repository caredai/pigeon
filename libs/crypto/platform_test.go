package crypto

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testKey signs tokens with one algorithm and publishes its JWK.
type testKey struct {
	kid, alg string
	priv     crypto.Signer
}

func newTestKey(t *testing.T, kid, alg string) testKey {
	t.Helper()
	var priv crypto.Signer
	var err error
	switch alg {
	case "EdDSA":
		_, priv, err = ed25519.GenerateKey(rand.Reader)
	case "RS256":
		priv, err = rsa.GenerateKey(rand.Reader, 2048)
	case "ES256":
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	}
	if err != nil {
		t.Fatal(err)
	}
	return testKey{kid: kid, alg: alg, priv: priv}
}

func (k testKey) jwk() map[string]string {
	m := map[string]string{"kid": k.kid, "use": "sig", "alg": k.alg}
	switch pub := k.priv.Public().(type) {
	case ed25519.PublicKey:
		m["kty"], m["crv"], m["x"] = "OKP", "Ed25519", b64url.EncodeToString(pub)
	case *rsa.PublicKey:
		m["kty"], m["n"], m["e"] = "RSA", b64url.EncodeToString(pub.N.Bytes()), b64url.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
	case *ecdsa.PublicKey:
		b, _ := pub.Bytes()
		m["kty"], m["crv"], m["x"], m["y"] = "EC", "P-256", b64url.EncodeToString(b[1:33]), b64url.EncodeToString(b[33:])
	}
	return m
}

func jwksJSON(keys ...testKey) []byte {
	var set struct {
		Keys []map[string]string `json:"keys"`
	}
	for _, k := range keys {
		set.Keys = append(set.Keys, k.jwk())
	}
	b, _ := json.Marshal(set)
	return b
}

func (k testKey) sign(t *testing.T, header map[string]any, claims map[string]any) string {
	t.Helper()
	h := map[string]any{"alg": k.alg, "typ": "JWT", "kid": k.kid}
	for n, v := range header {
		if v == nil {
			delete(h, n)
		} else {
			h[n] = v
		}
	}
	hb, _ := json.Marshal(h)
	cb, _ := json.Marshal(claims)
	signing := b64url.EncodeToString(hb) + "." + b64url.EncodeToString(cb)
	var sig []byte
	var err error
	switch p := k.priv.(type) {
	case ed25519.PrivateKey:
		sig = ed25519.Sign(p, []byte(signing))
	case *rsa.PrivateKey:
		sum := sha256.Sum256([]byte(signing))
		sig, err = rsa.SignPKCS1v15(rand.Reader, p, crypto.SHA256, sum[:])
	case *ecdsa.PrivateKey:
		sum := sha256.Sum256([]byte(signing))
		var r, s *big.Int
		r, s, err = ecdsa.Sign(rand.Reader, p, sum[:])
		sig = make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
	}
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + b64url.EncodeToString(sig)
}

var testNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func goodClaims() map[string]any {
	return map[string]any{
		"iss": "https://platform.example", "sub": "org-1", "aud": "pigeon",
		"region_id": "eu-1", "iat": testNow.Unix() - 10, "exp": testNow.Unix() + 600,
	}
}

func verifier(fetch JWKSFetcher) *PlatformVerifier {
	return &PlatformVerifier{
		Keys:   &JWKSCache{Fetch: fetch, Now: func() time.Time { return testNow }},
		Issuer: "https://platform.example", Audience: "pigeon", RegionID: "eu-1",
		Now: func() time.Time { return testNow },
	}
}

func static(b []byte) JWKSFetcher {
	return func(context.Context) ([]byte, error) { return b, nil }
}

func TestPlatformVerifyAlgorithms(t *testing.T) {
	ctx := context.Background()
	for _, alg := range PlatformAlgs {
		k := newTestKey(t, "k-"+alg, alg)
		v := verifier(static(jwksJSON(k)))
		c, err := v.Verify(ctx, k.sign(t, nil, goodClaims()), nil)
		if err != nil {
			t.Fatalf("%s: %v", alg, err)
		}
		if c.Subject != "org-1" || c.Principal() != `jwt "https://platform.example" "org-1"` {
			t.Errorf("%s: %+v %s", alg, c, c.Principal())
		}
		// Without a kid, every key of the right type is tried.
		if _, err := v.Verify(ctx, k.sign(t, map[string]any{"kid": nil}, goodClaims()), nil); err != nil {
			t.Errorf("%s without kid: %v", alg, err)
		}
	}
}

func TestPlatformVerifyRejects(t *testing.T) {
	ctx := context.Background()
	k := newTestKey(t, "k1", "EdDSA")
	other := newTestKey(t, "k1", "EdDSA") // same kid, other key
	v := verifier(static(jwksJSON(k)))
	with := func(name string, val any) map[string]any {
		c := goodClaims()
		if val == nil {
			delete(c, name)
		} else {
			c[name] = val
		}
		return c
	}
	hs := func() string {
		// alg HS256 "signed" with the public key bytes: the classic
		// algorithm confusion.
		hb, _ := json.Marshal(map[string]string{"alg": "HS256", "kid": "k1"})
		cb, _ := json.Marshal(goodClaims())
		return b64url.EncodeToString(hb) + "." + b64url.EncodeToString(cb) + ".c2ln"
	}
	none := func() string {
		hb, _ := json.Marshal(map[string]string{"alg": "none"})
		cb, _ := json.Marshal(goodClaims())
		return b64url.EncodeToString(hb) + "." + b64url.EncodeToString(cb) + "."
	}
	rs := newTestKey(t, "k1", "RS256")
	cases := map[string]string{
		"malformed":          "abc",
		"alg none":           none(),
		"alg HS256":          hs(),
		"wrong alg for key":  rs.sign(t, nil, goodClaims()),
		"other key":          other.sign(t, nil, goodClaims()),
		"crit":               k.sign(t, map[string]any{"crit": []string{"x"}}, goodClaims()),
		"typ":                k.sign(t, map[string]any{"typ": "dpop+jwt"}, goodClaims()),
		"wrong issuer":       k.sign(t, nil, with("iss", "https://evil.example")),
		"no subject":         k.sign(t, nil, with("sub", nil)),
		"wrong audience":     k.sign(t, nil, with("aud", []string{"other"})),
		"no audience":        k.sign(t, nil, with("aud", nil)),
		"wrong region":       k.sign(t, nil, with("region_id", "us-1")),
		"no region":          k.sign(t, nil, with("region_id", nil)),
		"expired":            k.sign(t, nil, with("exp", testNow.Unix()-31)),
		"no exp":             k.sign(t, nil, with("exp", nil)),
		"no iat":             k.sign(t, nil, with("iat", nil)),
		"issued in future":   k.sign(t, nil, with("iat", testNow.Unix()+120)),
		"not yet valid":      k.sign(t, nil, with("nbf", testNow.Unix()+120)),
		"lifetime too long":  k.sign(t, nil, with("exp", testNow.Unix()+3600)),
		"bound, no cert":     k.sign(t, nil, with("cnf", map[string]string{"x5t#S256": "abc"})),
		"tampered payload":   tamper(k.sign(t, nil, goodClaims())),
		"unknown kid":        newTestKey(t, "k2", "EdDSA").sign(t, nil, goodClaims()),
		"audience not array": k.sign(t, nil, with("aud", 5)),
	}
	for name, tok := range cases {
		if _, err := v.Verify(ctx, tok, nil); !errors.Is(err, ErrPlatformToken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Leeway: 20 s after exp still passes, an array aud too.
	c := with("exp", testNow.Unix()-20)
	c["iat"] = testNow.Unix() - 600
	c["aud"] = []string{"x", "pigeon"}
	if _, err := v.Verify(ctx, k.sign(t, nil, c), nil); err != nil {
		t.Errorf("within leeway: %v", err)
	}
}

func tamper(tok string) string {
	parts := strings.Split(tok, ".")
	c := goodClaims()
	c["sub"] = "org-2"
	b, _ := json.Marshal(c)
	return parts[0] + "." + b64url.EncodeToString(b) + "." + parts[2]
}

func TestPlatformCertBinding(t *testing.T) {
	ctx := context.Background()
	k := newTestKey(t, "k1", "EdDSA")
	v := verifier(static(jwksJSON(k)))
	cert := &x509.Certificate{Raw: []byte("client certificate DER")}
	otherCert := &x509.Certificate{Raw: []byte("another certificate")}
	bound := goodClaims()
	bound["cnf"] = map[string]string{"x5t#S256": CertThumbprint(cert)}
	tok := k.sign(t, nil, bound)
	if c, err := v.Verify(ctx, tok, cert); err != nil || c.CertThumbprint == "" {
		t.Fatalf("bound: %v %+v", err, c)
	}
	if _, err := v.Verify(ctx, tok, otherCert); !errors.Is(err, ErrPlatformToken) {
		t.Errorf("other cert: %v", err)
	}
	// An unbound token passes with a certificate unless binding is required.
	unbound := k.sign(t, nil, goodClaims())
	if _, err := v.Verify(ctx, unbound, cert); err != nil {
		t.Errorf("unbound: %v", err)
	}
	v.RequireCertBinding = true
	if _, err := v.Verify(ctx, unbound, cert); !errors.Is(err, ErrPlatformToken) {
		t.Errorf("unbound with binding required: %v", err)
	}
	if _, err := v.Verify(ctx, tok, cert); err != nil {
		t.Errorf("bound with binding required: %v", err)
	}
}

// An unknown kid refreshes the JWKS once; further unknown kids within
// MinRefreshInterval do not fetch again.
func TestJWKSRefreshOnUnknownKid(t *testing.T) {
	ctx := context.Background()
	k1, k2 := newTestKey(t, "k1", "EdDSA"), newTestKey(t, "k2", "RS256")
	var served atomic.Pointer[[]byte]
	first := jwksJSON(k1)
	served.Store(&first)
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		_, _ = w.Write(*served.Load())
	}))
	defer srv.Close()
	now := testNow
	v := verifier(HTTPJWKS(srv.Client(), srv.URL))
	v.Keys.Now = func() time.Time { return now }
	if err := v.Keys.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(ctx, k1.sign(t, nil, goodClaims()), nil); err != nil || fetches.Load() != 1 {
		t.Fatalf("k1: %v, %d fetches", err, fetches.Load())
	}
	// The platform rotates in k2; within the minimum interval an unknown
	// kid does not refetch.
	rotated := jwksJSON(k1, k2)
	served.Store(&rotated)
	now = now.Add(10 * time.Second)
	if _, err := v.Verify(ctx, k2.sign(t, nil, goodClaims()), nil); !errors.Is(err, ErrPlatformToken) || fetches.Load() != 1 {
		t.Fatalf("k2 too early: %v, %d fetches", err, fetches.Load())
	}
	now = now.Add(DefaultJWKSMinRefreshInterval)
	if _, err := v.Verify(ctx, k2.sign(t, nil, goodClaims()), nil); err != nil || fetches.Load() != 2 {
		t.Fatalf("k2: %v, %d fetches", err, fetches.Load())
	}
	// A flood of forged kids costs at most one fetch per interval.
	now = now.Add(DefaultJWKSMinRefreshInterval)
	for i := range 20 {
		forged := newTestKey(t, "forged-"+string(rune('a'+i)), "EdDSA")
		_, _ = v.Verify(ctx, forged.sign(t, nil, goodClaims()), nil)
	}
	if fetches.Load() != 3 {
		t.Errorf("%d fetches after forged kids, want 3", fetches.Load())
	}
	// A failing endpoint keeps the keys.
	broken := []byte("not json")
	served.Store(&broken)
	if err := v.Keys.Refresh(ctx); err == nil {
		t.Error("refresh of a broken JWKS succeeded")
	}
	if _, err := v.Verify(ctx, k2.sign(t, nil, goodClaims()), nil); err != nil {
		t.Errorf("after failed refresh: %v", err)
	}
}

func TestJWKSFileAndParse(t *testing.T) {
	k := newTestKey(t, "k1", "ES256")
	path := filepath.Join(t.TempDir(), "jwks.json")
	if err := os.WriteFile(path, jwksJSON(k), 0o600); err != nil {
		t.Fatal(err)
	}
	v := verifier(FileJWKS(path))
	if _, err := v.Verify(context.Background(), k.sign(t, nil, goodClaims()), nil); err != nil {
		t.Fatal(err)
	}
	// Unusable keys are skipped; a set of only those is an error.
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	weak := testKey{kid: "weak", alg: "RS256", priv: small}
	for name, doc := range map[string]string{
		"hmac":      `{"keys":[{"kty":"oct","k":"c2VjcmV0","alg":"HS256"}]}`,
		"enc":       `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + b64url.EncodeToString(make([]byte, 32)) + `","use":"enc"}]}`,
		"rsa 1024":  string(jwksJSON(weak)),
		"empty":     `{"keys":[]}`,
		"not json":  `x`,
		"alg none":  `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + b64url.EncodeToString(make([]byte, 32)) + `","alg":"none"}]}`,
		"short okp": `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"AAAA"}]}`,
	} {
		if _, err := ParsePublicJWKS([]byte(doc)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestHTTPJWKSCaching(t *testing.T) {
	ctx := context.Background()
	k1, k2 := newTestKey(t, "k1", "EdDSA"), newTestKey(t, "k2", "RS256")
	var served atomic.Pointer[[]byte]
	doc := jwksJSON(k1)
	served.Store(&doc)
	var fetches, notModified atomic.Int32
	var cacheControl atomic.Value
	cacheControl.Store("max-age=600")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		b := *served.Load()
		tag := fmt.Sprintf(`"%x"`, sha256.Sum256(b))
		w.Header().Set("ETag", tag)
		w.Header().Set("Cache-Control", cacheControl.Load().(string))
		if r.Header.Get("If-None-Match") == tag {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	now := testNow
	clock := func() time.Time { return now }
	fetch := httpJWKS(srv.Client(), srv.URL, clock)

	if b, err := fetch(ctx); err != nil || string(b) != string(doc) || fetches.Load() != 1 {
		t.Fatalf("first: %v, %d fetches", err, fetches.Load())
	}
	// Fresh: no request.
	now = now.Add(30 * time.Second)
	if b, err := fetch(ctx); err != nil || string(b) != string(doc) || fetches.Load() != 1 {
		t.Fatalf("fresh: %v, %d fetches", err, fetches.Load())
	}
	// Stale: a conditional request, answered 304.
	now = now.Add(10 * time.Minute)
	if b, err := fetch(ctx); err != nil || string(b) != string(doc) || fetches.Load() != 2 || notModified.Load() != 1 {
		t.Fatalf("revalidated: %v, %d fetches, %d 304", err, fetches.Load(), notModified.Load())
	}
	// The 304 renewed freshness.
	now = now.Add(30 * time.Second)
	if _, err := fetch(ctx); err != nil || fetches.Load() != 2 {
		t.Fatalf("fresh after 304: %v, %d fetches", err, fetches.Load())
	}
	// A rotation is found at once through the forced refresh of an
	// unknown kid, despite the cache.
	rotated := jwksJSON(k1, k2)
	served.Store(&rotated)
	v := verifier(fetch)
	v.Keys.Now = clock
	if err := v.Keys.Refresh(ctx); err != nil || fetches.Load() != 2 {
		t.Fatalf("periodic refresh while fresh: %v, %d fetches", err, fetches.Load())
	}
	now = now.Add(DefaultJWKSMinRefreshInterval)
	if _, err := v.Verify(ctx, k2.sign(t, nil, goodClaims()), nil); err != nil || fetches.Load() != 3 {
		t.Fatalf("k2: %v, %d fetches", err, fetches.Load())
	}
	// no-cache: every fetch asks (conditionally).
	cacheControl.Store("no-cache")
	now = now.Add(20 * time.Minute)
	for range 2 {
		if _, err := fetch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if fetches.Load() != 5 {
		t.Fatalf("no-cache: %d fetches", fetches.Load())
	}
}

func TestJWKSFreshUntil(t *testing.T) {
	now := testNow
	h := func(kv ...string) http.Header {
		out := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			out.Add(kv[i], kv[i+1])
		}
		return out
	}
	for _, c := range []struct {
		h    http.Header
		want time.Duration
	}{
		{h(), 0},
		{h("Cache-Control", "public, max-age=300"), 5 * time.Minute},
		{h("Cache-Control", "max-age=300", "Age", "100"), 200 * time.Second},
		{h("Cache-Control", "max-age=999999"), maxJWKSFreshness},
		{h("Cache-Control", "max-age=300, no-cache"), 0},
		{h("Cache-Control", "no-store"), 0},
		{h("Cache-Control", "max-age=junk"), 0},
		{h("Date", now.Format(http.TimeFormat), "Expires", now.Add(time.Hour).Format(http.TimeFormat)), time.Hour},
		{h("Expires", "0"), 0},
	} {
		if got := jwksFreshUntil(c.h, now).Sub(now); got != c.want {
			t.Errorf("%v: %v, want %v", c.h, got, c.want)
		}
	}
}

func TestMultiPlatformVerifier(t *testing.T) {
	ctx := context.Background()
	k1 := newTestKey(t, "k1", "EdDSA")
	k2 := newTestKey(t, "k2", "ES256")
	static := func(k testKey) JWKSFetcher {
		b := jwksJSON(k)
		return func(context.Context) ([]byte, error) { return b, nil }
	}
	v1 := verifier(static(k1))
	v1.Issuer = "https://platform-a.example"
	v2 := verifier(static(k2))
	v2.Issuer = "https://platform-b.example"
	if err := v1.Keys.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := v2.Keys.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	multi, err := NewMultiPlatformVerifier(v1, v2)
	if err != nil {
		t.Fatal(err)
	}

	c1 := goodClaims()
	c1["iss"] = "https://platform-a.example"
	tok1 := k1.sign(t, nil, c1)
	got1, err := multi.Verify(ctx, tok1, nil)
	if err != nil || got1.Issuer != "https://platform-a.example" {
		t.Fatalf("issuer A: %+v %v", got1, err)
	}

	c2 := goodClaims()
	c2["iss"] = "https://platform-b.example"
	tok2 := k2.sign(t, nil, c2)
	got2, err := multi.Verify(ctx, tok2, nil)
	if err != nil || got2.Issuer != "https://platform-b.example" {
		t.Fatalf("issuer B: %+v %v", got2, err)
	}

	// Cross-issuer key confusion must be rejected.
	crossTok := k1.sign(t, nil, c2)
	if _, err := multi.Verify(ctx, crossTok, nil); !errors.Is(err, ErrPlatformToken) {
		t.Errorf("cross-issuer token accepted: %v", err)
	}
	// Unknown issuer must be rejected.
	c3 := goodClaims()
	c3["iss"] = "https://untrusted.example"
	if _, err := multi.Verify(ctx, k1.sign(t, nil, c3), nil); !errors.Is(err, ErrPlatformToken) {
		t.Errorf("unknown issuer accepted: %v", err)
	}
	// Duplicate issuer rejected.
	if _, err := NewMultiPlatformVerifier(v1, v1); err == nil {
		t.Error("duplicate issuer should fail")
	}
}
