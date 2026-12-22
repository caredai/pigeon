package extensions

import "testing"

func TestCatalog(t *testing.T) {
	exts, ok, err := Catalog(19, "rag,anon")
	if err != nil || !ok || len(exts) == 0 {
		t.Fatalf("v19: %d extensions, %v %v", len(exts), ok, err)
	}
	by := map[string]Extension{}
	for _, e := range exts {
		by[e.Name] = e
	}
	for name, want := range map[string]bool{"vector": true, "postgis": true, "anon": true, "neon_test_utils": false, "pageinspect": false} {
		e, found := by[name]
		if !found {
			t.Errorf("%s missing", name)
			continue
		}
		if e.Creatable() != want {
			t.Errorf("%s creatable %v, want %v", name, e.Creatable(), want)
		}
	}
	if !by["anon"].Unstable || by["vector"].Unstable {
		t.Error("unstable marks")
	}
	if by["pg_cron"].PreloadLibrary != "pg_cron" || by["vector"].PreloadLibrary != "" {
		t.Error("preload libraries")
	}
	if e := by["earthdistance"]; len(e.Requires) != 1 || e.Requires[0] != "cube" {
		t.Errorf("earthdistance requires %v", e.Requires)
	}
	if _, ok, _ := Catalog(17, ""); ok {
		t.Error("v17 has a catalog")
	}
}

func TestMergeRemote(t *testing.T) {
	base, ok, err := Catalog(19, "anon")
	if err != nil || !ok {
		t.Fatalf("catalog: %v %v", ok, err)
	}
	merged := MergeRemote(base, map[string]string{
		"anon.control":       "# comment\ndefault_version = '3.4.0'\ncomment = 'Anonymization ''anon'''\ntrusted = true\nsuperuser = true\n",
		"custom_ext.control": "default_version = '1.2.0'\ncomment = 'Custom remote ext'\ntrusted = true\nrequires = 'cube, plpgsql'\n",
		"ignored.txt":        "default_version = '0.1'\n",
	}, "anon")
	by := map[string]Extension{}
	for _, e := range merged {
		by[e.Name] = e
	}
	if !by["anon"].Remote || !by["anon"].Unstable || by["anon"].Comment != "Anonymization 'anon'" {
		t.Errorf("anon = %+v", by["anon"])
	}
	c, found := by["custom_ext"]
	if !found || !c.Remote || !c.Creatable() || c.DefaultVersion != "1.2.0" || len(c.Requires) != 2 || c.Requires[0] != "cube" || c.Requires[1] != "plpgsql" {
		t.Errorf("custom_ext = %+v (found=%v)", c, found)
	}
	if by["vector"].Remote {
		t.Error("vector should remain non-remote")
	}
	if _, found := by["ignored"]; found {
		t.Error("non-.control file should be ignored")
	}
}
