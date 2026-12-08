package schemaload

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/dockertest"
)

// TestLoadSchema loads testdata/app.sql into a fresh database the way a
// schema copy does: as a superuser restore role, into a cluster that has
// the source's tracked roles (alice, "We""ird") and compute_ctl's
// superuser (cloud_admin) but not bob, whom the source created with SQL
// only.
func TestLoadSchema(t *testing.T) {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dockertest.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	db, role, pw := "schemaload_"+hex.EncodeToString(suffix), "restore_"+hex.EncodeToString(suffix), hex.EncodeToString(suffix)+"Pw"
	for _, sql := range []string{
		`DO $$BEGIN
		   IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alice') THEN CREATE ROLE alice LOGIN; END IF;
		   IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'We"ird') THEN CREATE ROLE "We""ird" LOGIN; END IF;
		   IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'cloud_admin') THEN CREATE ROLE cloud_admin SUPERUSER; END IF;
		 END$$`,
		`CREATE ROLE ` + role + ` SUPERUSER LOGIN PASSWORD '` + pw + `'`,
		`CREATE DATABASE ` + db + ` OWNER alice`,
	} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, `DROP DATABASE IF EXISTS `+db+` WITH (FORCE)`)
		_, _ = admin.Exec(ctx, `DROP ROLE IF EXISTS `+role)
	})
	u, err := url.Parse(admin.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	target := core.SchemaLoadTarget{Addr: u.Host, Database: db, User: role, Password: pw, DatabaseOwner: "alice"}

	stats, err := Loader{}.LoadSchema(ctx, target, strings.NewReader(fixture(t)))
	if err != nil {
		t.Fatal(err)
	}
	// Skipped: admin_only (cloud_admin), the subscription and its comment.
	// Tolerated: the two grants to bob.
	if stats.Skipped != 3 || stats.Tolerated != 2 {
		t.Fatalf("%+v", stats)
	}

	cfg := admin.Config().Copy()
	cfg.Database = db
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for query, want := range map[string]string{
		`SELECT tableowner FROM pg_tables WHERE schemaname = 's' AND tablename = 'items'`: "alice",
		`SELECT tableowner FROM pg_tables WHERE schemaname = 's' AND tablename = 'bobs'`:  "alice",
		`SELECT count(*)::text FROM pg_tables WHERE tablename = 'admin_only'`:             "0",
		`SELECT count(*)::text FROM pg_subscription`:                                      "0",
		`SELECT count(*)::text FROM pg_publication WHERE pubname = 'pub'`:                 "1",
		`SELECT extowner::regrole::text FROM pg_extension WHERE extname = 'pgcrypto'`:     "alice",
		`SELECT (s.tricky() LIKE '%ALTER ROLE alice SUPERUSER;%')::text`:                  "true",
		`SELECT s.atomic(2)::text`: "3",
		`SELECT has_schema_privilege((SELECT oid FROM pg_roles WHERE rolname = 'We"ird'), 's', 'USAGE')::text`:         "true",
		`SELECT obj_description('s.items'::regclass)`:                                                                  "items; with -- semicolons",
		`SELECT count(*)::text FROM pg_class c JOIN pg_roles r ON r.oid = c.relowner WHERE r.rolname = '` + role + `'`: "0",
		`SELECT relrowsecurity::text FROM pg_class WHERE oid = 's.items'::regclass`:                                    "true",
		`SELECT rolsuper::text FROM pg_roles WHERE rolname = 'alice'`:                                                  "false",
	} {
		var got string
		if err := conn.QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if got != want {
			t.Errorf("%s = %q, want %q", query, got, want)
		}
	}

	// A second load fails as a whole and leaves the database unchanged.
	if _, err := (Loader{}).LoadSchema(ctx, target, strings.NewReader(fixture(t))); err == nil {
		t.Fatal("reloaded")
	}
	// An incomplete dump runs nothing.
	full := fixture(t)
	if _, err := (Loader{}).LoadSchema(ctx, target, strings.NewReader(full[:len(full)/2])); err == nil {
		t.Fatal("loaded a truncated dump")
	}

	if err := (Loader{}).SealRole(ctx, target); err != nil {
		t.Fatal(err)
	}
	var login, super bool
	if err := admin.QueryRow(ctx, `SELECT rolcanlogin, rolsuper FROM pg_roles WHERE rolname = $1`, role).Scan(&login, &super); err != nil {
		t.Fatal(err)
	}
	if login || super {
		t.Fatalf("sealed role: login %v super %v", login, super)
	}
}
