package schemaload

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func fixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/app.sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func entry(t *testing.T, d *Dump, typ, name string) Entry {
	t.Helper()
	for _, e := range d.Entries {
		if e.Type == typ && e.Name == name {
			return e
		}
	}
	t.Fatalf("no %s %s", typ, name)
	return Entry{}
}

func TestParseFixture(t *testing.T) {
	// testdata/app.sql is pg_dump 19 --schema-only of the database
	// testdata/app.source.sql creates.
	d, err := Parse(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(d.Preamble, `\restrict`) || !strings.Contains(d.Preamble, "SET check_function_bodies = false;") {
		t.Fatalf("preamble:\n%s", d.Preamble)
	}
	for _, e := range d.Entries {
		if e.Name == "evil" || strings.Contains(e.Text, `\unrestrict`) {
			t.Fatalf("bogus entry %+v", e)
		}
	}
	tricky := entry(t, d, "FUNCTION", "tricky()")
	if !strings.Contains(tricky.Text, "ALTER ROLE alice SUPERUSER;") || len(tricky.Stmts) != 2 {
		t.Fatalf("tricky(): %d statements\n%s", len(tricky.Stmts), tricky.Text)
	}
	if got := tricky.Settings; !slices.Equal(got, []string{"SET default_tablespace = '';", "SET default_table_access_method = heap;"}) {
		t.Fatalf("settings after tricky(): %q", got)
	}
	if strings.Contains(tricky.Text, "default_tablespace") {
		t.Fatal("settings left in the entry text")
	}
	atomic := entry(t, d, "FUNCTION", "atomic(integer)")
	if len(atomic.Stmts) != 2 || !strings.HasPrefix(atomic.Text[atomic.Stmts[0].Start:], "CREATE FUNCTION") ||
		!strings.HasSuffix(atomic.Text[atomic.Stmts[0].Start:atomic.Stmts[0].End], "END;") {
		t.Fatalf("atomic: %+v\n%s", atomic.Stmts, atomic.Text)
	}
	rule := entry(t, d, "RULE", "items items_rule")
	if len(rule.Stmts) != 1 {
		t.Fatalf("rule: %d statements", len(rule.Stmts))
	}
	if e := entry(t, d, "COMMENT", "EXTENSION hstore"); e.Owner != "" {
		t.Fatalf("comment owner %q", e.Owner)
	}
	if e := entry(t, d, "EXTENSION", "hstore"); e.Owner != "" || e.Schema != "" {
		t.Fatalf("extension %+v", e)
	}
	if e := entry(t, d, "TABLE", "bobs"); e.Owner != "bob" || e.Schema != "s" {
		t.Fatalf("bobs %+v", e)
	}
	entry(t, d, "SUBSCRIPTION", "sub")
	entry(t, d, "DEFAULT ACL", "DEFAULT PRIVILEGES FOR TABLES")
}

func TestParseRejects(t *testing.T) {
	full := fixture(t)
	cases := map[string]string{
		"truncated":         full[:strings.Index(full, "-- Name: items; Type: TABLE")],
		"no trailer":        strings.Replace(full, "database dump complete", "database dump", 1),
		"meta-command":      strings.Replace(full, "SET row_security = off;", "SET row_security = off;\n\\! id", 1),
		"inline backslash":  strings.Replace(full, "SET row_security = off;", "SET row_security = off; \\gexec", 1),
		"open dollar quote": full[:strings.Index(full, "-- a fake header")] + "\n" + dumpComplete + "\n",
	}
	for name, s := range cases {
		if _, err := Parse(s); err == nil {
			t.Errorf("%s: parsed", name)
		} else if name == "no trailer" && !errors.Is(err, ErrIncomplete) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLexer(t *testing.T) {
	const tail = "\n" + dumpComplete + "\n"
	for name, tc := range map[string]struct {
		body  string
		stmts int
	}{
		"escape string":      {`SELECT E'a\';b'; SELECT 1;`, 2},
		"standard string":    {`SELECT 'a\'; SELECT 1;`, 2},
		"quoted identifier":  {`SELECT 1 AS "a"";b"; SELECT 2;`, 2},
		"tagged dollar":      {`SELECT $x$ ; $$ ; $x$; SELECT 2;`, 2},
		"identifier dollar":  {`SELECT a$b; SELECT 2;`, 2},
		"parameter":          {`PREPARE p AS SELECT $1; SELECT 2;`, 2},
		"parentheses":        {`CREATE RULE r AS ON DELETE TO t DO ALSO (NOTIFY a; NOTIFY b); SELECT 1;`, 2},
		"block comment":      {`SELECT /* ; /* nested ; */ ; */ 1; SELECT 2;`, 2},
		"line comment":       {"SELECT 1 -- ;\n; SELECT 2;", 2},
		"begin atomic case":  {`CREATE OR REPLACE PROCEDURE p() BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; SELECT 2; END; SELECT 3;`, 2},
		"begin outside body": {`BEGIN; SELECT 1; END;`, 3},
	} {
		d, err := Parse("--\n-- Name: x; Type: TABLE; Schema: public; Owner: a\n--\n" + tc.body + tail)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := len(d.Entries[0].Stmts); got != tc.stmts {
			t.Errorf("%s: %d statements, want %d", name, got, tc.stmts)
		}
	}
}

func TestReassign(t *testing.T) {
	d, err := Parse(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	got := reassign(entry(t, d, "TABLE", "bobs"), `"alice"`)
	if !strings.Contains(got, `ALTER TABLE s.bobs OWNER TO "alice";`) || strings.Contains(got, "bob;") {
		t.Fatalf("%s", got)
	}
	e := Entry{Owner: `We"ird`, Text: `ALTER SCHEMA x OWNER TO "We""ird";`}
	e.Stmts = []Stmt{{0, len(e.Text)}}
	if got := reassign(e, `"o"`); got != `ALTER SCHEMA x OWNER TO "o";` {
		t.Fatal(got)
	}
}
