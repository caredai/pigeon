// Package app is Pigeon's composition root: the only place that wires
// infrastructure modules to core ports (architecture §3.1).
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/otelconnect"
	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river/rivertype"
	"github.com/riverqueue/rivercontrib/otelriver"

	"github.com/caredai/pigeon/apps/server/internal/api"
	"github.com/caredai/pigeon/apps/server/internal/hook"
	"github.com/caredai/pigeon/apps/server/internal/telemetry"
	"github.com/caredai/pigeon/libs/cache"
	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/jobs"
	"github.com/caredai/pigeon/libs/metering"
	"github.com/caredai/pigeon/libs/neon/anonymize"
	"github.com/caredai/pigeon/libs/neon/computectl"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/neon/schemaload"
	"github.com/caredai/pigeon/libs/neon/slotclean"
	"github.com/caredai/pigeon/libs/neon/storcon"
	"github.com/caredai/pigeon/libs/pgident"
	meteringv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/metering/v1"
	"github.com/caredai/pigeon/libs/runtime/docker"
	"github.com/caredai/pigeon/libs/runtime/neonvm"
	"github.com/caredai/pigeon/libs/store"
	"github.com/caredai/pigeon/libs/webhooks"
)

// Role selects which parts of the control plane a process runs.
type Role string

const (
	RoleAll    Role = "all"
	RoleAPI    Role = "api"
	RoleWorker Role = "worker"
)

// ParseRole validates a --role value.
func ParseRole(s string) (Role, error) {
	switch r := Role(s); r {
	case RoleAll, RoleAPI, RoleWorker:
		return r, nil
	}
	return "", fmt.Errorf("unknown role %q (want all, api or worker)", s)
}

// shutdownTimeout bounds each shutdown step: draining HTTP requests (a
// wake-up can take WakeTimeout) and finishing running Operations.
const shutdownTimeout = 30 * time.Second

// telemetryShutdownTimeout bounds the final export of spans and metrics.
const telemetryShutdownTimeout = 5 * time.Second

// process is what serve runs besides the health endpoints.
type process struct {
	// routes register the role's HTTP handlers.
	routes []func(*http.ServeMux)
	// api registers the public API when it has its own listener
	// (APIConfig.Addr); apiTLS is that listener's TLS, nil for plain
	// HTTP with h2c.
	api    func(*http.ServeMux)
	apiTLS *tls.Config
	// apiLn is the API's listener, set by Run (tests set it themselves).
	apiLn net.Listener
	// metering registers the usage ingestion endpoints, served on their
	// own listener (MeteringConfig.Addr); nil when off.
	metering func(*http.ServeMux)
	// jobs executes Operations; nil in the api role.
	jobs *jobs.Client
	// background runs while serving and must return once its context
	// ends (the cache invalidation subscriber).
	background []func(context.Context)
	// closers are closed in reverse order after shutdown.
	closers []func()
}

func (p *process) close() {
	for i := len(p.closers) - 1; i >= 0; i-- {
		p.closers[i]()
	}
}

// Run serves until ctx is done. Every role serves /healthz and /readyz.
// The api role serves the data-plane hooks (spec pull, proxy cplane-v1)
// and will serve the Connect and REST APIs; the worker role executes
// Operations. Both need the compute runtime: wake-up starts computes
// synchronously.
func Run(ctx context.Context, cfg Config, log *slog.Logger) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	tel, err := telemetry.New(ctx, telemetry.Config{Version: cfg.Version, Role: string(cfg.Role), Log: log, MetricsRoute: cfg.MetricsRoute})
	if err != nil {
		return fmt.Errorf("opentelemetry: %w", err)
	}
	tel.Install()
	// From here on, records logged with a context carry its trace, and
	// are exported too if OTEL_LOGS_EXPORTER or an endpoint asks for it.
	log = tel.Logger(log.Handler())
	defer func() {
		// After everything else stopped: flush what they recorded.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), telemetryShutdownTimeout)
		defer cancel()
		if err := tel.Shutdown(sctx); err != nil {
			log.Warn("opentelemetry shutdown", "err", err)
		}
	}()
	if tel.Traces || tel.Metrics || tel.Logs {
		log.Info("opentelemetry enabled", "traces", tel.Traces, "metrics", tel.Metrics, "logs", tel.Logs)
	}
	p, err := assemble(ctx, cfg, log, assembly{tel: tel})
	if err != nil {
		return err
	}
	defer p.close()
	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return err
	}
	var mln net.Listener
	if p.metering != nil {
		if mln, err = net.Listen("tcp", cfg.Metering.Addr); err != nil {
			_ = ln.Close()
			return err
		}
	}
	if p.api != nil {
		if p.apiLn, err = net.Listen("tcp", cfg.API.Addr); err != nil {
			_ = ln.Close()
			if mln != nil {
				_ = mln.Close()
			}
			return err
		}
	}
	return serve(ctx, cfg, log, ln, mln, p)
}

