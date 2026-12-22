// Package extensions is the extension catalog of Pigeon's compute images:
// what CREATE EXTENSION can install on each PostgreSQL version.
//
// v<PG>.json is generated from the published image's control files by
// images/extension-catalog.sh; the e2e workflow fails when it no longer
// matches the image. This package adds what control files do not say:
// which extensions are Neon's own, which need a preloaded library, and
// which Neon marks unstable.
package extensions

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

//go:embed v19.json
var v19 []byte

// catalogs are the generated files by PostgreSQL major version. The v17
// baseline is for internal verification only and has none.
var catalogs = map[int][]byte{19: v19}

// Extension is one control file of the image.
type Extension struct {
	Name           string   `json:"name"`
	DefaultVersion string   `json:"default_version"`
	Comment        string   `json:"comment"`
	Trusted        bool     `json:"trusted"`
	Superuser      bool     `json:"superuser"`
	Requires       []string `json:"requires"`
	// PreloadLibrary is the library the extension needs in
	// shared_preload_libraries; empty if none.
	PreloadLibrary string `json:"-"`
	// Unstable extensions are in neon.unstable_extensions: a session
	// creates them only with neon.allow_unstable_extensions on.
	Unstable bool `json:"-"`
	// Remote is true when computes download the extension on demand from
	// the extension repository rather than carrying it in the image.
	Remote bool `json:"-"`
}

// Creatable reports whether a database owner (neon_superuser, not a
// superuser) can create e: it is trusted, or needs no superuser, and it
// is not one of Neon's internal extensions.
func (e *Extension) Creatable() bool {
	return (e.Trusted || !e.Superuser) && !internal[e.Name]
}

// internal are the extensions of Neon's own machinery and tests.
var internal = map[string]bool{"neon_rmgr": true, "neon_test_utils": true}

// preloads are the extensions whose library must be preloaded: they
// refuse to load otherwise, or collect nothing (pg_stat_statements).
var preloads = map[string]string{
	"pg_cron":            "pg_cron",
	"pg_stash_advice":    "pg_stash_advice",
	"pg_stat_statements": "pg_stat_statements",
}

// Catalog returns the extensions of PostgreSQL pgVersion's image, sorted
// by name. unstable is the neon.unstable_extensions setting of its
// computes (a comma-separated list). ok is false if there is no catalog
// for the version.
func Catalog(pgVersion int, unstable string) (exts []Extension, ok bool, err error) {
	raw, ok := catalogs[pgVersion]
	if !ok {
		return nil, false, nil
	}
	if err := json.Unmarshal(raw, &exts); err != nil {
		return nil, true, fmt.Errorf("extensions: v%d catalog: %w", pgVersion, err)
	}
	marked := strings.Split(unstable, ",")
	for i := range exts {
		e := &exts[i]
		e.PreloadLibrary = preloads[e.Name]
		e.Unstable = slices.Contains(marked, e.Name)
	}
	slices.SortFunc(exts, func(a, b Extension) int { return strings.Compare(a.Name, b.Name) })
	return exts, true, nil
}

// ParseControl parses a PostgreSQL extension .control file into an Extension,
// matching images/extension-catalog.sh.
func ParseControl(name, content string) Extension {
	ext := Extension{
		Name:      name,
		Superuser: true,
	}
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		// Strip trailing inline comment outside single quotes.
		if strings.HasPrefix(v, "'") {
			v = parseControlString(v)
		} else if i := strings.IndexByte(v, '#'); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		switch k {
		case "default_version":
			ext.DefaultVersion = v
		case "comment":
			ext.Comment = v
		case "trusted":
			ext.Trusted = parseControlBool(v)
		case "superuser":
			ext.Superuser = parseControlBool(v)
		case "requires":
			var req []string
			for r := range strings.SplitSeq(v, ",") {
				if r = strings.TrimSpace(r); r != "" {
					req = append(req, r)
				}
			}
			slices.Sort(req)
			ext.Requires = req
		}
	}
	return ext
}

func parseControlString(s string) string {
	// s starts with '\''. Read until the closing unescaped '\''.
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] == '\'' {
			if i+1 < len(s) && s[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			return b.String()
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func parseControlBool(v string) bool {
	switch strings.ToLower(v) {
	case "true", "on", "yes", "1":
		return true
	default:
		return false
	}
}

// MergeRemote overlays extensions from a remote extension index's control
// files (mapping "<name>.control" to its file content) onto base, marking
// them Remote and applying preload/unstable metadata.
func MergeRemote(base []Extension, controlFiles map[string]string, unstable string) []Extension {
	by := make(map[string]Extension, len(base)+len(controlFiles))
	for _, e := range base {
		by[e.Name] = e
	}
	marked := strings.Split(unstable, ",")
	for filename, content := range controlFiles {
		name, ok := strings.CutSuffix(filename, ".control")
		if !ok || name == "" {
			continue
		}
		e := ParseControl(name, content)
		e.PreloadLibrary = preloads[e.Name]
		e.Unstable = slices.Contains(marked, e.Name)
		e.Remote = true
		by[e.Name] = e
	}
	out := make([]Extension, 0, len(by))
	for _, e := range by {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Extension) int { return strings.Compare(a.Name, b.Name) })
	return out
}
