// Package crypto holds Pigeon's signing and credential primitives: EdDSA
// JWTs for storage_controller and compute_ctl, the JWKS handed to
// compute_ctl, SCRAM-SHA-256 verifiers, and generated passwords; and for
// the public API, the verification of platform JWTs against an external
// JWKS (PlatformVerifier, JWKSCache) and server TLS with client
// certificate verification (ServerTLS). It uses the standard library only.
package crypto

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var b64url = base64.RawURLEncoding

// Signer signs EdDSA (Ed25519) JWTs. Neon's storage_controller verifies
// them with libs/utils/src/auth.rs (EdDSA, exp optional), and compute_ctl
// with compute_tools/src/http/middleware/authorize.rs (JWKS, aud "compute").
type Signer struct {
	key ed25519.PrivateKey
	kid string
}

// NewSigner wraps key. The key ID is derived from the public key.
func NewSigner(key ed25519.PrivateKey) *Signer {
	pub := key.Public().(ed25519.PublicKey)
	sum := sha256.Sum256(pub)
	return &Signer{key: key, kid: b64url.EncodeToString(sum[:12])}
}

// GenerateSigner creates a signer with a new random key.
func GenerateSigner() (*Signer, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return NewSigner(key), nil
}

// ParseSignerPEM reads a PKCS #8 "PRIVATE KEY" PEM block, the format Neon's
// own tooling generates (openssl genpkey -algorithm ed25519).
func ParseSignerPEM(data []byte) (*Signer, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("crypto: no PRIVATE KEY PEM block")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("crypto: key is not Ed25519")
	}
	return NewSigner(key), nil
}