// assembly is what assemble takes besides the Config.
type assembly struct {
	// tel instruments the API, the hooks, the database pool and River;
	// nil records nothing.
	tel *telemetry.Telemetry
	// runtime replaces the configured compute runtime; tests set it.
	runtime core.ComputeRuntime
	// dataAPIRuntime replaces the Data API's runtime; tests set it.
	dataAPIRuntime core.DataAPIRuntime
}

// assemble connects to the store and wires the role's components.
func assemble(ctx context.Context, cfg Config, log *slog.Logger, opts assembly) (_ *process, err error) {
	tel := opts.tel
	if tel == nil {
		tel = telemetry.Noop()
	}
	p := &process{}
	defer func() {
		if err != nil {
			p.close()
		}
	}()
	opMetrics, err := newOperationMetrics(tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	if h := tel.MetricsHandler; h != nil {
		p.routes = append(p.routes, func(mux *http.ServeMux) { mux.Handle("GET /metrics", h) })
	}

	signer, err := cfg.signer()
	if err != nil {
		return nil, err
	}
	pool, err := openTracedPool(ctx, cfg.DatabaseURL, tel)
	if err != nil {
		return nil, err
	}
	p.closers = append(p.closers, pool.Close)
	riverOtel := []rivertype.Plugin{otelriver.NewMiddleware(&otelriver.MiddlewareConfig{
		TracerProvider: tel.TracerProvider,
		MeterProvider:  tel.MeterProvider,
		// The job's span links to the request that enqueued it.
		EnableTracePropagation: true,
	})}
	if cfg.SkipMigrationCheck {
		log.Warn("skipping the migration check")
	} else if err := store.CheckMigrations(ctx, pool); err != nil {
		return nil, err
	}
	coreStore := store.NewCoreStore(pool)

	runtime := opts.runtime
	if runtime == nil && cfg.Runtime == RuntimeNeonVM {
		warmBounds := computeplan.Bounds{
			Min: computeplan.CU(cfg.NeonVM.WarmPoolMinCU),
			Max: computeplan.CU(cfg.NeonVM.WarmPoolMaxCU),
		}
		if warmBounds.Min <= 0 {
			warmBounds.Min = 0.25
		}
		if warmBounds.Max < warmBounds.Min {
			warmBounds.Max = max(warmBounds.Min, 2)
		}
		nr, err := neonvm.NewFromKubeconfig(cfg.NeonVM.Kubeconfig, neonvm.Config{
			Image:               cfg.Docker.Image,
			Namespace:           cfg.NeonVM.Namespace,
			Instance:            cfg.NeonVM.Instance,
			SchedulerName:       cfg.NeonVM.SchedulerName,
			ExtraNetwork:        cfg.NeonVM.ExtraNetwork,
			MultusNetwork:       cfg.NeonVM.MultusNetwork,
			DisableAcceleration: cfg.NeonVM.DisableAcceleration,
			RemoteExtBaseURL:    cfg.RemoteExtensions.BaseURL,
			CPUScalingMode:      cfg.NeonVM.CPUScalingMode,
			WarmPoolSize:        cfg.NeonVM.WarmPoolSize,
			WarmPoolBounds:      warmBounds,
			WarmPoolSpecURL:     cfg.SpecURL,
			WarmPoolSpecToken: func(computeID string) (string, error) {
				return signer.SpecToken(computeID, time.Now(), cfg.SpecTokenTTL)
			},
			WarmPoolReadyCheck: func(probeCtx context.Context, warmID, httpAddr string) bool {
				pctx, cancel := context.WithTimeout(probeCtx, 2*time.Second)
				defer cancel()
				c := &computectl.Client{
					BaseURL:   "http://" + httpAddr,
					ComputeID: warmID,
					Token: func(_ context.Context, id string) (string, error) {
						return signer.ComputeToken(id, time.Now(), time.Minute)
					},
				}
				st, err := c.Status(pctx)
				return err == nil && st.Status == computectl.StatusEmpty
			},
			Log:           log,
			MeterProvider: tel.MeterProvider,
		})
		if err != nil {
			return nil, err
		}
		// Reads come from an informer cache from here on; the process
		// stops it on shutdown.
		if err := nr.Start(ctx); err != nil {
			return nil, err
		}
		p.closers = append(p.closers, nr.Stop)
		if cfg.Role.runsWorkers() && cfg.NeonVM.WarmPoolSize > 0 {
			interval := cfg.NeonVM.WarmPoolInterval
			if interval <= 0 {
				interval = 10 * time.Second
			}
			p.background = append(p.background, func(bgCtx context.Context) {
				if err := nr.ReconcileWarmPool(bgCtx); err != nil {
					log.WarnContext(bgCtx, "neonvm: warm pool reconcile failed", "err", err)
				}
				tick := time.NewTicker(interval)
				defer tick.Stop()
				for {
					select {
					case <-bgCtx.Done():
						return
					case <-tick.C:
						if err := nr.ReconcileWarmPool(bgCtx); err != nil {
							log.WarnContext(bgCtx, "neonvm: warm pool reconcile failed", "err", err)
						}
					}
				}
			})
		}
		runtime = nr
	}
	if runtime == nil {
		dr, dockerClient, err := docker.NewFromEnv(docker.Config{
			Image:            cfg.Docker.Image,
			Network:          cfg.Docker.Network,
			PublishPorts:     cfg.Docker.PublishPorts,
			HostIP:           cfg.Docker.HostIP,
			Instance:         cfg.Docker.Instance,
			EnforceLimits:    cfg.Docker.EnforceLimits,
			RemoteExtBaseURL: cfg.RemoteExtensions.BaseURL,
		})
		if err != nil {
			return nil, err
		}
		p.closers = append(p.closers, func() { _ = dockerClient.Close() })
		runtime = dr
	}

	hc := &http.Client{}
	jwks := crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}
	topology := cfg.Storage.topology(coreStore, signer)
	var prewarm *hook.Prewarm
	if cfg.EndpointStorage.Addr != "" {
		prewarm = &hook.Prewarm{
			Addr:            cfg.EndpointStorage.Addr,
			OffloadInterval: cfg.EndpointStorage.OffloadInterval,
			Mint: func(tenant pgident.TenantID, timeline pgident.TimelineID, endpointID string) (string, error) {
				// The compute keeps the token as long as its spec
				// token, which covers its lifetime.
				return signer.EndpointStorageToken(tenant.String(), timeline.String(), endpointID, time.Now(), cfg.SpecTokenTTL)
			},
		}
	}
	remoteExt, err := loadRemoteExtensions(ctx, hc, cfg.RemoteExtensions)
	if err != nil {
		return nil, err
	}
	extras := &hook.Extras{RemoteExtensions: remoteExt, PreloadLibraries: cfg.PreloadLibraries}
	configure, err := ComputeCtlConfigurer(signer, hc, topology, prewarm, extras, jwks)
	if err != nil {
		return nil, err
	}
	dataAPIRT, err := dataAPIRuntime(cfg, p, opts)
	if err != nil {
		return nil, err
	}
	// Every role gets the invalidator: the worker stops and replaces
	// computes, and the proxies must drop the addresses they cached for
	// them (architecture §4.4). Only the api keeps the access cache.
	accessCache, invalidator, err := cacheFor(cfg, pool, p, log)
	if err != nil {
		return nil, err
	}
	computes := control.NewComputes(coreStore, runtime, control.ComputesConfig{
		SpecURL: cfg.SpecURL,
		// The runtime defaults to the same image; naming it here records
		// it on every endpoint it starts (compute maintenance).
		Image: cfg.Docker.Image,
		SpecToken: func(computeID string) (string, error) {
			return signer.SpecToken(computeID, time.Now(), cfg.SpecTokenTTL)
		},
		Probe:         ComputeCtlProbe(signer, hc),
		Terminate:     ComputeCtlTerminator(signer, hc),
		Configure:     configure,
		Log:           log,
		WakeTimeout:   cfg.WakeTimeout,
		ResizeTimeout: cfg.ResizeTimeout,
		MaskingBounds: computeplan.Bounds{Min: computeplan.CU(cfg.AnonymizationCU), Max: computeplan.CU(cfg.AnonymizationCU)},
		History:       historyReader(cfg, signer),
		Archiver:      timelineArchiver(cfg, signer),
		SchemaDump:    ComputeCtlSchemaDump(signer, hc),
		SchemaLoad:    schemaload.Loader{},
		RoleSecret:    roleSecret,
		Anonymizer:    anonymize.Engine{},
		Invalidator:   invalidator,

		LogsExportHost:          cfg.TenantTelemetry.LogsExportHost,
		DataAPI:                 computesDataAPI(cfg, dataAPIRT),
		MaxTimeTravelPerProject: cfg.MaxTimeTravelPerProject,
		SlotCleaner:             slotclean.Cleaner{},
	})

	var svc *control.Service
	if cfg.Role.runsWorkers() {
		if err := jobs.Migrate(ctx, pool, cfg.RiverSchema); err != nil {
			return nil, err
		}
		storage := withEndpointStorage(storcon.NewStorage(&storcon.Client{
			BaseURL: cfg.Storage.ControllerURL,
			HTTP:    &http.Client{Timeout: storconTimeout},
			Tokens:  StorconTokens(signer),
		}), cfg.EndpointStorage, signer)
		var usageRuntime core.ComputeRuntime
		if cfg.Runtime != RuntimeNeonVM {
			usageRuntime = runtime
		}
		metered, err := meteringTasks(cfg.Metering, coreStore, usageRuntime, opMetrics, log)
		if err != nil {
			return nil, err
		}
		tenantTasks, err := tenantTelemetry(cfg.TenantTelemetry, p, func() *control.Service { return svc }, runtime, tel.MeterProvider, log)
		if err != nil {
			return nil, err
		}
		handlers := computes.OperationHandlers()
		maps.Copy(handlers, control.NewStorageOps(coreStore, storage, control.StorageOpsConfig{Log: log}).OperationHandlers())
		// The sweeps schedule through a Service on the same jobs client,
		// which exists only after jobs.New; they run only after Start.
		var sweeper *control.Sweeper
		p.jobs, err = jobs.New(pool, coreStore, jobs.Config{
			Schema:   cfg.RiverSchema,
			Handlers: handlers,
			Periodic: slices.Concat(periodicTasks(cfg, func() *control.Sweeper { return sweeper }, func() *jobs.Client { return p.jobs }, opMetrics, log),
				metered, tenantTasks, dataAPITasks(cfg, computes, func() *control.Service { return svc }, log)),
			MaxWorkers: cfg.MaxWorkers,
			ActionTimeouts: map[core.OperationAction]time.Duration{
				core.ActionInitAnonymization: cfg.AnonymizationTimeout,
				core.ActionAnonymizeBranch:   cfg.AnonymizationTimeout,
			},
			Plugins: riverOtel,
			Logger:  log,

			OnOperationStatus: chainOperationHooks(opMetrics.onStatus, operationWebhook(cfg.Metering)),
		})
		if err != nil {
			return nil, err
		}
		svc = control.New(coreStore, p.jobs, serviceConfig(cfg, invalidator, historyReader(cfg, signer), opMetrics))
		window, err := cfg.maintenanceWindow()
		if err != nil {
			return nil, err
		}
		sweeper = control.NewSweeper(svc, runtime, control.SweeperConfig{
			Activity:       ComputeCtlActivity(signer, hc),
			StaleAfter:     cfg.ComputeStaleAfter,
			TimelineGrace:  cfg.TimelineGrace,
			TimeTravelIdle: cfg.TimeTravelIdle,
			ArchiveAge:     cfg.BranchArchiveAge,
			ArchiveIdle:    cfg.BranchArchiveIdle,
			Image:          cfg.Docker.Image,

			MaintenanceWindow:        window,
			MaintenanceAfter:         cfg.MaintenanceAfter,
			MaintenanceNotice:        cfg.MaintenanceNotice,
			OnMaintenanceScheduled:   maintenanceWebhook(cfg.Metering),
			OnLargeMaintenanceNotice: maintenanceWebhook(cfg.Metering),
			OnMaintenanceCancelled:   maintenanceCancelWebhook(cfg.Metering),
			SlotCleaner:              slotclean.Cleaner{},
			SlotIdleTimeout:          cfg.SlotIdleTimeout,
			Log:                      log,
		})
	}
	if cfg.Role.servesAPI() {
		// The api role only enqueues Operations; in the all role the
		// worker's Service does both.
		if svc == nil {
			enqueuer, err := jobs.New(pool, nil, jobs.Config{Schema: cfg.RiverSchema, Plugins: riverOtel, Logger: log})
			if err != nil {
				return nil, err
			}
			svc = control.New(coreStore, enqueuer, serviceConfig(cfg, invalidator, historyReader(cfg, signer), opMetrics))
		}
		otelInterceptor, err := otelconnect.NewServerInterceptor(
			otelconnect.WithTracerProvider(tel.TracerProvider),
			otelconnect.WithMeterProvider(tel.MeterProvider),
			otelconnect.WithPropagator(tel.Propagator),
		)
		if err != nil {
			return nil, err
		}
		acfg := api.Config{
			Service: svc, Token: cfg.APIToken, Tokens: cfg.APITokens, EnforcePrincipalAuth: cfg.API.EnforcePrincipalAuth,
			ProxyDomain: cfg.ProxyDomain, Log: log,
			Interceptors: []connect.ServerInterceptor{otelInterceptor},
		}
		if cfg.DataAPI.enabled() {
			acfg.DataAPIAdvisors = computes
		}
		if acfg.Capabilities, err = capabilities(&cfg, remoteExt); err != nil {
			return nil, fmt.Errorf("capabilities: %w", err)
		}
		if cfg.API.JWT.enabled() {
			v, refresh, err := platformVerifier(ctx, cfg, log)
			if err != nil {
				return nil, err
			}
			acfg.JWT = v
			p.background = append(p.background, refresh)
		}
		a, err := api.New(acfg)
		if err != nil {
			return nil, err
		}
		if cfg.API.Addr == "" {
			p.routes = append(p.routes, a.Register)
		} else {
			p.api = a.Register
			if p.apiTLS, err = apiTLS(cfg.API, log); err != nil {
				return nil, err
			}
		}

		hcfg := hook.Config{
			Computes:    computes,
			AccessCache: accessCache,
			Topology:    topology,
			Prewarm:     prewarm,
			JWKS:        jwks,
			Extras:      extras,
			ProxyToken:  cfg.ProxyToken,
			Middleware:  tel.HTTPMiddleware(),
			OnWake:      opMetrics.onWake,
			Log:         log,
		}
		if cfg.Storage.topologyKind() == TopologyStorcon {
			hcfg.Storcon = &hook.StorconHook{
				Notifier: svc,
				// storage_controller gives a notification 10 s
				// (compute_hook.rs NOTIFY_REQUEST_TIMEOUT).
				Nodes: &storcon.Client{
					BaseURL: cfg.Storage.ControllerURL,
					HTTP:    &http.Client{Timeout: storconNodeTimeout},
					Tokens:  StorconTokens(signer),
				},
				Token: cfg.Storage.HookToken,
			}
		}
		h, err := hook.New(hcfg)
		if err != nil {
			return nil, err
		}
		p.routes = append(p.routes, h.Register)
		gw, err := dataAPIGateway(cfg, computes, log)
		if err != nil {
			return nil, err
		}
		if gw != nil {
			p.routes = append(p.routes, gw)
		}
		if cfg.Metering.Addr != "" {
			in := &metering.Ingester{Store: coreStore, Log: log}
			mw := tel.HTTPMiddleware()
			p.metering = func(mux *http.ServeMux) {
				inner := http.NewServeMux()
				in.Register(inner)
				for _, path := range []string{metering.PathPageserver, metering.PathProxy, metering.PathAutoscaler} {
					mux.Handle("POST "+path, mw(inner))
				}
			}
		}
	}
	return p, nil
}

