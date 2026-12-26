package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/api"
	"github.com/caredai/pigeon/libs/crypto"
)

// Client certificate modes (APIConfig.ClientAuth).
const (
	ClientAuthRequire       = "require"
	ClientAuthVerifyIfGiven = "verify-if-given"
)

// APIConfig configures the public API's own listener, its TLS and client
// certificates, and platform JWTs (architecture §5.2 item 2). The static
// API key is Config.APIToken.
type APIConfig struct {
	// Addr, if set, serves the public API on its own listener instead of
	// HTTPAddr, which then serves only the data-plane hooks and health
	// endpoints. TLS needs it: the proxy, compute_ctl and
	// storage_controller call the hooks over plain HTTP.
	Addr string
	// TLSCertFile and TLSKeyFile (PEM) turn on TLS for Addr.
	TLSCertFile string
	TLSKeyFile  string
	// ClientCAFile (PEM bundle) verifies client certificates (mTLS).
	ClientCAFile string
	// ClientAuth is ClientAuthRequire (default) or
	// ClientAuthVerifyIfGiven; the latter lets break-glass callers with
	// the API key connect without a certificate.
	ClientAuth string
	// EnforcePrincipalAuth restricts each JWT principal to projects it
	// created; the static API key remains admin/break-glass.
	EnforcePrincipalAuth bool
	JWT                  JWTConfig
}

// JWTConfig accepts short-lived JWTs of an upstream platform as bearer
// tokens. They are signed by a key of the platform's JWKS, from JWKSURL or
// JWKSFile, and carry iss = Issuer, aud ∋ Audience, the server's region ID
// in crypto.RegionClaim, exp and iat at most MaxTTL apart, and sub.
type JWTConfig struct {
	JWKSURL  string
	JWKSFile string
	Issuer   string
	Audience string
	// MaxTTL bounds exp - iat.
	MaxTTL time.Duration
	// RefreshInterval is how often the JWKS is fetched again; a token with
	// an unknown kid also fetches it, at most every 30 s.
	RefreshInterval time.Duration
	// RequireCertBinding rejects tokens not bound to the client
	// certificate (RFC 8705 cnf."x5t#S256"); it needs ClientCAFile.
	RequireCertBinding bool
	// IssuersFile, if set, points to a JSON array of additional issuer
	// configurations (multi-issuer platform JWT support).
	IssuersFile string
}

// JWTIssuerFileEntry is one entry in the JSON array of JWTConfig.IssuersFile.
type JWTIssuerFileEntry struct {
	JWKSURL            string `json:"jwks_url"`
	JWKSFile           string `json:"jwks_file"`
	Issuer             string `json:"issuer"`
	Audience           string `json:"audience"`
	MaxTTL             string `json:"max_ttl"`
	RefreshInterval    string `json:"refresh_interval"`
	RequireCertBinding bool   `json:"require_cert_binding"`
}

func (j JWTConfig) enabled() bool { return j.JWKSURL != "" || j.JWKSFile != "" || j.IssuersFile != "" }

// maxJWTTTL caps JWTConfig.MaxTTL: platform tokens are meant to be short.
const maxJWTTTL = 24 * time.Hour

// minJWKSRefresh is the smallest JWTConfig.RefreshInterval.
const minJWKSRefresh = time.Minute

