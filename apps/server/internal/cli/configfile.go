package cli

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/pflag"
)

// bindTOMLFile reads a pigeon.toml file and sets every flag not already set
// via command-line flags or PIGEON_* environment variables. Flat keys use
// either hyphen or underscore form (e.g. "http-addr" or "http_addr"); keys
// inside a [section] table resolve to "<section>-<key>" (or "<key>" if that
// exact flag exists).
func bindTOMLFile(fs *pflag.FlagSet, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("config %s: %w", path, err)
	}
	entries, err := parseTOML(b)
	if err != nil {
		return fmt.Errorf("config %s: %w", path, err)
	}
	var errs []error
	for _, e := range entries {
		name := normalizeTOMLKey(e.section, e.key)
		fl := fs.Lookup(name)
		if fl == nil && e.section != "" {
			// Also allow unprefixed key inside a grouping section (e.g. [server] role = "api").
			fl = fs.Lookup(normalizeTOMLKey("", e.key))
		}
		if fl == nil {
			errs = append(errs, fmt.Errorf("line %d: unknown setting %q", e.line, name))
			continue
		}
		if fl.Name == "config" {
			continue
		}
		if fl.Changed {
			continue
		}
		if err := fl.Value.Set(e.value); err != nil {
			errs = append(errs, fmt.Errorf("line %d: %s: %w", e.line, fl.Name, err))
		}
	}
	return errors.Join(errs...)
}

type tomlEntry struct {
	section string
	key     string
	value   string
	line    int
}

func normalizeTOMLKey(section, key string) string {
	k := strings.ReplaceAll(strings.TrimSpace(key), "_", "-")
	if section == "" {
		return k
	}
	s := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(section), ".", "-"), "_", "-")
	return s + "-" + k
}

// parseTOML parses the subset of TOML used by pigeon.toml: comments (#),
// [section] tables, and key = value pairs where value is a quoted string,
// boolean, number, or single-line array of scalars.
func parseTOML(data []byte) ([]tomlEntry, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	var out []tomlEntry
	section := ""
	for lineNo := 1; sc.Scan(); lineNo++ {
		line := strings.TrimSpace(stripTOMLComment(sc.Text()))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") || strings.HasPrefix(line, "[[") {
				return nil, fmt.Errorf("line %d: invalid section header %q", lineNo, line)
			}
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		k, raw, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected key = value", lineNo)
		}
		key := strings.TrimSpace(k)
		if key == "" {
			return nil, fmt.Errorf("line %d: empty key", lineNo)
		}
		val, err := parseTOMLValue(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("line %d: %s: %w", lineNo, key, err)
		}
		out = append(out, tomlEntry{section: section, key: key, value: val, line: lineNo})
	}
	return out, sc.Err()
}

func stripTOMLComment(s string) string {
	inDouble, inSingle := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inDouble && c == '\\':
			i++
		case !inSingle && c == '"':
			inDouble = !inDouble
		case !inDouble && c == '\'':
			inSingle = !inSingle
		case !inDouble && !inSingle && c == '#':
			return s[:i]
		}
	}
	return s
}

func parseTOMLValue(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty value")
	}
	switch raw[0] {
	case '"':
		u, err := strconv.Unquote(raw)
		if err != nil {
			return "", fmt.Errorf("invalid string %s: %w", raw, err)
		}
		return u, nil
	case '\'':
		if len(raw) < 2 || raw[len(raw)-1] != '\'' {
			return "", fmt.Errorf("unterminated literal string %s", raw)
		}
		return raw[1 : len(raw)-1], nil
	case '[':
		if raw[len(raw)-1] != ']' {
			return "", fmt.Errorf("unterminated array %s", raw)
		}
		inner := strings.TrimSpace(raw[1 : len(raw)-1])
		if inner == "" {
			return "", nil
		}
		parts, err := splitTOMLArray(inner)
		if err != nil {
			return "", err
		}
		items := make([]string, 0, len(parts))
		for _, p := range parts {
			v, err := parseTOMLValue(strings.TrimSpace(p))
			if err != nil {
				return "", err
			}
			items = append(items, v)
		}
		return strings.Join(items, ","), nil
	default:
		// Bare scalar: bool, integer, float, or duration token.
		return strings.ReplaceAll(raw, "_", ""), nil
	}
}

func splitTOMLArray(s string) ([]string, error) {
	var parts []string
	inDouble, inSingle := false, false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inDouble && c == '\\':
			i++
		case !inSingle && c == '"':
			inDouble = !inDouble
		case !inDouble && c == '\'':
			inSingle = !inSingle
		case !inDouble && !inSingle && c == ',':
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	if inDouble || inSingle {
		return nil, errors.New("unterminated string in array")
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts, nil
}