// meteringTasks are the worker's usage aggregator and webhook sender,
// and with a computeRuntime that has no autoscaler-agent (Docker) the
// compute usage reporter, all only with a webhook receiver.
func meteringTasks(cfg MeteringConfig, store core.Store, computeRuntime core.ComputeRuntime, metrics *operationMetrics, log *slog.Logger) ([]jobs.PeriodicTask, error) {
	if cfg.WebhookURL == "" {
		return nil, nil
	}
	signer, err := webhooks.ParseSecret(cfg.WebhookSecret)
	if err != nil {
		return nil, err
	}
	agg, err := metering.NewAggregator(metering.AggregatorConfig{Store: store, Retention: cfg.Retention})
	if err != nil {
		return nil, err
	}
	var onDelivery func(context.Context, string, string, time.Duration)
	if metrics != nil {
		onDelivery = metrics.onWebhookDelivery
	}
	sender, err := webhooks.NewSender(webhooks.Config{
		Store: store, URL: cfg.WebhookURL, Signer: signer, MaxAttempts: cfg.MaxAttempts, OnDelivery: onDelivery, Log: log,
	})
	if err != nil {
		return nil, err
	}
	var tasks []jobs.PeriodicTask
	add := func(name string, every time.Duration, run func(context.Context) (int, error)) {
		if every == 0 {
			return
		}
		tasks = append(tasks, jobs.PeriodicTask{Name: name, Interval: every, Run: func(ctx context.Context) error {
			start := time.Now()
			n, err := run(ctx)
			if metrics != nil {
				metrics.onSweep(ctx, name, n, time.Since(start), err)
			}
			if n > 0 {
				log.Debug("periodic metering task", "task", name, "count", n)
			}
			return err
		}})
	}
	add("usage_aggregator", cfg.AggregateInterval, agg.Run)
	add("webhook_sender", cfg.SendInterval, sender.Run)
	if b := cfg.Backup; b.Bucket != "" && b.Interval > 0 {
		r, err := metering.NewReconciler(metering.ReconcilerConfig{
			Store: store,
			Bucket: &metering.S3Bucket{
				Endpoint: b.Endpoint, Bucket: b.Bucket, Region: b.Region,
				AccessKeyID: b.AccessKeyID, SecretAccessKey: b.SecretAccessKey,
			},
			Sources: b.sources(), Lookback: b.Lookback, Log: log,
		})
		if err != nil {
			return nil, err
		}
		add("usage_reconcile", b.Interval, r.Run)
	}
	if computeRuntime != nil && cfg.ComputeUsageInterval > 0 {
		reporter, err := metering.NewComputeReporter(metering.ComputeReporterConfig{
			Store: store, Runtime: computeRuntime, Window: cfg.ComputeUsageInterval, Log: log,
		})
		if err != nil {
			return nil, err
		}
		add("compute_usage", cfg.ComputeUsageInterval, reporter.Run)
	}
	return tasks, nil
}

