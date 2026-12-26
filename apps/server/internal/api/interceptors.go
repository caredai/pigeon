package api

import (
	"context"
	"crypto/subtle"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
)

type principalKey struct{}

// apiKeyPrincipal is the principal of the static API key. Idempotency keys
// are scoped to the principal; a platform token's principal is its issuer
// and subject (crypto.PlatformClaims.Principal).
const apiKeyPrincipal = "api-key"

// TokenVerifier checks a platform JWT; *crypto.PlatformVerifier is one.
// cert is the connection's verified client certificate, nil without mTLS.
type TokenVerifier interface {
	Verify(ctx context.Context, token string, cert *x509.Certificate) (crypto.PlatformClaims, error)
}

type peerCertKey struct{}

// withPeerCert puts the request's verified client certificate into its
// context, where authInterceptor finds it. REST requests keep the context
// through the Vanguard transcoder.
func withPeerCert(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			r = r.WithContext(context.WithValue(r.Context(), peerCertKey{}, r.TLS.PeerCertificates[0]))
		}
		next.ServeHTTP(w, r)
	})
}

// authInterceptor accepts "Authorization: Bearer <token>" with either the
// static API key, compared in constant time, or a platform JWT that jwt
func collectTokens(primary string, extra []string) [][]byte {
	var out [][]byte
	if primary != "" {
		out = append(out, []byte(primary))
	}
	for _, t := range extra {
		if t != "" {
			out = append(out, []byte(t))
		}
	}
	return out
}

type recvCheckStream struct {
	connect.ServerStream
	check func(msg any) error
}

func (s *recvCheckStream) Receive(msg any) error {
	if err := s.ServerStream.Receive(msg); err != nil {
		return err
	}
	return s.check(msg)
}

// authInterceptor checks the static API keys first, then jwt if present.
func authInterceptor(tokens [][]byte, jwt TokenVerifier, log *slog.Logger) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			var authHeader string
			if ci, ok := connect.CallInfoForServerContext(ctx); ok {
				authHeader = ci.RequestHeader().Get("Authorization")
			}
			got, ok := strings.CutPrefix(authHeader, "Bearer ")
			if ok && got != "" {
				gotBytes := []byte(got)
				matched := false
				for _, want := range tokens {
					if subtle.ConstantTimeCompare(gotBytes, want) == 1 {
						matched = true
					}
				}
				if matched {
					return next(context.WithValue(ctx, principalKey{}, apiKeyPrincipal), spec, stream)
				}
				if jwt != nil && strings.Count(got, ".") == 2 {
					cert, _ := ctx.Value(peerCertKey{}).(*x509.Certificate)
					claims, err := jwt.Verify(ctx, got, cert)
					if err == nil {
						return next(context.WithValue(ctx, principalKey{}, claims.Principal()), spec, stream)
					}
					log.InfoContext(ctx, "api: platform token rejected", "procedure", spec.Procedure, "error", err)
				}
			}
			return connect.NewError(connect.CodeUnauthenticated, "missing or invalid API token")
		}
	}
}

// validateInterceptor checks the request against its protovalidate rules.
func validateInterceptor(v protovalidate.Validator) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			wrapped := &recvCheckStream{
				ServerStream: stream,
				check: func(msg any) error {
					if m, ok := msg.(proto.Message); ok {
						if err := v.Validate(m); err != nil {
							return connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
						}
					}
					return nil
				},
			}
			return next(ctx, spec, wrapped)
		}
	}
}

type projectScoped interface {
	GetProjectId() string
}

// principalAuthzInterceptor enforces per-principal project isolation when
// enabled: any project-scoped RPC called by a JWT principal (not the static
// API key) must target a project owned by that principal.
func principalAuthzInterceptor(enforce bool, svc *control.Service, log *slog.Logger) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if !enforce {
				return next(ctx, spec, stream)
			}
			p := callerPrincipal(ctx)
			if p == "" || p == apiKeyPrincipal {
				return next(ctx, spec, stream)
			}
			wrapped := &recvCheckStream{
				ServerStream: stream,
				check: func(msg any) error {
					if ps, ok := msg.(projectScoped); ok {
						if pid := ps.GetProjectId(); pid != "" {
							if err := svc.AuthorizeProject(ctx, pid, p); err != nil {
								return toConnectError(ctx, log, spec.Procedure, err)
							}
						}
					}
					return nil
				},
			}
			return next(ctx, spec, wrapped)
		}
	}
}

func callerPrincipal(ctx context.Context) string {
	p, _ := ctx.Value(principalKey{}).(string)
	return p
}

// errorInterceptor maps the handlers' errors to Connect codes.
func errorInterceptor(log *slog.Logger) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if err := next(ctx, spec, stream); err != nil {
				return toConnectError(ctx, log, spec.Procedure, err)
			}
			return nil
		}
	}
}

// toConnectError maps control's and core's errors to Connect codes.
// Unexpected errors become INTERNAL without their details, which are only
// logged.
func toConnectError(ctx context.Context, log *slog.Logger, procedure string, err error) error {
	if ce := new(connect.Error); errors.As(err, &ce) {
		return err
	}
	code := connect.CodeInternal
	switch {
	case errors.Is(err, core.ErrInvalidArgument), errors.Is(err, control.ErrIdempotencyMismatch):
		code = connect.CodeInvalidArgument
	case errors.Is(err, core.ErrNotFound):
		code = connect.CodeNotFound
	case errors.Is(err, core.ErrPermissionDenied):
		code = connect.CodePermissionDenied
	case errors.Is(err, core.ErrAlreadyExists):
		code = connect.CodeAlreadyExists
	case errors.Is(err, control.ErrLocked):
		// A conflicting Operation is unfinished; retry later (REST 409).
		code = connect.CodeAborted
	case errors.Is(err, core.ErrLimitExceeded), errors.Is(err, core.ErrFailedPrecondition),
		errors.Is(err, core.ErrStorageRejected):
		code = connect.CodeFailedPrecondition
	case errors.Is(err, core.ErrStorageUnavailable):
		// A storage query of the request failed; retry later.
		code = connect.CodeUnavailable
	case errors.Is(err, context.Canceled):
		code = connect.CodeCanceled
	case errors.Is(err, context.DeadlineExceeded):
		code = connect.CodeDeadlineExceeded
	}
	if code == connect.CodeInternal {
		log.ErrorContext(ctx, "api: internal error", "procedure", procedure, "error", err)
		return connect.NewError(code, "internal error")
	}
	return connect.NewError(code, err.Error()).WithCause(err)
}

// idempotency returns the request's Idempotency-Key, scoped to the caller.
func idempotency(ctx context.Context) control.Idempotency {
	var idem control.Idempotency
	idem.Principal, _ = ctx.Value(principalKey{}).(string)
	if ci, ok := connect.CallInfoForServerContext(ctx); ok {
		idem.Key = ci.RequestHeader().Get(IdempotencyKeyHeader)
	}
	return idem
}
