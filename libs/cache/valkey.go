package cache

import (
	"context"
	"fmt"

	"github.com/valkey-io/valkey-go"
)

// ValkeyBus publishes to and listens on the proxy's channel, so the proxies
// and every Pigeon replica see the same messages (architecture §2: Valkey
// is required in production).
type ValkeyBus struct {
	client valkey.Client
}

var _ Bus = (*ValkeyBus)(nil)

// NewValkeyBus connects to url (redis://[user:password@]host:port[/db], or
// rediss:// for TLS).
func NewValkeyBus(url string) (*ValkeyBus, error) {
	opt, err := valkey.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("cache: valkey URL: %w", err)
	}
	// Client-side caching (RESP3 tracking) is not needed for pub/sub.
	opt.DisableCache = true
	c, err := valkey.NewClient(opt)
	if err != nil {
		return nil, fmt.Errorf("cache: valkey: %w", err)
	}
	return &ValkeyBus{client: c}, nil
}

// Close closes the connections.
func (b *ValkeyBus) Close() { b.client.Close() }

// Publish implements Bus.
func (b *ValkeyBus) Publish(ctx context.Context, payload string) error {
	return b.client.Do(ctx, b.client.B().Publish().Channel(ProxyChannel).Message(payload).Build()).Error()
}

// Listen implements Bus on a dedicated connection.
func (b *ValkeyBus) Listen(ctx context.Context, ready func(), onMessage func(string)) error {
	dc, release := b.client.Dedicate()
	defer release()
	// Messages arrive in order on the connection's reader; the subscribe
	// confirmation comes first.
	broken := dc.SetPubSubHooks(valkey.PubSubHooks{
		OnSubscription: func(s valkey.PubSubSubscription) {
			if s.Kind == "subscribe" && s.Channel == ProxyChannel {
				ready()
			}
		},
		OnMessage: func(m valkey.PubSubMessage) { onMessage(m.Message) },
	})
	if err := dc.Do(ctx, dc.B().Subscribe().Channel(ProxyChannel).Build()).Error(); err != nil {
		return fmt.Errorf("cache: subscribe: %w", err)
	}
	select {
	case err := <-broken:
		return fmt.Errorf("cache: subscription: %w", err)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ReachesProxy implements Bus.
func (b *ValkeyBus) ReachesProxy() bool { return true }