// operationWebhook queues an operation.status webhook for every new
// Operation and every status change the job runner writes, in the same
// transaction, or is nil when no webhook URL is configured.
func operationWebhook(cfg MeteringConfig) func(context.Context, core.Tx, core.Operation) error {
	if cfg.WebhookURL == "" {
		return nil
	}
	return func(ctx context.Context, tx core.Tx, op core.Operation) error {
		msg, err := metering.OperationStatusMessage(api.OperationToProto(&op), time.Now())
		if err != nil {
			return err
		}
		return tx.EnqueueWebhookMessages(ctx, []core.WebhookMessage{msg})
	}
}

// maintenanceWebhook queues a maintenance.scheduled webhook in the
// transaction that schedules maintenance; nil without a receiver.
func maintenanceWebhook(cfg MeteringConfig) control.MaintenanceHook {
	if cfg.WebhookURL == "" {
		return nil
	}
	return func(ctx context.Context, tx core.Tx, n control.MaintenanceScheduled) error {
		msg, err := metering.MaintenanceNoticeMessage(n.ProjectID, n.Start, n.End, n.EndpointIDs, n.Urgent, n.ManualRestartRequired, time.Now())
		if err != nil {
			return err
		}
		return tx.EnqueueWebhookMessages(ctx, []core.WebhookMessage{msg})
	}
}

