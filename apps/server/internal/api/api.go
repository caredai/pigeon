// Package api serves Pigeon's public control API (libs/proto) over
// Connect, gRPC and gRPC-Web (architecture §5.2). Handlers translate
// between the protobuf contract and control.Service; they hold no business
// logic of their own. Every RPC is authenticated, its request validated
// with protovalidate, and control's errors mapped to Connect codes.
package api

import (
	"errors"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/access/v1/accessv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1/branchv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1/endpointv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1/operationv1connect"
	"github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1/projectv1connect"
)

// IdempotencyKeyHeader deduplicates mutating RPCs (architecture §4.3).
const IdempotencyKeyHeader = "Idempotency-Key"

// Config wires the API.
type Config struct {
	Service *control.Service
	// Token is the static API key callers present as a bearer token.
	Token string
	// ProxyDomain is the domain clients reach the proxy under; endpoint
	// hostnames are "<endpoint_id>[-pooler].<ProxyDomain>". Without it,
	// CreateProject returns no connection URIs.
	ProxyDomain string
	// Log defaults to slog.Default().
	Log *slog.Logger
}

// Handler serves the Connect services.
type Handler struct {
	svc         *control.Service
	proxyDomain string
	log         *slog.Logger
	opts        []connect.HandlerOption
}

// New checks cfg and returns a Handler.
func New(cfg Config) (*Handler, error) {
	if cfg.Service == nil {
		return nil, errors.New("api: Service is required")
	}
	if cfg.Token == "" {
		return nil, errors.New("api: Token is required")
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	v, err := protovalidate.New()
	if err != nil {
		return nil, err
	}
	h := &Handler{svc: cfg.Service, proxyDomain: cfg.ProxyDomain, log: cfg.Log}
	h.opts = []connect.HandlerOption{connect.WithInterceptors(
		// Order: authenticate, then validate, then map errors from the
		// handler (the first two already return Connect errors).
		authInterceptor(cfg.Token),
		validateInterceptor(v),
		errorInterceptor(cfg.Log),
	)}
	return h, nil
}

// Register adds the services to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle(projectv1connect.NewProjectServiceHandler(projectServer{h}, h.opts...))
	mux.Handle(branchv1connect.NewBranchServiceHandler(branchServer{h}, h.opts...))
	mux.Handle(endpointv1connect.NewEndpointServiceHandler(endpointServer{h}, h.opts...))
	mux.Handle(operationv1connect.NewOperationServiceHandler(operationServer{h}, h.opts...))
	mux.Handle(accessv1connect.NewAccessServiceHandler(accessServer{h}, h.opts...))
}
