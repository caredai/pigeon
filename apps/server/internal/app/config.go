package app

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/jobs"
	"github.com/caredai/pigeon/libs/metering"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/webhooks"
)

// Config is the process configuration. cli fills it from flags and
// PIGEON_* environment variables.
type Config struct {
	Role     Role
	HTTPAddr string
	Version  string
	// MetricsRoute serves Pigeon's own metrics at GET /metrics on
	// HTTPAddr in the Prometheus text format (architecture §2).
	MetricsRoute bool

	// DatabaseURL is the metadata store (PostgreSQL 17/18).
	DatabaseURL string
	// SkipMigrationCheck starts without checking that `atlas migrate
	// apply` is up to date.
	SkipMigrationCheck bool
	// RiverSchema holds River's tables (jobs.DefaultSchema if empty).
	RiverSchema string
	// MaxWorkers caps the Operations a worker runs at once.
	MaxWorkers int

	// SigningKeyFile or SigningKeyPEM is the Ed25519 key (PKCS #8 PEM)
	// for spec-pull, compute_ctl and storage tokens. Every process of a
	// deployment needs the same key.
	SigningKeyFile string
	SigningKeyPEM  string
	// ProxyToken authenticates the proxy (NEON_PROXY_TO_CONTROLPLANE_TOKEN).
	ProxyToken string
	// APIToken is the static API key of the public control API; empty
	// turns it off (API.JWT or APITokens must then be on).
	APIToken string
	// APITokens holds additional static API keys for zero-downtime key
	// rotation (PIGEON_API_TOKENS, comma-separated).
	APITokens []string
	// API configures the public API's listener, TLS and platform JWTs.
	API APIConfig
	// RegionID is stamped on every new project.
	RegionID string
	// ProxyDomain is the domain clients reach the proxy under; with it,
	// CreateProject returns connection URIs.
	ProxyDomain string
	// AllowBaselinePgVersion lets projects use the internal PG 17 baseline.
	AllowBaselinePgVersion bool
	// SpecURL is Pigeon's base URL as computes reach it
	// (compute_ctl --control-plane-uri), without a trailing slash.
	SpecURL string
	// SpecTokenTTL bounds a compute's spec-pull token.
	SpecTokenTTL time.Duration
	// WakeTimeout bounds one wake-up.
	WakeTimeout time.Duration
	// ResizeTimeout bounds how long a live resize may take before the
	// compute is restarted with its new bounds (control.ComputesConfig).
	ResizeTimeout time.Duration
	// AnonymizationCU is the fixed size of the compute that masks an
	// anonymized branch; 0 uses the Time Travel size.
	AnonymizationCU float64
	// AnonymizationTimeout bounds one attempt of initializing or masking
	// an anonymized branch (all of its databases).
	AnonymizationTimeout time.Duration
	// ScaleToZeroInterval is how often the worker suspends idle computes;
	// 0 disables scale-to-zero.
	ScaleToZeroInterval time.Duration
	// ReaperInterval is how often the worker cleans up after computes that
	// died; 0 disables the reaper.
	ReaperInterval time.Duration
	// ComputeStaleAfter is how long an endpoint may stay starting,
	// restarting or suspending before the reaper takes it over. It must
	// exceed WakeTimeout.
	ComputeStaleAfter time.Duration
	// PurgeInterval is how often the worker schedules the deletion of the
	// tenants of projects deleted more than core.SoftDeleteRetention ago;
	// 0 disables the purge.
	PurgeInterval time.Duration
	// BranchExpiryInterval is how often the worker deletes branches whose
	// expiry has passed (control.Sweeper.ExpireBranches); 0 disables it.
	BranchExpiryInterval time.Duration
	// BranchArchiveInterval is how often the worker archives unused
	// branches (control.Sweeper.ArchiveBranches); 0 disables it.
	BranchArchiveInterval time.Duration
	// BranchArchiveAge and BranchArchiveIdle are how old a branch must be
	// and how long it must have gone unused before that sweep archives it.
	BranchArchiveAge  time.Duration
	BranchArchiveIdle time.Duration
	// SnapshotInterval is how often the worker takes due scheduled
	// backups and deletes expired snapshots (control.Sweeper.Snapshots);
	// 0 disables both.
	SnapshotInterval time.Duration
	// SnapshotRestoreCooldown is how long after a restore from a snapshot
	// the children of the restored branch cannot be reset from it
	// (control.Config.SnapshotRestoreCooldown); 0 turns the rule off.
	SnapshotRestoreCooldown time.Duration
	// TimelineReapInterval is how often the worker deletes orphaned
	// timelines from storage (control.Sweeper.ReapTimelines); 0 disables
	// it.
	TimelineReapInterval time.Duration
	// TimelineGrace is how old an orphaned timeline must be before that
	// sweep deletes it.
	TimelineGrace time.Duration
	// TimeTravelReapInterval is how often the worker stops idle Time
	// Travel computes (control.Sweeper.ReapTimeTravel); 0 disables it.
	TimeTravelReapInterval time.Duration
	// TimeTravelIdle is how long a Time Travel compute may stay idle
	// before that sweep stops it.
	TimeTravelIdle time.Duration
	// MaintenanceInterval is how often the worker runs compute
	// maintenance (control.Sweeper.Maintain): it gives notice of and then
	// performs restarts that move computes to the current compute image;
	// 0 disables it.
	MaintenanceInterval time.Duration
	// MaintenanceWindow is the maintenance window of projects that set
	// none, in core.ParseMaintenanceWindow's format ("1-7 03:00-04:00":
	// ISO weekdays, then a UTC time range); empty means
	// control.DefaultMaintenanceWindow.
	MaintenanceWindow string
	// MaintenanceAfter is how long a compute must have run on an older
	// image before maintenance restarts it; MaintenanceNotice is how far
	// ahead it is scheduled.
	MaintenanceAfter  time.Duration
	MaintenanceNotice time.Duration
	// SlotGCInterval is how often the worker cleans 40h inactive logical
	// replication slots (0 disables it).
	SlotGCInterval time.Duration
	// SlotIdleTimeout is how long an inactive logical replication slot may
	// sit unused before GC (defaults to 40h).
	SlotIdleTimeout time.Duration
	// MaxTimeTravelPerProject caps concurrent Time Travel computes per
	// project (0 uses control.DefaultMaxTimeTravelPerProject; negative disables).
	MaxTimeTravelPerProject int
	// StuckOperationInterval is how often the worker fails Operations
	// whose job is gone (jobs.Client.FailStuckOperations); 0 disables it.
	StuckOperationInterval time.Duration
	// StuckOperationAfter is how long an unfinished Operation may stay
	// unchanged before that sweep checks its job.
	StuckOperationAfter time.Duration

	// Runtime is the compute runtime: docker (default) or neonvm.
	Runtime string
	Docker  DockerConfig
	NeonVM  NeonVMConfig
	// EndpointStorage, with an address, has primaries offload and prewarm
	// their LFC state.
	EndpointStorage EndpointStorageConfig
	// PreloadLibraries are added to every compute's
	// shared_preload_libraries after neon, where its PostgreSQL version
	// has them (computespec.PreloadableLibraries).
	PreloadLibraries []string
	// RemoteExtensions offers extension bundles that computes download
	// on demand (pg19-dev-plan X7).
	RemoteExtensions RemoteExtConfig
	Storage          StorageConfig
	Cache            CacheConfig
	Metering         MeteringConfig
	TenantTelemetry  TenantTelemetryConfig
	DataAPI          DataAPIConfig
}