// maintenanceCancelWebhook queues a maintenance.cancelled webhook in the
// transaction that withdraws a schedule; nil without a receiver.
func maintenanceCancelWebhook(cfg MeteringConfig) control.MaintenanceCancelHook {
	if cfg.WebhookURL == "" {
		return nil
	}
	return func(ctx context.Context, tx core.Tx, n control.MaintenanceCancelled) error {
		msg, err := metering.MaintenanceCancelledMessage(n.ProjectID, n.ScheduledFor, maintenanceCancelReason(n.Reason), time.Now())
		if err != nil {
			return err
		}
		return tx.EnqueueWebhookMessages(ctx, []core.WebhookMessage{msg})
	}
}

func maintenanceCancelReason(r control.MaintenanceCancelReason) meteringv1.MaintenanceCancelled_Reason {
	switch r {
	case control.MaintenanceNotNeeded:
		return meteringv1.MaintenanceCancelled_REASON_NOT_NEEDED
	case control.MaintenanceWindowChanged:
		return meteringv1.MaintenanceCancelled_REASON_WINDOW_CHANGED
	case control.MaintenanceWindowMissed:
		return meteringv1.MaintenanceCancelled_REASON_WINDOW_MISSED
	}
	return meteringv1.MaintenanceCancelled_REASON_UNSPECIFIED
}

