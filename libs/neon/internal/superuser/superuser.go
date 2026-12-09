// Package superuser holds what the control plane's own SQL sessions on a
// temporary compute share (architecture §4.1): connecting as the internal
// role (core.SchemaRestoreRole) that the compute's spec created as a
// superuser with a password of this attempt, and sealing that role when
// the work is done. The schema load of schema-only branches
// (libs/neon/schemaload) and static masking of anonymized branches
// (libs/neon/anonymize) use it; the Data API (libs/neon/dataapi) uses
// Connect for its own admin role (core.DataAPIAdminRole), which is never
// sealed. Passwords never appear in errors or logs.
package superuser

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/core"
)

// DefaultConnectTimeout bounds a connection attempt when the caller sets
// none.
const DefaultConnectTimeout = 10 * time.Second

// Connect opens a session on t as t.User. The compute is reached directly
// (not through the proxy), without TLS, as application appName.
func Connect(ctx context.Context, t core.SchemaLoadTarget, timeout time.Duration, appName string) (*pgx.Conn, error) {
	host, port, err := net.SplitHostPort(t.Addr)
	if err != nil {
		return nil, fmt.Errorf("address %q: %w", t.Addr, err)
	}
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil {
		return nil, err
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("port %q: %w", port, err)
	}
	cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.Database = host, uint16(p), t.User, t.Password, t.Database
	cfg.ConnectTimeout = timeout
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = DefaultConnectTimeout
	}
	cfg.RuntimeParams["application_name"] = appName
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		// pgx's error does not include the password.
		return nil, fmt.Errorf("connect to %s/%s: %w", t.Addr, t.Database, err)
	}
	return conn, nil
}

// Seal makes t.User a NOLOGIN role without SUPERUSER or password, as the
// last statement of its own session: once it runs, the role can neither
// log in again nor do anything a superuser could.
func Seal(ctx context.Context, t core.SchemaLoadTarget, timeout time.Duration, appName string) error {
	conn, err := Connect(ctx, t, timeout, appName)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "ALTER ROLE "+QuoteIdent(t.User)+" NOLOGIN NOSUPERUSER PASSWORD NULL"); err != nil {
		return fmt.Errorf("seal role %s: %w", t.User, err)
	}
	return nil
}

// QuoteIdent quotes a PostgreSQL identifier.
func QuoteIdent(s string) string { return pgx.Identifier{s}.Sanitize() }