func (c *Config) validateAPI() []error {
	var errs []error
	a, j := c.API, c.API.JWT
	if c.APIToken == "" && len(c.APITokens) == 0 && !j.enabled() {
		errs = append(errs, errors.New("an API credential is required: PIGEON_API_TOKEN(S), a JWKS (--jwt-jwks-url or --jwt-jwks-file), or both"))
	}
	tlsOn := a.TLSCertFile != "" || a.TLSKeyFile != ""
	switch {
	case (a.TLSCertFile == "") != (a.TLSKeyFile == ""):
		errs = append(errs, errors.New("API TLS needs both --api-tls-cert-file and --api-tls-key-file"))
	case tlsOn && a.Addr == "":
		errs = append(errs, errors.New("API TLS needs its own listener (--api-addr): the hooks on --http-addr stay plain HTTP"))
	case a.ClientCAFile != "" && !tlsOn:
		errs = append(errs, errors.New("client certificates (--api-client-ca-file) need API TLS (--api-tls-cert-file, --api-tls-key-file)"))
	}
	if a.Addr != "" && (a.Addr == c.HTTPAddr || a.Addr == c.Metering.Addr) {
		errs = append(errs, fmt.Errorf("API address %q must differ from --http-addr and --metering-addr", a.Addr))
	}
	switch a.ClientAuth {
	case "", ClientAuthRequire, ClientAuthVerifyIfGiven:
	default:
		errs = append(errs, fmt.Errorf("client auth %q is not %s or %s", a.ClientAuth, ClientAuthRequire, ClientAuthVerifyIfGiven))
	}
	if !j.enabled() {
		if j.RequireCertBinding {
			errs = append(errs, errors.New("--jwt-require-cert-binding needs a JWKS"))
		}
		return errs
	}
	if j.JWKSURL != "" || j.JWKSFile != "" {
		if j.JWKSURL != "" && j.JWKSFile != "" {
			errs = append(errs, errors.New("set one of --jwt-jwks-url and --jwt-jwks-file"))
		}
		if j.JWKSURL != "" {
			if u, err := url.Parse(j.JWKSURL); err != nil || u.Scheme != "https" || u.Host == "" {
				errs = append(errs, fmt.Errorf("JWKS URL (--jwt-jwks-url) %q must be an https URL", j.JWKSURL))
			}
		}
		if j.Issuer == "" || j.Audience == "" {
			errs = append(errs, errors.New("JWT issuer (--jwt-issuer) and audience (--jwt-audience) are required with a JWKS"))
		}
		if j.MaxTTL <= 0 || j.MaxTTL > maxJWTTTL {
			errs = append(errs, fmt.Errorf("JWT max TTL %s must be positive and at most %s", j.MaxTTL, maxJWTTTL))
		}
		if j.RefreshInterval < minJWKSRefresh {
			errs = append(errs, fmt.Errorf("JWKS refresh interval %s must be at least %s", j.RefreshInterval, minJWKSRefresh))
		}
	}
	if j.RequireCertBinding && a.ClientCAFile == "" {
		errs = append(errs, errors.New("--jwt-require-cert-binding needs client certificates (--api-client-ca-file)"))
	}
	return errs
}

func loadIssuerEntries(path string, defaults JWTConfig) ([]JWTConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("JWT issuers file %s: %w", path, err)
	}
	var entries []JWTIssuerFileEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("JWT issuers file %s: %w", path, err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("JWT issuers file %s: empty issuer list", path)
	}
	out := make([]JWTConfig, 0, len(entries))
	for i, e := range entries {
		jc := JWTConfig{
			JWKSURL:            e.JWKSURL,
			JWKSFile:           e.JWKSFile,
			Issuer:             e.Issuer,
			Audience:           e.Audience,
			MaxTTL:             defaults.MaxTTL,
			RefreshInterval:    defaults.RefreshInterval,
			RequireCertBinding: e.RequireCertBinding || defaults.RequireCertBinding,
		}
		if e.MaxTTL != "" {
			d, err := time.ParseDuration(e.MaxTTL)
			if err != nil {
				return nil, fmt.Errorf("JWT issuers file %s[%d] max_ttl: %w", path, i, err)
			}
			jc.MaxTTL = d
		}
		if e.RefreshInterval != "" {
			d, err := time.ParseDuration(e.RefreshInterval)
			if err != nil {
				return nil, fmt.Errorf("JWT issuers file %s[%d] refresh_interval: %w", path, i, err)
			}
			jc.RefreshInterval = d
		}
		if (jc.JWKSURL == "") == (jc.JWKSFile == "") {
			return nil, fmt.Errorf("JWT issuers file %s[%d]: set exactly one of jwks_url and jwks_file", path, i)
		}
		if jc.JWKSURL != "" {
			if u, err := url.Parse(jc.JWKSURL); err != nil || u.Scheme != "https" || u.Host == "" {
				return nil, fmt.Errorf("JWT issuers file %s[%d]: jwks_url %q must be https", path, i, jc.JWKSURL)
			}
		}
		if jc.Issuer == "" || jc.Audience == "" {
			return nil, fmt.Errorf("JWT issuers file %s[%d]: issuer and audience are required", path, i)
		}
		if jc.MaxTTL <= 0 || jc.MaxTTL > maxJWTTTL {
			return nil, fmt.Errorf("JWT issuers file %s[%d]: max_ttl %s out of range", path, i, jc.MaxTTL)
		}
		if jc.RefreshInterval < minJWKSRefresh {
			return nil, fmt.Errorf("JWT issuers file %s[%d]: refresh_interval %s below %s", path, i, jc.RefreshInterval, minJWKSRefresh)
		}
		out = append(out, jc)
	}
	return out, nil
}