func serviceConfig(cfg Config, inv *cache.Invalidator, history core.HistoryReader, ops *operationMetrics) control.Config {
	c := control.Config{
		RegionID: cfg.RegionID, AllowBaselinePgVersion: cfg.AllowBaselinePgVersion, RoleSecret: roleSecret,
		OnOperationCreated: chainOperationHooks(ops.onCreated, operationWebhook(cfg.Metering)), OnMaintenanceCancelled: maintenanceCancelWebhook(cfg.Metering),
		SnapshotRestoreCooldown: cfg.SnapshotRestoreCooldown,
	}
	if c.SnapshotRestoreCooldown == 0 {
		c.SnapshotRestoreCooldown = -1 // off; control's zero is its default
	}
	cfg.TenantTelemetry.serviceConfig(&c)
	if cfg.DataAPI.enabled() {
		c.DataAPIURL = strings.TrimSuffix(cfg.DataAPI.URL, "/")
	}
	if inv != nil {
		c.Invalidator = inv
	}
	if history != nil {
		c.History = history
	}
	return c
}

// roleSecret generates a role password and the SCRAM-SHA-256 verifier
// Pigeon stores in its place (architecture §4.5).
func roleSecret() (string, string, error) {
	pw := crypto.GeneratePassword()
	v, err := crypto.SCRAMVerifier(pw)
	return pw, v, err
}

// cacheFor builds the access-control cache of the hooks and the
// Invalidator that keeps it, the other replicas and the proxies current
// (architecture §2, §5.1). It registers the subscriber with p.
func cacheFor(cfg Config, pool *pgxpool.Pool, p *process, log *slog.Logger) (*cache.AccessCache[control.AccessControl], *cache.Invalidator, error) {
	var targets []cache.Target
	var ac *cache.AccessCache[control.AccessControl]
	if cfg.Cache.Size > 0 && cfg.Role.servesAPI() {
		ac = cache.NewAccessCache[control.AccessControl](cfg.Cache.Size, cfg.Cache.TTL, nil)
		targets = append(targets, ac)
	}
	var bus cache.Bus
	switch cfg.Cache.busKind() {
	case CacheBusValkey:
		vb, err := cache.NewValkeyBus(cfg.Cache.ValkeyURL)
		if err != nil {
			return nil, nil, err
		}
		p.closers = append(p.closers, vb.Close)
		bus = vb
	case CacheBusPostgres:
		bus = cache.NewPostgresBus(pool)
		log.Warn("cache invalidations travel over PostgreSQL NOTIFY; proxies keep cached answers until their TTL (set --valkey-url in production)")
	case CacheBusNone:
		log.Warn("cache invalidations stay in this process; other replicas and the proxies keep cached answers until their TTL")
	}
	inv := cache.NewInvalidator(cache.InvalidatorConfig{Bus: bus, Targets: targets, Log: log})
	p.background = append(p.background, inv.Run)
	return ac, inv, nil
}

