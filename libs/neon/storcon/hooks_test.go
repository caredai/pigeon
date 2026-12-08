package storcon

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestDecodeNotifyAttach(t *testing.T) {
	// Body as serialized by compute_hook.rs (NodeId and ShardNumber are bare
	// integers, ShardStripeSize a bare u32).
	n, err := DecodeNotifyAttach(strings.NewReader(`{"tenant_id":"3aa8fcc61f6d357410b7de754b1d9001","preferred_az":"az-1","stripe_size":32768,"shards":[{"node_id":1,"shard_number":0},{"node_id":2,"shard_number":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Shards) != 2 || *n.StripeSize != 32768 || n.Shards[1].NodeID != 2 {
		t.Errorf("got %+v", n)
	}
	for _, bad := range []string{
		`{"tenant_id":"3aa8fcc61f6d357410b7de754b1d9001","shards":[]}`,
		`{"tenant_id":"3aa8fcc61f6d357410b7de754b1d9001","shards":[{"node_id":1,"shard_number":0},{"node_id":2,"shard_number":0}]}`,
		`{"tenant_id":"nothex","shards":[{"node_id":1,"shard_number":0}]}`,
		`{`,
	} {
		if _, err := DecodeNotifyAttach(strings.NewReader(bad)); HookStatus(err) != http.StatusBadRequest {
			t.Errorf("%s: got %v, want a fatal error", bad, err)
		}
	}
}

func TestDecodeNotifySafekeepers(t *testing.T) {
	n, err := DecodeNotifySafekeepers(strings.NewReader(`{"tenant_id":"3aa8fcc61f6d357410b7de754b1d9001","timeline_id":"de200bd42b49cc1814412c7e592dd6e9","generation":3,"safekeepers":[{"id":1,"hostname":"sk-1"},{"id":2,"hostname":null}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if n.Generation != 3 || len(n.Safekeepers) != 2 || n.Safekeepers[1].Hostname != nil {
		t.Errorf("got %+v", n)
	}
	if _, err := DecodeNotifySafekeepers(strings.NewReader(`{"tenant_id":"3aa8fcc61f6d357410b7de754b1d9001","timeline_id":"de200bd42b49cc1814412c7e592dd6e9","generation":3,"safekeepers":[]}`)); err == nil {
		t.Error("empty safekeeper set accepted")
	}
}

func TestHookStatus(t *testing.T) {
	for err, want := range map[error]int{
		nil:                                 http.StatusOK,
		fmt.Errorf("op 1: %w", ErrHookBusy): http.StatusLocked,
		fmt.Errorf("unknown tenant: %w", ErrHookFatal): http.StatusBadRequest,
		errors.New("db down"):                          http.StatusServiceUnavailable,
	} {
		if got := HookStatus(err); got != want {
			t.Errorf("HookStatus(%v) = %d, want %d", err, got, want)
		}
	}
}
