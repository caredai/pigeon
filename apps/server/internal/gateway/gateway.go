// Package gateway is the Data API's public entry (architecture §4.7): it
// proxies <prefix>/<endpoint_id>/<database>/rest/v1/<path> to the
// PostgREST of the endpoint's branch as /<path>. PostgREST checks the
// request's JWT itself; the gateway only routes, so it sits outside the
// control API's authentication.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

// Targets resolves an endpoint and database to its PostgREST (host:port);
// *control.Computes implements it.
type Targets interface {
	DataAPITarget(ctx context.Context, endpointID, database string) (string, error)
}

// ProjectTargets is optionally implemented by Targets to also report the
// owning project ID for per-project rate limiting.
type ProjectTargets interface {
	DataAPITargetInfo(ctx context.Context, endpointID, database string) (addr, projectID string, err error)
}

// Config configures a Gateway.
type Config struct {
	Targets Targets
	// Prefix is the path the gateway is mounted under, such as
	// "/data-api"; it must start with a slash.
	Prefix string
	// CacheTTL is how long a resolved target is reused; default 5 s.
	// Disabling a Data API takes up to that long to reach the gateway.
	CacheTTL time.Duration
	// Transport reaches PostgREST; nil uses a clone of
	// http.DefaultTransport without its proxy.
	Transport http.RoundTripper
	// RateLimit is the sustained requests per second one endpoint may
	// make through this gateway, with bursts of up to Burst (default
	// 2 x RateLimit, at least 1); 0 does not limit. Each api replica
	// counts on its own.
	RateLimit float64
	Burst     int
	// MaxInFlight caps one endpoint's concurrent requests through this
	// gateway; 0 does not.
	MaxInFlight int
	// ProjectRateLimit, ProjectBurst and ProjectMaxInFlight cap requests
	// across all endpoints of one project through this gateway; 0 does not.
	ProjectRateLimit   float64
	ProjectBurst       int
	ProjectMaxInFlight int
	Log                *slog.Logger
}

// Gateway is the Data API's reverse proxy.
type Gateway struct {
	cfg   Config
	proxy *httputil.ReverseProxy
	mu    sync.Mutex
	cache map[string]cached
	// limits holds the rate limiter and in-flight count per endpoint,
	// projectLimits per project.
	limits        map[string]*limit
	projectLimits map[string]*limit
}

type limit struct {
	rate     *rate.Limiter
	inFlight int
	used     time.Time
}

type cached struct {
	addr      string
	projectID string
	expires   time.Time
}

type ctxKey struct{}

// New returns a Gateway.
func New(cfg Config) (*Gateway, error) {
	if cfg.Targets == nil {
		return nil, errors.New("gateway: Targets is required")
	}
	if !strings.HasPrefix(cfg.Prefix, "/") {
		return nil, errors.New("gateway: Prefix must start with /")
	}
	cfg.Prefix = strings.TrimSuffix(cfg.Prefix, "/")
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 5 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.RateLimit < 0 || cfg.Burst < 0 || cfg.MaxInFlight < 0 ||
		cfg.ProjectRateLimit < 0 || cfg.ProjectBurst < 0 || cfg.ProjectMaxInFlight < 0 {
		return nil, errors.New("gateway: rate limit, burst and in-flight cap must not be negative")
	}
	if cfg.RateLimit > 0 && cfg.Burst == 0 {
		cfg.Burst = max(1, int(2*cfg.RateLimit))
	}
	if cfg.ProjectRateLimit > 0 && cfg.ProjectBurst == 0 {
		cfg.ProjectBurst = max(1, int(2*cfg.ProjectRateLimit))
	}
	if cfg.Transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.Proxy = nil
		// PostgREST runs next to Pigeon: a slow connect means the instance
		// is gone (its container or pod replaced), not a slow network.
		t.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		t.ResponseHeaderTimeout = 2 * time.Minute
		cfg.Transport = t
	}
	g := &Gateway{cfg: cfg, cache: map[string]cached{}, limits: map[string]*limit{}, projectLimits: map[string]*limit{}}
	g.proxy = &httputil.ReverseProxy{
		Transport: cfg.Transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			t := pr.In.Context().Value(ctxKey{}).(target)
			pr.Out.URL.Scheme, pr.Out.URL.Host = "http", t.addr
			pr.Out.URL.Path, pr.Out.URL.RawPath = t.path, ""
			pr.Out.Host = t.addr
			pr.SetXForwarded()
			// PostgREST authenticates by bearer token only; cookies of the
			// gateway's domain are none of its business.
			pr.Out.Header.Del("Cookie")
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			cfg.Log.WarnContext(r.Context(), "data api gateway", "err", err)
			// Resolve the target again next time: it may have moved.
			g.forget(r.Context().Value(ctxKey{}).(target).key)
			writeError(w, http.StatusBadGateway, "PGRST_GATEWAY", "the Data API did not answer")
		},
	}
	return g, nil
}

type target struct{ key, addr, path string }

// Register mounts the gateway on mux under the prefix.
func (g *Gateway) Register(mux *http.ServeMux) {
	mux.Handle(g.cfg.Prefix+"/", g)
}

