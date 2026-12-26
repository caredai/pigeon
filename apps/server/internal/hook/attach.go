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
	"github.com/caredai/pigeon/libs/pgident"
)

// StorconPrefix is the base of storage_controller's compute hooks. Start
// it with --control-plane-url http://<pigeon>/storcon; it appends
// /notify-attach, /notify-safekeepers and /import_complete.
const StorconPrefix = "/storcon"

// Notifier is the part of control.Service the storage_controller hooks
// use.
type Notifier interface {
	NotifyAttach(ctx context.Context, ts core.TenantShards) (control.AttachResult, error)
	NotifySafekeepers(ctx context.Context, ts core.TimelineSafekeepers) (control.SafekeepersResult, error)
	NotifyImportComplete(ctx context.Context, tenantID pgident.TenantID, timelineID pgident.TimelineID, importErr string) error
}

var _ Notifier = (*control.Service)(nil)

// Nodes looks up pageservers and safekeepers in storage_controller's
// registries; *storcon.Client implements it.
type Nodes interface {
	GetNode(ctx context.Context, id uint64) (*storcon.Node, error)
	GetSafekeeper(ctx context.Context, id uint64) (*storcon.Safekeeper, error)
}

var _ Nodes = (*storcon.Client)(nil)

// StorconHook configures the storage_controller hooks.
type StorconHook struct {
	Notifier Notifier
	Nodes    Nodes
	// Token is the bearer token storage_controller sends: its
	// --control-plane-jwt-token (CONTROL_PLANE_JWT_TOKEN).
	Token string
}

// notifyAttach serves storage_controller's compute hook:
//
//	PUT /storcon/notify-attach
//	Authorization: Bearer <control_plane_jwt_token>
//	{"tenant_id", "preferred_az", "stripe_size", "shards": [{"node_id", "shard_number"}]}
//
// Contract: ../neon storage_controller/src/compute_hook.rs
// (NotifyAttachRequest, ComputeHookTenant::maybe_send,
// do_notify_iteration), checked at neon d7905b12f on 2026-12-08. An
// unsharded tenant has stripe_size null and the single shard 0; a sharded
// one is sent only once every shard is attached. The request names
// pageservers by node ID only, so Pigeon looks up each node's libpq
// address (GET /control/v1/node/:id) and stores it with the placement.
//
// storage_controller treats a 2xx as applied and does not send the same
// request again; it retries 429 and 502-504 within one attempt, fails the
// reconcile and retries later on 423 or any other status, and gives up
// on 400, 401 and 403. Pigeon answers 200 once the placement and the
// apply_config Operations for the running computes are committed
// (control.Service.NotifyAttach), 400 for a request that can never
// succeed, 401 for a bad token, and 503 for anything transient.
func (h *Handler) notifyAttach(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := h.cfg.Storcon
	tok, ok := bearer(r)
	if !ok || !tokenEqual(tok, sc.Token) {
		h.cfg.Log.WarnContext(ctx, "notify-attach: bad token")
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	req, err := storcon.DecodeNotifyAttach(r.Body)
	if err != nil {
		h.cfg.Log.WarnContext(ctx, "notify-attach: bad request", "err", err)
		http.Error(w, err.Error(), storcon.HookStatus(err))
		return
	}
	log := h.cfg.Log.With("tenant_id", req.TenantID.String())
	ts, err := h.placement(ctx, &req)
	if err == nil {
		var res control.AttachResult
		res, err = sc.Notifier.NotifyAttach(ctx, ts)
		if err == nil {
			log.InfoContext(ctx, "notify-attach", "shards", len(ts.Shards), "moved", res.Moved, "operations", len(res.Operations))
			w.WriteHeader(http.StatusOK)
			return
		}
		if errors.Is(err, core.ErrInvalidArgument) {
			err = fmt.Errorf("%w: %w", storcon.ErrHookFatal, err)
		}
	}
	status := storcon.HookStatus(err)
	log.ErrorContext(ctx, "notify-attach failed", "status", status, "err", err)
	http.Error(w, err.Error(), status)
}

// placement resolves the request's nodes to pageserver addresses.
func (h *Handler) placement(ctx context.Context, req *storcon.NotifyAttach) (core.TenantShards, error) {
	ts := core.TenantShards{TenantID: req.TenantID}
	if req.PreferredAZ != nil {
		ts.PreferredAZ = *req.PreferredAZ
	}
	if req.StripeSize != nil {
		if len(req.Shards) > 255 {
			return ts, fmt.Errorf("%w: %d shards", storcon.ErrHookFatal, len(req.Shards))
		}
		ts.Count, ts.StripeSize = uint8(len(req.Shards)), *req.StripeSize
	}
	urls := map[uint64]string{}
	for _, s := range req.Shards {
		url, ok := urls[s.NodeID]
		if !ok {
			n, err := h.cfg.Storcon.Nodes.GetNode(ctx, s.NodeID)
			if err != nil {
				return ts, fmt.Errorf("look up pageserver %d: %w", s.NodeID, err)
			}
			if n.ListenPgAddr == "" || n.ListenPgPort == 0 {
				return ts, fmt.Errorf("pageserver %d has no libpq address", s.NodeID)
			}
			// The form storage_controller's own neon_local notifier and
			// compute_ctl use (compute_hook.rs, compute_tools/src/compute.rs).
			url = "postgres://no_user@" + net.JoinHostPort(n.ListenPgAddr, strconv.Itoa(int(n.ListenPgPort)))
			urls[s.NodeID] = url
		}
		ts.Shards = append(ts.Shards, core.TenantShard{Number: s.ShardNumber, NodeID: s.NodeID, PageserverURL: url})
	}
	return ts, nil
}

// importComplete serves storage_controller's PUT /storcon/import_complete
// callback (storage_controller/src/timeline_import.rs).
func (h *Handler) importComplete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := h.cfg.Storcon
	tok, ok := bearer(r)
	if !ok || !tokenEqual(tok, sc.Token) {
		h.cfg.Log.WarnContext(ctx, "import_complete: bad token")
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	req, err := storcon.DecodeImportComplete(r.Body)
	if err != nil {
		h.cfg.Log.WarnContext(ctx, "import_complete: bad request", "err", err)
		http.Error(w, err.Error(), storcon.HookStatus(err))
		return
	}
	var errMsg string
	if req.Error != nil {
		errMsg = *req.Error
	}
	if err := sc.Notifier.NotifyImportComplete(ctx, req.TenantID, req.TimelineID, errMsg); err != nil {
		status := storcon.HookStatus(err)
		h.cfg.Log.ErrorContext(ctx, "import_complete failed", "tenant_id", req.TenantID.String(), "timeline_id", req.TimelineID.String(), "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	h.cfg.Log.InfoContext(ctx, "import_complete", "tenant_id", req.TenantID.String(), "timeline_id", req.TimelineID.String(), "has_error", errMsg != "")
	w.WriteHeader(http.StatusOK)
}