// MeteringConfig configures usage ingestion and the outbound webhooks
// (architecture §5.1 item 6, §5.2 item 4).
type MeteringConfig struct {
	// Addr is where the api role serves the ingestion endpoints of the
	// pageserver, the proxy and the autoscaler-agent; empty serves none.
	// They are unauthenticated (none of the three sends credentials), so
	// only the data plane may reach this address.
	Addr string
	// WebhookURL receives the outbound webhooks; empty sends none, and the
	// worker then aggregates no usage either.
	WebhookURL string
	// WebhookSecret signs them: whsec_<base64>, from PIGEON_WEBHOOK_SECRET.
	WebhookSecret string
	// AggregateInterval is how often the worker counts usage into
	// usage.batch messages; 0 never.
	AggregateInterval time.Duration
	// ComputeUsageInterval is how often the worker reports the compute
	// usage of running computes on the Docker runtime, which has no
	// autoscaler-agent, and the length of the reported windows; 0 never.
	// It is ignored on NeonVM.
	ComputeUsageInterval time.Duration
	// Retention keeps counted samples and finished messages.
	Retention time.Duration
	// SendInterval is how often the worker delivers due messages.
	SendInterval time.Duration
	// MaxAttempts is how often a message is tried before it is abandoned.
	MaxAttempts int
	// Backup reconciles usage against the sources' object-storage
	// backups; its zero value does not.
	Backup UsageBackupConfig
}

