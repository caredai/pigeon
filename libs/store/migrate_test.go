package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/caredai/pigeon/libs/store"
)

func TestMigrationVersions(t *testing.T) {
	vs, err := store.MigrationVersions()
	if err != nil || len(vs) < 3 || vs[0] != "20261208023050" {
		t.Fatalf("versions %v %v", vs, err)
	}
}

func TestCheckMigrations(t *testing.T) {
	st := newStore(t) // schema-scoped through search_path, like a URL with a schema
	pool := st.Pool()
	ctx := context.Background()
	vs, err := store.MigrationVersions()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CheckMigrations(ctx, pool); !errors.Is(err, store.ErrSchemaOutdated) {
		t.Fatalf("no revisions table: %v", err)
	}
	// The table atlas v1.0.1 creates.
	_, err = pool.Exec(ctx, `CREATE TABLE atlas_schema_revisions (
		version varchar PRIMARY KEY, description varchar NOT NULL, type bigint NOT NULL DEFAULT 2,
		applied bigint NOT NULL DEFAULT 0, total bigint NOT NULL DEFAULT 0, executed_at timestamptz NOT NULL DEFAULT now(),
		execution_time bigint NOT NULL DEFAULT 0, error text, error_stmt text, hash varchar NOT NULL DEFAULT '',
		partial_hashes jsonb, operator_version varchar NOT NULL DEFAULT '')`)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(version string, typ, applied, total int, errText string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO atlas_schema_revisions (version, description, type, applied, total, error)
			VALUES ($1, 'x', $2, $3, $4, $5)`, version, typ, applied, total, errText)
		if err != nil {
			t.Fatal(err)
		}
	}
	last := vs[len(vs)-1]
	for _, v := range vs[:len(vs)-1] {
		insert(v, 2, 1, 1, "")
	}
	// A partly applied migration does not count.
	insert(last, 2, 0, 1, "boom")
	if err := store.CheckMigrations(ctx, pool); !errors.Is(err, store.ErrSchemaOutdated) || !strings.Contains(err.Error(), last) {
		t.Fatalf("partial: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE atlas_schema_revisions SET applied = 1, error = '' WHERE version = $1`, last); err != nil {
		t.Fatal(err)
	}
	// A revision newer than this binary is fine.
	insert("29991231000000", 2, 1, 1, "")
	if err := store.CheckMigrations(ctx, pool); err != nil {
		t.Fatalf("applied: %v", err)
	}
	// A baseline covers the versions up to it.
	if _, err := pool.Exec(ctx, `DELETE FROM atlas_schema_revisions`); err != nil {
		t.Fatal(err)
	}
	insert(last, 1, 0, 0, "")
	if err := store.CheckMigrations(ctx, pool); err != nil {
		t.Fatalf("baseline: %v", err)
	}
}
