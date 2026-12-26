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
	"connectrpc.com/connect"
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
	Interceptors []connect.Interceptor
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
	opts                 []connect.HandlerOption
	// routes maps mux patterns to the Connect handlers and the REST
	// transcoder.
	routes map[string]http.Handler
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
	interceptors := slices.Concat(cfg.Interceptors, []connect.Interceptor{
		authInterceptor(tokens, cfg.JWT, cfg.Log),
		validateInterceptor(v),
		principalAuthzInterceptor(cfg.EnforcePrincipalAuth, cfg.Service, cfg.Log),
		errorInterceptor(cfg.Log),
	})
	h.opts = []connect.HandlerOption{connect.WithInterceptors(interceptors...)}
	type service struct {
		path    string
		handler http.Handler
	}
	services := []service{}
	add := func(path string, handler http.Handler) { services = append(services, service{path, handler}) }
	add(projectv1connect.NewProjectServiceHandler(projectServer{h}, h.opts...))
	add(projectv1connect.NewTelemetryServiceHandler(telemetryServer{h}, h.opts...))
	add(branchv1connect.NewBranchServiceHandler(branchServer{h}, h.opts...))
	add(branchv1connect.NewAnonymizationServiceHandler(anonymizationServer{h}, h.opts...))
	add(branchv1connect.NewDataAPIServiceHandler(dataAPIServer{h}, h.opts...))
	add(endpointv1connect.NewEndpointServiceHandler(endpointServer{h}, h.opts...))
	add(operationv1connect.NewOperationServiceHandler(operationServer{h}, h.opts...))
	add(accessv1connect.NewAccessServiceHandler(accessServer{h}, h.opts...))
	add(snapshotv1connect.NewSnapshotServiceHandler(snapshotServer{h}, h.opts...))
	add(capabilityv1connect.NewCapabilityServiceHandler(capabilityServer{h}, h.opts...))
	vs := make([]*vanguard.Service, 0, len(services))
	h.routes = map[string]http.Handler{}
	for _, svc := range services {
		vs = append(vs, vanguard.NewService(svc.path, svc.handler))
		h.routes[svc.path] = svc.handler
	}
	// Unknown query parameters are ignored, as unknown JSON fields in a
	// body are. Vanguard v0.4.0 would otherwise answer them with
	// INTERNAL (500).
	t, err := vanguard.NewTranscoder(vs, vanguard.WithDefaultServiceOptions(
		vanguard.WithRESTUnmarshalOptions(vanguard.RESTUnmarshalOptions{DiscardUnknownQueryParams: true}),
	))
	if err != nil {
		return nil, fmt.Errorf("api: REST transcoding: %w", err)
	}
	// Every google.api.http path in libs/proto lives under /v1/projects,
	// except GetCapabilities'.
	h.routes["/v1/projects"], h.routes["/v1/projects/"], h.routes["/v1/capabilities"] = t, t, t
	return h, nil
}

// Register adds the services to mux. Connect, gRPC and gRPC-Web reach the
// Connect handlers directly under "/<service>/", as before. REST requests
// under /v1/projects go to the Vanguard transcoder, which matches them
// against the google.api.http rules and calls the same handlers over
// Connect, so they pass the same interceptors. REST errors become a
// google.rpc.Status JSON body with Vanguard's HTTP status for the code (for
// example NOT_FOUND 404, ABORTED 409, UNAUTHENTICATED 401). On a TLS
// listener the client certificate reaches the JWT check for RFC 8705
// certificate binding.
func (h *Handler) Register(mux *http.ServeMux) {
	for path, handler := range h.routes {
		mux.Handle(path, withPeerCert(handler))
	}
}
