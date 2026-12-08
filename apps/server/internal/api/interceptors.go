package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"strings"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

type principalKey struct{}

// apiKeyPrincipal is the principal of the static API key. Idempotency keys
// are scoped to the principal.
const apiKeyPrincipal = "api-key"

// authInterceptor accepts "Authorization: Bearer <token>" with the static
// API key, compared in constant time.
func authInterceptor(token string) connect.UnaryInterceptorFunc {
	want := []byte(token)
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			got, ok := strings.CutPrefix(req.Header().Get("Authorization"), "Bearer ")
			if !ok || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
				return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("missing or invalid API token"))
			}
			return next(context.WithValue(ctx, principalKey{}, apiKeyPrincipal), req)
		}
	}
}

// validateInterceptor checks the request against its protovalidate rules.
func validateInterceptor(v protovalidate.Validator) connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			if m, ok := req.Any().(proto.Message); ok {
				if err := v.Validate(m); err != nil {
					return nil, connect.NewError(connect.CodeInvalidArgument, err)
				}
			}
			return next(ctx, req)
		}
	}
}

// errorInterceptor maps the handlers' errors to Connect codes.
func errorInterceptor(log *slog.Logger) connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			resp, err := next(ctx, req)
			if err != nil {
				return nil, toConnectError(ctx, log, req.Spec().Procedure, err)
			}
			return resp, nil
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
		return connect.NewError(code, errors.New("internal error"))
	}
	return connect.NewError(code, err)
}

// idempotency returns the request's Idempotency-Key, scoped to the caller.
func idempotency(ctx context.Context) control.Idempotency {
	var idem control.Idempotency
	idem.Principal, _ = ctx.Value(principalKey{}).(string)
	if ci, ok := connect.CallInfoForHandlerContext(ctx); ok {
		idem.Key = ci.RequestHeader().Get(IdempotencyKeyHeader)
	}
	return idem
}
