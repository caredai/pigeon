package schemaload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/caredai/pigeon/libs/core"
)

// Loader implements core.SchemaLoader over pgx.
type Loader struct {
	// ConnectTimeout bounds each connection attempt; default 10 s.
	ConnectTimeout time.Duration
}

var _ core.SchemaLoader = Loader{}

// skippedTypes are TOC entry types a schema-only branch does not get:
// subscriptions (a branch must not compete with its source for the same
// publisher; compute_ctl drops inherited ones for the same reason) and
// optimizer statistics.
var skippedTypes = map[string]bool{
	"SUBSCRIPTION":       true,
	"SUBSCRIPTION TABLE": true,
	"STATISTICS DATA":    true,
}

// tolerated are entry types whose failure on a role the branch lacks
// (SQLSTATE 42704, undefined_object) is accepted: grants to or by roles
// created with SQL only, which Pigeon does not copy.
var tolerated = map[string]bool{"ACL": true, "DEFAULT ACL": true}

const undefinedObject = "42704"

// ownerTo matches the end of an "ALTER … OWNER TO role;" statement.
var ownerTo = regexp.MustCompile(`(?s)^ALTER .* OWNER TO ("(?:[^"]|"")*"|[a-z_][a-z0-9_$]*);$`)

// LoadSchema implements core.SchemaLoader. The database is loaded in one
// transaction, so a failure leaves it unchanged. The dump is checked for
// pg_dump's completion comment before anything runs.
//
// Entries run as t.User, a superuser, with these exceptions: entries whose
// owner is a superuser on the target (compute_ctl's own objects, which it
// recreates) and those listed in skippedTypes are skipped; event triggers
// run as their owner (Neon's neon_ddl_handler.c refuses to let a superuser
// create one on a non-superuser's function); extensions are created as
// t.DatabaseOwner if it can (trusted extensions), else as t.User. Objects
// whose owner the target lacks go to t.DatabaseOwner, and so does
// everything t.User still owns at the end.
func (l Loader) LoadSchema(ctx context.Context, t core.SchemaLoadTarget, dump io.Reader) (core.SchemaLoadStats, error) {
	d, err := ReadDump(dump)
	if err != nil {
		return core.SchemaLoadStats{}, err
	}
	if t.DatabaseOwner == "" {
		return core.SchemaLoadStats{}, errors.New("schemaload: no database owner")
	}
	conn, err := l.connect(ctx, t)
	if err != nil {
		return core.SchemaLoadStats{}, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	roles, err := targetRoles(ctx, conn)
	if err != nil {
		return core.SchemaLoadStats{}, err
	}
	pc := conn.PgConn()
	exec := func(sql string) error { return pc.Exec(ctx, sql).Close() }
	owner := quoteIdent(t.DatabaseOwner)

	if err := exec("BEGIN"); err != nil {
		return core.SchemaLoadStats{}, fmt.Errorf("schemaload: begin: %w", err)
	}
	var stats core.SchemaLoadStats
	run := func() error {
		if err := exec(d.Preamble); err != nil {
			return fmt.Errorf("preamble: %w", err)
		}
		for _, e := range d.Entries {
			ok, err := l.entry(ctx, exec, roles, owner, e)
			if err != nil {
				if pe := (*pgconn.PgError)(nil); tolerated[e.Type] && errors.As(err, &pe) && pe.Code == undefinedObject {
					stats.Tolerated++
				} else {
					return fmt.Errorf("%s %s: %w", e.Type, e.Name, err)
				}
			} else if ok {
				stats.Applied++
			} else {
				stats.Skipped++
			}
			for _, set := range e.Settings {
				if err := exec(set); err != nil {
					return fmt.Errorf("after %s %s: %w", e.Type, e.Name, err)
				}
			}
		}
		if err := exec("RESET ROLE; REASSIGN OWNED BY CURRENT_USER TO " + owner); err != nil {
			return fmt.Errorf("reassign to the database owner: %w", err)
		}
		return exec("COMMIT")
	}
	if err := run(); err != nil {
		_ = exec("ROLLBACK")
		return stats, fmt.Errorf("schemaload: database %s: %w", t.Database, err)
	}
	return stats, nil
}

// entry runs one TOC entry inside the load's transaction and reports
// whether it ran; a failure has been rolled back to before the entry.
func (l Loader) entry(ctx context.Context, exec func(string) error, roles map[string]bool, dbOwner string, e Entry) (bool, error) {
	if skippedTypes[e.Type] || (e.Type == "COMMENT" || e.Type == "SECURITY LABEL") && strings.HasPrefix(e.Name, "SUBSCRIPTION ") {
		return false, nil
	}
	super, known := roles[e.Owner]
	if e.Owner != "" && known && super {
		return false, nil
	}
	text := e.Text
	if e.Owner != "" && !known {
		if e.Type == "EVENT TRIGGER" {
			return false, nil
		}
		text = reassign(e, dbOwner)
	}
	if err := exec("SAVEPOINT entry"); err != nil {
		return false, err
	}
	var err error
	switch {
	case e.Type == "EVENT TRIGGER" && e.Owner != "":
		err = exec("SET ROLE " + quoteIdent(e.Owner) + ";\n" + text + "\nRESET ROLE")
	case e.Type == "EXTENSION":
		// Try what a user of the branch could do first; fall back to the
		// superuser for extensions that are not trusted.
		if err = exec("SET ROLE " + dbOwner + ";\n" + text + "\nRESET ROLE"); err != nil {
			if err = exec("ROLLBACK TO SAVEPOINT entry"); err == nil {
				err = exec(text)
			}
		}
	default:
		err = exec(text)
	}
	if err != nil {
		if rerr := exec("ROLLBACK TO SAVEPOINT entry; RELEASE SAVEPOINT entry"); rerr != nil {
			return false, errors.Join(err, rerr)
		}
		return false, err
	}
	return true, exec("RELEASE SAVEPOINT entry")
}

// reassign rewrites the entry's "ALTER … OWNER TO <owner>" statements to
// name dbOwner instead. Only the role name changes, so a statement the
// lexer misjudged cannot turn into something else.
func reassign(e Entry, dbOwner string) string {
	var b strings.Builder
	last := 0
	for _, st := range e.Stmts {
		m := ownerTo.FindStringSubmatchIndex(e.Text[st.Start:st.End])
		if m == nil || unquoteIdent(e.Text[st.Start+m[2]:st.Start+m[3]]) != e.Owner {
			continue
		}
		b.WriteString(e.Text[last : st.Start+m[2]])
		b.WriteString(dbOwner)
		last = st.Start + m[3]
	}
	b.WriteString(e.Text[last:])
	return b.String()
}

// SealRole implements core.SchemaLoader.
func (l Loader) SealRole(ctx context.Context, t core.SchemaLoadTarget) error {
	conn, err := l.connect(ctx, t)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "ALTER ROLE "+quoteIdent(t.User)+" NOLOGIN NOSUPERUSER PASSWORD NULL"); err != nil {
		return fmt.Errorf("schemaload: seal role %s: %w", t.User, err)
	}
	return nil
}

