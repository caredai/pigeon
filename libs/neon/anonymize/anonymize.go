// Package anonymize implements core.Anonymizer: the SQL of an anonymized
// branch's static masking with the PostgreSQL Anonymizer (anon), run by
// the control plane on the branch's temporary compute as the internal
// superuser role (architecture §4.1).
//
// Masking rules are anon security labels on columns ("MASKED WITH
// FUNCTION <expression>" or "MASKED WITH VALUE <expression>"), so rules
// set through the API and with SECURITY LABEL in SQL are the same thing;
// anon validates each label when it is set (with its default
// anon.restrict_to_trusted_schemas, only functions of TRUSTED schemas and
// the pg_catalog functions anon trusts).
//
// A database is masked in one transaction:
//
//  1. With replace, the anon column labels become exactly the given
//     rules. The rules in effect are then read back from
//     anon.pg_masking_rules.
//  2. Columns of a foreign key cannot be masked (as on Neon): masking the
//     referenced key is what keeps the references intact. Every foreign
//     key that references a masked column, and transitively every one
//     that references a column such a key updates, is replaced for the
//     run by a NOT VALID copy with ON UPDATE CASCADE ("temporary FK
//     cascade handling"), so the new key values propagate to the
//     referencing rows.
//  3. Each table with masked columns gets one UPDATE that sets every
//     masked column to CAST((rule) AS its type), run as the table's owner
//     (SET ROLE), so a masking expression has no more privileges than the
//     user who owns the data; tables owned by a superuser are refused.
//     FORCE ROW LEVEL SECURITY is lifted for the statement so policies
//     cannot hide rows from masking. Triggers fire as usual, so columns
//     they derive stay consistent with the masked ones. Constraints are
//     enforced: masked values that collide in a unique constraint fail
//     the run with a hint at a function that keeps them distinct.
//  4. Each replaced foreign key is restored from its original definition
//     (pg_get_constraintdef, with its comment). Re-adding a validated key
//     validates it again, which checks that the cascade kept every
//     reference intact.
//
// A failure rolls the whole database back. Masking expressions must name
// their schemas: the transaction runs with an empty search_path
// (pg_catalog is still searched).
package anonymize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/neon/internal/superuser"
	"github.com/caredai/pigeon/libs/pgident"
)

// appName is the application_name of the sessions.
const appName = "pigeon_anonymize"

// Engine implements core.Anonymizer over pgx.
type Engine struct {
	// ConnectTimeout bounds each connection attempt; default 10 s.
	ConnectTimeout time.Duration
}

var _ core.Anonymizer = Engine{}

func (e Engine) connect(ctx context.Context, t core.SchemaLoadTarget) (*pgx.Conn, error) {
	conn, err := superuser.Connect(ctx, t, e.ConnectTimeout, appName)
	if err != nil {
		return nil, classify(fmt.Errorf("anonymize: %w", err))
	}
	return conn, nil
}

// classify wraps err with core.ErrTransient when retrying the step on a
// fresh compute may succeed: the connection failed or broke, the server is
// shutting down or not accepting connections yet, too many connections,
// or a serialization failure or deadlock.
func classify(err error) error {
	if err == nil || errors.Is(err, core.ErrTransient) || errors.Is(err, context.Canceled) {
		return err
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case strings.HasPrefix(pgErr.Code, "08"), // connection_exception
			pgErr.Code == "40001", pgErr.Code == "40P01", // serialization_failure, deadlock_detected
			pgErr.Code == "57P01", pgErr.Code == "57P02", pgErr.Code == "57P03", // admin/crash shutdown, cannot_connect_now
			pgErr.Code == "53300": // too_many_connections
			return fmt.Errorf("%w: %w", core.ErrTransient, err)
		}
		return err
	}
	var connectErr *pgconn.ConnectError
	var netErr net.Error
	if errors.As(err, &connectErr) || errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		pgconn.SafeToRetry(err) {
		return fmt.Errorf("%w: %w", core.ErrTransient, err)
	}
	return err
}

