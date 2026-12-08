package anonymize

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/dockertest"
)

// EnvComputeImage names the compute image the integration test runs anon
// from; it must contain PostgreSQL with the anon extension.
const EnvComputeImage = "PIGEON_TEST_COMPUTE_IMAGE"

func TestPlan(t *testing.T) {
	// users(1).id <- orders(2).user_id; tree(3).parent -> tree.id;
	// audit(4).order_ref -> orders.ref (2:2), already cascading;
	// notes(5).order_ref -> orders.ref.
	cols := []column{{rel: 1, attnum: 1, name: "id"}, {rel: 3, attnum: 1, name: "id"}}
	fks := []foreignKey{
		{name: "orders_user", rel: 2, refRel: 1, keys: []int16{1}, refs: []int16{1}, updateType: "a", childCols: []string{"user_id"}, parentCols: []string{"id"}},
		{name: "tree_parent", rel: 3, refRel: 3, keys: []int16{2}, refs: []int16{1}, updateType: "r", childCols: []string{"parent"}, parentCols: []string{"id"}},
		{name: "orders_ref", rel: 6, refRel: 2, keys: []int16{1}, refs: []int16{2}, updateType: "a", childCols: []string{"x"}, parentCols: []string{"ref"}},
		{name: "unrelated", rel: 7, refRel: 8, keys: []int16{1}, refs: []int16{1}, updateType: "a", childCols: []string{"y"}, parentCols: []string{"id"}},
		// chain: users.id -> orders.user_id (cascaded) -> follow-up (10)
		// references orders.user_id, so it must cascade too.
		{name: "chain", rel: 10, refRel: 2, keys: []int16{3}, refs: []int16{1}, updateType: "a", childCols: []string{"uid"}, parentCols: []string{"user_id"}},
		{name: "chain_cascade", rel: 11, refRel: 2, keys: []int16{1}, refs: []int16{1}, updateType: "c", childCols: []string{"uid"}, parentCols: []string{"user_id"}},
		{name: "chain2", rel: 12, refRel: 11, keys: []int16{1}, refs: []int16{1}, updateType: "a", childCols: []string{"uid"}, parentCols: []string{"uid"}},
	}
	got, err := plan(cols, fks)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range got {
		names = append(names, f.name)
	}
	if want := []string{"orders_user", "tree_parent", "chain", "chain2"}; !slices.Equal(names, want) {
		t.Fatalf("plan = %v, want %v", names, want)
	}

	// A masked foreign key column is refused.
	_, err = plan([]column{{rel: 2, attnum: 1, name: "user_id"}}, fks)
	if err == nil || !strings.Contains(err.Error(), "cannot be masked") || !strings.Contains(err.Error(), "user_id") {
		t.Fatalf("plan on a foreign key column: %v", err)
	}
}

func TestStatements(t *testing.T) {
	c := "a comment's"
	f := foreignKey{
		name: "orders_user", child: "public.orders", childKind: "r", childCols: []string{"user_id"},
		parent: "public.users", parentCols: []string{"id"}, matchFull: true,
		def: "FOREIGN KEY (user_id) REFERENCES public.users(id) MATCH FULL ON DELETE CASCADE", comment: &c,
	}
	if got, want := f.temporary(), `ALTER TABLE public.orders DROP CONSTRAINT "orders_user"; ALTER TABLE public.orders ADD CONSTRAINT "orders_user" FOREIGN KEY (user_id) REFERENCES public.users (id) MATCH FULL ON UPDATE CASCADE NOT VALID`; got != want {
		t.Errorf("temporary:\n got %s\nwant %s", got, want)
	}
	if got, want := f.restore(), `ALTER TABLE public.orders DROP CONSTRAINT "orders_user"; ALTER TABLE public.orders ADD CONSTRAINT "orders_user" FOREIGN KEY (user_id) REFERENCES public.users(id) MATCH FULL ON DELETE CASCADE; COMMENT ON CONSTRAINT "orders_user" ON public.orders IS 'a comment''s'`; got != want {
		t.Errorf("restore:\n got %s\nwant %s", got, want)
	}
	f.childKind = "p"
	if strings.Contains(f.temporary(), "NOT VALID") {
		t.Error("a partitioned table's temporary key is NOT VALID")
	}
}

