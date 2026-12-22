package crypto

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Platform tokens are the short-lived JWTs upstream cloud platforms present
// to Pigeon's public API (architecture §5.2 item 2). They are signed by a
// key from the platform's JWKS with one of PlatformAlgs; "none" and the
// HMAC algorithms are never accepted.
var PlatformAlgs = []string{"EdDSA", "RS256", "ES256"}

// RegionClaim is the claim that scopes a platform token to one region: it
// must equal the server's region ID.
const RegionClaim = "region_id"

// ErrPlatformToken wraps every reason a platform token is rejected.
var ErrPlatformToken = errors.New("crypto: invalid platform token")

func tokenErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPlatformToken, fmt.Sprintf(format, args...))
}

// PlatformClaims are the checked claims of a platform token.
type PlatformClaims struct {
	Issuer    string
	Subject   string
	Audience  []string
	RegionID  string
	IssuedAt  time.Time
	ExpiresAt time.Time
	// CertThumbprint is cnf."x5t#S256" (RFC 8705), empty if unbound.
	CertThumbprint string
}

// Principal names the caller for idempotency scoping: issuer and subject,
// quoted so that no two pairs give the same string, and distinct from the
// static API key's principal.
func (c PlatformClaims) Principal() string {
	return "jwt " + strconv.Quote(c.Issuer) + " " + strconv.Quote(c.Subject)
}

// CertThumbprint is the RFC 8705 "x5t#S256" of cert: the base64url SHA-256
// of its DER encoding.
func CertThumbprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return b64url.EncodeToString(sum[:])
}

// PlatformVerifier checks platform tokens.
type PlatformVerifier struct {
	Keys *JWKSCache
	// Issuer must equal iss.
	Issuer string
	// Audience must be one of aud.
	Audience string
	// RegionID must equal the RegionClaim.
	RegionID string
	// MaxLifetime bounds exp - iat; DefaultMaxTokenLifetime if zero.
	MaxLifetime time.Duration
	// Leeway is the clock skew allowed on exp, nbf and iat;
	// DefaultTokenLeeway if zero.
	Leeway time.Duration
	// RequireCertBinding rejects tokens without cnf."x5t#S256". A token
	// that carries one must match the client certificate either way.
	RequireCertBinding bool
	// Now defaults to time.Now.
	Now func() time.Time
}

// Defaults of PlatformVerifier.
const (
	DefaultMaxTokenLifetime = time.Hour
	DefaultTokenLeeway      = 30 * time.Second
)

type tokenHeader struct {
	Alg  string          `json:"alg"`
	Kid  string          `json:"kid"`
	Typ  string          `json:"typ"`
	Crit json.RawMessage `json:"crit"`
}

// audience is a JWT aud: a string or an array of strings (RFC 7519 §4.1.3).
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*a = audience{s}
		return nil
	}
	var l []string
	if err := json.Unmarshal(b, &l); err != nil {
		return errors.New("aud is neither a string nor an array of strings")
	}
	*a = l
	return nil
}

type platformClaimsJSON struct {
	Iss      string   `json:"iss"`
	Sub      string   `json:"sub"`
	Aud      audience `json:"aud"`
	Exp      *float64 `json:"exp"`
	Nbf      *float64 `json:"nbf"`
	Iat      *float64 `json:"iat"`
	RegionID string   `json:"region_id"`
	Cnf      *struct {
		X5tS256 string `json:"x5t#S256"`
	} `json:"cnf"`
}

func unixTime(f float64) time.Time {
	sec := int64(f)
	return time.Unix(sec, int64((f-float64(sec))*1e9))
}

