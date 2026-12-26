package cli

import (
	"time"

	"github.com/spf13/pflag"

	"github.com/caredai/pigeon/apps/server/internal/app"
)

// addDataAPIFlags adds the flags of the managed Data API (architecture
// §4.7). It needs PIGEON_SECRETS_KEY.
func addDataAPIFlags(f *pflag.FlagSet, cfg *app.Config) {
	d := &cfg.DataAPI
	f.StringVar(&d.URL, "data-api-url", "", "public base URL of the Data API gateway, e.g. https://api.example.com/data-api; its path is served on --http-addr (empty: Data API off)")
	f.StringVar(&d.Image, "data-api-image", "", "PostgREST image (empty: the runtime's default, postgrest/postgrest:v16.7)")
	f.StringVar(&d.ProxyAddr, "data-api-proxy-addr", "", "the proxy's libpq address as PostgREST reaches it, host:port")
	f.StringVar(&d.ProxySSLMode, "data-api-proxy-sslmode", "require", "libpq sslmode of PostgREST towards the proxy")
	f.StringVar(&d.Namespace, "data-api-namespace", "", "namespace of the PostgREST Deployments with --runtime neonvm (empty: --neonvm-namespace)")
	f.DurationVar(&d.ReapInterval, "data-api-reap-interval", 5*time.Minute, "how often the worker stops PostgREST instances whose Data API is gone (0: never)")
	f.DurationVar(&d.KeyRefreshInterval, "data-api-key-refresh-interval", 10*time.Minute, "how often the worker fetches the JWKS URLs of ready Data APIs and restarts PostgREST with the keys that changed (0: never)")
	f.Float64Var(&d.RateLimit, "data-api-rate-limit", 0, "sustained requests per second one endpoint may make through this api replica's gateway (0: no limit)")
	f.IntVar(&d.Burst, "data-api-burst", 0, "requests one endpoint may burst above --data-api-rate-limit (0: twice the rate)")
	f.IntVar(&d.MaxInFlight, "data-api-max-in-flight", 0, "concurrent requests one endpoint may have through this api replica's gateway (0: no limit)")
	f.Float64Var(&d.ProjectRateLimit, "data-api-project-rate-limit", 0, "sustained requests per second all endpoints of one project may make through this api replica's gateway (0: no limit)")
	f.IntVar(&d.ProjectBurst, "data-api-project-burst", 0, "requests one project may burst above --data-api-project-rate-limit (0: twice the rate)")
	f.IntVar(&d.ProjectMaxInFlight, "data-api-project-max-in-flight", 0, "concurrent requests one project may have through this api replica's gateway (0: no limit)")
	f.BoolVar(&d.AllowInsecureJWKS, "data-api-allow-insecure-jwks", false, "fetch JWKS URLs over http and from private addresses (local stacks only)")
}