// UsageBackupConfig points the worker's usage_reconcile task at the
// bucket the proxy (--metric-backup-collection-remote-storage) and the
// autoscaler-agent (billing.clients.s3) back their pushes up to
// (metering.Reconciler).
type UsageBackupConfig struct {
	// Endpoint and Bucket of the S3-compatible store; an empty Bucket
	// disables reconciliation. Region defaults to us-east-1 (R2: auto).
	Endpoint, Bucket, Region string
	// AccessKeyID and SecretAccessKey, from PIGEON_USAGE_BACKUP_ACCESS_KEY_ID
	// and PIGEON_USAGE_BACKUP_SECRET_ACCESS_KEY; read access suffices.
	AccessKeyID, SecretAccessKey string
	// ProxyPrefix and AutoscalerPrefix are where each source writes; a
	// source with an empty prefix is not reconciled.
	ProxyPrefix, AutoscalerPrefix string
	// Interval is how often the worker reconciles; 0 never.
	Interval time.Duration
	// Lookback is how far back each run reads.
	Lookback time.Duration
}

func (b *UsageBackupConfig) sources() []metering.BackupSource {
	var out []metering.BackupSource
	if b.ProxyPrefix != "" {
		out = append(out, metering.BackupSource{Source: core.UsageSourceProxy, Prefix: b.ProxyPrefix})
	}
	if b.AutoscalerPrefix != "" {
		out = append(out, metering.BackupSource{Source: core.UsageSourceAutoscaler, Prefix: b.AutoscalerPrefix})
	}
	return out
}

// Cache buses (CacheConfig.Bus).
const (
	CacheBusValkey   = "valkey"
	CacheBusPostgres = "postgres"
	CacheBusNone     = "none"
)

// CacheConfig configures the hooks' access-control cache and how
// invalidations travel (libs/cache).
type CacheConfig struct {
	// Size caps the cached access-control answers; 0 turns the cache off
	// (invalidations still reach the proxies).
	Size int
	// TTL bounds how long an answer is kept, and so how stale it can get
	// when an invalidation is lost.
	TTL time.Duration
	// ValkeyURL (redis://...) is the Valkey the proxies subscribe to.
	ValkeyURL string
	// Bus is valkey, postgres (LISTEN/NOTIFY between Pigeon replicas only)
	// or none (this process only). Empty: valkey with a ValkeyURL,
	// postgres otherwise.
	Bus string
}

func (c CacheConfig) busKind() string {
	switch {
	case c.Bus != "":
		return c.Bus
	case c.ValkeyURL != "":
		return CacheBusValkey
	}
	return CacheBusPostgres
}

// Compute runtimes (Config.Runtime).
const (
	RuntimeDocker = "docker"
	RuntimeNeonVM = "neonvm"
)

