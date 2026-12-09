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
