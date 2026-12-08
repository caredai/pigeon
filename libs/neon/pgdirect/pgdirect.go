// Package pgdirect opens connections straight to a compute's Postgres,
// past the proxy, as one of Pigeon's internal roles: the schema restore
// role of a schema-only branch (libs/neon/schemaload) and the Data API's
// admin role (libs/neon/dataapi). The proxy knows neither role, so these
// connections only work from Pigeon's network.
package pgdirect

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Target is a database on a compute and the credentials to log in.
type Target struct {
	// Addr is the compute's PostgreSQL host:port.
	Addr     string
	Database string
	User     string
	Password string
}

// DefaultConnectTimeout bounds a connection attempt when the caller sets
// none.
const DefaultConnectTimeout = 10 * time.Second

// Connect logs in to t without TLS (the compute network is internal) and
// tags the session with application. Errors never include the password.
func Connect(ctx context.Context, t Target, application string, timeout time.Duration) (*pgx.Conn, error) {
	host, port, err := net.SplitHostPort(t.Addr)
	if err != nil {
		return nil, fmt.Errorf("pgdirect: address %q: %w", t.Addr, err)
	}
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil {
		return nil, err
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("pgdirect: port %q: %w", port, err)
	}
	cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.Database = host, uint16(p), t.User, t.Password, t.Database
	cfg.ConnectTimeout = timeout
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = DefaultConnectTimeout
	}
	cfg.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("pgdirect: connect to %s/%s: %w", t.Addr, t.Database, err)
	}
	return conn, nil
}

// QuoteIdent quotes s as an SQL identifier.
func QuoteIdent(s string) string { return pgx.Identifier{s}.Sanitize() }