// DockerConfig configures the Docker compute runtime (libs/runtime/docker).
// Image is the compute image for either runtime: with neonvm, a VM image
// built by vm-builder.
type DockerConfig struct {
	Image         string
	Network       string
	PublishPorts  bool
	HostIP        string
	Instance      string
	EnforceLimits bool
}

// EndpointStorageConfig configures LFC offload and prewarm through
// endpoint_storage.
type EndpointStorageConfig struct {
	// Addr is endpoint_storage's host:port as computes reach it; empty
	// turns offload and prewarm off.
	Addr string
	// URL is where Pigeon reaches endpoint_storage to delete a purged
	// tenant's objects; empty uses http://Addr.
	URL string
	// OffloadInterval is how often a primary saves its LFC state.
	OffloadInterval time.Duration
}

// RemoteExtConfig configures remote extensions (computespec.RemoteExtSpec).
// Both fields are needed; with neither, computes get none.
type RemoteExtConfig struct {
	// BaseURL is compute_ctl's --remote-ext-base-url, e.g.
	// https://pigeon-assets.cared.dev/extensions. compute_ctl appends
	// <BUILD_TAG>/<arch>/v<PG>/extensions/<ext>.tar.zst.
	BaseURL string
	// IndexURL is the ext_index.json of the compute image's build, read
	// at startup. Its content does not depend on the architecture.
	IndexURL string
}

// NeonVMConfig configures the NeonVM compute runtime (libs/runtime/neonvm).
type NeonVMConfig struct {
	// Kubeconfig is a kubeconfig file; empty uses the in-cluster service
	// account.
	Kubeconfig    string
	Namespace     string
	Instance      string
	SchedulerName string
	// ExtraNetwork routes to status.extraNetIP on the Multus overlay
	// (MultusNetwork, "namespace/name").
	ExtraNetwork  bool
	MultusNetwork string
	// DisableAcceleration runs VMs without KVM (development clusters).
	DisableAcceleration bool
	// CPUScalingMode is the VMs' spec.cpuScalingMode (QmpScaling or
	// SysfsScaling); empty uses the controller's default.
	CPUScalingMode string
	// WarmPoolSize keeps this many Empty-state NeonVMs pre-booted for
	// sub-second cold starts (0 turns the warm pool off).
	WarmPoolSize int
	// WarmPoolMinCU and WarmPoolMaxCU set the hardware CU bounds of
	// warm-pool VMs (defaults to 0.25 and 2).
	WarmPoolMinCU float64
	WarmPoolMaxCU float64
	// WarmPoolInterval is how often the worker reconciles the warm pool
	// (defaults to 10 s).
	WarmPoolInterval time.Duration
}

// Topologies (StorageConfig.Topology).
const (
	// TopologyStatic puts every tenant on the one pageserver of
	// --pageserver-url: the local single-pageserver setup.
	TopologyStatic = "static"
	// TopologyStorcon takes each tenant's pageservers and each
	// timeline's safekeepers from what storage_controller reports with
	// notify-attach and notify-safekeepers.
	TopologyStorcon = "storcon"
)

// StorageConfig locates the storage layer: the storage_controller the
// worker creates tenants and timelines through, and where compute specs
// (served by the hooks, pushed by apply_config) find each tenant's
// pageservers and safekeepers.
type StorageConfig struct {
	// ControllerURL is the storage_controller's HTTP API,
	// http://host:port. Its auth public key must be the signing key's.
	ControllerURL string
	// Topology is TopologyStatic (default) or TopologyStorcon.
	Topology string
	// HookToken is the bearer token storage_controller sends to its
	// hooks (its --control-plane-jwt-token); TopologyStorcon only.
	HookToken string
	// PageserverURL is the pageserver's libpq address,
	// postgresql://host:port. With TopologyStorcon it is optional: the
	// fallback for tenants storage_controller has not reported yet.
	PageserverURL string
	PageserverID  uint64
	// Safekeepers are "host:port" of the safekeepers. With
	// TopologyStorcon they apply to timelines storage_controller has not
	// reported safekeepers for.
	Safekeepers []string
	// Auth puts a "tenant" scope storage token, signed with the signing
	// key, in every compute spec (storage_auth_token): required when the
	// pageservers and safekeepers validate JWTs against Pigeon's public
	// key.
	Auth bool
	// TokenTTL is the lifetime of those tokens; 0 omits exp. A compute
	// keeps its token for its lifetime (compute_ctl exports it as
	// NEON_AUTH_TOKEN when PostgreSQL starts), so a TTL must exceed the
	// longest-running compute.
	TokenTTL time.Duration
}

