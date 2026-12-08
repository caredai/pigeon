package hook

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/neon/storcon"
)

// notifySafekeepers serves storage_controller's safekeeper hook:
//
//	PUT /storcon/notify-safekeepers
//	Authorization: Bearer <control_plane_jwt_token>
//	{"tenant_id", "timeline_id", "generation", "safekeepers": [{"id", "hostname"}]}
//
// Contract: ../neon storage_controller/src/compute_hook.rs
// (NotifySafekeepersRequest, SafekeeperInfo, ComputeHookTimeline) and
// src/service/safekeeper_service.rs (cplane_notify_safekeepers), checked
// at neon b4ca0cb8a on 2026-12-08 (unchanged since fa504217c).
// storage_controller sends it when it changes a timeline's safekeeper
// membership: during a migration the list is the joint configuration (old
// and new members), then the new members with the next generation. The
// generation is a u32 that only grows; hostname is for debugging and may
// be null, so Pigeon looks up each safekeeper's libpq address
// (GET /control/v1/safekeeper/:id) and stores host:port.
//
// The status contract is notify-attach's. Pigeon answers 200 once the
// set and the apply_config Operations for the timeline's running computes
// are committed (control.Service.NotifySafekeepers); a repeated or older
// generation is a no-op and also 200.
func (h *Handler) notifySafekeepers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := h.cfg.Storcon
	tok, ok := bearer(r)
	if !ok || !tokenEqual(tok, sc.Token) {
		h.cfg.Log.WarnContext(ctx, "notify-safekeepers: bad token")
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	req, err := storcon.DecodeNotifySafekeepers(r.Body)
	if err != nil {
		h.cfg.Log.WarnContext(ctx, "notify-safekeepers: bad request", "err", err)
		http.Error(w, err.Error(), storcon.HookStatus(err))
		return
	}
	log := h.cfg.Log.With("tenant_id", req.TenantID.String(), "timeline_id", req.TimelineID.String(), "generation", req.Generation)
	ts, err := h.safekeepers(ctx, &req)
	if err == nil {
		var res control.SafekeepersResult
		res, err = sc.Notifier.NotifySafekeepers(ctx, ts)
		if err == nil {
			log.InfoContext(ctx, "notify-safekeepers", "safekeepers", len(ts.Safekeepers), "changed", res.Changed, "operations", len(res.Operations))
			w.WriteHeader(http.StatusOK)
			return
		}
		if errors.Is(err, core.ErrInvalidArgument) {
			err = fmt.Errorf("%w: %w", storcon.ErrHookFatal, err)
		}
	}
	status := storcon.HookStatus(err)
	log.ErrorContext(ctx, "notify-safekeepers failed", "status", status, "err", err)
	http.Error(w, err.Error(), status)
}

// safekeepers resolves the request's safekeepers to libpq addresses.
func (h *Handler) safekeepers(ctx context.Context, req *storcon.NotifySafekeepers) (core.TimelineSafekeepers, error) {
	ts := core.TimelineSafekeepers{TenantID: req.TenantID, TimelineID: req.TimelineID, Generation: req.Generation}
	for _, s := range req.Safekeepers {
		sk, err := h.cfg.Storcon.Nodes.GetSafekeeper(ctx, s.ID)
		if err != nil {
			return ts, fmt.Errorf("look up safekeeper %d: %w", s.ID, err)
		}
		if sk.Host == "" || sk.Port <= 0 || sk.Port > 65535 {
			return ts, fmt.Errorf("safekeeper %d has no libpq address", s.ID)
		}
		ts.Safekeepers = append(ts.Safekeepers, core.TimelineSafekeeper{
			NodeID: s.ID, Addr: net.JoinHostPort(sk.Host, strconv.Itoa(int(sk.Port))),
		})
	}
	return ts, nil
}
