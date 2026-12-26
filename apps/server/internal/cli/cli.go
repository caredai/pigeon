// Package cli defines pigeon's command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/caredai/pigeon/apps/server/internal/app"
)

// Version is set at link time with -ldflags "-X …/cli.Version=…".
var Version = "dev"

// EnvPrefix prefixes the environment variable of every flag: --spec-url is
// also PIGEON_SPEC_URL. A flag on the command line wins.
const EnvPrefix = "PIGEON_"

// Execute runs the command line and returns the process exit code.
func Execute(args []string, stdout, stderr io.Writer) int {
	root := newRoot(stdout, stderr, os.LookupEnv, app.Run, app.Migrate)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(stderr, "pigeon:", err)
		return 1
	}
	return 0
}

// lookupEnv is os.LookupEnv; tests substitute a map.
type lookupEnv func(string) (string, bool)

func newRoot(stdout, stderr io.Writer, env lookupEnv, serve, migrate runFunc) *cobra.Command {
	root := &cobra.Command{
		Use:           "pigeon",
		Short:         "Pigeon serverless PostgreSQL control plane",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintln(cmd.OutOrStdout(), Version)
		},
	})
	root.AddCommand(newServe(stderr, env, serve), newMigrate(stderr, env, migrate), newToken(env), newWebhookSink(env))
	return root
}

// runFunc is app.Run or app.Migrate; tests substitute a recorder.
type runFunc func(context.Context, app.Config, *slog.Logger) error

