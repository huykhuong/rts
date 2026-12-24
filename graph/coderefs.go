package graph

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"rts/index"
)

// Code references are the one kind of link RTS reads off the code itself
// rather than taking from a session: which project classes each Ruby or ERB
// file names. Every map edge is a session's claim, and in steroidd only 3 of
// 1,541 of them crossed into another map, so a map could not say what other
// code its files lean on or are leaned on by unless someone had written it
// down. This file finds the references; codelinks.go turns them into links
// between maps.
//
// The references are cached in graph.db (code_refs), one row per file and
// class it names, with origin "code" so they can never be mistaken for a
// session's edges. The cache is derived, not memory: it is rebuilt whole
// against each new symbol index, and the files of the map being read are
// always scanned afresh. Its tables are created on first use and the schema
// version is left alone, so an older rts sharing the same graph.db never
// meets a version it refuses.

const codeRefsSchema = `
CREATE TABLE IF NOT EXISTS code_refs (
	path   TEXT NOT NULL,
	ref    TEXT NOT NULL,
	origin TEXT NOT NULL DEFAULT 'code',
	PRIMARY KEY (path, ref, origin)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS code_refs_ref ON code_refs(ref);
CREATE TABLE IF NOT EXISTS code_meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// codeOrigin marks references read from the code.
const codeOrigin = "code"

// stampLayout sorts as a string, unlike RFC3339Nano, which drops trailing
// zeros.
const stampLayout = "2006-01-02T15:04:05.000000000Z"

func indexStamp(idx *index.IndexFile) string {
	return idx.GeneratedAt.UTC().Format(stampLayout)
}

// codeIndex answers "which file defines this class?" for Ruby code, built
// once per loaded symbol index.
type codeIndex struct {
	defs   map[string][]string // qualified class or module name -> the .rb files that open it
	byPath map[string][]string // .rb file -> qualified class and module names opened in it

	mu    sync.Mutex
	canon map[string]string // memo of canonical(): "" when ambiguous or unknown
}

var (
	codeIndexMu   sync.Mutex
	codeIndexFor  *index.IndexFile
	codeIndexMemo *codeIndex
)

// codeIndexOf builds the lookup for idx, or returns the one already built
// for it. The MCP server keeps one *index.IndexFile until symbols.json
// changes, so this is built once per reindex, not per call.
func codeIndexOf(idx *index.IndexFile) *codeIndex {
	codeIndexMu.Lock()
	defer codeIndexMu.Unlock()
	if codeIndexFor == idx && codeIndexMemo != nil {
		return codeIndexMemo
	}
	ci := &codeIndex{defs: map[string][]string{}, byPath: map[string][]string{}, canon: map[string]string{}}
	seen := map[[2]string]bool{}
	for _, s := range idx.Symbols {
		if (s.Kind != "class" && s.Kind != "module") || filepath.Ext(s.Path) != ".rb" {
			continue
		}
		q := index.QualifiedName(s)
		key := [2]string{q, s.Path}
		if seen[key] {
			continue
		}
		seen[key] = true
		ci.defs[q] = append(ci.defs[q], s.Path)
		ci.byPath[s.Path] = append(ci.byPath[s.Path], q)
	}
	codeIndexFor, codeIndexMemo = idx, ci
	return ci
}

// canonical is the file a class lives in, or "" when that cannot be said.
//
// Rails reopens classes and namespace modules across many files, so a name
// often has several. Zeitwerk's convention picks the one that defines it
// (Projects::PdfDownload lives in .../projects/pdf_download.rb); failing
// that, a name opened in a single non-test file is taken as defined there.
// Anything else — a namespace module opened in two hundred files — is left
// unresolved rather than guessed, since a wrong link is worse than none.
func (ci *codeIndex) canonical(q string) string {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	if p, ok := ci.canon[q]; ok {
		return p
	}
	p := ci.pick(q)
	ci.canon[q] = p
	return p
}

func (ci *codeIndex) pick(q string) string {
	paths := ci.defs[q]
	if len(paths) == 0 {
		return ""
	}
	conv := "/" + underscore(q) + ".rb"
	var nonTest []string
	for _, p := range paths {
		if isTestPath(p) {
			continue
		}
		if strings.HasSuffix("/"+p, conv) {
			return p
		}
		nonTest = append(nonTest, p)
	}
	if len(nonTest) == 1 {
		return nonTest[0]
	}
	return ""
}

// definedIn is the classes whose canonical file is path.
func (ci *codeIndex) definedIn(path string) []string {
	var out []string
	for _, q := range ci.byPath[path] {
		if ci.canonical(q) == path {
			out = append(out, q)
		}
	}
	return out
}

// namespaces is every lexical scope a reference in path may be resolved
// in, innermost first: for a file opening Projects::Reports::Export, that is
// Projects::Reports::Export, Projects::Reports and Projects.
func (ci *codeIndex) namespaces(path string) []string {
	set := map[string]bool{}
	for _, q := range ci.byPath[path] {
		for {
			set[q] = true
			i := strings.LastIndex(q, "::")
			if i < 0 {
				break
			}
			q = q[:i]
		}
	}
	out := make([]string, 0, len(set))
	for q := range set {
		out = append(out, q)
	}
	sort.Slice(out, func(i, j int) bool {
		ci, cj := strings.Count(out[i], "::"), strings.Count(out[j], "::")
		if ci != cj {
			return ci > cj
		}
		return out[i] < out[j]
	})
	return out
}

// resolve turns a constant as written into the class it names and that
// class's file, trying the file's own namespaces before the top level, as
// Ruby does; ::Foo is looked for only at the top level. Foo::BAR names
// Foo: a trailing segment that is not a class is dropped until what is
// left is one.
func (ci *codeIndex) resolve(name string, nss []string) (string, string) {
	if strings.HasPrefix(name, "::") {
		name, nss = name[2:], nil
	}
	segs := strings.Split(name, "::")
	for k := len(segs); k >= 1; k-- {
		cand := strings.Join(segs[:k], "::")
		for _, ns := range nss {
			q := ns + "::" + cand
			if p := ci.canonical(q); p != "" {
				return q, p
			}
		}
		if p := ci.canonical(cand); p != "" {
			return cand, p
		}
	}
	return "", ""
}

// fileRefs is the project classes a file references, by qualified name,
// leaving out those it defines or opens itself.
func (ci *codeIndex) fileRefs(path string, src []byte) []string {
	var consts []string
	switch filepath.Ext(path) {
	case ".rb", ".rake":
		consts = rubyConstants(src)
	case ".erb":
		consts = erbConstants(src)
	default:
		return nil
	}
	nss := ci.namespaces(path)
	// A class the file opens itself, or a namespace it opens it in, is a
	// declaration, not a dependency: a test reopening BoardTemplate, or
	// every file under module Reports, does not use them by doing so.
	seen := map[string]bool{}
	for _, ns := range nss {
		seen[ns] = true
	}
	var out []string
	for _, c := range consts {
		q, p := ci.resolve(c, nss)
		if q == "" || p == path || seen[q] {
			continue
		}
		seen[q] = true
		out = append(out, q)
	}
	sort.Strings(out)
	return out
}

// isIdent reports whether c can be part of a Ruby identifier.
func isIdent(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

var associationLine = regexp.MustCompile(`(?m)^\s*(has_many|has_one|belongs_to|has_and_belongs_to_many)\s+:(\w+)([^\n]*)`)
var classNameOption = regexp.MustCompile(`class_name:\s*["']:{0,2}([A-Z][\w:]*)["']`)

// rubyConstants returns every constant written in Ruby source, as written
// (Foo, Foo::Bar, ::Foo), plus the classes its associations name.
//
// It is a scanner, not a parser: comments and string contents are skipped
// so prose ("Project not found") is not read as a reference, string
// interpolation is read as code, and everything else is taken at face
// value. A heredoc is read as code; its capitalised words resolve to no
// class and fall away.
func rubyConstants(src []byte) []string {
	var out []string
	scanRuby(src, &out)
	for _, m := range associationLine.FindAllSubmatch(src, -1) {
		if cn := classNameOption.FindSubmatch(m[3]); cn != nil {
			out = append(out, string(cn[1]))
			continue
		}
		name := string(m[2])
		if string(m[1]) == "has_many" || string(m[1]) == "has_and_belongs_to_many" {
			name = singularize(name)
		}
		out = append(out, camelize(name))
	}
	return out
}

func scanRuby(src []byte, out *[]string) {
	n := len(src)
	lineStart := true
	for i := 0; i < n; {
		c := src[i]
		if lineStart && c == '=' && hasPrefixAt(src, i, "=begin") {
			end := indexFrom(src, i, "\n=end")
			if end < 0 {
				return
			}
			i = end + len("\n=end")
			continue
		}
		lineStart = c == '\n'
		switch {
		case c == '#':
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '"' || c == '`':
			i = skipString(src, i+1, c, true, out)
		case c == '\'':
			i = skipString(src, i+1, c, false, out)
		case c >= 'A' && c <= 'Z' && (i == 0 || (!isIdent(src[i-1]) && src[i-1] != '@' && src[i-1] != '$' && !(src[i-1] == ':' && (i < 2 || src[i-2] != ':')))):
			j := i
			for {
				for j < n && isIdent(src[j]) {
					j++
				}
				if j+2 < n && src[j] == ':' && src[j+1] == ':' && src[j+2] >= 'A' && src[j+2] <= 'Z' {
					j += 2
					continue
				}
				break
			}
			// A leading :: names the top level, so it is kept.
			start := i
			if i >= 2 && src[i-1] == ':' && src[i-2] == ':' && (i < 3 || !isIdent(src[i-3])) {
				start = i - 2
			}
			// "Foo:" is a hash key or keyword argument, not a constant.
			if !(j < n && src[j] == ':' && (j+1 >= n || src[j+1] != ':')) {
				*out = append(*out, string(src[start:j]))
			}
			i = j
		case isIdent(c):
			for i < n && isIdent(src[i]) {
				i++
			}
		default:
			i++
		}
	}
}

// skipString moves past a string literal that opened just before i and
// returns the index after its closing quote. In an interpolating string the
// code inside #{...} is scanned for constants.
func skipString(src []byte, i int, quote byte, interpolates bool, out *[]string) int {
	n := len(src)
	for i < n {
		c := src[i]
		switch {
		case c == '\\':
			i += 2
		case c == quote:
			return i + 1
		case interpolates && c == '#' && i+1 < n && src[i+1] == '{':
			depth, j := 1, i+2
			for j < n && depth > 0 {
				switch src[j] {
				case '{':
					depth++
				case '}':
					depth--
				}
				j++
			}
			end := j - 1
			if end < i+2 {
				end = i + 2
			}
			scanRuby(src[i+2:end], out)
			i = j
		default:
			i++
		}
	}
	return n
}

// erbConstants scans only the Ruby inside <% %> tags; the page text around
// them is prose.
func erbConstants(src []byte) []string {
	var out []string
	s := string(src)
	for {
		start := strings.Index(s, "<%")
		if start < 0 {
			break
		}
		s = s[start+2:]
		end := strings.Index(s, "%>")
		if end < 0 {
			end = len(s)
		}
		code := s[:end]
		if strings.HasPrefix(code, "#") { // an ERB comment
			code = ""
		}
		out = append(out, rubyConstants([]byte(code))...)
		if end == len(s) {
			break
		}
		s = s[end+2:]
	}
	return out
}

func hasPrefixAt(b []byte, i int, p string) bool {
	return len(b)-i >= len(p) && string(b[i:i+len(p)]) == p
}

func indexFrom(b []byte, i int, p string) int {
	j := strings.Index(string(b[i:]), p)
	if j < 0 {
		return -1
	}
	return i + j
}

// underscore is ActiveSupport's String#underscore, which Zeitwerk uses to
// turn a constant into its file: Projects::PDFExport -> projects/pdf_export.
func underscore(q string) string {
	var b strings.Builder
	parts := strings.Split(q, "::")
	for k, part := range parts {
		if k > 0 {
			b.WriteByte('/')
		}
		for i := 0; i < len(part); i++ {
			c := part[i]
			if c >= 'A' && c <= 'Z' {
				if i > 0 {
					prev := part[i-1]
					nextLower := i+1 < len(part) && part[i+1] >= 'a' && part[i+1] <= 'z'
					if prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9' || (prev >= 'A' && prev <= 'Z' && nextLower) {
						b.WriteByte('_')
					}
				}
				b.WriteByte(c + 'a' - 'A')
				continue
			}
			b.WriteByte(c)
		}
	}
	return b.String()
}