// SealRole implements core.Anonymizer.
func (e Engine) SealRole(ctx context.Context, t core.SchemaLoadTarget) error {
	if err := superuser.Seal(ctx, t, e.ConnectTimeout, appName); err != nil {
		return fmt.Errorf("anonymize: %w", err)
	}
	return nil
}

// FlushLsn implements core.Anonymizer.
func (e Engine) FlushLsn(ctx context.Context, t core.SchemaLoadTarget) (pgident.Lsn, error) {
	conn, err := e.connect(ctx, t)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var s string
	if err := conn.QueryRow(ctx, "SELECT pg_current_wal_flush_lsn()::text").Scan(&s); err != nil {
		return 0, classify(fmt.Errorf("anonymize: WAL flush LSN: %w", err))
	}
	lsn, err := pgident.ParseLsn(s)
	if err != nil {
		return 0, fmt.Errorf("anonymize: WAL flush LSN %q: %w", s, err)
	}
	return lsn, nil
}

// Initialize implements core.Anonymizer. The extension is created as
// t.DatabaseOwner if it can (anon is a trusted extension), so the owner
// owns it as if they had created it; otherwise as t.User. Neon keeps anon
// in neon.unstable_extensions, so the session opts in with
// neon.allow_unstable_extensions. Whatever t.User still owns afterwards
// goes to t.DatabaseOwner, so the role can be dropped later.
func (e Engine) Initialize(ctx context.Context, t core.SchemaLoadTarget) error {
	if t.DatabaseOwner == "" {
		return errors.New("anonymize: no database owner")
	}
	conn, err := e.connect(ctx, t)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	pc := conn.PgConn()
	exec := func(sql string) error { return pc.Exec(ctx, sql).Close() }
	owner := superuser.QuoteIdent(t.DatabaseOwner)
	run := func() error {
		if err := exec("SET neon.allow_unstable_extensions = 'true'"); err != nil {
			return fmt.Errorf("allow unstable extensions: %w", err)
		}
		if err := exec("BEGIN; SAVEPOINT ext"); err != nil {
			return err
		}
		if err := exec("SET LOCAL ROLE " + owner + "; CREATE EXTENSION IF NOT EXISTS anon; RESET ROLE"); err != nil {
			if err := exec("ROLLBACK TO SAVEPOINT ext"); err != nil {
				return err
			}
			if err := exec("CREATE EXTENSION IF NOT EXISTS anon"); err != nil {
				return fmt.Errorf("create extension anon: %w", err)
			}
		}
		// Skip anon.init() if fake data is already initialized in this database.
		var initialized bool
		if err := exec("SAVEPOINT init_check"); err == nil {
			if err := conn.QueryRow(ctx, "SELECT anon.is_initialized()").Scan(&initialized); err != nil {
				_ = exec("ROLLBACK TO SAVEPOINT init_check")
				initialized = false
			}
		}
		if !initialized {
			var ok bool
			if err := conn.QueryRow(ctx, "SELECT anon.init()").Scan(&ok); err != nil {
				return fmt.Errorf("anon.init(): %w", err)
			}
			if !ok {
				return errors.New("anon.init() loaded no fake data")
			}
		}
		if err := exec("REASSIGN OWNED BY CURRENT_USER TO " + owner); err != nil {
			return fmt.Errorf("reassign to the database owner: %w", err)
		}
		return exec("COMMIT")
	}
	if err := run(); err != nil {
		_ = exec("ROLLBACK")
		return classify(fmt.Errorf("anonymize: initialize database %s: %w", t.Database, err))
	}
	return nil
}

// column is a masked column, read from anon.pg_masking_rules.
type column struct {
	rel     uint32
	attnum  int16
	schema  string
	table   string
	name    string
	typ     string
	fn      string
	value   string
	relkind string
	owner   string
	super   bool
	force   bool
}