// computeSpec runs a bare PostgreSQL from the compute image, with anon
// preloaded and Neon's privileged role setting, as a compute of an
// anonymized branch has them.
func computeSpec(image string) dockertest.Spec {
	return dockertest.Spec{
		Image:      image,
		Entrypoint: []string{"sh", "-c"},
		Cmd: []string{`set -e; initdb -D /tmp/pg -U cloud_admin --auth=trust >/dev/null
cat >> /tmp/pg/postgresql.conf <<EOF
listen_addresses = '*'
shared_preload_libraries = 'anon'
neon.privileged_role_name = 'neon_superuser'
fsync = off
EOF
echo "host all all 0.0.0.0/0 trust" >> /tmp/pg/pg_hba.conf
exec postgres -D /tmp/pg`},
		Port:  5432,
		Ready: []string{"pg_isready", "-h", "127.0.0.1", "-U", "cloud_admin"},
		URL:   func(hp string) string { return "postgres://cloud_admin@" + hp + "/postgres?sslmode=disable" },
	}
}

// TestAnonymize runs the engine against the anon of a real compute image:
// initialize, mask through a foreign key chain, a self-referencing key
// and a table with FORCE ROW LEVEL SECURITY, refuse bad rules, keep rules
// set in SQL, and seal the role.
func TestAnonymize(t *testing.T) {
	if os.Getenv(dockertest.EnvDocker) != "1" {
		t.Skipf("set %s=1 to run anon from a local compute image", dockertest.EnvDocker)
	}
	image := os.Getenv(EnvComputeImage)
	if image == "" {
		image = "pigeon/compute-node-v19:local"
	}
	ctx := context.Background()
	c, err := dockertest.Start(ctx, computeSpec(image))
	if err != nil {
		if strings.Contains(err.Error(), "unavailable") {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Remove(context.Background()) })

	admin := connect(t, c.URL)
	for _, sql := range []string{
		`CREATE ROLE neon_superuser NOLOGIN CREATEDB CREATEROLE`,
		`CREATE ROLE alice LOGIN IN ROLE neon_superuser`,
		`CREATE ROLE pigeon_schema_restore SUPERUSER LOGIN PASSWORD 'secret'`,
		`CREATE DATABASE app OWNER alice`,
	} {
		mustExec(t, admin, sql)
	}
	alice := connect(t, strings.Replace(strings.Replace(c.URL, "cloud_admin@", "alice@", 1), "/postgres?", "/app?", 1))
	for _, sql := range []string{
		`CREATE TABLE users (id text PRIMARY KEY, email text UNIQUE, name text)`,
		`CREATE TABLE orders (id int PRIMARY KEY, user_id text REFERENCES users (id) ON DELETE CASCADE, note text)`,
		`COMMENT ON CONSTRAINT orders_user_id_fkey ON orders IS 'who ordered'`,
		`CREATE TABLE shipments (id int PRIMARY KEY, order_user text, order_id int, FOREIGN KEY (order_id) REFERENCES orders (id))`,
		`CREATE TABLE tree (id int PRIMARY KEY, parent int REFERENCES tree (id), label text)`,
		`CREATE TABLE secrets (id int PRIMARY KEY, token text)`,
		`ALTER TABLE secrets ENABLE ROW LEVEL SECURITY`,
		`ALTER TABLE secrets FORCE ROW LEVEL SECURITY`,
		`CREATE POLICY none ON secrets USING (false)`,
		`INSERT INTO users VALUES ('u1', 'a@x.com', 'Alice'), ('u2', 'b@x.com', 'Bob')`,
		`INSERT INTO orders VALUES (1, 'u1', 'n1'), (2, 'u2', 'n2'), (3, 'u1', 'n3')`,
		`INSERT INTO shipments VALUES (1, 'u1', 1)`,
		`INSERT INTO tree VALUES (1, NULL, 'root'), (2, 1, 'a'), (3, 2, 'b')`,
	} {
		mustExec(t, alice, sql)
	}
	adminApp := connect(t, strings.Replace(c.URL, "/postgres?", "/app?", 1))
	mustExec(t, adminApp, `INSERT INTO secrets VALUES (1, 's1'), (2, 's2')`) // rows alice cannot see

	target := core.SchemaLoadTarget{Addr: c.HostPort, Database: "app", User: "pigeon_schema_restore", Password: "secret", DatabaseOwner: "alice"}
	e := Engine{}

	// Masking before initialization fails.
	if _, _, err := e.Anonymize(ctx, target, nil, false); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("Anonymize before Initialize: %v", err)
	}
	if err := e.Initialize(ctx, target); err != nil {
		t.Fatal(err)
	}
	if err := e.Initialize(ctx, target); err != nil {
		t.Fatalf("second Initialize: %v", err)
	}
	var owner string
	queryRow(t, adminApp, `SELECT extowner::regrole::text FROM pg_extension WHERE extname = 'anon'`, &owner)
	if owner != "alice" {
		t.Fatalf("anon is owned by %s, want alice", owner)
	}

	rule := func(table, col, fn, val string) core.MaskingRule {
		return core.MaskingRule{DatabaseName: "app", SchemaName: "public", TableName: table, ColumnName: col, Function: fn, Value: val}
	}
	// A foreign key column cannot be masked; nothing changes.
	_, _, err = e.Anonymize(ctx, target, []core.MaskingRule{rule("orders", "user_id", "anon.dummy_uuidv4()", "")}, true)
	if err == nil || !strings.Contains(err.Error(), "cannot be masked") {
		t.Fatalf("masking a foreign key column: %v", err)
	}
	// anon refuses an untrusted function.
	_, _, err = e.Anonymize(ctx, target, []core.MaskingRule{rule("orders", "note", "pg_catalog.pg_read_file('/etc/passwd')", "")}, true)
	if err == nil {
		t.Fatal("anon accepted pg_read_file")
	}
	var labels int
	queryRow(t, adminApp, `SELECT count(*) FROM pg_seclabel WHERE provider = 'anon' AND classoid = 'pg_class'::regclass`, &labels)
	if labels != 0 {
		t.Fatalf("%d labels left by failed runs", labels)
	}

	rules := []core.MaskingRule{
		rule("users", "id", "anon.dummy_uuidv4()", ""),
		rule("users", "email", "pg_catalog.concat(anon.dummy_uuidv4(), '@example.com')", ""),
		rule("users", "name", "anon.dummy_first_name()", ""),
		rule("orders", "note", "", "'REDACTED'"),
		rule("tree", "id", "anon.random_int_between(1000, 1000000)", ""),
		rule("secrets", "token", "", "'***'"),
		{DatabaseName: "other", SchemaName: "public", TableName: "x", ColumnName: "y", Value: "1"},
	}
	got, stats, err := e.Anonymize(ctx, target, rules, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("rules in effect: %+v", got)
	}
	// users(3) + orders(1) + tree(1) + secrets(1) columns; the keys that
	// cascade for the run are orders.user_id and tree.parent (orders.id,
	// which shipments references, is not masked).
	if stats.Tables != 4 || stats.Columns != 6 || stats.ForeignKeys != 2 || stats.Rows != 2+3+3+2 {
		t.Fatalf("stats = %+v", stats)
	}

	var stale int
	queryRow(t, adminApp, `SELECT count(*) FROM users WHERE id IN ('u1', 'u2') OR email LIKE '%@x.com' OR name IN ('Alice', 'Bob')`, &stale)
	if stale != 0 {
		t.Fatalf("%d users rows unmasked", stale)
	}
	var orphans, notes int
	queryRow(t, adminApp, `SELECT count(*) FROM orders o WHERE NOT EXISTS (SELECT FROM users u WHERE u.id = o.user_id)`, &orphans)
	queryRow(t, adminApp, `SELECT count(*) FROM orders WHERE note = 'REDACTED'`, &notes)
	if orphans != 0 || notes != 3 {
		t.Fatalf("orders: %d orphans, %d masked notes", orphans, notes)
	}
	var perUser string
	queryRow(t, adminApp, `SELECT string_agg(n::text, ',' ORDER BY n) FROM (SELECT count(*) n FROM orders GROUP BY user_id) s`, &perUser)
	if perUser != "1,2" {
		t.Fatalf("orders per user = %s, want 1,2", perUser)
	}
	queryRow(t, adminApp, `SELECT count(*) FROM tree c WHERE parent IS NOT NULL AND NOT EXISTS (SELECT FROM tree p WHERE p.id = c.parent)`, &orphans)
	var low int
	queryRow(t, adminApp, `SELECT count(*) FROM tree WHERE id < 1000`, &low)
	if orphans != 0 || low != 0 {
		t.Fatalf("tree: %d orphans, %d unmasked", orphans, low)
	}
	var masked int
	queryRow(t, adminApp, `SELECT count(*) FROM secrets WHERE token = '***'`, &masked)
	if masked != 2 {
		t.Fatalf("%d of 2 secrets masked under FORCE ROW LEVEL SECURITY", masked)
	}
	var forced bool
	queryRow(t, adminApp, `SELECT relforcerowsecurity FROM pg_class WHERE oid = 'public.secrets'::regclass`, &forced)
	if !forced {
		t.Fatal("FORCE ROW LEVEL SECURITY was not restored")
	}
	// The keys are back as they were: same definitions, validated, same
	// comment.
	var defs string
	queryRow(t, adminApp, `SELECT string_agg(conname || ' ' || pg_get_constraintdef(oid) || ' ' || convalidated || ' ' || coalesce(obj_description(oid, 'pg_constraint'), '-'), E'\n' ORDER BY conname) FROM pg_constraint WHERE contype = 'f' AND connamespace = 'public'::regnamespace`, &defs)
	want := strings.Join([]string{
		"orders_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE true who ordered",
		"shipments_order_id_fkey FOREIGN KEY (order_id) REFERENCES orders(id) true -",
		"tree_parent_fkey FOREIGN KEY (parent) REFERENCES tree(id) true -",
	}, "\n")
	if defs != want {
		t.Fatalf("foreign keys after masking:\n%s\nwant\n%s", defs, want)
	}

	// Without replace, the labels in the database win, including ones set
	// in SQL; a run reads them back.
	mustExec(t, alice, `SECURITY LABEL FOR anon ON COLUMN public.tree.label IS 'MASKED WITH VALUE ''x'''`)
	got, _, err = e.Anonymize(ctx, target, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 7 || !slices.ContainsFunc(got, func(r core.MaskingRule) bool {
		return r.TableName == "tree" && r.ColumnName == "label" && r.Value == "'x'"
	}) {
		t.Fatalf("rules read back: %+v", got)
	}
	var labelled int
	queryRow(t, adminApp, `SELECT count(*) FROM tree WHERE label = 'x'`, &labelled)
	if labelled != 3 {
		t.Fatalf("%d of 3 tree labels masked", labelled)
	}

	// The role cannot log in once sealed.
	if err := e.SealRole(ctx, target); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Anonymize(ctx, target, nil, false); err == nil {
		t.Fatal("the sealed role still logs in")
	}
	var super, login bool
	queryRow(t, adminApp, `SELECT rolsuper, rolcanlogin FROM pg_roles WHERE rolname = 'pigeon_schema_restore'`, &super, &login)
	if super || login {
		t.Fatalf("sealed role: superuser %v, login %v", super, login)
	}
}

func connect(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func mustExec(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func queryRow(t *testing.T, conn *pgx.Conn, sql string, dst ...any) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), sql).Scan(dst...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
