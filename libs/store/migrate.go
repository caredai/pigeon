package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrSchemaOutdated is returned by CheckMigrations when the database lacks
// migrations this binary needs.
var ErrSchemaOutdated = errors.New("store: schema is not migrated")

// MigrationVersions returns the versions of the embedded migrations in
// order (the file-name prefix before "_").
func MigrationVersions() ([]string, error) {
	entries, err := fs.ReadDir(Migrations, "migrations")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		v, _, ok := strings.Cut(e.Name(), "_")
		if ok && strings.HasSuffix(e.Name(), ".sql") {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Atlas revision types (ariga.io/atlas/sql/migrate RevisionType bit flags).
const (
	atlasRevisionBaseline = 1
	atlasRevisionExecute  = 2
)

// CheckMigrations verifies that `atlas migrate apply` has fully applied
// every embedded migration. Atlas records them in atlas_schema_revisions:
// in the schema of that name when its URL names no schema, otherwise in
// the connection's schema (checked with atlas v1.0.1 on 2026-12-07). A
// revision counts when it applied all its statements without error, or
// when a baseline revision covers it. Revisions newer than this binary are
// allowed, so an older binary keeps running during a rolling upgrade.
func CheckMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	want, err := MigrationVersions()
	if err != nil {
		return err
	}
	var table *string
	err = pool.QueryRow(ctx, `SELECT coalesce(
		to_regclass('atlas_schema_revisions.atlas_schema_revisions'),
		to_regclass('atlas_schema_revisions'))::text`).Scan(&table)
	if err != nil {
		return fmt.Errorf("store: find atlas_schema_revisions: %w", err)
	}
	if table == nil {
		return fmt.Errorf("%w: no atlas_schema_revisions table; run `atlas migrate apply`", ErrSchemaOutdated)
	}
	rows, err := pool.Query(ctx, `SELECT version, type, applied, total, coalesce(error, '') FROM `+*table)
	if err != nil {
		return fmt.Errorf("store: read %s: %w", *table, err)
	}
	defer rows.Close()
	done := map[string]bool{}
	baseline := ""
	for rows.Next() {
		var (
			version, errText    string
			typ, applied, total int64
		)
		if err := rows.Scan(&version, &typ, &applied, &total, &errText); err != nil {
			return fmt.Errorf("store: read %s: %w", *table, err)
		}
		if typ&atlasRevisionBaseline != 0 && version > baseline {
			baseline = version
		}
		if typ&atlasRevisionExecute != 0 && applied == total && errText == "" {
			done[version] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: read %s: %w", *table, err)
	}
	var missing []string
	for _, v := range want {
		if !done[v] && v > baseline {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: migrations %s are not applied; run `atlas migrate apply`", ErrSchemaOutdated, strings.Join(missing, ", "))
	}
	return nil
}
