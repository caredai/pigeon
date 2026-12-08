package cache

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// Bus carries invalidation messages between processes.
type Bus interface {
	// Publish sends one message.
	Publish(ctx context.Context, payload string) error
	// Listen subscribes and delivers messages to onMessage until ctx is
	// done or the subscription breaks; it always returns an error. ready
	// runs once the subscription is in place and before any message.
	Listen(ctx context.Context, ready func(), onMessage func(payload string)) error
	// ReachesProxy tells whether the proxies receive the messages too.
	ReachesProxy() bool
}

// Target is a local cache an Invalidator keeps in step.
type Target interface {
	Invalidate(inv core.Invalidation)
	Flush()
}

// Defaults of InvalidatorConfig.
const (
	DefaultPublishTimeout = 2 * time.Second
	defaultRetryMin       = 500 * time.Millisecond
	defaultRetryMax       = 30 * time.Second
)

// InvalidatorConfig configures an Invalidator.
type InvalidatorConfig struct {
	// Bus, if nil, keeps invalidations in this process.
	Bus Bus
	// Targets are this process's caches.
	Targets []Target
	// PublishTimeout bounds one publish; default DefaultPublishTimeout.
	PublishTimeout time.Duration
	Log            *slog.Logger
}

// Invalidator implements core.CacheInvalidator: it drops the entries from
// this process's caches at once and publishes the change on the bus, where
// the proxies and the other replicas (through Run) pick it up.
type Invalidator struct {
	cfg InvalidatorConfig
}

var _ core.CacheInvalidator = (*Invalidator)(nil)

// NewInvalidator returns an Invalidator.
func NewInvalidator(cfg InvalidatorConfig) *Invalidator {
	if cfg.PublishTimeout <= 0 {
		cfg.PublishTimeout = DefaultPublishTimeout
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Invalidator{cfg: cfg}
}

// Invalidate implements core.CacheInvalidator. It publishes even when ctx
// is cancelled, since the change it reports has already committed; a
// failure is logged, and the caches' TTLs bound its cost.
func (i *Invalidator) Invalidate(ctx context.Context, invs ...core.Invalidation) {
	for _, inv := range invs {
		i.apply(inv)
	}
	if i.cfg.Bus == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), i.cfg.PublishTimeout)
	defer cancel()
	for _, inv := range invs {
		payload, err := EncodeMessage(inv)
		if err == nil {
			err = i.cfg.Bus.Publish(ctx, payload)
		}
		if err != nil {
			i.cfg.Log.Error("publishing a cache invalidation", "kind", inv.Kind, "project_id", inv.ProjectID,
				"endpoint_id", inv.EndpointID, "err", err)
		}
	}
}

func (i *Invalidator) apply(inv core.Invalidation) {
	for _, t := range i.cfg.Targets {
		t.Invalidate(inv)
	}
}

func (i *Invalidator) flush() {
	for _, t := range i.cfg.Targets {
		t.Flush()
	}
}

// Run applies the bus's messages to the local caches until ctx is done,
// resubscribing after a break. Each (re)subscription flushes the caches,
// because messages sent while it was down are lost. Without a bus it
// returns at once.
func (i *Invalidator) Run(ctx context.Context) {
	if i.cfg.Bus == nil {
		return
	}
	delay := defaultRetryMin
	for {
		subscribed := false
		err := i.cfg.Bus.Listen(ctx, func() {
			subscribed = true
			i.flush()
		}, func(payload string) {
			invs, err := DecodeMessage(payload)
			if err != nil {
				i.cfg.Log.Warn("ignoring a cache invalidation", "err", err)
			}
			for _, inv := range invs {
				i.apply(inv)
			}
		})
		if ctx.Err() != nil {
			return
		}
		if subscribed {
			delay = defaultRetryMin
		}
		if err == nil {
			err = errors.New("subscription ended")
		}
		i.cfg.Log.Warn("cache invalidation subscription lost; retrying", "err", err, "retry_in", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, defaultRetryMax)
	}
}
