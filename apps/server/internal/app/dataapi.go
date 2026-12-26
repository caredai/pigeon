package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caredai/pigeon/apps/server/internal/gateway"
	"github.com/caredai/pigeon/apps/server/internal/tenant"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/jobs"
	"github.com/caredai/pigeon/libs/neon/dataapi"
	"github.com/caredai/pigeon/libs/runtime/docker"
	"github.com/caredai/pigeon/libs/runtime/neonvm"
)

// DataAPIConfig configures the managed Data API (architecture §4.7): a
// PostgREST per branch, run by the compute runtime's platform, and the
// gateway the api role serves in front of them.
type DataAPIConfig struct {
	// URL is the gateway's public base URL, such as
	// https://api.example.com/data-api; its path is where the api role
	// mounts the gateway on --http-addr. Empty turns the Data API off.
	// It needs PIGEON_SECRETS_KEY, which seals the Data API's role
	// passwords.
	URL string
	// Image is the PostgREST image; empty uses the runtime's default.
	Image string
	// ProxyAddr is the proxy's libpq address (host:port) as PostgREST
	// reaches it; ProxySSLMode is libpq's sslmode towards it (default
	// require).
	ProxyAddr    string
	ProxySSLMode string
	// Namespace holds the PostgREST Deployments with --runtime neonvm;
	// empty uses the VMs' namespace.
	Namespace string
	// RateLimit, Burst and MaxInFlight limit each endpoint's requests
	// through one api replica's gateway (gateway.Config); 0 does not.
	RateLimit   float64
	Burst       int
	MaxInFlight int
	// ProjectRateLimit, ProjectBurst and ProjectMaxInFlight cap requests
	// across all endpoints of one project through this gateway; 0 does not.
	ProjectRateLimit   float64
	ProjectBurst       int
	ProjectMaxInFlight int
	// ReapInterval is how often the worker stops PostgREST instances
	// whose Data API is gone; 0 never.
	ReapInterval time.Duration
	// KeyRefreshInterval is how often the worker fetches the JWKS URLs of
	// ready Data APIs and refreshes those whose keys changed; 0 never.
	KeyRefreshInterval time.Duration
	// AllowInsecureJWKS lets JWKS URLs be fetched over http and from
	// private addresses: local stacks only.
	AllowInsecureJWKS bool
}

func (d *DataAPIConfig) enabled() bool { return d.URL != "" }

// prefix is the path the gateway is mounted under.
func (d *DataAPIConfig) prefix() string {
	u, err := url.Parse(d.URL)
	if err != nil || u.Path == "" || u.Path == "/" {
		return "/data-api"
	}
	return strings.TrimSuffix(u.Path, "/")
}

func (d *DataAPIConfig) validate(c *Config) []error {
	if !d.enabled() {
		return nil
	}
	var errs []error
	if u, err := url.Parse(d.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		errs = append(errs, fmt.Errorf("data API URL (--data-api-url) %q must be an http(s) URL without query", d.URL))
	} else if p := d.prefix(); p == "/v1" || strings.HasPrefix(p, "/v1/") || p == "/compute" || strings.HasPrefix(p, "/compute/") {
		errs = append(errs, fmt.Errorf("data API URL path %q collides with Pigeon's own routes", p))
	}
	if c.TenantTelemetry.SecretsKey == "" {
		errs = append(errs, errors.New("the Data API (--data-api-url) needs PIGEON_SECRETS_KEY to seal its role passwords"))
	}
	if _, _, err := net.SplitHostPort(d.ProxyAddr); d.ProxyAddr == "" || err != nil {
		errs = append(errs, fmt.Errorf("data API proxy address (--data-api-proxy-addr) %q must be host:port", d.ProxyAddr))
	}
	switch d.ProxySSLMode {
	case "", "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		errs = append(errs, fmt.Errorf("data API proxy sslmode %q is not a libpq sslmode", d.ProxySSLMode))
	}
	if d.RateLimit < 0 || d.Burst < 0 || d.MaxInFlight < 0 ||
		d.ProjectRateLimit < 0 || d.ProjectBurst < 0 || d.ProjectMaxInFlight < 0 {
		errs = append(errs, errors.New("data API rate limit, burst and in-flight cap must not be negative"))
	}
	if c.Role.runsWorkers() && d.ReapInterval != 0 && d.ReapInterval < jobs.MinPeriodicInterval {
		errs = append(errs, fmt.Errorf("data API reap interval %s must be 0 (off) or at least %s", d.ReapInterval, jobs.MinPeriodicInterval))
	}
	if c.Role.runsWorkers() && d.KeyRefreshInterval != 0 && d.KeyRefreshInterval < jobs.MinPeriodicInterval {
		errs = append(errs, fmt.Errorf("data API key refresh interval %s must be 0 (off) or at least %s", d.KeyRefreshInterval, jobs.MinPeriodicInterval))
	}
	return errs
}

