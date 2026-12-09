// Package dataapi prepares a branch's database for the managed Data API
// and runs its security advisors (architecture §4.7). It connects
// directly to the compute as core.DataAPIAdminRole, a superuser that
// compute_ctl creates from the spec, like the schema restore role of a
// schema-only branch.
package dataapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/neon/internal/superuser"
)

// Admin implements core.DataAPIAdmin over pgx.
type Admin struct {
	// ConnectTimeout bounds each connection attempt; default 10 s.
	ConnectTimeout time.Duration
	// Authenticator is the role PostgREST logs in as; default
	// core.DataAPIAuthenticatorRole.
	Authenticator string
	// skipExtension leaves out CREATE EXTENSION pg_session_jwt, for tests
	// on a stock PostgreSQL without it.
	skipExtension bool
}

var _ core.DataAPIAdmin = Admin{}

// reloadSchema holds the function of the schema reload event triggers;
// it is never exposed.
const reloadSchema = "pigeon_data_api"

// Event triggers that make PostgREST reload its schema cache
// (PostgREST's documented "automatic schema cache reloading" recipe).
const (
	reloadTrigger = "pigeon_data_api_reload"
	dropTrigger   = "pigeon_data_api_reload_drop"
)

func (a Admin) connect(ctx context.Context, t core.DataAPIDatabase) (*pgx.Conn, error) {
	conn, err := superuser.Connect(ctx, core.SchemaLoadTarget{Addr: t.Addr, Database: t.Database, User: t.User, Password: t.Password},
		a.ConnectTimeout, "pigeon_data_api")
	if err != nil {
		return nil, fmt.Errorf("dataapi: %w", err)
	}
	return conn, nil
}

func (a Admin) authenticator() string {
	if a.Authenticator == "" {
		return core.DataAPIAuthenticatorRole
	}
	return a.Authenticator
}

var q = superuser.QuoteIdent

// ErrUnsafeRole is wrapped when a role the authenticator would switch to
// exists with privileges that bypass row-level security or can log in.
var ErrUnsafeRole = errors.New("unsafe data api role")

// SetupDataAPI implements core.DataAPIAdmin, in one transaction:
//
//   - CREATE EXTENSION pg_session_jwt (its auth schema: auth.user_id(),
//     which reads PostgREST's request.jwt.claims when pg_session_jwt.jwk
//     is unset, as it is here);
//   - each role of s.Roles NOLOGIN if missing, refused if it exists as a
//     login role, superuser, BYPASSRLS or neon_superuser member;
//   - GRANT role TO authenticator WITH INHERIT FALSE (SET ROLE only) and
//     USAGE on the auth schema;
//   - the reload event triggers when s.AutoReload, else none.
func (a Admin) SetupDataAPI(ctx context.Context, t core.DataAPIDatabase, s core.DataAPISetup) error {
	conn, err := a.connect(ctx, t)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("dataapi: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	exec := func(sql string, args ...any) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}
	auth := a.authenticator()
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = $1)", auth).Scan(&exists); err != nil {
		return fmt.Errorf("dataapi: find %s: %w", auth, err)
	}
	if !exists {
		return fmt.Errorf("dataapi: role %s does not exist yet; the compute has not applied the Data API's configuration", auth)
	}
	if !a.skipExtension {
		if err := exec("CREATE EXTENSION IF NOT EXISTS pg_session_jwt"); err != nil {
			return fmt.Errorf("dataapi: create extension pg_session_jwt: %w", err)
		}
	}
	for _, r := range s.Roles {
		if err := a.setupRole(ctx, tx, auth, r); err != nil {
			return err
		}
	}
	if err := exec("DROP EVENT TRIGGER IF EXISTS " + reloadTrigger + "; DROP EVENT TRIGGER IF EXISTS " + dropTrigger); err != nil {
		return fmt.Errorf("dataapi: drop reload triggers: %w", err)
	}
	if s.AutoReload {
		for _, sql := range []string{
			"CREATE SCHEMA IF NOT EXISTS " + reloadSchema,
			"REVOKE ALL ON SCHEMA " + reloadSchema + " FROM PUBLIC",
			`CREATE OR REPLACE FUNCTION ` + reloadSchema + `.reload_schema() RETURNS event_trigger
			 LANGUAGE plpgsql SET search_path = pg_catalog AS $$
			 BEGIN NOTIFY pgrst, 'reload schema'; END $$`,
			"CREATE EVENT TRIGGER " + reloadTrigger + " ON ddl_command_end EXECUTE FUNCTION " + reloadSchema + ".reload_schema()",
			"CREATE EVENT TRIGGER " + dropTrigger + " ON sql_drop EXECUTE FUNCTION " + reloadSchema + ".reload_schema()",
		} {
			if err := exec(sql); err != nil {
				return fmt.Errorf("dataapi: install reload triggers: %w", err)
			}
		}
	} else if err := exec("DROP SCHEMA IF EXISTS " + reloadSchema + " CASCADE"); err != nil {
		return fmt.Errorf("dataapi: drop reload function: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("dataapi: commit: %w", err)
	}
	return nil
}

func (a Admin) setupRole(ctx context.Context, tx pgx.Tx, auth, role string) error {
	var found, unsafe, member bool
	err := tx.QueryRow(ctx, `
		SELECT true,
		       r.rolcanlogin OR r.rolsuper OR r.rolbypassrls OR r.rolcreaterole OR r.rolreplication OR EXISTS (
		         SELECT FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles s ON s.oid = m.roleid
		         WHERE m.member = r.oid AND s.rolname = 'neon_superuser'),
		       EXISTS (
		         SELECT FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles u ON u.oid = m.member
		         WHERE m.roleid = r.oid AND u.rolname = $2)
		FROM pg_catalog.pg_roles r WHERE r.rolname = $1`, role, auth).Scan(&found, &unsafe, &member)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := tx.Exec(ctx, "CREATE ROLE "+q(role)+" NOLOGIN"); err != nil {
			return fmt.Errorf("dataapi: create role %s: %w", role, err)
		}
	case err != nil:
		return fmt.Errorf("dataapi: find role %s: %w", role, err)
	case unsafe:
		return fmt.Errorf("dataapi: %w: role %s can log in, bypasses row-level security or is a neon_superuser member; "+
			"the Data API switches only to NOLOGIN roles without such privileges", ErrUnsafeRole, role)
	}
	if !member {
		if _, err := tx.Exec(ctx, "GRANT "+q(role)+" TO "+q(auth)+" WITH INHERIT FALSE, SET TRUE"); err != nil {
			return fmt.Errorf("dataapi: grant %s to %s: %w", role, auth, err)
		}
	}
	if !a.skipExtension {
		if _, err := tx.Exec(ctx, "GRANT USAGE ON SCHEMA auth TO "+q(role)); err != nil {
			return fmt.Errorf("dataapi: grant usage on schema auth to %s: %w", role, err)
		}
	}
	return nil
}