func (s StorageConfig) topologyKind() string {
	if s.Topology == "" {
		return TopologyStatic
	}
	return s.Topology
}

func (r Role) servesAPI() bool   { return r == RoleAll || r == RoleAPI }
func (r Role) runsWorkers() bool { return r == RoleAll || r == RoleWorker }

// maintenanceWindow parses MaintenanceWindow; empty is
// control.DefaultMaintenanceWindow.
func (c *Config) maintenanceWindow() (core.MaintenanceWindow, error) {
	if c.MaintenanceWindow == "" {
		return control.DefaultMaintenanceWindow, nil
	}
	return core.ParseMaintenanceWindow(c.MaintenanceWindow)
}

// Validate checks the settings the role needs.
func (c *Config) Validate() error {
	var errs []error
	need := func(ok bool, what string) {
		if !ok {
			errs = append(errs, fmt.Errorf("%s is required", what))
		}
	}
	need(c.DatabaseURL != "", "database URL (--database-url, PIGEON_DATABASE_URL)")
	need(c.SigningKeyFile != "" || c.SigningKeyPEM != "", "signing key (--signing-key-file or PIGEON_SIGNING_KEY)")
	need(c.Docker.Image != "", "compute image (--compute-image)")
	switch c.Runtime {
	case "", RuntimeDocker, RuntimeNeonVM:
	default:
		errs = append(errs, fmt.Errorf("runtime %q must be docker or neonvm", c.Runtime))
	}
	if c.SpecURL == "" {
		need(false, "spec URL (--spec-url)")
	} else if u, err := url.Parse(c.SpecURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.HasSuffix(c.SpecURL, "/") {
		errs = append(errs, fmt.Errorf("spec URL %q must be an http(s) URL without a trailing slash", c.SpecURL))
	}
	if rx := c.RemoteExtensions; rx.BaseURL != "" || rx.IndexURL != "" {
		for _, u := range []struct{ name, v string }{{"--remote-ext-base-url", rx.BaseURL}, {"--remote-ext-index-url", rx.IndexURL}} {
			if p, err := url.Parse(u.v); err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
				errs = append(errs, fmt.Errorf("%s %q must be an http(s) URL (both remote-extension flags are needed)", u.name, u.v))
			}
		}
	}
	// The hooks serve the spec pull and the worker's apply_config pushes
	// the same spec, so both roles need the storage topology.
	needStorcon := c.Role.runsWorkers()
	switch c.Storage.topologyKind() {
	case TopologyStatic:
		need(c.Storage.PageserverURL != "", "pageserver URL (--pageserver-url)")
	case TopologyStorcon:
		// The api role serves notify-attach and notify-safekeepers, which
		// look up pageservers and safekeepers in storage_controller's
		// registries.
		needStorcon = true
		if c.Role.servesAPI() {
			need(c.Storage.HookToken != "", "storage_controller hook token (PIGEON_STORCON_HOOK_TOKEN) for --topology storcon")
		}
	default:
		errs = append(errs, fmt.Errorf("topology %q is not static or storcon", c.Storage.Topology))
	}
	need(len(c.Storage.Safekeepers) > 0, "safekeepers (--safekeepers)")
	if needStorcon {
		if u, err := url.Parse(c.Storage.ControllerURL); c.Storage.ControllerURL == "" || err != nil ||
			(u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("storage controller URL (--storcon-url) %q must be an http(s) URL", c.Storage.ControllerURL))
		}
	}
	if c.Storage.TokenTTL < 0 {
		errs = append(errs, fmt.Errorf("storage token TTL %s must be 0 (no expiry) or positive", c.Storage.TokenTTL))
	}
	if c.SnapshotRestoreCooldown < 0 {
		errs = append(errs, fmt.Errorf("snapshot restore cooldown %s must be 0 (off) or positive", c.SnapshotRestoreCooldown))
	}
	for _, lib := range c.PreloadLibraries {
		if !computespec.IsPreloadable(lib) {
			errs = append(errs, fmt.Errorf("preload library %q is not one computes may preload (%s)", lib,
				strings.Join(computespec.PreloadableLibraries(core.PgVersionGA), ", ")))
		}
	}
	if c.AnonymizationCU != 0 && !computeplan.ValidSize(computeplan.CU(c.AnonymizationCU)) {
		errs = append(errs, fmt.Errorf("anonymization compute size %g CU is not a valid compute size", c.AnonymizationCU))
	}
	if c.AnonymizationTimeout < 0 {
		errs = append(errs, errors.New("anonymization timeout must not be negative"))
	}
	switch c.NeonVM.CPUScalingMode {
	case "", "QmpScaling", "SysfsScaling":
	default:
		errs = append(errs, fmt.Errorf("neonvm CPU scaling mode %q must be QmpScaling or SysfsScaling", c.NeonVM.CPUScalingMode))
	}
	if c.SpecTokenTTL <= 0 || c.WakeTimeout <= 0 {
		errs = append(errs, errors.New("spec token TTL and wake timeout must be positive"))
	}
	if c.Role.runsWorkers() {
		for _, d := range []time.Duration{c.ScaleToZeroInterval, c.ReaperInterval, c.PurgeInterval, c.BranchExpiryInterval, c.BranchArchiveInterval, c.SnapshotInterval, c.TimelineReapInterval, c.TimeTravelReapInterval, c.StuckOperationInterval, c.MaintenanceInterval, c.SlotGCInterval} {
			if d != 0 && d < jobs.MinPeriodicInterval {
				errs = append(errs, fmt.Errorf("sweep interval %s must be 0 (off) or at least %s", d, jobs.MinPeriodicInterval))
			}
		}
		if c.ReaperInterval != 0 && c.ComputeStaleAfter <= c.WakeTimeout {
			errs = append(errs, fmt.Errorf("compute stale-after %s must exceed the wake timeout %s", c.ComputeStaleAfter, c.WakeTimeout))
		}
		if c.TimelineReapInterval != 0 && c.TimelineGrace <= 0 {
			errs = append(errs, fmt.Errorf("orphaned-timeline grace period %s must be positive", c.TimelineGrace))
		}
		if c.StuckOperationInterval != 0 && c.StuckOperationAfter <= 0 {
			errs = append(errs, fmt.Errorf("stuck-operation threshold %s must be positive", c.StuckOperationAfter))
		}
		if c.MaintenanceInterval != 0 {
			if _, err := c.maintenanceWindow(); err != nil {
				errs = append(errs, fmt.Errorf("default maintenance window (--maintenance-window): %w", err))
			}
			if c.MaintenanceAfter <= 0 || c.MaintenanceNotice <= 0 {
				errs = append(errs, fmt.Errorf("maintenance threshold %s and notice %s must be positive", c.MaintenanceAfter, c.MaintenanceNotice))
			}
		}
	}
	errs = append(errs, c.Metering.validate(c.Role)...)
	errs = append(errs, c.TenantTelemetry.validate(c)...)
	errs = append(errs, c.DataAPI.validate(c)...)
	if c.Role.servesAPI() {
		need(c.ProxyToken != "", "proxy token (PIGEON_PROXY_TOKEN)")
		errs = append(errs, c.validateAPI()...)
		need(c.RegionID != "", "region ID (--region-id)")
		switch c.Cache.busKind() {
		case CacheBusValkey:
			need(c.Cache.ValkeyURL != "", "Valkey URL (--valkey-url) for --cache-bus valkey")
		case CacheBusPostgres, CacheBusNone:
		default:
			errs = append(errs, fmt.Errorf("cache bus %q is not valkey, postgres or none", c.Cache.Bus))
		}
		if c.Cache.Size < 0 || (c.Cache.Size > 0 && c.Cache.TTL <= 0) {
			errs = append(errs, errors.New("access cache size must not be negative, and its TTL must be positive"))
		}
	}
	return errors.Join(errs...)
}

