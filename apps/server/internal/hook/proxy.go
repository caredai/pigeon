package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/caredai/pigeon/libs/cache"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/neon/cplane"
	"github.com/caredai/pigeon/libs/pgident"
)

// The proxy's cplane-v1 API. Contract: ../neon
// proxy/src/control_plane/client/cplane_proxy_v1.rs (do_get_auth_req,
// do_wake_compute, do_get_endpoint_jwks) and messages.rs, checked at neon
// 9df141174 on 2026-12-07. Each call is a GET of one path segment below
// --auth-endpoint with "Authorization: Bearer <token>" and X-Request-ID.
// Error bodies carry a Reason that decides whether the proxy retries; a
// not-found reason on get_endpoint_access_control means "no secret", which
// fails authentication without an error.

// retryAfter is the retry_info delay for transient failures.
const retryAfter = 500 * time.Millisecond

// proxyAuth checks the proxy's bearer token.
func (h *Handler) proxyAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := bearer(r)
		if !ok || !tokenEqual(tok, h.cfg.ProxyToken) {
			cplane.NewError(http.StatusUnauthorized, cplane.ReasonUnknown, "invalid control-plane token", "").Write(w)
			return
		}
		next(w, r)
	})
}

func (h *Handler) proxyLog(r *http.Request) *slog.Logger {
	return h.cfg.Log.With("request_id", r.Header.Get("X-Request-ID"), "session_id", r.URL.Query().Get("session_id"))
}

// endpointID validates the endpoint part of an endpointish value.
func endpointID(endpointish string) (id string, pooled bool, err error) {
	id, pooled = pgident.SplitEndpointish(endpointish)
	if err := pgident.ValidateEndpointID(id); err != nil {
		return "", false, err
	}
	return id, pooled, nil
}

func notFound(endpointish string) *cplane.Error {
	return cplane.NewError(http.StatusNotFound, cplane.ReasonEndpointNotFound,
		"endpoint "+endpointish+" not found", "endpoint "+endpointish+" not found")
}