// camelize turns an association name into a class name: board_template ->
// BoardTemplate.
func camelize(s string) string {
	var b strings.Builder
	up := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' {
			up = true
			continue
		}
		if up && c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		up = false
		b.WriteByte(c)
	}
	return b.String()
}

// singularize covers the plurals association names use. A miss costs one
// link: the result has to resolve to a real class to count.
func singularize(s string) string {
	switch {
	case strings.HasSuffix(s, "ies"):
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "sses"), strings.HasSuffix(s, "ches"), strings.HasSuffix(s, "shes"), strings.HasSuffix(s, "xes"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "ss"):
		return s
	case strings.HasSuffix(s, "s"):
		return s[:len(s)-1]
	}
	return s
}

func ensureCodeTables(db *sql.DB) error {
	_, err := db.Exec(codeRefsSchema)
	return err
}

// codeSources is every file whose references are cached: each .rb file the
// index holds a class or method from, and every file a map names (which
// brings in the ERB views maps hold).
func codeSources(db *sql.DB, idx *index.IndexFile) ([]string, error) {
	set := map[string]bool{}
	for _, s := range idx.Symbols {
		if filepath.Ext(s.Path) == ".rb" {
			set[s.Path] = true
		}
	}
	rows, err := db.Query("SELECT DISTINCT path FROM members WHERE fingerprint <> ''")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		switch filepath.Ext(p) {
		case ".rb", ".erb", ".rake":
			set[p] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// RefreshCodeRefs rebuilds the code reference cache against idx when it was
// built against an older index, and returns how many files it read (0 when
// the cache was current). `rts index` calls it after writing a new index, so
// a session usually finds the cache ready; a touchpoints call that finds it
// behind rebuilds it itself.
func RefreshCodeRefs(db *sql.DB, projectRoot string, idx *index.IndexFile) (int, error) {
	if idx == nil {
		return 0, nil
	}
	if err := ensureCodeTables(db); err != nil {
		return 0, err
	}
	stamp := indexStamp(idx)
	if current, err := codeStamp(db); err != nil || current >= stamp {
		return 0, err
	}

	sources, err := codeSources(db, idx)
	if err != nil {
		return 0, err
	}
	ci := codeIndexOf(idx)

	// Reading and scanning is the cost (about 11,000 files in steroidd), and
	// it is independent per file.
	refs := make([][]string, len(sources))
	var wg sync.WaitGroup
	next := make(chan int)
	workers := runtime.GOMAXPROCS(0)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				data, err := os.ReadFile(filepath.Join(projectRoot, sources[i]))
				if err != nil {
					continue
				}
				refs[i] = ci.fileRefs(sources[i], data)
			}
		}()
	}
	for i := range sources {
		next <- i
	}
	close(next)
	wg.Wait()

	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// Another session may have rebuilt it while this one was reading.
	var current string
	_ = tx.QueryRow("SELECT value FROM code_meta WHERE key = 'stamp'").Scan(&current)
	if current >= stamp {
		return 0, nil
	}
	if _, err := tx.Exec("DELETE FROM code_refs WHERE origin = ?", codeOrigin); err != nil {
		return 0, err
	}
	ins, err := tx.Prepare("INSERT OR IGNORE INTO code_refs (path, ref, origin) VALUES (?, ?, ?)")
	if err != nil {
		return 0, err
	}
	defer func() { _ = ins.Close() }()
	for i, path := range sources {
		for _, r := range refs[i] {
			if _, err := ins.Exec(path, r, codeOrigin); err != nil {
				return 0, err
			}
		}
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO code_meta (key, value) VALUES ('stamp', ?), ('built_at', ?)",
		stamp, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return 0, err
	}
	return len(sources), tx.Commit()
}

func codeStamp(db *sql.DB) (string, error) {
	var s string
	err := db.QueryRow("SELECT value FROM code_meta WHERE key = 'stamp'").Scan(&s)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return s, err
}
