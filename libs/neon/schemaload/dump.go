// Package schemaload applies the plain-format output of pg_dump
// --schema-only, as compute_ctl's GET /database_schema streams it
// (compute_tools/src/catalog.rs get_database_schema), to a database of a
// schema-only branch (architecture §4.1). It implements core.SchemaLoader.
//
// The dump is split into pg_dump's TOC entries by their header comments
// ("-- Name: …; Type: …; Schema: …; Owner: …", pg_backup_archiver.c
// _printTocEntry). A small lexer that follows psql's rules
// (src/fe_utils/psqlscan.l: quotes, dollar quotes, comments, parentheses,
// BEGIN ATOMIC bodies) recognizes headers and statement ends only outside
// literals, so text inside a function body can never start an entry or a
// statement of its own. Each entry is sent to the server whole; the server
// parses it.
package schemaload

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// MaxDumpBytes caps the size of one database's schema dump.
const MaxDumpBytes = 256 << 20

// Entry is one TOC entry of a dump.
type Entry struct {
	Name   string
	Type   string
	Schema string
	// Owner is the owning role, empty for objects without one ("-").
	Owner string
	// Text is the entry's SQL, without the trailing session settings.
	Text string
	// Settings are whitelisted session settings (SET default_tablespace,
	// SET default_table_access_method) that pg_dump writes after this
	// entry for the next one; they apply even when this entry is skipped.
	Settings []string
	// Stmts are the entry's top-level statements, as found by the lexer.
	Stmts []Stmt
}

// Stmt is a top-level statement: Text[Start:End] of its entry, ending with
// its semicolon.
type Stmt struct {
	Start, End int
}

// Dump is a parsed schema-only dump.
type Dump struct {
	// Preamble is what precedes the first entry: pg_dump's session
	// settings.
	Preamble string
	Entries  []Entry
}

var (
	header = regexp.MustCompile(`^-- (?:Data for )?Name: (.*); Type: ([A-Z][A-Z ]*); Schema: (.*); Owner: (.*?)(?:; Tablespace: .*)?$`)
	// psql meta-commands pg_dump writes: \restrict and \unrestrict
	// around the whole dump (pg_backup_archiver.c RestoreArchive).
	restrictCmd = regexp.MustCompile(`^\\(?:un)?restrict [A-Za-z0-9]+\s*$`)
	sessionSet  = regexp.MustCompile(`^SET (?:default_tablespace|default_table_access_method) = (?:''|[a-z_][a-z0-9_]*|"(?:[^"]|"")*");$`)
)

// dumpComplete is the comment pg_dump writes once the dump is complete;
// compute_ctl streams pg_dump's output without checking its exit status, so
// a dump without it was cut short.
const dumpComplete = "-- PostgreSQL database dump complete"

// ErrIncomplete means the dump lacks pg_dump's completion comment.
var ErrIncomplete = errors.New("schemaload: dump is incomplete")

// ReadDump reads and parses a dump of at most MaxDumpBytes.
func ReadDump(r io.Reader) (*Dump, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxDumpBytes+1))
	if err != nil {
		return nil, fmt.Errorf("schemaload: read dump: %w", err)
	}
	if len(b) > MaxDumpBytes {
		return nil, fmt.Errorf("schemaload: dump exceeds %d bytes", MaxDumpBytes)
	}
	return Parse(string(b))
}

type rawEntry struct {
	hdr        []string // name, type, schema, owner
	start, end int      // text span in the dump
	stmts      []Stmt   // absolute spans
}

