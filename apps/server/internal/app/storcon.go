package app

import (
	"context"
	"net/http"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/storcon"
)

const (
	// storconTimeout bounds one storage_controller request. Timeline
	// deletion waits up to about 25 s inside the controller before it
	// answers 409 (storage_controller/src/http.rs deletion_wrapper).
	storconTimeout = 2 * time.Minute
	// storconNodeTimeout bounds a node lookup while serving notify-attach.
	storconNodeTimeout = 5 * time.Second
	// storconHistoryTimeout bounds get_lsn_by_timestamp, which an API
	// request waits for; the pageserver binary-searches the history.
	storconHistoryTimeout = 30 * time.Second
	// storconTokenTTL is the lifetime of a token minted per request.
	storconTokenTTL = 5 * time.Minute
)

// StorconTokens returns a storcon.TokenSource that mints a short-lived
// {"scope": …} EdDSA token per request with signer. The storage controller
// verifies it with its --public-key (or PUBLIC_KEY), which must be the
// signing key's public half (storage_controller/src/main.rs,
// libs/utils/src/auth.rs).
func StorconTokens(signer *crypto.Signer) storcon.TokenSource {
	return tokenFunc(func(_ context.Context, scope storcon.Scope) (string, error) {
		return signer.StorageToken(string(scope), time.Now(), storconTokenTTL)
	})
}

type tokenFunc func(ctx context.Context, scope storcon.Scope) (string, error)

func (f tokenFunc) Token(ctx context.Context, scope storcon.Scope) (string, error) {
	return f(ctx, scope)
}

// historyReader is the storage_controller client the Service resolves
// restore timestamps with, or nil without a controller URL (the static
// topology of an api replica), where such restores fail.
func historyReader(cfg Config, signer *crypto.Signer) core.HistoryReader {
	if cfg.Storage.ControllerURL == "" {
		return nil
	}
	return requestStorage(cfg, signer)
}

// timelineArchiver is the storage_controller client a wake-up unarchives
// an archived branch with, or nil without a controller URL, where waking
// an archived branch fails.
func timelineArchiver(cfg Config, signer *crypto.Signer) core.TimelineArchiver {
	if cfg.Storage.ControllerURL == "" {
		return nil
	}
	return requestStorage(cfg, signer)
}

// requestStorage is a storage_controller client for calls made while a
// request waits, bounded by storconHistoryTimeout.
func requestStorage(cfg Config, signer *crypto.Signer) *storcon.Storage {
	return storcon.NewStorage(&storcon.Client{
		BaseURL: cfg.Storage.ControllerURL,
		HTTP:    &http.Client{Timeout: storconHistoryTimeout},
		Tokens:  StorconTokens(signer),
	})
}