func (c *column) qualifiedTable() string {
	return superuser.QuoteIdent(c.schema) + "." + superuser.QuoteIdent(c.table)
}

// foreignKey is a top-level foreign key constraint of the database.
type foreignKey struct {
	oid         uint32
	name        string
	rel, refRel uint32
	keys, refs  []int16
	updateType  string // confupdtype
	matchFull   bool
	child       string // qualified, quoted
	childKind   string // relkind
	childCols   []string
	parent      string
	parentCols  []string
	def         string // pg_get_constraintdef, schema-qualified
	comment     *string
}

type attr struct {
	rel uint32
	num int16
}

// Anonymize implements core.Anonymizer.
func (e Engine) Anonymize(ctx context.Context, t core.SchemaLoadTarget, rules []core.MaskingRule, replace bool) ([]core.MaskingRule, core.AnonymizeStats, error) {
	conn, err := e.connect(ctx, t)
	if err != nil {
		return nil, core.AnonymizeStats{}, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	pc := conn.PgConn()
	exec := func(sql string) error { return pc.Exec(ctx, sql).Close() }

	var (
		out   []core.MaskingRule
		stats core.AnonymizeStats
	)
	run := func() error {
		// SECURITY LABEL FOR anon needs the library loaded; computes of
		// anonymized branches preload it, LOAD covers any other.
		if err := exec("LOAD 'anon'"); err != nil {
			return fmt.Errorf("load anon: %w", err)
		}
		if err := exec("BEGIN; SET LOCAL search_path TO ''; SET LOCAL standard_conforming_strings TO on"); err != nil {
			return err
		}
		if replace {
			if err := applyRules(ctx, conn, exec, t.Database, rules); err != nil {
				return err
			}
		}
		cols, err := maskedColumns(ctx, conn)
		if err != nil {
			return err
		}
		for i := range cols {
			c := &cols[i]
			out = append(out, core.MaskingRule{
				DatabaseName: t.Database, SchemaName: c.schema, TableName: c.table, ColumnName: c.name,
				Function: c.fn, Value: c.value,
			})
		}
		fks, err := foreignKeys(ctx, conn)
		if err != nil {
			return err
		}
		cascade, err := plan(cols, fks)
		if err != nil {
			return err
		}
		for _, fk := range cascade {
			if err := exec(fk.temporary()); err != nil {
				return fmt.Errorf("foreign key %s on %s: switch to ON UPDATE CASCADE: %w", fk.name, fk.child, err)
			}
		}
		stats.ForeignKeys = len(cascade)
		n, err := mask(ctx, conn, exec, cols)
		if err != nil {
			return err
		}
		stats.Rows = n
		stats.Columns = len(cols)
		for i := range cols {
			if i == 0 || cols[i].rel != cols[i-1].rel {
				stats.Tables++
			}
		}
		for _, fk := range cascade {
			if err := exec(fk.restore()); err != nil {
				return fmt.Errorf("foreign key %s on %s: restore: %w", fk.name, fk.child, err)
			}
		}
		return exec("COMMIT")
	}
	if err := run(); err != nil {
		_ = exec("ROLLBACK")
		return nil, core.AnonymizeStats{}, classify(fmt.Errorf("anonymize: database %s: %w", t.Database, err))
	}
	return out, stats, nil
}

// applyRules makes the database's anon column labels exactly the rules of
// database db.
func applyRules(ctx context.Context, conn *pgx.Conn, exec func(string) error, db string, rules []core.MaskingRule) error {
	want := map[string]bool{}
	var mine []core.MaskingRule
	for _, r := range rules {
		if r.DatabaseName != db {
			continue
		}
		mine = append(mine, r)
		want[r.SchemaName+"\x00"+r.TableName+"\x00"+r.ColumnName] = true
	}
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname, a.attname
		FROM pg_catalog.pg_seclabel sl
		JOIN pg_catalog.pg_class c ON c.oid = sl.objoid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum = sl.objsubid
		WHERE sl.provider = 'anon' AND sl.classoid = 'pg_catalog.pg_class'::pg_catalog.regclass AND sl.objsubid > 0
		ORDER BY 1, 2, 3`)
	if err != nil {
		return fmt.Errorf("list masking labels: %w", err)
	}
	var stale [][3]string
	var s, tb, c string
	_, err = pgx.ForEachRow(rows, []any{&s, &tb, &c}, func() error {
		if !want[s+"\x00"+tb+"\x00"+c] {
			stale = append(stale, [3]string{s, tb, c})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("list masking labels: %w", err)
	}
	for _, x := range stale {
		if err := exec("SECURITY LABEL FOR anon ON COLUMN " + qualifiedColumn(x[0], x[1], x[2]) + " IS NULL"); err != nil {
			return fmt.Errorf("remove masking rule for %s.%s.%s: %w", x[0], x[1], x[2], err)
		}
	}
	for _, r := range mine {
		if err := exec("SECURITY LABEL FOR anon ON COLUMN " + qualifiedColumn(r.SchemaName, r.TableName, r.ColumnName) + " IS " + quoteLiteral(r.Label())); err != nil {
			return fmt.Errorf("masking rule for %s.%s.%s: %w", r.SchemaName, r.TableName, r.ColumnName, err)
		}
	}
	return nil
}

// maskedColumns reads the rules set with security labels (not anon's
// privacy_by_default ones), with what masking needs to know about their
// tables, ordered by table and column.
func maskedColumns(ctx context.Context, conn *pgx.Conn) ([]column, error) {
	var present bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_catalog.pg_extension WHERE extname = 'anon')`).Scan(&present); err != nil {
		return nil, err
	}
	if !present {
		return nil, errors.New("the anon extension is not installed; the branch was not initialized")
	}
	rows, err := conn.Query(ctx, `
		SELECT r.attrelid::pg_catalog.oid, r.attnum, n.nspname, c.relname, r.attname,
		       r.format_type, COALESCE(r.masking_function, ''), COALESCE(r.masking_value, ''),
		       c.relkind::text, o.rolname, o.rolsuper, c.relforcerowsecurity
		FROM anon.pg_masking_rules r
		JOIN pg_catalog.pg_class c ON c.oid = r.attrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_roles o ON o.oid = c.relowner
		WHERE r.col_description IS NOT NULL
		ORDER BY n.nspname, c.relname, r.attnum`)
	if err != nil {
		return nil, fmt.Errorf("read masking rules: %w", err)
	}
	var (
		out []column
		c   column
	)
	_, err = pgx.ForEachRow(rows, []any{&c.rel, &c.attnum, &c.schema, &c.table, &c.name, &c.typ, &c.fn, &c.value, &c.relkind, &c.owner, &c.super, &c.force}, func() error {
		out = append(out, c)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read masking rules: %w", err)
	}
	for i := range out {
		c := &out[i]
		switch {
		case c.fn == "" && c.value == "":
			return nil, fmt.Errorf("masking rule for %s.%s.%s has neither a function nor a value", c.schema, c.table, c.name)
		case c.relkind != "r" && c.relkind != "p":
			return nil, fmt.Errorf("masking rule for %s.%s.%s: only tables can be masked", c.schema, c.table, c.name)
		case c.super:
			return nil, fmt.Errorf("masking rule for %s.%s.%s: the table is owned by superuser %s", c.schema, c.table, c.name, c.owner)
		}
	}
	return out, nil
}

// foreignKeys reads every top-level foreign key of the database. The
// definitions are schema-qualified because the transaction's search_path
// is empty.
func foreignKeys(ctx context.Context, conn *pgx.Conn) ([]foreignKey, error) {
	rows, err := conn.Query(ctx, `
		SELECT con.oid, con.conname, con.conrelid::pg_catalog.oid, con.confrelid::pg_catalog.oid, con.conkey, con.confkey,
		       con.confupdtype::text, con.confmatchtype = 'f',
		       pg_catalog.quote_ident(cn.nspname) || '.' || pg_catalog.quote_ident(c.relname), c.relkind::text,
		       ARRAY(SELECT pg_catalog.quote_ident(a.attname) FROM pg_catalog.unnest(con.conkey) WITH ORDINALITY k(n, i)
		             JOIN pg_catalog.pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.n ORDER BY k.i),
		       pg_catalog.quote_ident(pn.nspname) || '.' || pg_catalog.quote_ident(p.relname),
		       ARRAY(SELECT pg_catalog.quote_ident(a.attname) FROM pg_catalog.unnest(con.confkey) WITH ORDINALITY k(n, i)
		             JOIN pg_catalog.pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = k.n ORDER BY k.i),
		       pg_catalog.pg_get_constraintdef(con.oid),
		       pg_catalog.obj_description(con.oid, 'pg_constraint')
		FROM pg_catalog.pg_constraint con
		JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
		JOIN pg_catalog.pg_namespace cn ON cn.oid = c.relnamespace
		JOIN pg_catalog.pg_class p ON p.oid = con.confrelid
		JOIN pg_catalog.pg_namespace pn ON pn.oid = p.relnamespace
		WHERE con.contype = 'f' AND con.conparentid = 0
		ORDER BY con.oid`)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	var (
		out []foreignKey
		f   foreignKey
	)
	_, err = pgx.ForEachRow(rows, []any{
		&f.oid, &f.name, &f.rel, &f.refRel, &f.keys, &f.refs, &f.updateType, &f.matchFull,
		&f.child, &f.childKind, &f.childCols, &f.parent, &f.parentCols, &f.def, &f.comment,
	}, func() error {
		out = append(out, f)
		f = foreignKey{}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return out, nil
}

// plan refuses masked foreign key columns and returns the foreign keys to
// switch to ON UPDATE CASCADE for the run: those referencing a column the
// masking or a cascade updates, except the ones that cascade already
// (they still propagate).
func plan(cols []column, fks []foreignKey) ([]foreignKey, error) {
	masked := map[attr]bool{}
	for _, c := range cols {
		masked[attr{c.rel, c.attnum}] = true
	}
	for _, f := range fks {
		for _, k := range f.keys {
			if masked[attr{f.rel, k}] {
				i := slices.Index(f.keys, k)
				return nil, fmt.Errorf("column %s of %s is part of foreign key %s and cannot be masked; mask the column it references (%s of %s) instead",
					f.childCols[i], f.child, superuser.QuoteIdent(f.name), f.parentCols[i], f.parent)
			}
		}
	}
	changed := maps.Clone(masked)
	picked := make([]bool, len(fks))
	for grew := true; grew; {
		grew = false
		for i, f := range fks {
			if picked[i] {
				continue
			}
			hit := false
			for _, r := range f.refs {
				if changed[attr{f.refRel, r}] {
					hit = true
				}
			}
			if !hit {
				continue
			}
			picked[i], grew = true, true
			for _, k := range f.keys {
				changed[attr{f.rel, k}] = true
			}
		}
	}
	var out []foreignKey
	for i, f := range fks {
		if picked[i] && f.updateType != "c" {
			out = append(out, f)
		}
	}
	return out, nil
}

// temporary returns the statements that replace fk by an ON UPDATE
// CASCADE copy of itself. NOT VALID skips a scan the run does not need;
// PostgreSQL before 18 cannot add a NOT VALID foreign key to a
// partitioned table, so those are validated.
func (f *foreignKey) temporary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "ALTER TABLE %s DROP CONSTRAINT %s; ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
		f.child, superuser.QuoteIdent(f.name), f.child, superuser.QuoteIdent(f.name),
		strings.Join(f.childCols, ", "), f.parent, strings.Join(f.parentCols, ", "))
	if f.matchFull {
		b.WriteString(" MATCH FULL")
	}
	b.WriteString(" ON UPDATE CASCADE")
	if f.childKind != "p" {
		b.WriteString(" NOT VALID")
	}
	return b.String()
}

// restore returns the statements that put fk's original definition and
// comment back.
func (f *foreignKey) restore() string {
	s := fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s; ALTER TABLE %s ADD CONSTRAINT %s %s",
		f.child, superuser.QuoteIdent(f.name), f.child, superuser.QuoteIdent(f.name), f.def)
	if f.comment != nil {
		s += fmt.Sprintf("; COMMENT ON CONSTRAINT %s ON %s IS %s", superuser.QuoteIdent(f.name), f.child, quoteLiteral(*f.comment))
	}
	return s
}