func newServe(stderr io.Writer, env lookupEnv, run runFunc) *cobra.Command {
	cfg := app.Config{}
	var role, configFile string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the control plane",
		Long: `Run the control plane. Every flag can also be set in a TOML config file
(--config / PIGEON_CONFIG) or with an environment variable (--spec-url is
PIGEON_SPEC_URL; precedence: flag > env > config file > default). Secrets are
read only from the environment: PIGEON_SIGNING_KEY (Ed25519 PKCS #8 PEM, unless
--signing-key-file is set), PIGEON_PROXY_TOKEN, PIGEON_API_TOKEN (and optional
comma-separated PIGEON_API_TOKENS for key rotation; optional with --jwt-jwks-url
or --jwt-jwks-file, which accept platform JWTs too), with --topology storcon
PIGEON_STORCON_HOOK_TOKEN (storage_controller's --control-plane-jwt-token),
with --webhook-url PIGEON_WEBHOOK_SECRET (whsec_<base64>, the Standard
Webhooks signing secret), and PIGEON_SECRETS_KEY (base64 AES-256 key that
seals stored secrets such as tenant telemetry export headers and the Data
API's role passwords).`,
		Args: cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := bindEnv(cmd.Flags(), env); err != nil {
				return err
			}
			if configFile != "" {
				if err := bindTOMLFile(cmd.Flags(), configFile); err != nil {
					return err
				}
			}
			cfg.SigningKeyPEM, _ = env(EnvPrefix + "SIGNING_KEY")
			cfg.ProxyToken, _ = env(EnvPrefix + "PROXY_TOKEN")
			cfg.APIToken, _ = env(EnvPrefix + "API_TOKEN")
			if extra, ok := env(EnvPrefix + "API_TOKENS"); ok {
				for part := range strings.SplitSeq(extra, ",") {
					if tok := strings.TrimSpace(part); tok != "" {
						cfg.APITokens = append(cfg.APITokens, tok)
					}
				}
			}
			cfg.Storage.HookToken, _ = env(EnvPrefix + "STORCON_HOOK_TOKEN")
			cfg.Metering.WebhookSecret, _ = env(EnvPrefix + "WEBHOOK_SECRET")
			cfg.Metering.Backup.AccessKeyID, _ = env(EnvPrefix + "USAGE_BACKUP_ACCESS_KEY_ID")
			cfg.Metering.Backup.SecretAccessKey, _ = env(EnvPrefix + "USAGE_BACKUP_SECRET_ACCESS_KEY")
			cfg.TenantTelemetry.SecretsKey, _ = env(EnvPrefix + "SECRETS_KEY")
			r, err := app.ParseRole(role)
			cfg.Role = r
			return err
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runWithSignals(cmd, stderr, cfg, run)
		},
	}
	f := cmd.Flags()
	f.StringVar(&configFile, "config", "", "path to a pigeon.toml configuration file (flags and PIGEON_* env vars override it)")
	f.StringVar(&role, "role", string(app.RoleAll), "process role: all, api or worker")
	f.StringVar(&cfg.HTTPAddr, "http-addr", ":8080", "address of the API, hooks and health endpoints")
	f.BoolVar(&cfg.MetricsRoute, "metrics-route", false, "serve Pigeon's own metrics at GET /metrics on --http-addr in the Prometheus text format (no tenant labels; turns metrics on)")
	f.StringVar(&cfg.API.Addr, "api-addr", "", "serve the public API on this address instead of --http-addr (needed for TLS)")
	f.StringVar(&cfg.API.TLSCertFile, "api-tls-cert-file", "", "TLS certificate (PEM) of --api-addr; reloaded when the file changes")
	f.StringVar(&cfg.API.TLSKeyFile, "api-tls-key-file", "", "TLS private key (PEM) of --api-addr")
	f.StringVar(&cfg.API.ClientCAFile, "api-client-ca-file", "", "CA bundle (PEM) that verifies client certificates on --api-addr (mTLS)")
	f.StringVar(&cfg.API.ClientAuth, "api-client-auth", app.ClientAuthRequire, "with --api-client-ca-file: require a client certificate, or verify-if-given")
	f.BoolVar(&cfg.API.EnforcePrincipalAuth, "api-enforce-principal-auth", false, "restrict each JWT principal to projects it created (the static API key bypasses)")
	f.StringVar(&cfg.API.JWT.JWKSURL, "jwt-jwks-url", "", "https URL of the platform JWKS; turns on platform JWT authentication")
	f.StringVar(&cfg.API.JWT.JWKSFile, "jwt-jwks-file", "", "platform JWKS file, instead of --jwt-jwks-url; read again on every refresh")
	f.StringVar(&cfg.API.JWT.IssuersFile, "jwt-issuers-file", "", "JSON file listing additional trusted JWT issuers (multi-issuer platform auth)")
	f.StringVar(&cfg.API.JWT.Issuer, "jwt-issuer", "", "required iss of platform JWTs")
	f.StringVar(&cfg.API.JWT.Audience, "jwt-audience", "", "required aud of platform JWTs")
	f.DurationVar(&cfg.API.JWT.MaxTTL, "jwt-max-ttl", time.Hour, "longest exp - iat a platform JWT may have")
	f.DurationVar(&cfg.API.JWT.RefreshInterval, "jwt-jwks-refresh-interval", 5*time.Minute, "how often the JWKS is fetched again (an unknown kid also fetches it, at most every 30s)")
	f.BoolVar(&cfg.API.JWT.RequireCertBinding, "jwt-require-cert-binding", false, `reject platform JWTs not bound to the client certificate (cnf "x5t#S256", RFC 8705)`)
	addStoreFlags(f, &cfg)
	f.StringVar(&cfg.RegionID, "region-id", "local", "region stamped on new projects")
	f.StringVar(&cfg.ProxyDomain, "proxy-domain", "", "domain of the proxy's endpoint hostnames, for the connection URIs CreateProject returns (empty: none)")
	f.BoolVar(&cfg.AllowBaselinePgVersion, "allow-baseline-pg-version", false, "allow projects on the internal PostgreSQL 17 baseline")
	f.IntVar(&cfg.MaxWorkers, "max-workers", 0, "Operations a worker runs at once (0: the jobs default)")
	f.StringVar(&cfg.SigningKeyFile, "signing-key-file", "", "Ed25519 signing key, PKCS #8 PEM (or PIGEON_SIGNING_KEY)")
	f.StringVar(&cfg.SpecURL, "spec-url", "", "Pigeon's base URL as computes reach it, for the spec pull")
	f.DurationVar(&cfg.SpecTokenTTL, "spec-token-ttl", 24*time.Hour, "lifetime of a compute's spec-pull token")
	f.DurationVar(&cfg.WakeTimeout, "wake-timeout", 60*time.Second, "limit on one compute wake-up")
	f.StringSliceVar(&cfg.PreloadLibraries, "preload-libraries", []string{"pg_stat_statements", "pg_cron", "pg_partman_bgw", "pg_stash_advice"},
		"libraries every compute preloads after neon, where its PostgreSQL version has them (Neon's default set)")
	f.Float64Var(&cfg.AnonymizationCU, "anonymization-compute-cu", 0, "fixed size of the compute that masks anonymized branches, in CU (0: the Time Travel compute size)")
	f.DurationVar(&cfg.AnonymizationTimeout, "anonymization-timeout", time.Hour, "limit on one attempt of initializing or masking an anonymized branch")
	f.DurationVar(&cfg.ResizeTimeout, "resize-timeout", 2*time.Minute, "how long a compute may take to scale into new bounds before it is restarted with them (negative: do not wait)")
	f.DurationVar(&cfg.ScaleToZeroInterval, "scale-to-zero-interval", 15*time.Second, "how often the worker suspends idle computes (0: never)")
	f.DurationVar(&cfg.ReaperInterval, "reaper-interval", time.Minute, "how often the worker cleans up after failed computes (0: never)")
	f.DurationVar(&cfg.ComputeStaleAfter, "compute-stale-after", 5*time.Minute, "how long a compute may stay starting or suspending before the reaper takes over; above --wake-timeout")
	f.DurationVar(&cfg.PurgeInterval, "purge-interval", time.Hour, "how often the worker deletes the tenants of projects deleted more than 7 days ago (0: never)")
	f.DurationVar(&cfg.BranchExpiryInterval, "branch-expiry-interval", time.Minute, "how often the worker deletes branches whose expiry has passed (0: never)")
	f.DurationVar(&cfg.BranchArchiveInterval, "branch-archive-interval", time.Hour, "how often the worker archives unused branches (0: never)")
	f.DurationVar(&cfg.SnapshotInterval, "snapshot-interval", 5*time.Minute, "how often the worker takes due scheduled backups and deletes expired snapshots (0: never)")
	f.DurationVar(&cfg.SnapshotRestoreCooldown, "snapshot-restore-cooldown", 24*time.Hour, "how long after a restore from a snapshot the restored branch's children cannot be reset from it (0: no cooldown)")
	f.DurationVar(&cfg.BranchArchiveAge, "branch-archive-age", 14*24*time.Hour, "how old a branch must be before the worker archives it")
	f.DurationVar(&cfg.BranchArchiveIdle, "branch-archive-idle", 24*time.Hour, "how long a branch must go unused before the worker archives it")
	f.DurationVar(&cfg.TimelineReapInterval, "timeline-reap-interval", time.Hour, "how often the worker deletes orphaned timelines from storage (0: never)")
	f.DurationVar(&cfg.TimelineGrace, "timeline-grace", time.Hour, "how old an orphaned timeline must be before the worker deletes it")
	f.DurationVar(&cfg.TimeTravelReapInterval, "time-travel-reap-interval", 15*time.Second, "how often the worker stops idle Time Travel computes (0: never)")
	f.DurationVar(&cfg.TimeTravelIdle, "time-travel-idle", 30*time.Second, "how long a Time Travel compute may stay idle before the worker stops it")
	f.DurationVar(&cfg.MaintenanceInterval, "maintenance-interval", 5*time.Minute, "how often the worker schedules and performs the restarts that move computes to the current --compute-image (0: never)")
	f.DurationVar(&cfg.SlotGCInterval, "slot-gc-interval", time.Hour, "how often the worker cleans 40h inactive logical replication slots (0: never)")
	f.DurationVar(&cfg.SlotIdleTimeout, "slot-idle-timeout", 40*time.Hour, "how long an inactive logical replication slot may sit unused before GC")
	f.IntVar(&cfg.MaxTimeTravelPerProject, "max-time-travel-per-project", 4, "maximum concurrent Time Travel computes per project (-1: unlimited)")
	f.StringVar(&cfg.MaintenanceWindow, "maintenance-window", "1-7 03:00-04:00", "maintenance window of projects that set none: ISO weekdays (1 = Monday; lists and ranges) and a UTC time range, at least 1h within one day")
	f.DurationVar(&cfg.MaintenanceAfter, "maintenance-after", 28*24*time.Hour, "how long a compute must have run on an older image before maintenance restarts it")
	f.DurationVar(&cfg.MaintenanceNotice, "maintenance-notice", 24*time.Hour, "how far ahead maintenance is scheduled and announced (maintenance.scheduled webhook)")
	f.DurationVar(&cfg.StuckOperationInterval, "stuck-operation-interval", 5*time.Minute, "how often the worker fails Operations whose job is gone (0: never)")
	f.DurationVar(&cfg.StuckOperationAfter, "stuck-operation-after", 30*time.Minute, "how long an unfinished Operation may stay unchanged before the stuck-operation sweep checks its job")
	f.IntVar(&cfg.Cache.Size, "access-cache-size", 10000, "access-control answers cached per api process (0: no cache)")
	f.DurationVar(&cfg.Cache.TTL, "access-cache-ttl", time.Minute, "how long a cached access-control answer is kept")
	f.StringVar(&cfg.Cache.ValkeyURL, "valkey-url", "", "Valkey the proxies subscribe to, redis://[user:password@]host:port (or PIGEON_VALKEY_URL)")
	f.StringVar(&cfg.Cache.Bus, "cache-bus", "", "how cache invalidations travel: valkey, postgres or none (default: valkey with --valkey-url, else postgres)")
	f.StringVar(&cfg.Metering.Addr, "metering-addr", "", "address of the unauthenticated usage ingestion endpoints for the pageserver, proxy and autoscaler-agent; reachable by the data plane only (empty: off)")
	f.StringVar(&cfg.Metering.WebhookURL, "webhook-url", "", "receiver of the outbound Standard Webhooks (usage batches); empty: none")
	f.DurationVar(&cfg.Metering.AggregateInterval, "usage-aggregate-interval", time.Minute, "how often the worker counts usage into usage.batch webhooks (0: never)")
	f.DurationVar(&cfg.Metering.ComputeUsageInterval, "compute-usage-interval", time.Minute, "with --runtime docker, which has no autoscaler-agent: how often the worker reports the compute usage of running computes, and the window it reports (0: never)")
	f.DurationVar(&cfg.Metering.Retention, "usage-retention", 7*24*time.Hour, "how long counted usage samples and finished webhooks are kept")
	f.DurationVar(&cfg.Metering.SendInterval, "webhook-send-interval", 5*time.Second, "how often the worker delivers due webhooks (0: never)")
	f.IntVar(&cfg.Metering.MaxAttempts, "webhook-max-attempts", 20, "attempts before a webhook is abandoned")
	f.StringVar(&cfg.Metering.Backup.Endpoint, "usage-backup-endpoint", "", "S3-compatible endpoint of the bucket the proxy and the autoscaler-agent back their usage pushes up to")
	f.StringVar(&cfg.Metering.Backup.Bucket, "usage-backup-bucket", "", "that bucket; the worker recovers lost pushes from it (empty: no reconciliation). Credentials: PIGEON_USAGE_BACKUP_ACCESS_KEY_ID, PIGEON_USAGE_BACKUP_SECRET_ACCESS_KEY")
	f.StringVar(&cfg.Metering.Backup.Region, "usage-backup-region", "", "region that signs the bucket's requests (empty: us-east-1; R2: auto)")
	f.StringVar(&cfg.Metering.Backup.ProxyPrefix, "usage-backup-proxy-prefix", "", "prefix the proxy's backups are under (empty: not reconciled)")
	f.StringVar(&cfg.Metering.Backup.AutoscalerPrefix, "usage-backup-autoscaler-prefix", "", "prefix the autoscaler-agent's billing backups are under (empty: not reconciled)")
	f.DurationVar(&cfg.Metering.Backup.Interval, "usage-reconcile-interval", 15*time.Minute, "how often the worker reconciles usage against the backups (0: never)")
	f.DurationVar(&cfg.Metering.Backup.Lookback, "usage-reconcile-lookback", 3*time.Hour, "how far back each reconciliation reads")
	f.StringVar(&cfg.Runtime, "runtime", app.RuntimeDocker, "compute runtime: docker or neonvm")
	f.StringVar(&cfg.Docker.Image, "compute-image", "", "compute image, e.g. a local build of compute-node-v19 (with --runtime neonvm: a vm-builder image)")
	f.StringVar(&cfg.NeonVM.Kubeconfig, "neonvm-kubeconfig", "", "kubeconfig for the NeonVM cluster (empty: in-cluster service account)")
	f.StringVar(&cfg.NeonVM.Namespace, "neonvm-namespace", "default", "namespace of the compute VirtualMachines")
	f.StringVar(&cfg.NeonVM.Instance, "neonvm-instance", "default", "label that tells apart Pigeon instances sharing a namespace")
	f.StringVar(&cfg.NeonVM.SchedulerName, "neonvm-scheduler", "autoscale-scheduler", "scheduler of the compute VMs")
	f.BoolVar(&cfg.NeonVM.ExtraNetwork, "neonvm-extra-network", false, "attach VMs to the Multus overlay and route to status.extraNetIP, which survives live migration")
	f.StringVar(&cfg.NeonVM.MultusNetwork, "neonvm-multus-network", "", "NetworkAttachmentDefinition for --neonvm-extra-network, namespace/name (empty: the controller's default)")
	f.StringVar(&cfg.NeonVM.CPUScalingMode, "neonvm-cpu-scaling-mode", "", "spec.cpuScalingMode of compute VMs: QmpScaling or SysfsScaling, which arm64 needs (empty: the controller's default)")
	f.BoolVar(&cfg.NeonVM.DisableAcceleration, "neonvm-disable-acceleration", false, "run VMs without KVM (development clusters)")
	f.IntVar(&cfg.NeonVM.WarmPoolSize, "neonvm-warm-pool-size", 0, "number of pre-booted Empty-state NeonVMs kept ready for instant claim (0: off)")
	f.Float64Var(&cfg.NeonVM.WarmPoolMinCU, "neonvm-warm-pool-min-cu", 0.25, "minimum CU of warm-pool NeonVMs")
	f.Float64Var(&cfg.NeonVM.WarmPoolMaxCU, "neonvm-warm-pool-max-cu", 2, "maximum CU of warm-pool NeonVMs")
	f.DurationVar(&cfg.NeonVM.WarmPoolInterval, "neonvm-warm-pool-interval", 10*time.Second, "how often the worker reconciles the NeonVM warm pool")
	f.StringVar(&cfg.Docker.Network, "docker-network", "", "Docker network computes join (empty: the default bridge)")
	f.BoolVar(&cfg.Docker.PublishPorts, "docker-publish-ports", false, "publish compute ports on --docker-host-ip, for a Pigeon and proxy on the host")
	f.StringVar(&cfg.Docker.HostIP, "docker-host-ip", "127.0.0.1", "host IP published compute ports bind to")
	f.StringVar(&cfg.Docker.Instance, "docker-instance", "default", "label that tells apart Pigeon instances sharing a Docker daemon")
	f.BoolVar(&cfg.Docker.EnforceLimits, "docker-enforce-limits", false, "cap compute CPU and memory at the endpoint's maximum CU")
	f.StringVar(&cfg.EndpointStorage.Addr, "endpoint-storage-addr", "", "endpoint_storage host:port as computes reach it; primaries then offload their LFC state there and prewarm from it on start (empty: off)")
	f.StringVar(&cfg.EndpointStorage.URL, "endpoint-storage-url", "", "endpoint_storage as the worker reaches it, to delete purged tenants' objects (empty: http://<endpoint-storage-addr>)")
	f.StringVar(&cfg.RemoteExtensions.BaseURL, "remote-ext-base-url", "", "where computes download extension bundles (compute_ctl --remote-ext-base-url; empty: off)")
	f.StringVar(&cfg.RemoteExtensions.IndexURL, "remote-ext-index-url", "", "ext_index.json of the compute image's build, offered to PostgreSQL 19 computes (needs --remote-ext-base-url)")
	f.DurationVar(&cfg.EndpointStorage.OffloadInterval, "lfc-offload-interval", 5*time.Minute, "how often a primary saves its LFC state to endpoint_storage")
	f.StringVar(&cfg.Storage.ControllerURL, "storcon-url", "", "storage_controller HTTP API, http://host:port (worker; api too with --topology storcon)")
	f.StringVar(&cfg.Storage.Topology, "topology", app.TopologyStatic, "where compute specs find each tenant's pageservers and safekeepers: static (--pageserver-url, --safekeepers) or storcon (storage_controller's notify-attach and notify-safekeepers)")
	f.StringVar(&cfg.Storage.PageserverURL, "pageserver-url", "", "pageserver libpq address, postgresql://host:port (with --topology storcon: the fallback for tenants not reported yet)")
	f.Uint64Var(&cfg.Storage.PageserverID, "pageserver-id", 1, "pageserver node ID")
	f.StringSliceVar(&cfg.Storage.Safekeepers, "safekeepers", nil, "safekeeper host:port list, comma-separated (with --topology storcon: for timelines not reported yet)")
	f.BoolVar(&cfg.Storage.Auth, "storage-auth", false, "put a tenant-scoped storage JWT in every compute spec, for pageservers and safekeepers that check JWTs")
	f.DurationVar(&cfg.Storage.TokenTTL, "storage-token-ttl", 0, "lifetime of those tokens (0: no expiry; a compute keeps its token while it runs)")
	addTenantTelemetryFlags(f, &cfg)
	addDataAPIFlags(f, &cfg)
	return cmd
}