// Verify checks token's signature and claims. cert is the verified client
// certificate of the connection, nil without mTLS.
func (v *PlatformVerifier) Verify(ctx context.Context, token string, cert *x509.Certificate) (PlatformClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return PlatformClaims{}, tokenErr("not a compact JWS")
	}
	hb, err := b64url.DecodeString(parts[0])
	if err != nil {
		return PlatformClaims{}, tokenErr("header encoding")
	}
	var h tokenHeader
	if err := json.Unmarshal(hb, &h); err != nil {
		return PlatformClaims{}, tokenErr("header: %v", err)
	}
	switch {
	case !slices.Contains(PlatformAlgs, h.Alg):
		return PlatformClaims{}, tokenErr("algorithm %q is not allowed", h.Alg)
	case h.Crit != nil:
		return PlatformClaims{}, tokenErr("critical header parameters are not supported")
	case h.Typ != "" && !strings.EqualFold(h.Typ, "JWT") && !strings.EqualFold(h.Typ, "at+jwt"):
		return PlatformClaims{}, tokenErr("type %q is not a JWT", h.Typ)
	}
	sig, err := b64url.DecodeString(parts[2])
	if err != nil {
		return PlatformClaims{}, tokenErr("signature encoding")
	}
	keys, err := v.Keys.lookup(ctx, h.Kid, h.Alg)
	if err != nil {
		return PlatformClaims{}, err
	}
	signed := []byte(parts[0] + "." + parts[1])
	if !slices.ContainsFunc(keys, func(k publicKey) bool { return k.verify(h.Alg, signed, sig) }) {
		return PlatformClaims{}, tokenErr("signature does not verify")
	}
	pb, err := b64url.DecodeString(parts[1])
	if err != nil {
		return PlatformClaims{}, tokenErr("payload encoding")
	}
	var c platformClaimsJSON
	if err := json.Unmarshal(pb, &c); err != nil {
		return PlatformClaims{}, tokenErr("claims: %v", err)
	}
	return v.check(c, cert)
}

// MultiPlatformVerifier verifies platform tokens from several configured
// issuers, routing each token to the verifier matching its unverified "iss"
// claim so keys of one issuer can never sign for another.
type MultiPlatformVerifier struct {
	verifiers map[string]*PlatformVerifier
}

// NewMultiPlatformVerifier indexes vs by Issuer. Duplicate or empty issuers
// are rejected.
func NewMultiPlatformVerifier(vs ...*PlatformVerifier) (*MultiPlatformVerifier, error) {
	m := make(map[string]*PlatformVerifier, len(vs))
	for _, v := range vs {
		if v == nil || v.Issuer == "" {
			return nil, errors.New("crypto: platform verifier requires a non-empty issuer")
		}
		if _, dup := m[v.Issuer]; dup {
			return nil, fmt.Errorf("crypto: duplicate JWT issuer %q", v.Issuer)
		}
		m[v.Issuer] = v
	}
	if len(m) == 0 {
		return nil, errors.New("crypto: at least one platform verifier is required")
	}
	return &MultiPlatformVerifier{verifiers: m}, nil
}

// Verify dispatches token to the PlatformVerifier matching its "iss" claim.
func (m *MultiPlatformVerifier) Verify(ctx context.Context, token string, cert *x509.Certificate) (PlatformClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return PlatformClaims{}, tokenErr("not a compact JWS")
	}
	pb, err := b64url.DecodeString(parts[1])
	if err != nil {
		return PlatformClaims{}, tokenErr("payload encoding")
	}
	var peek struct {
		Iss string `json:"iss"`
	}
	if err := json.Unmarshal(pb, &peek); err != nil || peek.Iss == "" {
		return PlatformClaims{}, tokenErr("missing or invalid issuer")
	}
	v, ok := m.verifiers[peek.Iss]
	if !ok {
		return PlatformClaims{}, tokenErr("issuer %q is not trusted", peek.Iss)
	}
	return v.Verify(ctx, token, cert)
}

