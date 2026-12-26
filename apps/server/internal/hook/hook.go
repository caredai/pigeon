// Package hook serves the HTTP interfaces the Neon data plane calls on
// Pigeon (architecture §3, §5.1): compute_ctl's spec pull, the proxy's
// cplane-v1 API and storage_controller's notify-attach and
// notify-safekeepers hooks. Handlers translate between Neon's wire
// contracts (libs/neon) and the control services (libs/control); they
// hold no business logic of their own.
package hook

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/cache"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/storcon"
)

// Computes is the part of control.Computes the handlers use.
type Computes interface {
	AccessControl(ctx context.Context, endpointID, role string) (control.AccessControl, error)
	WakeCompute(ctx context.Context, endpointID string) (control.Wake, error)
	WakeTimeTravel(ctx context.Context, endpointID string, target control.TimeTravelTarget) (control.Wake, error)
	ComputeConfig(ctx context.Context, computeID string) (control.ComputeConfig, error)
	EndpointJWKS(ctx context.Context, endpointID string) (core.DataAPI, error)
}

var _ Computes = (*control.Computes)(nil)

// Config wires the handlers.
type Config struct {
	Computes Computes
	// Topology locates each tenant's pageservers and safekeepers.
	Topology Topology
	// JWKS verifies the tokens computes present when they pull their spec
	// and is handed to compute_ctl to verify Pigeon's own calls. During a
	// key rotation it holds the old and the new key.
	JWKS crypto.JWKS
	// AccessCache, if set, caches successful access-control answers; the
	// cache.Invalidator that control reports changes to keeps it current.
	AccessCache *cache.AccessCache[control.AccessControl]
	// ProxyToken is the bearer token the proxy sends
	// (NEON_PROXY_TO_CONTROLPLANE_TOKEN).
	ProxyToken string
	// Prewarm, if set, has primaries offload and prewarm their LFC state
	// through endpoint_storage.
	Prewarm *Prewarm
	// Extras are added to every spec.
	Extras *Extras
	// Storcon, if set, serves storage_controller's notify-attach and
	// notify-safekeepers hooks.
	Storcon *StorconHook
	// Middleware, if set, wraps every route where it is registered, so
	// the request carries its pattern (telemetry.HTTPMiddleware). It sits
	// outside the authentication, which it sees rejecting requests.
	Middleware func(http.Handler) http.Handler
	// OnWake, if set, observes every wake_compute completion (kind is
	// "primary" or "time_travel").
	OnWake func(ctx context.Context, kind string, cold bool, d time.Duration, err error)
	// Log defaults to slog.Default().
	Log *slog.Logger
	// Now defaults to time.Now.
	Now func() time.Time
}

// Handler serves the hooks.
type Handler struct {
	cfg  Config
	jwks []byte
}

// New checks cfg and returns a Handler.
func New(cfg Config) (*Handler, error) {
	switch {
	case cfg.Computes == nil || cfg.Topology == nil:
		return nil, errors.New("hook: Computes and Topology are required")
	case len(cfg.JWKS.Keys) == 0:
		return nil, errors.New("hook: JWKS has no keys")
	case cfg.ProxyToken == "":
		return nil, errors.New("hook: ProxyToken is required")
	case cfg.Storcon != nil && (cfg.Storcon.Notifier == nil || cfg.Storcon.Nodes == nil || cfg.Storcon.Token == ""):
		return nil, errors.New("hook: Storcon needs Notifier, Nodes and Token")
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	jwks, err := marshalJWKS(cfg.JWKS)
	if err != nil {
		return nil, err
	}
	return &Handler{cfg: cfg, jwks: jwks}, nil
}

// ProxyPrefix is the base of the cplane-v1 routes. Start the proxy with
// --auth-backend control-plane --auth-endpoint http://<pigeon>/proxy/api/v1
// (no trailing slash: the proxy appends one path segment).
const ProxyPrefix = "/proxy/api/v1"

// Register adds the routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	handle := func(pattern string, handler http.Handler) {
		if h.cfg.Middleware != nil {
			handler = h.cfg.Middleware(handler)
		}
		mux.Handle(pattern, handler)
	}
	handle("GET /compute/api/v2/computes/{compute_id}/spec", http.HandlerFunc(h.spec))
	handle("GET "+ProxyPrefix+"/get_endpoint_access_control", h.proxyAuth(h.accessControl))
	handle("GET "+ProxyPrefix+"/wake_compute", h.proxyAuth(h.wakeCompute))
	handle("GET "+ProxyPrefix+"/endpoints/{endpoint_id}/jwks", h.proxyAuth(h.endpointJWKS))
	if h.cfg.Storcon != nil {
		handle("PUT "+StorconPrefix+storcon.NotifyAttachPath, http.HandlerFunc(h.notifyAttach))
		handle("PUT "+StorconPrefix+storcon.NotifySafekeepersPath, http.HandlerFunc(h.notifySafekeepers))
		handle("PUT "+StorconPrefix+storcon.ImportCompletePath, http.HandlerFunc(h.importComplete))
	}
}

// bearer returns the token of an "Authorization: Bearer" header.
func bearer(r *http.Request) (string, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return tok, ok && tok != ""
}

// tokenEqual compares in constant time.
func tokenEqual(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