// Parse splits a plain-format schema-only dump into entries.
func Parse(s string) (*Dump, error) {
	var (
		entries  []rawEntry
		cur      = rawEntry{start: 0}
		complete bool
		lx       lexer
		meta     [][2]int // spans of \restrict lines, blanked below
	)
	cur.end = -1
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '-' && i+1 < len(s) && s[i+1] == '-':
			end := lineEnd(s, i)
			if !lx.inStmt() {
				line := strings.TrimRight(s[i:end], "\r")
				if m := header.FindStringSubmatch(line); m != nil {
					cur.end = lineStart(s, i)
					entries = append(entries, cur)
					cur = rawEntry{hdr: m[1:5], start: i, end: -1}
				} else if line == dumpComplete {
					complete = true
				}
			}
			i = end
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			end, err := blockComment(s, i)
			if err != nil {
				return nil, err
			}
			i = end
		case c == '\\':
			if lx.inStmt() || lineStart(s, i) != i {
				return nil, fmt.Errorf("schemaload: unexpected backslash at offset %d", i)
			}
			end := lineEnd(s, i)
			if !restrictCmd.MatchString(s[i:end]) {
				return nil, fmt.Errorf("schemaload: unexpected psql meta-command at offset %d", i)
			}
			meta = append(meta, [2]int{i, end})
			i = end
		default:
			if !lx.inStmt() {
				lx.begin(i)
			}
			next, done, err := lx.token(s, i)
			if err != nil {
				return nil, err
			}
			if done {
				cur.stmts = append(cur.stmts, Stmt{Start: lx.start, End: next})
				lx.reset()
			}
			i = next
		}
	}
	if lx.inStmt() {
		return nil, fmt.Errorf("schemaload: unterminated statement at offset %d", lx.start)
	}
	if !complete {
		return nil, ErrIncomplete
	}
	cur.end = len(s)
	entries = append(entries, cur)
	if len(meta) > 0 {
		// The server must not see them; blanking keeps the offsets.
		b := []byte(s)
		for _, m := range meta {
			for k := m[0]; k < m[1]; k++ {
				b[k] = ' '
			}
		}
		s = string(b)
	}

	d := &Dump{}
	for k, e := range entries {
		if k == 0 {
			d.Preamble = s[e.start:e.end]
			continue
		}
		out := Entry{Name: e.hdr[0], Type: e.hdr[1], Schema: e.hdr[2], Owner: e.hdr[3]}
		if out.Owner == "-" {
			out.Owner = ""
		}
		if out.Schema == "-" {
			out.Schema = ""
		}
		end := e.end
		// Peel trailing session settings off the entry.
		n := len(e.stmts)
		for n > 0 && sessionSet.MatchString(s[e.stmts[n-1].Start:e.stmts[n-1].End]) {
			n--
		}
		for _, st := range e.stmts[n:] {
			out.Settings = append(out.Settings, s[st.Start:st.End])
		}
		if n < len(e.stmts) {
			end = e.stmts[n].Start
		}
		out.Text = s[e.start:end]
		for _, st := range e.stmts[:n] {
			out.Stmts = append(out.Stmts, Stmt{Start: st.Start - e.start, End: st.End - e.start})
		}
		d.Entries = append(d.Entries, out)
	}
	return d, nil
}

func lineEnd(s string, i int) int {
	if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
		return i + j
	}
	return len(s)
}

func lineStart(s string, i int) int {
	return strings.LastIndexByte(s[:i], '\n') + 1
}

// blockComment returns the end of the (nested) block comment at i.
func blockComment(s string, i int) (int, error) {
	depth := 0
	for j := i; j+1 < len(s); {
		switch {
		case s[j] == '/' && s[j+1] == '*':
			depth++
			j += 2
		case s[j] == '*' && s[j+1] == '/':
			depth--
			j += 2
			if depth == 0 {
				return j, nil
			}
		default:
			j++
		}
	}
	return 0, fmt.Errorf("schemaload: unterminated comment at offset %d", i)
}

// lexer tracks one statement the way psql does: it ends at a semicolon
// outside parentheses and outside the BEGIN … END of a CREATE [OR REPLACE]
// FUNCTION|PROCEDURE.
type lexer struct {
	start      int
	parenDepth int
	beginDepth int
	idents     []string // the first words, lowercased
	active     bool
}