func (m *MeteringConfig) validate(role Role) []error {
	var errs []error
	if role.servesAPI() && m.Addr != "" && m.WebhookURL == "" {
		errs = append(errs, errors.New("metering ingestion (--metering-addr) needs --webhook-url: usage is aggregated only for a receiver"))
	}
	if m.WebhookURL == "" {
		return errs
	}
	if u, err := url.Parse(m.WebhookURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Errorf("webhook URL (--webhook-url) %q must be an http(s) URL", m.WebhookURL))
	}
	if role.runsWorkers() {
		if _, err := webhooks.ParseSecret(m.WebhookSecret); err != nil {
			errs = append(errs, fmt.Errorf("webhook secret (PIGEON_WEBHOOK_SECRET): %w", err))
		}
		for _, d := range []time.Duration{m.AggregateInterval, m.SendInterval, m.ComputeUsageInterval} {
			if d != 0 && d < jobs.MinPeriodicInterval {
				errs = append(errs, fmt.Errorf("metering interval %s must be 0 (off) or at least %s", d, jobs.MinPeriodicInterval))
			}
		}
		if m.Retention < 0 || m.MaxAttempts < 0 {
			errs = append(errs, errors.New("metering retention and webhook attempts must not be negative"))
		}
		errs = append(errs, m.Backup.validate(m.Retention)...)
	}
	return errs
}

