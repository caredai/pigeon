package storcon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/caredai/pigeon/libs/pgident"
)

// The storage_controller calls back into the control plane when a tenant's
// pageservers or a timeline's safekeepers change, so that running computes
// can be reconfigured (storage_controller/src/compute_hook.rs). Both hooks
// are PUT {control_plane_url}/notify-attach and /notify-safekeepers with a
// JSON body and the configured control_plane_jwt_token as bearer token.
//
// The storage_controller reads the response status only:
//
//	2xx            done
//	429            slow down, retry
//	423 Locked     busy: the reconcile fails and is retried later; use it when
//	               an Operation holds the tenant and may itself be waiting on
//	               this reconcile
//	502, 503, 504  unavailable, retry
//	400, 401, 403  fatal
const (
	NotifyAttachPath      = "/notify-attach"
	NotifySafekeepersPath = "/notify-safekeepers"
	ImportCompletePath    = "/import_complete"
)

// ImportComplete is storage_controller/src/timeline_import.rs ImportCompleteRequest.
type ImportComplete struct {
	TenantID   pgident.TenantID   `json:"tenant_id"`
	TimelineID pgident.TimelineID `json:"timeline_id"`
	Error      *string            `json:"error,omitempty"`
}

// NotifyAttach is NotifyAttachRequest: where each shard of a tenant is
// attached now.
type NotifyAttach struct {
	TenantID    pgident.TenantID    `json:"tenant_id"`
	PreferredAZ *string             `json:"preferred_az"`
	StripeSize  *uint32             `json:"stripe_size"`
	Shards      []NotifyAttachShard `json:"shards"`
}

// NotifyAttachShard is NotifyAttachRequestShard.
type NotifyAttachShard struct {
	NodeID      uint64 `json:"node_id"`
	ShardNumber uint8  `json:"shard_number"`
}

// NotifySafekeepers is NotifySafekeepersRequest: the safekeeper set of a
// timeline and its membership generation.
type NotifySafekeepers struct {
	TenantID    pgident.TenantID   `json:"tenant_id"`
	TimelineID  pgident.TimelineID `json:"timeline_id"`
	Generation  uint32             `json:"generation"`
	Safekeepers []SafekeeperInfo   `json:"safekeepers"`
}

// SafekeeperInfo is compute_hook.rs SafekeeperInfo. Hostname is for
// debugging only; resolve the node by ID.
type SafekeeperInfo struct {
	ID       uint64  `json:"id"`
	Hostname *string `json:"hostname"`
}

const maxHookBody = 1 << 20

// DecodeNotifyAttach reads and checks a notify-attach body.
func DecodeNotifyAttach(r io.Reader) (NotifyAttach, error) {
	var n NotifyAttach
	if err := decodeHook(r, &n); err != nil {
		return n, err
	}
	if n.TenantID.IsZero() || len(n.Shards) == 0 {
		return n, fmt.Errorf("%w: notify-attach needs a tenant and at least one shard", ErrHookFatal)
	}
	seen := map[uint8]bool{}
	for _, s := range n.Shards {
		if seen[s.ShardNumber] {
			return n, fmt.Errorf("%w: notify-attach lists shard %d twice", ErrHookFatal, s.ShardNumber)
		}
		seen[s.ShardNumber] = true
	}
	return n, nil
}

// DecodeNotifySafekeepers reads and checks a notify-safekeepers body.
func DecodeNotifySafekeepers(r io.Reader) (NotifySafekeepers, error) {
	var n NotifySafekeepers
	if err := decodeHook(r, &n); err != nil {
		return n, err
	}
	if n.TenantID.IsZero() || n.TimelineID.IsZero() || len(n.Safekeepers) == 0 {
		return n, fmt.Errorf("%w: notify-safekeepers needs a tenant, a timeline and safekeepers", ErrHookFatal)
	}
	return n, nil
}

// DecodeImportComplete reads and checks an import_complete body.
func DecodeImportComplete(r io.Reader) (ImportComplete, error) {
	var ic ImportComplete
	if err := decodeHook(r, &ic); err != nil {
		return ic, err
	}
	if ic.TenantID.IsZero() || ic.TimelineID.IsZero() {
		return ic, fmt.Errorf("%w: import_complete needs a tenant and a timeline", ErrHookFatal)
	}
	return ic, nil
}

func decodeHook(r io.Reader, v any) error {
	b, err := io.ReadAll(io.LimitReader(r, maxHookBody+1))
	if err != nil {
		return fmt.Errorf("storcon: reading hook body: %w", err)
	}
	if len(b) > maxHookBody {
		return fmt.Errorf("%w: hook body too large", ErrHookFatal)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%w: hook body: %w", ErrHookFatal, err)
	}
	return nil
}

// HookStatus maps the outcome of handling a hook to the status the
// storage_controller acts on: nil → 200, ErrHookBusy → 423, ErrHookFatal →
// 400 (not retried), anything else → 503 (retried). Unclassified errors are
// retried because most are transient (database, network); only a request
// that can never succeed should be fatal.
func HookStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, ErrHookBusy):
		return http.StatusLocked
	case errors.Is(err, ErrHookFatal):
		return http.StatusBadRequest
	}
	return http.StatusServiceUnavailable
}

var (
	// ErrHookBusy: an Operation holds the tenant; the storage_controller
	// fails this reconcile and retries later.
	ErrHookBusy = errors.New("storcon: tenant is locked by an operation")
	// ErrHookFatal: the request can never succeed (malformed body, unknown
	// tenant or timeline); the storage_controller does not retry it.
	ErrHookFatal = errors.New("storcon: invalid hook request")
)