func (l *lexer) inStmt() bool { return l.active }

func (l *lexer) begin(i int) { *l = lexer{start: i, active: true} }

func (l *lexer) reset() { *l = lexer{} }

func identStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func identCont(c byte) bool {
	return identStart(c) || c >= '0' && c <= '9' || c == '$'
}

// token consumes the token at i (not whitespace or a comment) and returns
// the offset after it and whether it ended the statement.
func (l *lexer) token(s string, i int) (int, bool, error) {
	c := s[i]
	switch {
	case c == '\'':
		return l.quoted(s, i, false)
	case (c == 'E' || c == 'e') && i+1 < len(s) && s[i+1] == '\'':
		return l.quoted(s, i+1, true)
	case c == '"':
		for j := i + 1; j < len(s); j++ {
			if s[j] == '"' {
				if j+1 < len(s) && s[j+1] == '"' {
					j++
					continue
				}
				return j + 1, false, nil
			}
		}
		return 0, false, fmt.Errorf("schemaload: unterminated quoted identifier at offset %d", i)
	case c == '$':
		j := i + 1
		if j < len(s) && identStart(s[j]) {
			for j < len(s) && identCont(s[j]) && s[j] != '$' {
				j++
			}
		}
		if j < len(s) && s[j] == '$' {
			tag := s[i : j+1]
			k := strings.Index(s[j+1:], tag)
			if k < 0 {
				return 0, false, fmt.Errorf("schemaload: unterminated dollar quote at offset %d", i)
			}
			return j + 1 + k + len(tag), false, nil
		}
		// A parameter such as $1.
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		return max(j, i+1), false, nil
	case identStart(c):
		j := i
		for j < len(s) && identCont(s[j]) {
			j++
		}
		l.word(strings.ToLower(s[i:j]))
		return j, false, nil
	case c == '(':
		l.parenDepth++
	case c == ')':
		if l.parenDepth > 0 {
			l.parenDepth--
		}
	case c == ';':
		if l.parenDepth == 0 && l.beginDepth == 0 {
			return i + 1, true, nil
		}
	case c == '-' && i+1 < len(s) && s[i+1] == '-':
		return lineEnd(s, i), false, nil
	case c == '/' && i+1 < len(s) && s[i+1] == '*':
		end, err := blockComment(s, i)
		return end, false, err
	}
	return i + 1, false, nil
}

// quoted consumes the string literal whose opening quote is at q;
// escapes allows backslash escapes (E'…').
func (l *lexer) quoted(s string, q int, escapes bool) (int, bool, error) {
	for j := q + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			if escapes {
				j++
			}
		case '\'':
			if j+1 < len(s) && s[j+1] == '\'' {
				j++
				continue
			}
			return j + 1, false, nil
		}
	}
	return 0, false, fmt.Errorf("schemaload: unterminated string at offset %d", q)
}

// word tracks BEGIN/CASE/END inside CREATE [OR REPLACE]
// FUNCTION|PROCEDURE (psqlscan.l psqlscan_track_identifier).
func (l *lexer) word(w string) {
	if l.parenDepth != 0 {
		return
	}
	if len(l.idents) < 4 {
		l.idents = append(l.idents, w)
	}
	if !l.createRoutine() {
		return
	}
	switch w {
	case "begin":
		l.beginDepth++
	case "case":
		if l.beginDepth >= 1 {
			l.beginDepth++
		}
	case "end":
		if l.beginDepth > 0 {
			l.beginDepth--
		}
	}
}

func (l *lexer) createRoutine() bool {
	id := l.idents
	routine := func(w string) bool { return w == "function" || w == "procedure" }
	return len(id) >= 2 && id[0] == "create" &&
		(routine(id[1]) || len(id) >= 4 && id[1] == "or" && id[2] == "replace" && routine(id[3]))
}