// proxyError maps a control error onto the proxy's reasons.
func proxyError(ctx context.Context, log *slog.Logger, endpointish string, err error) *cplane.Error {
	switch {
	case errors.Is(err, core.ErrNotFound):
		return notFound(endpointish)
	case errors.Is(err, control.ErrWrongLsnOrTimestamp):
		return cplane.NewError(http.StatusBadRequest, cplane.ReasonWrongLsnOrTimestamp, err.Error(), err.Error())
	case errors.Is(err, control.ErrEndpointDisabled):
		return cplane.NewError(http.StatusNotAcceptable, cplane.ReasonEndpointDisabled, err.Error(),
			"endpoint is disabled")
	case errors.Is(err, core.ErrLimitExceeded):
		return cplane.NewError(http.StatusLocked, cplane.ReasonActiveEndpointsLimit, err.Error(),
			"the project's limit of active computes is reached")
	case errors.Is(err, control.ErrComputeBusy):
		return cplane.NewError(http.StatusConflict, cplane.ReasonRunningOperations, err.Error(),
			"endpoint is busy, retry shortly").WithRetry(retryAfter)
	case errors.Is(err, control.ErrComputeNotReady), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		log.WarnContext(ctx, "compute not ready", "err", err)
		return cplane.NewError(http.StatusServiceUnavailable, cplane.ReasonUnknown, err.Error(),
			"compute is starting, retry shortly").WithRetry(retryAfter)
	}
	log.ErrorContext(ctx, "cplane request failed", "err", err)
	return cplane.NewError(http.StatusServiceUnavailable, cplane.ReasonUnknown, "internal error", "").WithRetry(retryAfter)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// accessControl serves
// GET get_endpoint_access_control?session_id&application_name&endpointish&role.
func (h *Handler) accessControl(w http.ResponseWriter, r *http.Request) {
	log := h.proxyLog(r)
	req, err := cplane.ParseAccessControlRequest(r.URL.Query())
	if err != nil {
		cplane.NewError(http.StatusBadRequest, cplane.ReasonUnknown, err.Error(), "").Write(w)
		return
	}
	id, _, err := endpointID(req.Endpointish)
	if err != nil {
		notFound(req.Endpointish).Write(w)
		return
	}
	ac, err := h.accessControlFor(r.Context(), id, req.Role)
	if err != nil {
		proxyError(r.Context(), log, req.Endpointish, err).Write(w)
		return
	}
	writeJSON(w, cplane.AccessControl{RoleSecret: ac.RoleSecret, ProjectID: ac.ProjectID, AllowedIPs: ac.AllowedIPs})
}

// accessControlFor answers from AccessCache if it can. Only answers are
// cached, not errors: a suspended or unknown endpoint is read every time.
func (h *Handler) accessControlFor(ctx context.Context, endpointID, role string) (control.AccessControl, error) {
	c := h.cfg.AccessCache
	if c == nil {
		return h.cfg.Computes.AccessControl(ctx, endpointID, role)
	}
	key := cache.AccessKey{EndpointID: endpointID, Role: role}
	if ac, ok := c.Get(key); ok {
		return ac, nil
	}
	epoch := c.Epoch()
	ac, err := h.cfg.Computes.AccessControl(ctx, endpointID, role)
	if err == nil {
		c.Put(key, ac.ProjectID, ac, epoch)
	}
	return ac, err
}

// wakeCompute serves
// GET wake_compute?session_id&application_name&endpointish[&options[k]=v].
// It blocks until the compute is ready (architecture §4.4).
func (h *Handler) wakeCompute(w http.ResponseWriter, r *http.Request) {
	log := h.proxyLog(r)
	req, err := cplane.ParseWakeComputeRequest(r.URL.Query())
	if err != nil {
		cplane.NewError(http.StatusBadRequest, cplane.ReasonUnknown, err.Error(), "").Write(w)
		return
	}
	id, pooled, err := endpointID(req.Endpointish)
	if err != nil {
		notFound(req.Endpointish).Write(w)
		return
	}
	target, travel, err := timeTravelTarget(req.Options)
	if err != nil {
		cplane.NewError(http.StatusBadRequest, cplane.ReasonWrongLsnOrTimestamp, err.Error(), err.Error()).Write(w)
		return
	}
	start := h.cfg.Now()
	kind := "primary"
	var wake control.Wake
	if travel {
		kind = "time_travel"
		wake, err = h.cfg.Computes.WakeTimeTravel(r.Context(), id, target)
	} else {
		wake, err = h.cfg.Computes.WakeCompute(r.Context(), id)
	}
	dur := h.cfg.Now().Sub(start)
	if h.cfg.OnWake != nil {
		h.cfg.OnWake(r.Context(), kind, wake.Cold, dur, err)
	}
	if err != nil {
		proxyError(r.Context(), log, req.Endpointish, err).Write(w)
		return
	}
	addr := wake.Compute.PostgresAddr
	if pooled {
		addr = wake.Compute.PoolerAddr
	}
	if addr == "" {
		cplane.NewError(http.StatusBadRequest, cplane.ReasonUnknown, "compute has no pooler address",
			"connection pooling is not available for this endpoint").Write(w)
		return
	}
	cold := cplane.ColdStartWarm
	if wake.Cold {
		cold = cplane.ColdStartPoolMiss
	}
	log.InfoContext(r.Context(), "woke compute", "endpoint_id", id, "compute_id", wake.Compute.ComputeID, "cold", wake.Cold,
		"duration", h.cfg.Now().Sub(start))
	writeJSON(w, cplane.WakeCompute{
		Address: addr,
		Aux: cplane.Aux{
			EndpointID: id, ProjectID: wake.Endpoint.ProjectID, BranchID: wake.Endpoint.BranchID,
			ComputeID: wake.Compute.ComputeID, ColdStartInfo: cold,
		},
	})
}

// timeTravelTarget reads the proxy's neon_lsn and neon_timestamp startup
// options (forwarded as options[lsn] and options[timestamp]): an LSN in
// the X/X form, or an RFC 3339 timestamp. travel is false when neither is
// set.
func timeTravelTarget(opts map[string]string) (target control.TimeTravelTarget, travel bool, err error) {
	lsn, ts := opts["lsn"], opts["timestamp"]
	switch {
	case lsn != "" && ts != "":
		return target, false, errors.New("neon_lsn and neon_timestamp cannot be combined")
	case lsn != "":
		l, err := pgident.ParseLsn(lsn)
		if err != nil || !l.IsValid() {
			return target, false, fmt.Errorf("invalid neon_lsn %q: want an LSN such as 0/1A2B3C4", lsn)
		}
		target.Lsn = l
	case ts != "":
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return target, false, fmt.Errorf("invalid neon_timestamp %q: want an RFC 3339 time such as 2026-12-08T09:00:00Z", ts)
		}
		target.Timestamp = t
	default:
		return target, false, nil
	}
	return target, true, nil
}

// endpointJWKS serves GET endpoints/{endpoint_id}/jwks. When the endpoint's
// branch has an enabled Data API with JWKS URLs, Pigeon returns one
// JwksSettings entry per (jwks_url, jwt_audience) pair for pg_session_jwt
// authentication through the proxy.
func (h *Handler) endpointJWKS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	endpointID := r.PathValue("endpoint_id")
	d, err := h.cfg.Computes.EndpointJWKS(ctx, endpointID)
	if err != nil || !d.Enabled() || len(d.JWKSURLs) == 0 {
		writeJSON(w, cplane.JWKSResponse{JWKS: []cplane.JWKSSettings{}})
		return
	}
	roles := []string{core.DataAPIAuthenticatedRole}
	if d.AnonRole != "" && d.AnonRole != core.DataAPIAuthenticatedRole {
		roles = append([]string{d.AnonRole}, roles...)
	}
	auds := d.EffectiveAudiences()
	if len(auds) == 0 {
		auds = []string{""}
	}
	settings := make([]cplane.JWKSSettings, 0, len(d.JWKSURLs)*len(auds))
	for i, u := range d.JWKSURLs {
		for j, a := range auds {
			var audPtr *string
			if a != "" {
				v := a
				audPtr = &v
			}
			settings = append(settings, cplane.JWKSSettings{
				ID:           fmt.Sprintf("%s-%d-%d", d.BranchID, i, j),
				JWKSURL:      u,
				ProviderName: d.ProviderName,
				JWTAudience:  audPtr,
				RoleNames:    roles,
			})
		}
	}
	writeJSON(w, cplane.JWKSResponse{JWKS: settings})
}
