// Package api serves Pigeon's public control API (libs/proto) over
// Connect, gRPC, gRPC-Web and REST/JSON (architecture §5.2). REST requests
// follow each method's google.api.http rule and are transcoded to Connect
// by connectrpc.com/vanguard in front of the same handlers, so they pass
// the same interceptors. Handlers translate
// between the protobuf contract and control.Service; they hold no business
// logic of their own. Every RPC is authenticated, its request validated
// with protovalidate, and control's errors mapped to Connect codes.
package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/vanguard"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1/accessv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1/branchv1connect"
	capabilityv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/capability/v1"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/capability/v1/capabilityv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1/endpointv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1/operationv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1/projectv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/snapshot/v1/snapshotv1connect"
)

// IdempotencyKeyHeader deduplicates mutating RPCs (architecture §4.3).
const IdempotencyKeyHeader = "Idempotency-Key"

// Config wires the API.
type Config struct {
	Service *control.Service
	// Token is the static API key callers present as a bearer token;
	// empty turns it off.
	Token string
	// Tokens holds additional static API keys accepted alongside Token
	// for zero-downtime key rotation.
	Tokens []string
	// JWT, if set, accepts platform JWTs as bearer tokens. At least one of
	// Token and JWT is required; the API key is checked first.
	JWT TokenVerifier
	// EnforcePrincipalAuth restricts each JWT principal to projects it
	// created (ListProjects filters by owner, project-scoped RPCs check
	// ownership). The static API key bypasses this check.
	EnforcePrincipalAuth bool
	// ProxyDomain is the domain clients reach the proxy under; endpoint
	// hostnames are "<endpoint_id>[-pooler].<ProxyDomain>". Without it,
	// CreateProject returns no connection URIs.
	ProxyDomain string
	// DataAPIAdvisors serves GetDataAPIAdvisors; nil refuses it.
	DataAPIAdvisors DataAPIAdvisors
	// Capabilities is what GetCapabilities returns; nil refuses it.
	Capabilities *capabilityv1.Capabilities
	// Log defaults to slog.Default().
	Log *slog.Logger
	// Interceptors run before the API's own, outermost first (the
	// OpenTelemetry interceptor), so they also see rejected calls.
	Interceptors []connect.ServerInterceptor
}

type route struct {
	pattern string
	handler http.Handler
}

type routeRecorder struct {
	routes []route
}

func (r *routeRecorder) Handle(pattern string, handler http.Handler) {
	r.routes = append(r.routes, route{pattern: pattern, handler: handler})
}

// Handler serves the Connect services.
type Handler struct {
	svc         *control.Service
	proxyDomain string
	advisors    DataAPIAdvisors
	// capabilities is GetCapabilities' answer.
	capabilities         *capabilityv1.Capabilities
	enforcePrincipalAuth bool
	log                  *slog.Logger
	routes               []route
}

// New checks cfg and returns a Handler.
func New(cfg Config) (*Handler, error) {
	if cfg.Service == nil {
		return nil, errors.New("api: Service is required")
	}
	tokens := collectTokens(cfg.Token, cfg.Tokens)
	if len(tokens) == 0 && cfg.JWT == nil {
		return nil, errors.New("api: Token or JWT is required")
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	v, err := protovalidate.New()
	if err != nil {
		return nil, err
	}
	h := &Handler{
		svc: cfg.Service, proxyDomain: cfg.ProxyDomain, advisors: cfg.DataAPIAdvisors,
		capabilities: cfg.Capabilities, enforcePrincipalAuth: cfg.EnforcePrincipalAuth, log: cfg.Log,
	}
	// Order: the caller's, then authenticate, then validate, then authorize
	// project ownership, then map errors from the handler.
	interceptors := slices.Concat(cfg.Interceptors, []connect.ServerInterceptor{
		authInterceptor(tokens, cfg.JWT, cfg.Log),
		validateInterceptor(v),
		principalAuthzInterceptor(cfg.EnforcePrincipalAuth, cfg.Service, cfg.Log),
		errorInterceptor(cfg.Log),
	})
	srv := connect.NewServer(interceptors...)
	projectv1connect.RegisterProjectServiceHandler(srv, projectServer{h})
	projectv1connect.RegisterTelemetryServiceHandler(srv, telemetryServer{h})
	branchv1connect.RegisterBranchServiceHandler(srv, branchServer{h})
	branchv1connect.RegisterAnonymizationServiceHandler(srv, anonymizationServer{h})
	branchv1connect.RegisterDataAPIServiceHandler(srv, dataAPIServer{h})
	endpointv1connect.RegisterEndpointServiceHandler(srv, endpointServer{h})
	operationv1connect.RegisterOperationServiceHandler(srv, operationServer{h})
	accessv1connect.RegisterAccessServiceHandler(srv, accessServer{h})
	snapshotv1connect.RegisterSnapshotServiceHandler(srv, snapshotServer{h})
	capabilityv1connect.RegisterCapabilityServiceHandler(srv, capabilityServer{h})

	var rec routeRecorder
	connecthttp.Mount(&rec, srv)
	// Unknown query parameters are ignored, as unknown JSON fields in a
	// body are.
	if err := vanguard.Mount(&rec, srv, vanguard.WithDiscardUnknownQueryParams(true)); err != nil {
		return nil, fmt.Errorf("api: REST transcoding: %w", err)
	}
	h.routes = rec.routes
	return h, nil
}

// Register adds the services to mux. Connect, gRPC and gRPC-Web are served
// by connecthttp under "/<service>/<method>", and REST/JSON by Vanguard
// under each method's google.api.http rule, both backed by the same
// connect.Server and interceptors. On a TLS listener the client
// certificate reaches the JWT check for RFC 8705 certificate binding.
func (h *Handler) Register(mux *http.ServeMux) {
	for _, r := range h.routes {
		mux.Handle(r.pattern, withPeerCert(r.handler))
	}
}