// PublicKeyPEM returns the public key as a "PUBLIC KEY" PEM block, which is
// what storage_controller and pageservers load (--public-key / auth key
// files).
func (s *Signer) PublicKeyPEM() []byte {
	der, err := x509.MarshalPKIXPublicKey(s.key.Public())
	if err != nil {
		panic(err) // cannot fail for Ed25519
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

// KeyID is the "kid" in headers and the JWKS.
func (s *Signer) KeyID() string { return s.kid }

// Sign returns a compact JWS of claims.
func (s *Signer) Sign(claims any) (string, error) {
	header, err := json.Marshal(map[string]string{"alg": "EdDSA", "typ": "JWT", "kid": s.kid})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signing := b64url.EncodeToString(header) + "." + b64url.EncodeToString(payload)
	sig := ed25519.Sign(s.key, []byte(signing))
	return signing + "." + b64url.EncodeToString(sig), nil
}

// StorageClaims are ../neon libs/utils/src/auth.rs Claims (checked against
// neon b4ca0cb8a on 2026-12-08). Neon reads tenant_id with #[serde(default)],
// so an absent tenant_id is None, and validates exp only when it is present
// (required_spec_claims is empty). endpoint_id is not modelled: it belongs to
// the "tenantendpoint" scope, which Pigeon does not issue.
type StorageClaims struct {
	// TenantID is the tenant's 32-hex-digit ID; only the "tenant" scope
	// carries one.
	TenantID  string `json:"tenant_id,omitempty"`
	Scope     string `json:"scope"`
	ExpiresAt int64  `json:"exp,omitempty"`
}

// Storage scopes are the serde names of libs/utils/src/auth.rs Scope. Who
// accepts which:
//   - pageserver (pageserver/src/auth.rs check_permission): "tenant" for its
//     own tenant, "pageserverapi" for everything; nothing else.
//   - safekeeper (safekeeper/src/auth.rs check_permission): "tenant" for its
//     own tenant, "safekeeperdata" for everything; nothing else.
//   - storage_controller (storage_controller/src/auth.rs, http.rs
//     check_permissions): the route's scope exactly, or "admin".
const (
	ScopeTenant         = "tenant"
	ScopePageserverAPI  = "pageserverapi"
	ScopeSafekeeperData = "safekeeperdata"
	ScopeGenerationsAPI = "generations_api"
	ScopeAdmin          = "admin"
	ScopeInfra          = "infra"
	ScopeScrubber       = "scrubber"
	ScopeControllerPeer = "controller_peer"
)

// StorageScopes lists the scopes NewStorageClaims accepts.
var StorageScopes = []string{
	ScopeTenant, ScopePageserverAPI, ScopeSafekeeperData, ScopeGenerationsAPI,
	ScopeAdmin, ScopeInfra, ScopeScrubber, ScopeControllerPeer,
}

// NewStorageClaims checks scope and tenantID and returns the claims of a
// storage token. The "tenant" scope requires a tenant ID (the pageserver
// unwraps it), and no other scope takes one. A ttl of 0 omits exp, so the
// token never expires; Neon itself issues such tokens to computes.
func NewStorageClaims(scope, tenantID string, now time.Time, ttl time.Duration) (StorageClaims, error) {
	if !slices.Contains(StorageScopes, scope) {
		return StorageClaims{}, fmt.Errorf("crypto: unknown storage scope %q (want one of %s)", scope, strings.Join(StorageScopes, ", "))
	}
	switch {
	case scope == ScopeTenant && tenantID == "":
		return StorageClaims{}, errors.New(`crypto: scope "tenant" needs a tenant ID`)
	case scope != ScopeTenant && tenantID != "":
		return StorageClaims{}, fmt.Errorf("crypto: scope %q takes no tenant ID", scope)
	case tenantID != "" && !isTenantID(tenantID):
		return StorageClaims{}, fmt.Errorf("crypto: tenant ID %q is not 32 lowercase hex digits", tenantID)
	case ttl < 0:
		return StorageClaims{}, errors.New("crypto: negative token lifetime")
	}
	c := StorageClaims{TenantID: tenantID, Scope: scope}
	if ttl > 0 {
		c.ExpiresAt = now.Add(ttl).Unix()
	}
	return c, nil
}

func isTenantID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// StorageToken signs a token for storage_controller with the given scope
// that expires after ttl.
func (s *Signer) StorageToken(scope string, now time.Time, ttl time.Duration) (string, error) {
	return s.Sign(StorageClaims{Scope: scope, ExpiresAt: now.Add(ttl).Unix()})
}

// TenantToken signs a "tenant" scope token for tenantID, the token a compute
// presents to the pageservers and safekeepers (ComputeSpec
// storage_auth_token). A ttl of 0 omits exp.
func (s *Signer) TenantToken(tenantID string, now time.Time, ttl time.Duration) (string, error) {
	c, err := NewStorageClaims(ScopeTenant, tenantID, now, ttl)
	if err != nil {
		return "", err
	}
	return s.Sign(c)
}

// EndpointStorageClaims are endpoint_storage's EndpointStorageClaims
// (../neon endpoint_storage/src/claims.rs): a token for one endpoint's
// objects on one timeline. endpoint_storage validates exp, which is
// required.
type EndpointStorageClaims struct {
	TenantID   string `json:"tenant_id"`
	TimelineID string `json:"timeline_id"`
	EndpointID string `json:"endpoint_id"`
	ExpiresAt  int64  `json:"exp"`
}

// EndpointStorageToken signs the token a compute presents to endpoint_storage
// to offload and prewarm its LFC state (ComputeSpec endpoint_storage_token).
func (s *Signer) EndpointStorageToken(tenantID, timelineID, endpointID string, now time.Time, ttl time.Duration) (string, error) {
	switch {
	case !isTenantID(tenantID) || !isTenantID(timelineID):
		return "", fmt.Errorf("crypto: tenant %q and timeline %q must be 32 lowercase hex digits", tenantID, timelineID)
	case endpointID == "":
		return "", errors.New("crypto: empty endpoint ID")
	case ttl <= 0:
		return "", errors.New("crypto: endpoint_storage tokens need a lifetime")
	}
	return s.Sign(EndpointStorageClaims{TenantID: tenantID, TimelineID: timelineID, EndpointID: endpointID, ExpiresAt: now.Add(ttl).Unix()})
}

// EndpointStoragePrefixClaims are endpoint_storage's DeletePrefixClaims: a
// token to delete every object under a tenant, or under one of its
// timelines or endpoints.
type EndpointStoragePrefixClaims struct {
	TenantID   string  `json:"tenant_id"`
	TimelineID *string `json:"timeline_id"`
	EndpointID *string `json:"endpoint_id"`
	ExpiresAt  int64   `json:"exp"`
}

// EndpointStorageTenantToken signs a token that deletes all of tenantID's
// objects in endpoint_storage (DELETE /{tenant_id}).
func (s *Signer) EndpointStorageTenantToken(tenantID string, now time.Time, ttl time.Duration) (string, error) {
	if !isTenantID(tenantID) {
		return "", fmt.Errorf("crypto: tenant ID %q is not 32 lowercase hex digits", tenantID)
	}
	return s.Sign(EndpointStoragePrefixClaims{TenantID: tenantID, ExpiresAt: now.Add(ttl).Unix()})
}

// ComputeAudience is compute_api::requests::COMPUTE_AUDIENCE.
const ComputeAudience = "compute"

// ComputeClaims are compute_api::requests::ComputeClaims for a token bound
// to one compute.
type ComputeClaims struct {
	ComputeID string   `json:"compute_id"`
	Audience  []string `json:"aud"`
	ExpiresAt int64    `json:"exp"`
}

// ComputeToken signs a token that only the compute with computeID accepts.
// compute_ctl validates exp, so ttl must cover the call.
func (s *Signer) ComputeToken(computeID string, now time.Time, ttl time.Duration) (string, error) {
	if computeID == "" {
		return "", errors.New("crypto: empty compute ID")
	}
	return s.Sign(ComputeClaims{ComputeID: computeID, Audience: []string{ComputeAudience}, ExpiresAt: now.Add(ttl).Unix()})
}

// SpecAudience is the audience of the token a compute presents when it
// pulls its spec from Pigeon (NEON_CONTROL_PLANE_TOKEN). It differs from
// ComputeAudience so a token Pigeon sends to compute_ctl cannot be replayed
// against Pigeon, and the other way round.
const SpecAudience = "pigeon-compute-spec"

// SpecToken signs the spec-pull token for computeID. The compute keeps it
// for its lifetime and presents it whenever compute_ctl (re)starts, so ttl
// should cover the longest expected compute lifetime; the endpoint's
// current compute ID is the real check.
func (s *Signer) SpecToken(computeID string, now time.Time, ttl time.Duration) (string, error) {
	if computeID == "" {
		return "", errors.New("crypto: empty compute ID")
	}
	return s.Sign(ComputeClaims{ComputeID: computeID, Audience: []string{SpecAudience}, ExpiresAt: now.Add(ttl).Unix()})
}

// VerifyComputeToken checks a token signed by a key in jwks, issued for
// audience and computeID, and not expired at now.
func VerifyComputeToken(token string, jwks JWKS, audience, computeID string, now time.Time) error {
	var c ComputeClaims
	if err := Verify(token, jwks, &c); err != nil {
		return err
	}
	switch {
	case !slices.Contains(c.Audience, audience):
		return fmt.Errorf("crypto: token audience %v, want %q", c.Audience, audience)
	case c.ComputeID == "" || c.ComputeID != computeID:
		return fmt.Errorf("crypto: token is for compute %q, not %q", c.ComputeID, computeID)
	case c.ExpiresAt == 0 || now.Unix() >= c.ExpiresAt:
		return errors.New("crypto: token expired")
	}
	return nil
}

// JWK is an OKP Ed25519 public key (RFC 8037).
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
}

// JWKS is a JSON Web Key Set. compute_ctl gets it in compute_ctl_config.
// Every key carries a kid: compute_ctl logs it when a key fails.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// JWK returns the signer's public key. During key rotation, publish the
// JWKs of both the old and the new signer.
func (s *Signer) JWK() JWK {
	return JWK{
		Kty: "OKP", Crv: "Ed25519", X: b64url.EncodeToString(s.key.Public().(ed25519.PublicKey)),
		Kid: s.kid, Alg: "EdDSA", Use: "sig",
	}
}

// Verify checks a token's signature against jwks and decodes its claims.
// It does not check exp or other claims; it exists for tests and for
// Pigeon's own endpoints.
func Verify(token string, jwks JWKS, claims any) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("crypto: malformed token")
	}
	sig, err := b64url.DecodeString(parts[2])
	if err != nil {
		return fmt.Errorf("crypto: signature: %w", err)
	}
	for _, k := range jwks.Keys {
		if k.Kty != "OKP" || k.Crv != "Ed25519" {
			continue
		}
		pub, err := b64url.DecodeString(k.X)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			continue
		}
		if ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig) {
			payload, err := b64url.DecodeString(parts[1])
			if err != nil {
				return err
			}
			return json.Unmarshal(payload, claims)
		}
	}
	return errors.New("crypto: no key verifies the token")
}