// dataAPIRuntime returns the PostgREST runtime of the compute runtime's
// platform, nil when the Data API is off.
func dataAPIRuntime(cfg Config, p *process, opts assembly) (core.DataAPIRuntime, error) {
	if !cfg.DataAPI.enabled() {
		return nil, nil
	}
	if opts.dataAPIRuntime != nil {
		return opts.dataAPIRuntime, nil
	}
	if cfg.Runtime == RuntimeNeonVM {
		ns := cfg.DataAPI.Namespace
		if ns == "" {
			ns = cfg.NeonVM.Namespace
		}
		return neonvm.NewDataAPIFromKubeconfig(cfg.NeonVM.Kubeconfig, neonvm.DataAPIConfig{
			Image: cfg.DataAPI.Image, Namespace: ns, Instance: cfg.NeonVM.Instance,
		})
	}
	r, c, err := docker.NewDataAPIFromEnv(docker.DataAPIConfig{
		Image: cfg.DataAPI.Image, Network: cfg.Docker.Network, PublishPorts: cfg.Docker.PublishPorts,
		HostIP: cfg.Docker.HostIP, Instance: cfg.Docker.Instance,
	})
	if err != nil {
		return nil, err
	}
	p.closers = append(p.closers, func() { _ = c.Close() })
	return r, nil
}

// computesDataAPI is the Data API part of the ComputesConfig.
func computesDataAPI(cfg Config, rt core.DataAPIRuntime) control.DataAPIConfig {
	if rt == nil {
		return control.DataAPIConfig{}
	}
	fetcher := tenant.NewExporter(tenant.ExporterConfig{AllowInsecure: cfg.DataAPI.AllowInsecureJWKS})
	return control.DataAPIConfig{
		Runtime:      rt,
		Admin:        dataapi.Admin{},
		Secrets:      cfg.TenantTelemetry.secrets(),
		Image:        cfg.DataAPI.Image,
		ProxyAddr:    cfg.DataAPI.ProxyAddr,
		ProxySSLMode: cfg.DataAPI.ProxySSLMode,
		PublicURL:    strings.TrimSuffix(cfg.DataAPI.URL, "/"),
		FetchJWKS: func(ctx context.Context, u string) ([]byte, error) {
			return fetcher.Get(ctx, u, core.MaxDataAPIJWKSBytes)
		},
	}
}

// dataAPIGateway returns the gateway's routes, nil when the Data API is
// off.
func dataAPIGateway(cfg Config, computes *control.Computes, log *slog.Logger) (func(*http.ServeMux), error) {
	if !cfg.DataAPI.enabled() {
		return nil, nil
	}
	g, err := gateway.New(gateway.Config{
		Targets: computes, Prefix: cfg.DataAPI.prefix(), Log: log,
		RateLimit: cfg.DataAPI.RateLimit, Burst: cfg.DataAPI.Burst, MaxInFlight: cfg.DataAPI.MaxInFlight,
		ProjectRateLimit: cfg.DataAPI.ProjectRateLimit, ProjectBurst: cfg.DataAPI.ProjectBurst, ProjectMaxInFlight: cfg.DataAPI.ProjectMaxInFlight,
	})
	if err != nil {
		return nil, err
	}
	return g.Register, nil
}

// dataAPITasks is the worker's reaper of orphaned PostgREST instances.
func dataAPITasks(cfg Config, computes *control.Computes, svc func() *control.Service, log *slog.Logger) []jobs.PeriodicTask {
	if !cfg.DataAPI.enabled() {
		return nil
	}
	var tasks []jobs.PeriodicTask
	add := func(name string, every time.Duration, run func(context.Context) (int, error)) {
		if every == 0 {
			return
		}
		tasks = append(tasks, jobs.PeriodicTask{Name: name, Interval: every, Run: func(ctx context.Context) error {
			n, err := run(ctx)
			if n > 0 {
				log.Info("periodic sweep", "task", name, "count", n)
			}
			return err
		}})
	}
	add("data_api_reaper", cfg.DataAPI.ReapInterval, computes.ReapDataAPIs)
	add("data_api_key_refresh", cfg.DataAPI.KeyRefreshInterval, func(ctx context.Context) (int, error) {
		return computes.RefreshDataAPIKeys(ctx, svc())
	})
	return tasks
}