func (v *PlatformVerifier) check(c platformClaimsJSON, cert *x509.Certificate) (PlatformClaims, error) {
	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	leeway := cmpOr(v.Leeway, DefaultTokenLeeway)
	maxLife := cmpOr(v.MaxLifetime, DefaultMaxTokenLifetime)
	switch {
	case c.Iss == "" || c.Iss != v.Issuer:
		return PlatformClaims{}, tokenErr("issuer %q is not %q", c.Iss, v.Issuer)
	case c.Sub == "":
		return PlatformClaims{}, tokenErr("no subject")
	case !slices.Contains(c.Aud, v.Audience):
		return PlatformClaims{}, tokenErr("audience %v does not include %q", []string(c.Aud), v.Audience)
	case c.RegionID != v.RegionID:
		return PlatformClaims{}, tokenErr("%s %q is not this region (%q)", RegionClaim, c.RegionID, v.RegionID)
	case c.Exp == nil || c.Iat == nil:
		return PlatformClaims{}, tokenErr("exp and iat are required")
	}
	exp, iat := unixTime(*c.Exp), unixTime(*c.Iat)
	switch {
	case !now.Before(exp.Add(leeway)):
		return PlatformClaims{}, tokenErr("expired at %s", exp.UTC().Format(time.RFC3339))
	case iat.After(now.Add(leeway)):
		return PlatformClaims{}, tokenErr("issued in the future")
	case c.Nbf != nil && now.Add(leeway).Before(unixTime(*c.Nbf)):
		return PlatformClaims{}, tokenErr("not valid yet")
	case !exp.After(iat) || exp.Sub(iat) > maxLife:
		return PlatformClaims{}, tokenErr("lifetime %s is not within (0, %s]", exp.Sub(iat), maxLife)
	}
	out := PlatformClaims{
		Issuer: c.Iss, Subject: c.Sub, Audience: c.Aud, RegionID: c.RegionID,
		IssuedAt: iat, ExpiresAt: exp,
	}
	if c.Cnf != nil {
		out.CertThumbprint = c.Cnf.X5tS256
	}
	switch {
	case out.CertThumbprint == "" && v.RequireCertBinding:
		return PlatformClaims{}, tokenErr(`no cnf."x5t#S256" certificate binding`)
	case out.CertThumbprint == "":
	case cert == nil:
		return PlatformClaims{}, tokenErr("token is bound to a client certificate, but the connection has none")
	case subtle.ConstantTimeCompare([]byte(CertThumbprint(cert)), []byte(out.CertThumbprint)) != 1:
		return PlatformClaims{}, tokenErr("token is bound to another client certificate")
	}
	return out, nil
}

func cmpOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// publicKey is one verification key of a JWKS.
type publicKey struct {
	kid string
	// alg is the JWK's "alg"; empty allows every algorithm of the key type.
	alg string
	key crypto.PublicKey
}

func (k publicKey) verify(alg string, signed, sig []byte) bool {
	if k.alg != "" && k.alg != alg {
		return false
	}
	switch key := k.key.(type) {
	case ed25519.PublicKey:
		return alg == "EdDSA" && ed25519.Verify(key, signed, sig)
	case *rsa.PublicKey:
		if alg != "RS256" {
			return false
		}
		sum := sha256.Sum256(signed)
		return rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) == nil
	case *ecdsa.PublicKey:
		if alg != "ES256" || len(sig) != 64 {
			return false
		}
		sum := sha256.Sum256(signed)
		r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
		return ecdsa.Verify(key, sum[:], r, s)
	}
	return false
}

func (k publicKey) fits(alg string) bool {
	if k.alg != "" && k.alg != alg {
		return false
	}
	switch k.key.(type) {
	case ed25519.PublicKey:
		return alg == "EdDSA"
	case *rsa.PublicKey:
		return alg == "RS256"
	case *ecdsa.PublicKey:
		return alg == "ES256"
	}
	return false
}

// minRSABits is the smallest RSA modulus accepted.
const minRSABits = 2048

type rawJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	X   string `json:"x"`
	Y   string `json:"y"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// ParsePublicJWKS reads a JWKS. Keys Pigeon cannot use (another key type
// or curve, "use" other than "sig", an algorithm outside PlatformAlgs, RSA
// below 2048 bits) are skipped; a set with no usable key is an error.
func ParsePublicJWKS(data []byte) ([]publicKey, error) {
	var set struct {
		Keys []rawJWK `json:"keys"`
	}
	if err := json.Unmarshal(data, &set); err != nil {
		return nil, fmt.Errorf("crypto: JWKS: %w", err)
	}
	var out []publicKey
	for _, j := range set.Keys {
		if (j.Use != "" && j.Use != "sig") || (j.Alg != "" && !slices.Contains(PlatformAlgs, j.Alg)) {
			continue
		}
		k := publicKey{kid: j.Kid, alg: j.Alg}
		switch {
		case j.Kty == "OKP" && j.Crv == "Ed25519":
			x, err := b64url.DecodeString(j.X)
			if err != nil || len(x) != ed25519.PublicKeySize {
				continue
			}
			k.key = ed25519.PublicKey(x)
		case j.Kty == "RSA":
			n, err1 := b64url.DecodeString(j.N)
			e, err2 := b64url.DecodeString(j.E)
			if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
				continue
			}
			pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
			if pub.N.BitLen() < minRSABits || pub.E < 3 || pub.E%2 == 0 {
				continue
			}
			k.key = pub
		case j.Kty == "EC" && j.Crv == "P-256":
			x, err1 := b64url.DecodeString(j.X)
			y, err2 := b64url.DecodeString(j.Y)
			if err1 != nil || err2 != nil || len(x) != 32 || len(y) != 32 {
				continue
			}
			pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), slices.Concat([]byte{4}, x, y))
			if err != nil {
				continue
			}
			k.key = pub
		default:
			continue
		}
		out = append(out, k)
	}
	if len(out) == 0 {
		return nil, errors.New("crypto: JWKS has no usable signing key")
	}
	return out, nil
}

// JWKSFetcher returns the raw JWKS document.
type JWKSFetcher func(ctx context.Context) ([]byte, error)

// maxJWKSBytes caps a JWKS document.
const maxJWKSBytes = 1 << 20

// maxJWKSFreshness caps how long a JWKS response's caching headers can
// keep HTTPJWKS from asking again.
const maxJWKSFreshness = 24 * time.Hour

// HTTPJWKS fetches a JWKS with GET from url and honours HTTP caching
// (RFC 9111): while the last response is fresh (Cache-Control max-age,
// else Expires; at most a day) a periodic refresh reuses it without a
// request, and later requests are conditional (If-None-Match,
// If-Modified-Since), a 304 keeping the document. no-store and no-cache
// responses are fetched again each time. A refresh for an unknown kid
// (JWKSCache) always asks the server, so a rotated key is found at once.
func HTTPJWKS(client *http.Client, url string) JWKSFetcher {
	return httpJWKS(client, url, time.Now)
}

func httpJWKS(client *http.Client, url string, now func() time.Time) JWKSFetcher {
	var (
		mu         sync.Mutex
		body       []byte
		etag, mod  string
		freshUntil time.Time
	)
	return func(ctx context.Context) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if body != nil && !forcedRefresh(ctx) && now().Before(freshUntil) {
			return body, nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/jwk-set+json, application/json")
		if body != nil {
			if etag != "" {
				req.Header.Set("If-None-Match", etag)
			}
			if mod != "" {
				req.Header.Set("If-Modified-Since", mod)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotModified && body != nil:
			freshUntil = jwksFreshUntil(resp.Header, now())
			return body, nil
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("crypto: JWKS %s: HTTP %d", url, resp.StatusCode)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes+1))
		if err != nil {
			return nil, err
		}
		if len(b) > maxJWKSBytes {
			return nil, fmt.Errorf("crypto: JWKS %s is larger than %d bytes", url, maxJWKSBytes)
		}
		if _, err := ParsePublicJWKS(b); err != nil {
			// Not cached: the next refresh asks again in full.
			return b, nil
		}
		body, etag, mod = b, resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
		if cacheDirective(resp.Header, "no-store") {
			body, etag, mod = nil, "", ""
		}
		freshUntil = jwksFreshUntil(resp.Header, now())
		return b, nil
	}
}

// jwksFreshUntil is when a response with header h, received at now,
// stops being fresh: max-age (or Expires), capped at maxJWKSFreshness;
// now for no-cache, no-store or neither header.
func jwksFreshUntil(h http.Header, now time.Time) time.Time {
	if cacheDirective(h, "no-cache") || cacheDirective(h, "no-store") {
		return now
	}
	var d time.Duration
	if v, ok := cacheDirectiveValue(h, "max-age"); ok {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return now
		}
		d = time.Duration(min(n, int64(maxJWKSFreshness/time.Second))) * time.Second
	} else if e := h.Get("Expires"); e != "" {
		t, err := http.ParseTime(e)
		if err != nil {
			return now
		}
		base := now
		if date, err := http.ParseTime(h.Get("Date")); err == nil {
			base = date
		}
		d = min(t.Sub(base), maxJWKSFreshness)
	}
	if age, err := strconv.ParseInt(h.Get("Age"), 10, 64); err == nil && age > 0 {
		d -= time.Duration(age) * time.Second
	}
	if d <= 0 {
		return now
	}
	return now.Add(d)
}

// cacheDirective reports whether Cache-Control in h has directive name.
func cacheDirective(h http.Header, name string) bool {
	_, ok := cacheDirectiveValue(h, name)
	return ok
}

// cacheDirectiveValue returns the value of the Cache-Control directive
// name in h.
func cacheDirectiveValue(h http.Header, name string) (string, bool) {
	for _, line := range h.Values("Cache-Control") {
		for d := range strings.SplitSeq(line, ",") {
			k, v, _ := strings.Cut(strings.TrimSpace(d), "=")
			if strings.EqualFold(k, name) {
				return strings.Trim(v, `"`), true
			}
		}
	}
	return "", false
}