// periodicTasks are the worker's periodic sweeps: the compute sweeps
// (architecture §4.4), the project purge, the branch expiry, the backup
// scheduler and the orphan sweep (§4.1), and the stuck-operation sweep (§4.3). sweeper and client
// return the Sweeper and the jobs client, which are built after the task
// list.
func periodicTasks(cfg Config, sweeper func() *control.Sweeper, client func() *jobs.Client, metrics *operationMetrics, log *slog.Logger) []jobs.PeriodicTask {
	var tasks []jobs.PeriodicTask
	add := func(name string, every time.Duration, run func(context.Context) (int, error)) {
		if every == 0 {
			return
		}
		tasks = append(tasks, jobs.PeriodicTask{Name: name, Interval: every, Run: func(ctx context.Context) error {
			start := time.Now()
			n, err := run(ctx)
			if metrics != nil {
				metrics.onSweep(ctx, name, n, time.Since(start), err)
			}
			if n > 0 {
				log.Info("periodic sweep", "task", name, "count", n)
			}
			return err
		}})
	}
	add("scale_to_zero", cfg.ScaleToZeroInterval, func(ctx context.Context) (int, error) { return sweeper().SuspendIdle(ctx) })
	add("compute_reaper", cfg.ReaperInterval, func(ctx context.Context) (int, error) { return sweeper().Reap(ctx) })
	add("project_purge", cfg.PurgeInterval, func(ctx context.Context) (int, error) { return sweeper().Purge(ctx) })
	add("branch_expiry", cfg.BranchExpiryInterval, func(ctx context.Context) (int, error) { return sweeper().ExpireBranches(ctx) })
	add("branch_archiver", cfg.BranchArchiveInterval, func(ctx context.Context) (int, error) { return sweeper().ArchiveBranches(ctx) })
	add("snapshot_scheduler", cfg.SnapshotInterval, func(ctx context.Context) (int, error) { return sweeper().Snapshots(ctx) })
	add("timeline_reaper", cfg.TimelineReapInterval, func(ctx context.Context) (int, error) { return sweeper().ReapTimelines(ctx) })
	add("time_travel_reaper", cfg.TimeTravelReapInterval, func(ctx context.Context) (int, error) { return sweeper().ReapTimeTravel(ctx) })
	add("maintenance", cfg.MaintenanceInterval, func(ctx context.Context) (int, error) { return sweeper().Maintain(ctx) })
	add("slot_gc", cfg.SlotGCInterval, func(ctx context.Context) (int, error) { return sweeper().CleanInactiveSlots(ctx) })
	add("stuck_operations", cfg.StuckOperationInterval, func(ctx context.Context) (int, error) {
		return client().FailStuckOperations(ctx, cfg.StuckOperationAfter)
	})
	return tasks
}

func openPool(ctx context.Context, url string) (*pgxpool.Pool, error) {
	return openTracedPool(ctx, url, nil)
}

// openTracedPool opens a pool whose queries become spans of the request or
// job that runs them (not the query parameters), with query and pool
// metrics. A nil tel leaves the pool uninstrumented.
func openTracedPool(ctx context.Context, url string, tel *telemetry.Telemetry) (*pgxpool.Pool, error) {
	pc, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("database URL: %w", err)
	}
	if tel != nil {
		pc.ConnConfig.Tracer = otelpgx.NewTracer(
			otelpgx.WithTracerProvider(telemetry.ChildSpansOnly(tel.TracerProvider)),
			otelpgx.WithMeterProvider(tel.MeterProvider),
			// Pool acquisition is not a query; one span per query is
			// enough.
			otelpgx.WithDisableAcquireTracer(),
		)
	}
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: %w", err)
	}
	if tel != nil && tel.Metrics {
		if err := otelpgx.RecordStats(pool, otelpgx.WithStatsMeterProvider(tel.MeterProvider)); err != nil {
			pool.Close()
			return nil, fmt.Errorf("database pool metrics: %w", err)
		}
	}
	return pool, nil
}

// topology is where compute specs find each tenant's storage: the
// static single-pageserver topology, or the placements and safekeepers
// storage_controller reports with notify-attach and notify-safekeepers,
// falling back to --pageserver-url and --safekeepers. With --storage-auth
// every Storage also carries a tenant token signed by signer.
func (s StorageConfig) topology(store core.Store, signer *crypto.Signer) hook.Topology {
	static := hook.StaticTopology{Safekeepers: s.Safekeepers}
	if s.PageserverURL != "" {
		static.Pageservers = []computespec.Shard{{PageserverID: s.PageserverID, LibpqURL: s.PageserverURL}}
	}
	var t hook.Topology = static
	if s.topologyKind() != TopologyStatic {
		placements := control.NewPlacements(store)
		t = hook.StoredTopology{Shards: placements, Safekeepers: placements, Static: static, Fallback: s.PageserverURL != ""}
	}
	if !s.Auth {
		return t
	}
	return hook.TenantTokens{Topology: t, Mint: func(tenant pgident.TenantID) (string, error) {
		return signer.TenantToken(tenant.String(), time.Now(), s.TokenTTL)
	}}
}