func (b *UsageBackupConfig) validate(retention time.Duration) []error {
	if b.Bucket == "" || b.Interval == 0 {
		return nil
	}
	var errs []error
	if u, err := url.Parse(b.Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Errorf("usage backup endpoint (--usage-backup-endpoint) %q must be an http(s) URL", b.Endpoint))
	}
	if b.AccessKeyID == "" || b.SecretAccessKey == "" {
		errs = append(errs, errors.New("usage backup credentials (PIGEON_USAGE_BACKUP_ACCESS_KEY_ID, PIGEON_USAGE_BACKUP_SECRET_ACCESS_KEY) are required"))
	}
	if len(b.sources()) == 0 {
		errs = append(errs, errors.New("usage backup bucket needs --usage-backup-proxy-prefix, --usage-backup-autoscaler-prefix or both"))
	}
	if b.Interval < jobs.MinPeriodicInterval {
		errs = append(errs, fmt.Errorf("usage reconcile interval %s must be 0 (off) or at least %s", b.Interval, jobs.MinPeriodicInterval))
	}
	if b.Lookback <= b.Interval || (retention > 0 && b.Lookback >= retention) {
		errs = append(errs, fmt.Errorf("usage reconcile lookback %s must exceed the interval %s and stay under the usage retention %s", b.Lookback, b.Interval, retention))
	}
	return errs
}

// signer loads the signing key.
func (c *Config) signer() (*crypto.Signer, error) {
	pem := []byte(c.SigningKeyPEM)
	if c.SigningKeyFile != "" {
		b, err := os.ReadFile(c.SigningKeyFile)
		if err != nil {
			return nil, fmt.Errorf("signing key: %w", err)
		}
		pem = b
	}
	s, err := crypto.ParseSignerPEM(pem)
	if err != nil {
		return nil, fmt.Errorf("signing key: %w", err)
	}
	return s, nil
}
