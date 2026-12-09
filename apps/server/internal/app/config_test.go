package app

import (
	"context"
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
	"github.com/caredai/pigeon/libs/pgident"
)

func testKeyPEM(t *testing.T) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func validConfig(t *testing.T, role Role) Config {
	return Config{
		Role:          role,
		DatabaseURL:   "postgres://localhost/pigeon",
		SigningKeyPEM: testKeyPEM(t),
		ProxyToken:    "secret",
		APIToken:      "api-secret",
		RegionID:      "local",
		SpecURL:       "http://pigeon:8080",
		SpecTokenTTL:  time.Hour,
		WakeTimeout:   time.Minute,
		Docker:        DockerConfig{Image: "compute-node-v19:local"},
		Storage: StorageConfig{
			ControllerURL: "http://storcon:1234",
			PageserverURL: "postgresql://pageserver:6400", PageserverID: 1, Safekeepers: []string{"sk:5454"},
		},
	}
}

func validJWT() JWTConfig {
	return JWTConfig{
		JWKSURL: "https://platform.example/.well-known/jwks.json", Issuer: "https://platform.example",
		Audience: "pigeon", MaxTTL: time.Hour, RefreshInterval: 5 * time.Minute,
	}
}

func TestConfigValidateAPI(t *testing.T) {
	tlsAPI := APIConfig{Addr: ":8443", TLSCertFile: "tls.crt", TLSKeyFile: "tls.key", ClientCAFile: "ca.crt", JWT: validJWT()}
	for name, mutate := range map[string]func(*Config){
		"JWT only":              func(c *Config) { c.APIToken, c.API.JWT = "", validJWT() },
		"JWT and API key":       func(c *Config) { c.API.JWT = validJWT() },
		"JWKS file":             func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.JWKSURL, c.API.JWT.JWKSFile = "", "/etc/jwks.json" },
		"own listener, no TLS":  func(c *Config) { c.API.Addr = ":8443" },
		"mTLS with binding":     func(c *Config) { c.API = tlsAPI; c.API.JWT.RequireCertBinding = true },
		"optional client certs": func(c *Config) { c.API = tlsAPI; c.API.ClientAuth = ClientAuthVerifyIfGiven },
		"worker ignores API":    func(c *Config) { c.Role, c.APIToken, c.API = RoleWorker, "", APIConfig{ClientAuth: "bogus"} },
	} {
		c := validConfig(t, RoleAll)
		mutate(&c)
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, tc := range map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"no credential":        {func(c *Config) { c.APIToken = "" }, "API credential"},
		"cert without key":     {func(c *Config) { c.API.Addr, c.API.TLSCertFile = ":8443", "tls.crt" }, "both"},
		"TLS on http-addr":     {func(c *Config) { c.API.TLSCertFile, c.API.TLSKeyFile = "c", "k" }, "own listener"},
		"CA without TLS":       {func(c *Config) { c.API.Addr, c.API.ClientCAFile = ":8443", "ca.crt" }, "need API TLS"},
		"same address":         {func(c *Config) { c.HTTPAddr, c.API.Addr = ":8080", ":8080" }, "must differ"},
		"bad client auth":      {func(c *Config) { c.API = tlsAPI; c.API.ClientAuth = "maybe" }, "client auth"},
		"URL and file":         {func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.JWKSFile = "f" }, "one of"},
		"http JWKS":            {func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.JWKSURL = "http://platform/jwks" }, "https URL"},
		"no issuer":            {func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.Issuer = "" }, "issuer"},
		"no audience":          {func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.Audience = "" }, "audience"},
		"long TTL":             {func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.MaxTTL = 48 * time.Hour }, "max TTL"},
		"zero TTL":             {func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.MaxTTL = 0 }, "max TTL"},
		"fast refresh":         {func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.RefreshInterval = time.Second }, "refresh interval"},
		"binding without mTLS": {func(c *Config) { c.API.JWT = validJWT(); c.API.JWT.RequireCertBinding = true }, "client certificates"},
		"binding without JWKS": {func(c *Config) { c.API.JWT.RequireCertBinding = true }, "needs a JWKS"},
	} {
		c := validConfig(t, RoleAPI)
		tc.mutate(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	for _, role := range []Role{RoleAll, RoleAPI, RoleWorker} {
		cfg := validConfig(t, role)
		if err := cfg.Validate(); err != nil {
			t.Errorf("%s: %v", role, err)
		}
	}
	// A worker needs no proxy token, an api process no storage
	// controller. Both need the storage topology: the worker pushes specs
	// with apply_config.
	w := validConfig(t, RoleWorker)
	w.ProxyToken, w.APIToken, w.RegionID = "", "", ""
	if err := w.Validate(); err != nil {
		t.Errorf("worker: %v", err)
	}
	w.Storage.Safekeepers = nil
	if err := w.Validate(); err == nil || !strings.Contains(err.Error(), "safekeepers") {
		t.Errorf("worker without safekeepers: %v", err)
	}
	a := validConfig(t, RoleAPI)
	a.Storage.ControllerURL = ""
	if err := a.Validate(); err != nil {
		t.Errorf("api: %v", err)
	}
	// With storage_controller's topology the pageserver URL is only a
	// fallback, and the api role needs the controller (node lookups) and
	// the hook token.
	for _, role := range []Role{RoleAll, RoleAPI, RoleWorker} {
		c := validConfig(t, role)
		c.Storage.Topology, c.Storage.PageserverURL, c.Storage.HookToken = TopologyStorcon, "", "hook-secret"
		if err := c.Validate(); err != nil {
			t.Errorf("storcon topology, %s: %v", role, err)
		}
	}
	m := validConfig(t, RoleAll)
	m.Metering = MeteringConfig{
		Addr: ":8081", WebhookURL: "https://hooks.example/pigeon", WebhookSecret: "whsec_" + strings.Repeat("A", 32),
		AggregateInterval: time.Minute, SendInterval: 5 * time.Second,
	}
	if err := m.Validate(); err != nil {
		t.Errorf("metering: %v", err)
	}
	// The api role does not sign.
	m.Role, m.Metering.WebhookSecret = RoleAPI, ""
	if err := m.Validate(); err != nil {
		t.Errorf("api metering without a secret: %v", err)
	}
	sw := validConfig(t, RoleWorker)
	sw.Storage.Topology = TopologyStorcon
	if err := sw.Validate(); err != nil {
		t.Errorf("storcon topology, worker without the hook token: %v", err)
	}
	for name, tc := range map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"no database":           {func(c *Config) { c.DatabaseURL = "" }, "database URL"},
		"no key":                {func(c *Config) { c.SigningKeyPEM = "" }, "signing key"},
		"no image":              {func(c *Config) { c.Docker.Image = "" }, "compute image"},
		"bad runtime":           {func(c *Config) { c.Runtime = "kvm" }, "runtime"},
		"no spec URL":           {func(c *Config) { c.SpecURL = "" }, "spec URL"},
		"slash spec URL":        {func(c *Config) { c.SpecURL = "http://pigeon:8080/" }, "trailing slash"},
		"bad spec URL":          {func(c *Config) { c.SpecURL = "pigeon:8080" }, "http(s) URL"},
		"no proxy token":        {func(c *Config) { c.ProxyToken = "" }, "proxy token"},
		"no API token":          {func(c *Config) { c.APIToken = "" }, "API credential"},
		"no region":             {func(c *Config) { c.RegionID = "" }, "region ID"},
		"no pageserver":         {func(c *Config) { c.Storage.PageserverURL = "" }, "pageserver URL"},
		"no storcon":            {func(c *Config) { c.Storage.ControllerURL = "" }, "storage controller URL"},
		"bad storcon":           {func(c *Config) { c.Storage.ControllerURL = "storcon:1234" }, "storage controller URL"},
		"no safekeepers":        {func(c *Config) { c.Storage.Safekeepers = nil }, "safekeepers"},
		"unknown topology":      {func(c *Config) { c.Storage.Topology = "dns" }, "topology"},
		"storcon without token": {func(c *Config) { c.Storage.Topology = TopologyStorcon }, "hook token"},
		"api storcon without URL": {func(c *Config) {
			c.Role, c.Storage.Topology, c.Storage.HookToken, c.Storage.ControllerURL = RoleAPI, TopologyStorcon, "t", ""
		}, "storage controller URL"},
		"zero wake timeout":      {func(c *Config) { c.WakeTimeout = 0 }, "must be positive"},
		"valkey bus without URL": {func(c *Config) { c.Cache.Bus = CacheBusValkey }, "Valkey URL"},
		"unknown bus":            {func(c *Config) { c.Cache.Bus = "kafka" }, "cache bus"},
		"cache without TTL":      {func(c *Config) { c.Cache.Size = 10 }, "TTL must be positive"},
		"short sweep":            {func(c *Config) { c.ScaleToZeroInterval = 10 * time.Millisecond }, "sweep interval"},
		"short purge":            {func(c *Config) { c.PurgeInterval = time.Millisecond }, "sweep interval"},
		"short branch expiry":    {func(c *Config) { c.BranchExpiryInterval = time.Millisecond }, "sweep interval"},
		"short timeline reaper":  {func(c *Config) { c.TimelineReapInterval = time.Millisecond }, "sweep interval"},
		"no timeline grace":      {func(c *Config) { c.TimelineReapInterval, c.TimelineGrace = time.Hour, 0 }, "grace period"},
		"no stuck threshold": {func(c *Config) {
			c.StuckOperationInterval, c.StuckOperationAfter = time.Minute, 0
		}, "stuck-operation threshold"},
		"short maintenance": {func(c *Config) { c.MaintenanceInterval = time.Millisecond }, "sweep interval"},
		"bad maintenance window": {func(c *Config) {
			c.MaintenanceInterval, c.MaintenanceWindow = time.Minute, "1-7 03:00-03:30"
		}, "--maintenance-window"},
		"no maintenance notice": {func(c *Config) {
			c.MaintenanceInterval, c.MaintenanceAfter = time.Minute, time.Hour
		}, "maintenance threshold"},
		"ingestion without webhooks": {func(c *Config) { c.Metering.Addr = ":8081" }, "--webhook-url"},
		"bad webhook URL": {func(c *Config) {
			c.Metering.WebhookURL, c.Metering.WebhookSecret = "hooks.example", "whsec_"+strings.Repeat("A", 32)
		}, "webhook URL"},
		"no webhook secret": {func(c *Config) { c.Metering.WebhookURL = "https://hooks.example/pigeon" }, "PIGEON_WEBHOOK_SECRET"},
		"short webhook send": {func(c *Config) {
			c.Metering.WebhookURL, c.Metering.WebhookSecret = "https://hooks.example", "whsec_"+strings.Repeat("A", 32)
			c.Metering.SendInterval = time.Millisecond
		}, "metering interval"},
		"short compute usage": {func(c *Config) {
			c.Metering.WebhookURL, c.Metering.WebhookSecret = "https://hooks.example", "whsec_"+strings.Repeat("A", 32)
			c.Metering.ComputeUsageInterval = time.Millisecond
		}, "metering interval"},
		"usage backup without prefixes": {func(c *Config) {
			c.Metering.WebhookURL, c.Metering.WebhookSecret = "https://hooks.example", "whsec_"+strings.Repeat("A", 32)
			c.Metering.Retention = 7 * 24 * time.Hour
			c.Metering.Backup = UsageBackupConfig{
				Endpoint: "https://s3.example", Bucket: "usage", AccessKeyID: "a", SecretAccessKey: "s",
				Interval: 15 * time.Minute, Lookback: 3 * time.Hour,
			}
		}, "--usage-backup-proxy-prefix"},
		"usage backup without credentials": {func(c *Config) {
			c.Metering.WebhookURL, c.Metering.WebhookSecret = "https://hooks.example", "whsec_"+strings.Repeat("A", 32)
			c.Metering.Retention = 7 * 24 * time.Hour
			c.Metering.Backup = UsageBackupConfig{
				Endpoint: "https://s3.example", Bucket: "usage", ProxyPrefix: "proxy",
				Interval: 15 * time.Minute, Lookback: 3 * time.Hour,
			}
		}, "PIGEON_USAGE_BACKUP_ACCESS_KEY_ID"},
		"usage backup lookback": {func(c *Config) {
			c.Metering.WebhookURL, c.Metering.WebhookSecret = "https://hooks.example", "whsec_"+strings.Repeat("A", 32)
			c.Metering.Retention = 7 * 24 * time.Hour
			c.Metering.Backup = UsageBackupConfig{
				Endpoint: "https://s3.example", Bucket: "usage", AccessKeyID: "a", SecretAccessKey: "s",
				AutoscalerPrefix: "billing", Interval: time.Hour, Lookback: time.Hour,
			}
		}, "lookback"},
		"early reaper": {func(c *Config) {
			c.ReaperInterval, c.ComputeStaleAfter = time.Minute, c.WakeTimeout
		}, "stale-after"},
	} {
		cfg := validConfig(t, RoleAll)
		tc.mutate(&cfg)
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestConfigSigner(t *testing.T) {
	cfg := validConfig(t, RoleAll)
	if _, err := cfg.signer(); err != nil {
		t.Fatal(err)
	}
	// The file wins over the environment.
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, []byte(cfg.SigningKeyPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.SigningKeyFile, cfg.SigningKeyPEM = path, "garbage"
	if _, err := cfg.signer(); err != nil {
		t.Fatal(err)
	}
	cfg.SigningKeyFile = filepath.Join(t.TempDir(), "missing.pem")
	if _, err := cfg.signer(); err == nil {
		t.Error("missing key file accepted")
	}
	cfg.SigningKeyFile, cfg.SigningKeyPEM = "", "garbage"
	if _, err := cfg.signer(); err == nil {
		t.Error("bad PEM accepted")
	}
}

func TestStorageAuthTopology(t *testing.T) {
	signer, err := crypto.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	tenant := pgident.TenantID{1, 2, 3}
	base := validConfig(t, RoleAll).Storage

	st, err := base.topology(nil, signer).Storage(context.Background(), tenant, pgident.TimelineID{4})
	if err != nil || st.StorageAuthToken != "" {
		t.Fatalf("without --storage-auth: %q %v", st.StorageAuthToken, err)
	}

	for _, ttl := range []time.Duration{0, time.Hour} {
		s := base
		s.Auth, s.TokenTTL = true, ttl
		st, err := s.topology(nil, signer).Storage(context.Background(), tenant, pgident.TimelineID{4})
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Pageservers) != 1 || len(st.Safekeepers) != 1 {
			t.Errorf("storage lost: %+v", st)
		}
		var c crypto.StorageClaims
		if err := crypto.Verify(st.StorageAuthToken, crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}, &c); err != nil {
			t.Fatal(err)
		}
		if c.Scope != crypto.ScopeTenant || c.TenantID != tenant.String() || (ttl == 0) != (c.ExpiresAt == 0) {
			t.Errorf("ttl %s: claims %+v", ttl, c)
		}
	}

	c := validConfig(t, RoleAll)
	c.Storage.TokenTTL = -time.Second
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "storage token TTL") {
		t.Errorf("negative storage token TTL: %v", err)
	}
}