// serve serves p on ln, with mln p.metering on mln, and with p.apiLn the
// public API on it (TLS with p.apiTLS).
func serve(ctx context.Context, cfg Config, log *slog.Logger, ln, mln net.Listener, p *process) error {
	var ready atomic.Bool
	type server struct {
		name string
		srv  *http.Server
		ln   net.Listener
		errc chan error
	}
	// gRPC clients speak HTTP/2 without TLS (h2c) where TLS ends at the
	// ingress, and HTTP/2 over TLS (ALPN) on a TLS API listener.
	h2c := func(srv *http.Server) *http.Server {
		srv.Protocols = new(http.Protocols)
		srv.Protocols.SetHTTP1(true)
		srv.Protocols.SetUnencryptedHTTP2(true)
		return srv
	}
	servers := []*server{{name: "http", ln: ln, srv: h2c(&http.Server{
		Handler:           NewMux(&ready, p.routes...),
		ReadHeaderTimeout: 10 * time.Second,
	})}}
	if mln != nil {
		servers = append(servers, &server{name: "usage ingestion", ln: mln, srv: &http.Server{
			Handler: NewMux(&ready, p.metering), ReadHeaderTimeout: 10 * time.Second,
		}})
	}
	if p.apiLn != nil {
		srv := &http.Server{Handler: NewMux(&ready, p.api), ReadHeaderTimeout: 10 * time.Second}
		aln := p.apiLn
		if p.apiTLS != nil {
			srv.TLSConfig = p.apiTLS
			srv.Protocols = new(http.Protocols)
			srv.Protocols.SetHTTP1(true)
			srv.Protocols.SetHTTP2(true)
			aln = tls.NewListener(aln, p.apiTLS)
		} else {
			h2c(srv)
		}
		servers = append(servers, &server{name: "api", ln: aln, srv: srv})
	}
	closeAll := func() {
		for _, s := range servers {
			_ = s.ln.Close()
		}
	}
	if p.jobs != nil {
		// River stops hard when its start context ends; Stop below ends it
		// gracefully instead.
		if err := p.jobs.Start(context.WithoutCancel(ctx)); err != nil {
			closeAll()
			return err
		}
	}
	bctx, stopBackground := context.WithCancel(context.WithoutCancel(ctx))
	var background sync.WaitGroup
	for _, run := range p.background {
		background.Go(func() { run(bctx) })
	}
	defer func() { stopBackground(); background.Wait() }()
	done := make(chan *server, len(servers))
	for _, s := range servers {
		s.errc = make(chan error, 1)
		go func() {
			err := s.srv.Serve(s.ln)
			s.errc <- err
			done <- s
		}()
	}
	ready.Store(true)
	log.Info("pigeon started", "role", cfg.Role, "addr", ln.Addr().String(), "version", cfg.Version)
	for _, s := range servers[1:] {
		log.Info("serving "+s.name, "addr", s.ln.Addr().String(), "tls", s.srv.TLSConfig != nil)
	}

	// The first server to fail, or the end of ctx, stops them all.
	var failed *server
	select {
	case failed = <-done:
	case <-ctx.Done():
	}
	ready.Store(false)
	var errs []error
	for _, s := range servers {
		if s == failed {
			errs = append(errs, fmt.Errorf("%s: %w", s.name, <-s.errc))
			continue
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		errs = append(errs, s.srv.Shutdown(sctx))
		cancel()
		if err := <-s.errc; !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
	}
	if p.jobs != nil {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		errs = append(errs, p.jobs.Stop(sctx))
		cancel()
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	log.Info("pigeon stopped")
	return nil
}

// NewMux returns the health endpoints plus whatever each register adds
// (for example hook.Handler.Register). /healthz reports liveness; /readyz
// reports 503 until ready is set and again during shutdown.
func NewMux(ready *atomic.Bool, register ...func(*http.ServeMux)) *http.ServeMux {
	mux := http.NewServeMux()
	for _, r := range register {
		r(mux)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

// Migrate brings River's tables up to date after checking that the Atlas
// migrations (`atlas migrate apply`) are. Worker processes also run it at
// startup; running it ahead of a rollout keeps that a no-op.
func Migrate(ctx context.Context, cfg Config, log *slog.Logger) error {
	if cfg.DatabaseURL == "" {
		return errors.New("database URL (--database-url, PIGEON_DATABASE_URL) is required")
	}
	pool, err := openPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if !cfg.SkipMigrationCheck {
		if err := store.CheckMigrations(ctx, pool); err != nil {
			return err
		}
	}
	if err := jobs.Migrate(ctx, pool, cfg.RiverSchema); err != nil {
		return err
	}
	log.Info("River migrations applied")
	return nil
}