func newMigrate(stderr io.Writer, env lookupEnv, run runFunc) *cobra.Command {
	cfg := app.Config{}
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Apply River's migrations after checking the Atlas migrations",
		Long: `Apply River's migrations. The metadata schema itself is migrated with
` + "`atlas migrate apply`" + ` (libs/store/migrations); this command checks that it
ran first. Flags can also be set as PIGEON_<FLAG> environment variables.`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return bindEnv(cmd.Flags(), env) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runWithSignals(cmd, stderr, cfg, run)
		},
	}
	addStoreFlags(cmd.Flags(), &cfg)
	return cmd
}

func addStoreFlags(f *pflag.FlagSet, cfg *app.Config) {
	f.StringVar(&cfg.DatabaseURL, "database-url", "", "metadata store, postgres://… (PostgreSQL 17 or 18)")
	f.BoolVar(&cfg.SkipMigrationCheck, "skip-migration-check", false, "start without checking the Atlas migrations")
	f.StringVar(&cfg.RiverSchema, "river-schema", "river", "schema of River's tables")
}

func runWithSignals(cmd *cobra.Command, stderr io.Writer, cfg app.Config, run runFunc) error {
	cfg.Version = Version
	ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	err := run(ctx, cfg, log)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// bindEnv sets every flag not given on the command line from its
// PIGEON_<FLAG> environment variable, if set.
func bindEnv(fs *pflag.FlagSet, env lookupEnv) error {
	var errs []error
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Changed {
			return
		}
		name := EnvVar(f.Name)
		v, ok := env(name)
		if !ok {
			return
		}
		if err := f.Value.Set(v); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			return
		}
		f.Changed = true
	})
	return errors.Join(errs...)
}

// EnvVar is the environment variable of a flag.
func EnvVar(flag string) string {
	return EnvPrefix + strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}