func (l Loader) connect(ctx context.Context, t core.SchemaLoadTarget) (*pgx.Conn, error) {
	host, port, err := net.SplitHostPort(t.Addr)
	if err != nil {
		return nil, fmt.Errorf("schemaload: address %q: %w", t.Addr, err)
	}
	cfg, err := pgx.ParseConfig("sslmode=disable")
	if err != nil {
		return nil, err
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("schemaload: port %q: %w", port, err)
	}
	cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.Database = host, uint16(p), t.User, t.Password, t.Database
	cfg.ConnectTimeout = l.ConnectTimeout
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 10 * time.Second
	}
	cfg.RuntimeParams["application_name"] = "pigeon_schema_load"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		// pgx's error does not include the password.
		return nil, fmt.Errorf("schemaload: connect to %s/%s: %w", t.Addr, t.Database, err)
	}
	return conn, nil
}

// targetRoles returns the target's roles and whether each is a superuser.
func targetRoles(ctx context.Context, conn *pgx.Conn) (map[string]bool, error) {
	rows, err := conn.Query(ctx, "SELECT rolname, rolsuper FROM pg_catalog.pg_roles")
	if err != nil {
		return nil, fmt.Errorf("schemaload: list roles: %w", err)
	}
	out := map[string]bool{}
	var (
		name  string
		super bool
	)
	_, err = pgx.ForEachRow(rows, []any{&name, &super}, func() error {
		out[name] = super
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("schemaload: list roles: %w", err)
	}
	return out, nil
}

func quoteIdent(s string) string { return pgx.Identifier{s}.Sanitize() }

func unquoteIdent(s string) string {
	if len(s) >= 2 && s[0] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return s
}