// mask updates every table of cols (ordered by table) as its owner and
// returns the rows updated.
func mask(ctx context.Context, conn *pgx.Conn, exec func(string) error, cols []column) (int64, error) {
	var total int64
	for start := 0; start < len(cols); {
		end := start + 1
		for end < len(cols) && cols[end].rel == cols[start].rel {
			end++
		}
		tbl := cols[start:end:end]
		c0 := &tbl[0]
		sets := make([]string, len(tbl))
		for i := range tbl {
			expr := tbl[i].fn
			if expr == "" {
				expr = tbl[i].value
			}
			sets[i] = fmt.Sprintf("%s = CAST((%s) AS %s)", superuser.QuoteIdent(tbl[i].name), expr, tbl[i].typ)
		}
		if c0.force {
			if err := exec("ALTER TABLE " + c0.qualifiedTable() + " NO FORCE ROW LEVEL SECURITY"); err != nil {
				return 0, fmt.Errorf("table %s.%s: %w", c0.schema, c0.table, err)
			}
		}
		if err := exec("SET LOCAL ROLE " + superuser.QuoteIdent(c0.owner)); err != nil {
			return 0, fmt.Errorf("table %s.%s: become its owner %s: %w", c0.schema, c0.table, c0.owner, err)
		}
		tag, err := conn.Exec(ctx, "UPDATE "+c0.qualifiedTable()+" SET "+strings.Join(sets, ", "))
		if err != nil {
			return 0, fmt.Errorf("mask table %s.%s: %w%s", c0.schema, c0.table, err, maskHint(err))
		}
		total += tag.RowsAffected()
		if err := exec("RESET ROLE"); err != nil {
			return 0, err
		}
		if c0.force {
			if err := exec("ALTER TABLE " + c0.qualifiedTable() + " FORCE ROW LEVEL SECURITY"); err != nil {
				return 0, fmt.Errorf("table %s.%s: %w", c0.schema, c0.table, err)
			}
		}
		start = end
	}
	return total, nil
}

// maskHint explains a masking UPDATE's failure that the masking rules
// cause rather than the database.
func maskHint(err error) string {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return ""
	}
	switch pgErr.Code {
	case "23505": // unique_violation
		return fmt.Sprintf(" (the masked values of unique constraint %s are not distinct: mask its columns with a function that keeps them unique, such as "+
			"pg_catalog.concat(anon.dummy_uuidv4(), '@example.com') for e-mail addresses)", pgErr.ConstraintName)
	case "23502", "23514": // not_null_violation, check_violation
		return " (a masking rule produced a value the column's constraints reject)"
	}
	return ""
}

func qualifiedColumn(schema, table, col string) string {
	return superuser.QuoteIdent(schema) + "." + superuser.QuoteIdent(table) + "." + superuser.QuoteIdent(col)
}

// quoteLiteral quotes a string constant; the transaction sets
// standard_conforming_strings, so only quotes need doubling.
func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
