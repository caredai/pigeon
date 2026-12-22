// Package slotclean drops logical replication slots on running primary
// PostgreSQL computes (restored timelines and 40h inactive slot GC).
package slotclean

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/core"
)

// Cleaner connects to a compute's Postgres port as cloud_admin (direct
// cluster-internal connection, bypassing the proxy) to drop logical
// replication slots.
type Cleaner struct {
	// User defaults to "cloud_admin".
	User string
	// Password, if set, authenticates the connection.
	Password string
	// Timeout bounds one cleanup operation; defaults to 15 s.
	Timeout time.Duration
}

func (c Cleaner) connect(ctx context.Context, inst core.ComputeInstance) (*pgx.Conn, context.CancelFunc, error) {
	if inst.PostgresAddr == "" {
		return nil, func() {}, fmt.Errorf("slotclean: compute %s has no Postgres address", inst.ComputeID)
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	user := c.User
	if user == "" {
		user = "cloud_admin"
	}
	u := &url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, c.Password),
		Host:     inst.PostgresAddr,
		Path:     "/postgres",
		RawQuery: "sslmode=disable&application_name=pigeon_slotclean",
	}
	conn, err := pgx.Connect(cctx, u.String())
	if err != nil {
		cancel()
		return nil, func() {}, fmt.Errorf("slotclean: connect %s: %w", inst.PostgresAddr, err)
	}
	return conn, cancel, nil
}

// DropAllSlots drops every inactive logical replication slot on the compute
// (called on a restored timeline's first primary start).
func (c Cleaner) DropAllSlots(ctx context.Context, inst core.ComputeInstance) error {
	conn, cancel, err := c.connect(ctx, inst)
	if err != nil {
		return err
	}
	defer cancel()
	defer func() { _ = conn.Close(ctx) }()

	_, err = conn.Exec(ctx, `
		SELECT pg_drop_replication_slot(slot_name)
		FROM pg_replication_slots
		WHERE slot_type = 'logical' AND NOT active`)
	if err != nil {
		return fmt.Errorf("slotclean: drop all slots on %s: %w", inst.ComputeID, err)
	}
	return nil
}

// DropInactiveSlots drops logical replication slots that have been inactive
// for at least idleFor (PostgreSQL 17+ pg_replication_slots.inactive_since).
func (c Cleaner) DropInactiveSlots(ctx context.Context, inst core.ComputeInstance, idleFor time.Duration) error {
	conn, cancel, err := c.connect(ctx, inst)
	if err != nil {
		return err
	}
	defer cancel()
	defer func() { _ = conn.Close(ctx) }()

	secs := int64(idleFor / time.Second)
	_, err = conn.Exec(ctx, `
		SELECT pg_drop_replication_slot(slot_name)
		FROM pg_replication_slots
		WHERE slot_type = 'logical'
		  AND NOT active
		  AND inactive_since IS NOT NULL
		  AND inactive_since <= now() - make_interval(secs => $1)`, secs)
	if err != nil {
		return fmt.Errorf("slotclean: drop inactive slots on %s: %w", inst.ComputeID, err)
	}
	return nil
}