// ServeHTTP implements http.Handler.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), g.cfg.Prefix+"/")
	if !ok {
		writeError(w, http.StatusNotFound, "PGRST_GATEWAY", "not found")
		return
	}
	// <endpoint_id>/<database>/rest/v1[/<path>]
	parts := strings.SplitN(rest, "/", 5)
	if len(parts) < 4 || parts[2] != "rest" || parts[3] != "v1" || parts[0] == "" || parts[1] == "" {
		writeError(w, http.StatusNotFound, "PGRST_GATEWAY", "want /<endpoint_id>/<database>/rest/v1/<path>")
		return
	}
	db, err := url.PathUnescape(parts[1])
	if err != nil {
		writeError(w, http.StatusNotFound, "PGRST_GATEWAY", "bad database name")
		return
	}
	path := "/"
	if len(parts) == 5 {
		path += parts[4]
	}
	if p, err := url.PathUnescape(path); err == nil {
		path = p
	}
	release, wait := g.admit(g.limits, parts[0], g.cfg.RateLimit, g.cfg.Burst, g.cfg.MaxInFlight)
	if release == nil {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int((wait+time.Second-1)/time.Second))))
		writeError(w, http.StatusTooManyRequests, "PGRST_GATEWAY", "too many requests for this endpoint")
		return
	}
	defer release()
	key := parts[0] + "/" + db
	addr, projectID, err := g.target(r.Context(), key, parts[0], db)
	if err != nil {
		g.fail(w, r, err)
		return
	}
	if projectID != "" {
		releaseProj, projWait := g.admit(g.projectLimits, projectID, g.cfg.ProjectRateLimit, g.cfg.ProjectBurst, g.cfg.ProjectMaxInFlight)
		if releaseProj == nil {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int((projWait+time.Second-1)/time.Second))))
			writeError(w, http.StatusTooManyRequests, "PGRST_GATEWAY", "too many requests for this project")
			return
		}
		defer releaseProj()
	}
	ctx := context.WithValue(r.Context(), ctxKey{}, target{key: key, addr: addr, path: path})
	g.proxy.ServeHTTP(w, r.WithContext(ctx))
}

// admit takes a request through the specified limit map. It returns the
// function that ends the request, or nil and how long to wait.
func (g *Gateway) admit(m map[string]*limit, id string, rateLimit float64, burst, maxInFlight int) (func(), time.Duration) {
	if rateLimit == 0 && maxInFlight == 0 {
		return func() {}, 0
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	l := m[id]
	if l == nil {
		if len(m) >= maxLimits {
			evictLimits(m, now)
		}
		l = &limit{}
		if rateLimit > 0 {
			l.rate = rate.NewLimiter(rate.Limit(rateLimit), burst)
		}
		m[id] = l
	}
	l.used = now
	if maxInFlight > 0 && l.inFlight >= maxInFlight {
		return nil, time.Second
	}
	if l.rate != nil {
		res := l.rate.ReserveN(now, 1)
		if d := res.DelayFrom(now); d > 0 {
			res.CancelAt(now)
			return nil, d
		}
	}
	l.inFlight++
	return func() {
		g.mu.Lock()
		l.inFlight--
		g.mu.Unlock()
	}, 0
}

// maxLimits bounds the entries a gateway limit map keeps.
const maxLimits = 100000

// evictLimits drops idle entries; g.mu is held.
func evictLimits(m map[string]*limit, now time.Time) {
	for id, l := range m {
		if l.inFlight == 0 && now.Sub(l.used) > time.Minute {
			delete(m, id)
		}
	}
}

func (g *Gateway) forget(key string) {
	g.mu.Lock()
	delete(g.cache, key)
	g.mu.Unlock()
}

func (g *Gateway) target(ctx context.Context, key, endpointID, db string) (addr, projectID string, err error) {
	now := time.Now()
	g.mu.Lock()
	c, ok := g.cache[key]
	g.mu.Unlock()
	if ok && now.Before(c.expires) {
		return c.addr, c.projectID, nil
	}
	if pt, ok := g.cfg.Targets.(ProjectTargets); ok {
		addr, projectID, err = pt.DataAPITargetInfo(ctx, endpointID, db)
	} else {
		addr, err = g.cfg.Targets.DataAPITarget(ctx, endpointID, db)
	}
	if err != nil {
		return "", "", err
	}
	g.mu.Lock()
	if len(g.cache) > 10000 {
		clear(g.cache)
	}
	g.cache[key] = cached{addr: addr, projectID: projectID, expires: now.Add(g.cfg.CacheTTL)}
	g.mu.Unlock()
	return addr, projectID, nil
}

func (g *Gateway) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, core.ErrNotFound):
		writeError(w, http.StatusNotFound, "PGRST_GATEWAY", "no Data API for this endpoint and database")
	case errors.Is(err, control.ErrEndpointDisabled):
		writeError(w, http.StatusForbidden, "PGRST_GATEWAY", "the project is suspended or deleted")
	case errors.Is(err, control.ErrDataAPIUnavailable):
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "PGRST_GATEWAY", "the Data API is starting")
	default:
		g.cfg.Log.ErrorContext(r.Context(), "data api gateway: resolve target", "err", err)
		writeError(w, http.StatusBadGateway, "PGRST_GATEWAY", "the Data API is unavailable")
	}
}

// writeError answers in PostgREST's error format.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": msg, "details": nil, "hint": nil})
}