// jwksTimeout bounds one JWKS fetch.
const jwksTimeout = 10 * time.Second

func buildSingleVerifier(ctx context.Context, regionID string, j JWTConfig, log *slog.Logger) (*crypto.PlatformVerifier, func(context.Context), error) {
	keys := &crypto.JWKSCache{
		RefreshInterval: j.RefreshInterval,
		OnError: func(err error) {
			log.Warn("api: JWKS refresh failed; keeping the keys", "issuer", j.Issuer, "error", err)
		},
	}
	if j.JWKSFile != "" {
		keys.Fetch = crypto.FileJWKS(j.JWKSFile)
	} else {
		keys.Fetch = crypto.HTTPJWKS(&http.Client{Timeout: jwksTimeout}, j.JWKSURL)
	}
	fctx, cancel := context.WithTimeout(ctx, jwksTimeout)
	defer cancel()
	if err := keys.Refresh(fctx); err != nil && j.JWKSFile != "" {
		return nil, nil, fmt.Errorf("JWKS file %s: %w", j.JWKSFile, err)
	}
	v := &crypto.PlatformVerifier{
		Keys:               keys,
		Issuer:             j.Issuer,
		Audience:           j.Audience,
		RegionID:           regionID,
		MaxLifetime:        j.MaxTTL,
		RequireCertBinding: j.RequireCertBinding,
	}
	return v, keys.Run, nil
}

// platformVerifier builds the JWT verifier (single-issuer or multi-issuer)
// and fetches every JWKS once. It returns the periodic refresh runner.
func platformVerifier(ctx context.Context, cfg Config, log *slog.Logger) (api.TokenVerifier, func(context.Context), error) {
	j := cfg.API.JWT
	var configs []JWTConfig
	if j.JWKSURL != "" || j.JWKSFile != "" {
		configs = append(configs, j)
	}
	if j.IssuersFile != "" {
		extra, err := loadIssuerEntries(j.IssuersFile, j)
		if err != nil {
			return nil, nil, err
		}
		for _, ec := range extra {
			if ec.RequireCertBinding && cfg.API.ClientCAFile == "" {
				return nil, nil, fmt.Errorf("JWT issuer %q requires client certificates (--api-client-ca-file)", ec.Issuer)
			}
		}
		configs = append(configs, extra...)
	}
	if len(configs) == 1 {
		return buildSingleVerifier(ctx, cfg.RegionID, configs[0], log)
	}
	verifiers := make([]*crypto.PlatformVerifier, 0, len(configs))
	runners := make([]func(context.Context), 0, len(configs))
	for _, jc := range configs {
		v, run, err := buildSingleVerifier(ctx, cfg.RegionID, jc, log)
		if err != nil {
			return nil, nil, err
		}
		verifiers = append(verifiers, v)
		runners = append(runners, run)
	}
	multi, err := crypto.NewMultiPlatformVerifier(verifiers...)
	if err != nil {
		return nil, nil, err
	}
	runAll := func(ctx context.Context) {
		var wg sync.WaitGroup
		for _, r := range runners {
			wg.Add(1)
			go func(fn func(context.Context)) {
				defer wg.Done()
				fn(ctx)
			}(r)
		}
		wg.Wait()
	}
	return multi, runAll, nil
}

// apiTLS returns the TLS configuration of the API listener, or nil
// without TLS. The certificate, key and client CA files are reloaded when
// they change (checked at most every crypto.DefaultTLSCheckInterval).
func apiTLS(a APIConfig, log *slog.Logger) (*tls.Config, error) {
	if a.TLSCertFile == "" {
		return nil, nil
	}
	st := &crypto.ServerTLS{
		CertFile: a.TLSCertFile, KeyFile: a.TLSKeyFile, ClientCAFile: a.ClientCAFile,
		ClientAuth: tls.RequireAndVerifyClientCert,
		OnReloadError: func(err error) {
			log.Warn("api: TLS files changed but did not load; keeping the previous ones", "error", err)
		},
	}
	if a.ClientAuth == ClientAuthVerifyIfGiven {
		st.ClientAuth = tls.VerifyClientCertIfGiven
	}
	return st.Config()
}
