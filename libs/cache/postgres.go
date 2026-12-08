package cache

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresChannel is the NOTIFY channel of PostgresBus.
const PostgresChannel = "pigeon_cache_invalidation"

// PostgresBus carries invalidations between Pigeon replicas over the
// metadata store's LISTEN/NOTIFY, for local development without Valkey.
// The proxies do not see them and keep cached answers until their TTL
// (architecture §2).
type PostgresBus struct {
	pool *pgxpool.Pool
}

var _ Bus = (*PostgresBus)(nil)

// NewPostgresBus returns a bus on pool.
func NewPostgresBus(pool *pgxpool.Pool) *PostgresBus { return &PostgresBus{pool: pool} }

// Publish implements Bus.
func (b *PostgresBus) Publish(ctx context.Context, payload string) error {
	_, err := b.pool.Exec(ctx, "SELECT pg_notify($1, $2)", PostgresChannel, payload)
	return err
}

// Listen implements Bus on a connection taken from the pool for as long as
// it listens.
func (b *PostgresBus) Listen(ctx context.Context, ready func(), onMessage func(string)) error {
	pc, err := b.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("cache: listen: %w", err)
	}
	// A listening connection must not go back to the pool.
	conn := pc.Hijack()
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{PostgresChannel}.Sanitize()); err != nil {
		return fmt.Errorf("cache: listen: %w", err)
	}
	ready()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return fmt.Errorf("cache: listen: %w", err)
		}
		onMessage(n.Payload)
	}
}

// ReachesProxy implements Bus.
func (b *PostgresBus) ReachesProxy() bool { return false }
