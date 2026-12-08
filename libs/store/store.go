// Package store is Pigeon's PostgreSQL metadata store: the Atlas schema in
// schema/, versioned migrations in migrations/, and sqlc queries compiled
// into package db.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/caredai/pigeon/libs/store/db"
)

// Migrations holds the Atlas migration directory. Production applies it
// with `atlas migrate apply`; ApplyMigrations exists for tests and local
// development.
//
//go:embed migrations/*.sql
var Migrations embed.FS

// Store wraps a connection pool.
type Store struct {
	pool *pgxpool.Pool
	*db.Queries
}

// New returns a Store over pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, Queries: db.New(pool)}
}

// Pool returns the connection pool, e.g. for NewCoreStore.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// InTx runs fn in a transaction and commits if fn returns nil. Business
// writes, their Operations and River jobs share this transaction.
func (s *Store) InTx(ctx context.Context, fn func(tx pgx.Tx, q *db.Queries) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(tx, s.WithTx(tx))
	})
}

// ApplyMigrations runs every migration in file-name order on an empty
// database. It does not track applied versions; use Atlas for that.
func ApplyMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	entries, err := fs.ReadDir(Migrations, "migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		return errors.New("store: no migrations")
	}
	for _, n := range names {
		b, err := Migrations.ReadFile("migrations/" + n)
		if err != nil {
			return err
		}
		// Without arguments pgx uses the simple protocol, which accepts a
		// file of several statements.
		if _, err := pool.Exec(ctx, string(b)); err != nil {
			return fmt.Errorf("store: migration %s: %w", n, err)
		}
	}
	return nil
}