type forceRefreshKey struct{}

// forcedRefresh reports whether ctx asks a fetcher to bypass its cache.
func forcedRefresh(ctx context.Context) bool {
	v, _ := ctx.Value(forceRefreshKey{}).(bool)
	return v
}

// FileJWKS reads a JWKS file; each refresh reads it again.
func FileJWKS(path string) JWKSFetcher {
	return func(context.Context) ([]byte, error) { return os.ReadFile(path) }
}

// Defaults of JWKSCache.
const (
	DefaultJWKSRefreshInterval    = 5 * time.Minute
	DefaultJWKSMinRefreshInterval = 30 * time.Second
)

// JWKSCache holds the keys of a JWKS. Run refreshes them periodically; a
// token with an unknown kid triggers a refresh too, at most once per
// MinRefreshInterval, so forged kids cannot flood the JWKS endpoint. A
// failed refresh keeps the keys it had.
type JWKSCache struct {
	Fetch JWKSFetcher
	// RefreshInterval is the period of Run; DefaultJWKSRefreshInterval if
	// zero.
	RefreshInterval time.Duration
	// MinRefreshInterval spaces refreshes caused by unknown kids;
	// DefaultJWKSMinRefreshInterval if zero.
	MinRefreshInterval time.Duration
	// OnError, if set, is told about failed refreshes.
	OnError func(error)
	// Now defaults to time.Now.
	Now func() time.Time

	refreshMu sync.Mutex // serializes fetches
	mu        sync.RWMutex
	keys      []publicKey
	lastTry   time.Time
}

func (c *JWKSCache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Refresh fetches the JWKS now.
func (c *JWKSCache) Refresh(ctx context.Context) error {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	return c.refreshLocked(ctx)
}

func (c *JWKSCache) refreshLocked(ctx context.Context) error {
	c.mu.Lock()
	c.lastTry = c.now()
	c.mu.Unlock()
	b, err := c.Fetch(ctx)
	if err == nil {
		var keys []publicKey
		if keys, err = ParsePublicJWKS(b); err == nil {
			c.mu.Lock()
			c.keys = keys
			c.mu.Unlock()
			return nil
		}
	}
	if c.OnError != nil {
		c.OnError(err)
	}
	return err
}

// Run refreshes the keys every RefreshInterval until ctx ends.
func (c *JWKSCache) Run(ctx context.Context) {
	t := time.NewTicker(cmpOr(c.RefreshInterval, DefaultJWKSRefreshInterval))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = c.Refresh(ctx)
		}
	}
}

// candidates returns the keys that may have signed a token with kid and
// alg. Without a kid, every key that fits alg is a candidate.
func (c *JWKSCache) candidates(kid, alg string) []publicKey {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []publicKey
	for _, k := range c.keys {
		if (kid == "" || k.kid == kid) && k.fits(alg) {
			out = append(out, k)
		}
	}
	return out
}

// lookup returns the candidate keys, refreshing once (rate limited) when
// there are none.
func (c *JWKSCache) lookup(ctx context.Context, kid, alg string) ([]publicKey, error) {
	if keys := c.candidates(kid, alg); len(keys) > 0 {
		return keys, nil
	}
	c.refreshMu.Lock()
	// Another caller may have refreshed while this one waited.
	if keys := c.candidates(kid, alg); len(keys) > 0 {
		c.refreshMu.Unlock()
		return keys, nil
	}
	c.mu.RLock()
	due := c.lastTry.IsZero() || c.now().Sub(c.lastTry) >= cmpOr(c.MinRefreshInterval, DefaultJWKSMinRefreshInterval)
	c.mu.RUnlock()
	if due {
		// The kid may be new: past any HTTP cache.
		_ = c.refreshLocked(context.WithValue(ctx, forceRefreshKey{}, true))
	}
	c.refreshMu.Unlock()
	if keys := c.candidates(kid, alg); len(keys) > 0 {
		return keys, nil
	}
	return nil, tokenErr("no %s key with kid %q", alg, kid)
}
