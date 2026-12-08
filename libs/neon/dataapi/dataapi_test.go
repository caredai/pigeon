package dataapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/dockertest"
)

// TestSetupAndLint runs the setup twice (it is idempotent) and the lints
// on a stock PostgreSQL, where pg_session_jwt is missing: the test plays
// the extension's part with its own auth schema.
func TestSetupAndLint(t *testing.T) {
	ctx := context.Background()
	super, err := pgx.Connect(ctx, dockertest.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	sfx := hex.EncodeToString(b)
	db, admin, auth, owner := "dataapi_"+sfx, "admin_"+sfx, "authenticator_"+sfx, "owner_"+sfx
	anon, authd := "anon_"+sfx, "authd_"+sfx
	for _, sql := range []string{
		`CREATE ROLE ` + admin + ` SUPERUSER LOGIN PASSWORD 'pw'`,
		`CREATE ROLE ` + auth + ` LOGIN PASSWORD 'pw'`,
		`CREATE ROLE ` + owner + ` LOGIN`,
		`CREATE DATABASE ` + db + ` OWNER ` + owner,
	} {
		if _, err := super.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = super.Exec(ctx, `DROP DATABASE IF EXISTS `+db+` WITH (FORCE)`)
		for _, r := range []string{auth, anon, authd, owner, admin} {
			_, _ = super.Exec(ctx, `DROP ROLE IF EXISTS `+r)
		}
	})
	u, err := url.Parse(super.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	target := core.DataAPIDatabase{Addr: u.Host, Database: db, User: admin, Password: "pw"}
	a := Admin{Authenticator: auth, skipExtension: true}
	setup := core.DataAPISetup{Roles: []string{anon, authd}, Schemas: []string{"public", "api"}, AutoReload: true}

	cfg := super.Config().Copy()
	cfg.Database = db
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, sql := range []string{
		`SET ROLE ` + owner,
		`CREATE SCHEMA api`,
		`CREATE TABLE public.open (id int)`,
		`CREATE TABLE public.guarded (id int, owner text)`,
		`ALTER TABLE public.guarded ENABLE ROW LEVEL SECURITY`,
		`CREATE TABLE public.disabled (id int)`,
		`CREATE POLICY p ON public.disabled USING (true)`,
		`CREATE TABLE api.items (id int, user_id text)`,
		`ALTER TABLE api.items ENABLE ROW LEVEL SECURITY`,
		`CREATE POLICY own ON api.items USING (current_user = user_id)`,
		`CREATE POLICY loose ON api.items FOR DELETE USING (true)`,
		`CREATE VIEW api.v AS SELECT * FROM api.items`,
		`CREATE FUNCTION api.f() RETURNS int LANGUAGE sql SECURITY DEFINER SET search_path = '' AS 'SELECT 1'`,
		`CREATE FUNCTION api.g() RETURNS int LANGUAGE sql AS 'SELECT 1'`,
		`RESET ROLE`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	if err := a.SetupDataAPI(ctx, target, setup); err != nil {
		t.Fatal(err)
	}
	setup.AutoReload = false
	if err := a.SetupDataAPI(ctx, target, setup); err != nil {
		t.Fatalf("second setup: %v", err)
	}
	for query, want := range map[string]bool{
		`SELECT rolcanlogin FROM pg_roles WHERE rolname = '` + anon + `'`:                                                        false,
		`SELECT pg_has_role('` + auth + `', '` + authd + `', 'SET')`:                                                             true,
		`SELECT pg_has_role('` + auth + `', '` + authd + `', 'USAGE')`:                                                           false,
		`SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = 'pigeon_data_api')`:                                             false,
		`SELECT EXISTS (SELECT FROM pg_event_trigger WHERE evtname LIKE 'pigeon_data_api%')`:                                     false,
		`SELECT pg_has_role('` + auth + `', '` + anon + `', 'SET') AND NOT pg_has_role('` + auth + `', '` + anon + `', 'USAGE')`: true,
	} {
		var got bool
		if err := conn.QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if got != want {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}

	// A login role cannot be the target of SET ROLE.
	bad := setup
	bad.Roles = []string{owner}
	if err := a.SetupDataAPI(ctx, target, bad); !errors.Is(err, ErrUnsafeRole) {
		t.Errorf("setup with a login role: %v", err)
	}

	if _, err := conn.Exec(ctx, `GRANT USAGE ON SCHEMA api TO `+authd+`; GRANT SELECT ON api.items, api.v TO `+authd); err != nil {
		t.Fatal(err)
	}
	got, err := a.LintDataAPI(ctx, target, setup)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, f := range got {
		keys = append(keys, f.Lint+" "+f.Schema+"."+f.Object)
		if f.Detail == "" || f.Remediation == "" {
			t.Errorf("finding without text: %+v", f)
		}
	}
	for _, want := range []string{
		"rls_disabled_in_public public.open",
		"policy_exists_rls_disabled public.disabled",
		"rls_enabled_no_policy public.guarded",
		"rls_policy_always_true api.items",
		"security_definer_view api.v",
		"security_definer_function api.f()",
		"function_search_path_mutable api.g()",
		"schema_usage_missing api." + anon,
		"table_grants_missing public.open",
	} {
		if !slices.Contains(keys, want) {
			t.Errorf("missing finding %q in %q", want, keys)
		}
	}
	for _, unwanted := range []string{"rls_disabled_in_public api.items", "table_grants_missing api.items", "function_search_path_mutable api.f()"} {
		if slices.Contains(keys, unwanted) {
			t.Errorf("unexpected finding %q", unwanted)
		}
	}
}
