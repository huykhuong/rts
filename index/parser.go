// Package index builds and queries a symbol index for a Rails codebase.
//
// The parser walks Ruby source line by line, tracking the enclosing
// class/module stack so methods can be reported as User#calculate_metrics
// rather than a bare "calculate_metrics". This is a pattern-based parser
// (same style as the skeletonizer), not a full Ruby parser — it handles
// the common Rails cases and intentionally trades edge-case correctness
// for simplicity.
package index

import (
	"bufio"
	"bytes"
	"path/filepath"
	"regexp"
	"strings"
)

// Symbol describes one indexed definition. Fields are shaped to be
// serialized directly to JSON as .rts/symbols.json.
type Symbol struct {
	Name string `json:"name"` // "calculate_metrics"
	// Kind is one of "class", "module", "method", "class_method", "scope",
	// "constant", "association" (has_many and friends), "attribute"
	// (attr_* and `attribute`), "delegate", "alias" (alias_method, or a
	// constant naming another class), "column" (db/schema.rb),
	// or a script kind (see ParseTypeScript).
	Kind string `json:"kind"`
	Path string `json:"path"` // "app/services/metrics.rb"
	Line int    `json:"line"` // 1-indexed
	// Container is the full name of what encloses the definition, outermost
	// first: "Projects::Reports" for a class inside `module Projects` and
	// `module Reports`. A column's container is its table. "" at top level.
	Container string `json:"container"`
}

// Regexes for symbol detection. All are anchored to the trimmed line
// (leading whitespace already stripped), so they only match definitions,
// not references to a name inside a method body.
var (
	// class Foo, class Foo < Bar, class Foo::Bar
	classPattern = regexp.MustCompile(`^class\s+([A-Z][A-Za-z0-9_:]*)`)

	// class << self opens a block whose defs are class methods.
	singletonPattern = regexp.MustCompile(`^class\s*<<\s*self\b`)

	// module Foo, module Foo::Bar
	modulePattern = regexp.MustCompile(`^module\s+([A-Z][A-Za-z0-9_:]*)`)

	// def foo, def foo(args), def foo?, def foo=, def self.foo. The rest of
	// the line is kept to tell an endless `def foo = expr` from one that
	// opens a block.
	defPattern = regexp.MustCompile(`^def\s+(self\.)?([A-Za-z_][A-Za-z0-9_]*[?!=]?)(.*)$`)

	// scope :active, -> { ... }
	scopePattern = regexp.MustCompile(`^scope\s*\(?\s*:([a-z_][A-Za-z0-9_]*[?!=]?)`)

	// FOO = ..., Value = Data.define(...), Pdf::RenderedHtml = Data.define(...).
	// The character after = rules out ==, =~ and =>.
	constantPattern = regexp.MustCompile(`^((?:[A-Z][A-Za-z0-9_]*::)*[A-Z][A-Za-z0-9_]*)\s*=(?:[^=~>]|$)\s*(.*)$`)

	// The value of a constant that only names another: A::B, ::A, A::B.freeze.
	constantPath = regexp.MustCompile(`^(?:::)?[A-Z][A-Za-z0-9_]*(?:::[A-Z][A-Za-z0-9_]*)*(?:\.freeze)?\s*(?:#.*)?$`)

	// has_many :pages, belongs_to :report ...
	associationPattern = regexp.MustCompile(`^(?:has_many|has_one|belongs_to|has_and_belongs_to_many)\s*\(?\s*:([a-z_][A-Za-z0-9_]*)`)

	// attr_accessor :a, :b and the Rails variants; every leading symbol is a name.
	attrPattern = regexp.MustCompile(`^(?:attr_reader|attr_writer|attr_accessor|attr|cattr_reader|cattr_writer|cattr_accessor|mattr_reader|mattr_writer|mattr_accessor|thread_mattr_accessor|thread_cattr_accessor|class_attribute)\s*\(?\s*(:.*)$`)

	// attribute :status, :string, default: ... — only the first symbol is a name.
	attributePattern = regexp.MustCompile(`^attribute\s*\(?\s*:([a-z_][A-Za-z0-9_]*[?!]?)`)

	// delegate :a, :b, to: :target, prefix: ...
	delegatePattern = regexp.MustCompile(`^delegate\s*\(?\s*(:.*)$`)
	delegateTo      = regexp.MustCompile(`\bto:\s*:?([A-Za-z_@][A-Za-z0-9_]*)`)
	delegatePrefix  = regexp.MustCompile(`\bprefix:\s*(?:true|:([A-Za-z_][A-Za-z0-9_]*))`)

	// alias_method :new, :old and alias new old
	aliasMethodPattern = regexp.MustCompile(`^alias_method\s*\(?\s*[:"']([A-Za-z_][A-Za-z0-9_]*[?!=]?)`)
	aliasPattern       = regexp.MustCompile(`^alias\s+:?([A-Za-z_][A-Za-z0-9_]*[?!=]?)\s`)

	// define_method(:name) with a literal name; an interpolated one is skipped.
	defineMethodPattern = regexp.MustCompile(`(?:^|\.)define_method\s*\(?\s*[:"']([A-Za-z_][A-Za-z0-9_]*[?!=]?)["']?(?:\s|\)|,|$)`)

	// A leading :symbol in a list ("a, :b, to: :c" stops at the keyword).
	leadingSymbol = regexp.MustCompile(`^:([A-Za-z_][A-Za-z0-9_]*[?!=]?)\s*,?\s*`)

	// x = if ..., x = case ..., x ||= begin ...: an assignment whose value
	// is a block-opening keyword, which the prefix check cannot see.
	assignedBlock = regexp.MustCompile(`=\s*(?:if|unless|case|begin|while|until)(?:\s|$)`)

	// <<~SQL, <<-EOS, <<~'TEXT': the body runs to a line holding only the tag.
	heredocPattern = regexp.MustCompile(`<<[~-]?(['"]?)([A-Za-z_][A-Za-z0-9_]*)['"]?`)
)

// rubyParser holds the nesting state ParseFile threads through a file.
type rubyParser struct {
	path    string
	symbols []Symbol

	// depth counts every open block (class, def, if, do…). Each container
	// and each `class << self` remembers the depth it opened at, so the
	// `end` that brings depth back there closes it.
	depth           int
	containers      []string
	containerDepths []int
	singletonDepths []int
}

func (p *rubyParser) container() string {
	return strings.Join(p.containers, "::")
}

func (p *rubyParser) add(name, kind string, line int) {
	p.symbols = append(p.symbols, Symbol{Name: name, Kind: kind, Path: p.path, Line: line, Container: p.container()})
}

func (p *rubyParser) openContainer(name string) {
	p.containers = append(p.containers, name)
	p.containerDepths = append(p.containerDepths, p.depth)
	p.depth++
}

func (p *rubyParser) inSingleton() bool {
	return len(p.singletonDepths) > 0
}

func (p *rubyParser) closeBlock() {
	if p.depth == 0 {
		return // an `end` the parser never saw open; do not drift below zero
	}
	p.depth--
	if n := len(p.containerDepths); n > 0 && p.depth == p.containerDepths[n-1] {
		p.containers = p.containers[:n-1]
		p.containerDepths = p.containerDepths[:n-1]
	}
	if n := len(p.singletonDepths); n > 0 && p.depth == p.singletonDepths[n-1] {
		p.singletonDepths = p.singletonDepths[:n-1]
	}
}

// ParseFile extracts every symbol defined in the given Ruby source.
// The path is used only to populate the Path field on each Symbol.
func ParseFile(path string, source []byte) []Symbol {
	p := &rubyParser{path: path}

	scanner := bufio.NewScanner(bytes.NewReader(source))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	heredoc := ""           // the tag that ends the heredoc being skipped
	inBlockComment := false // between =begin and =end

	lineNum := 0
	for scanner.Scan() {
		lineNum++
		raw := scanner.Text()
		trimmed := strings.TrimSpace(raw)

		// A heredoc's body is text, not code: a line in it reading `end` or
		// `if ...` must not move the nesting.
		if heredoc != "" {
			if trimmed == heredoc {
				heredoc = ""
			}
			continue
		}
		if inBlockComment {
			if strings.HasPrefix(raw, "=end") {
				inBlockComment = false
			}
			continue
		}
		if strings.HasPrefix(raw, "=begin") {
			inBlockComment = true
			continue
		}
		if trimmed == "__END__" {
			break
		}

		// Skip empty lines and comments — they never define symbols and
		// they never change nesting depth.
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.Contains(trimmed, "<<") {
			// no heredoc starts here
		} else if m := heredocPattern.FindStringSubmatchIndex(trimmed); m != nil && strings.Count(trimmed[:m[0]], `"`)%2 == 0 {
			// A << inside a string literal ("sed <<'EOF' | sh") starts nothing.
			heredoc = trimmed[m[4]:m[5]]
		}

		p.parseLine(trimmed, lineNum)
	}

	if strings.HasSuffix(filepath.ToSlash(path), "db/schema.rb") {
		p.symbols = append(p.symbols, parseSchemaColumns(path, source)...)
	}
	return p.symbols
}

// firstWord is a line's leading identifier: "def" in "def foo(x)",
// "has_many" in "has_many(:pages)". Most lines are not declarations, and
// telling them apart by one word costs far less than trying every pattern.
func firstWord(trimmed string) string {
	for i := 0; i < len(trimmed); i++ {
		switch trimmed[i] {
		case ' ', '\t', '(', ';':
			return trimmed[:i]
		}
	}
	return trimmed
}

func (p *rubyParser) parseLine(trimmed string, lineNum int) {
	oneLiner := endsWithEnd(trimmed)
	word := firstWord(trimmed)

	// `private def foo` is still a def.
	switch word {
	case "private", "protected", "public", "private_class_method", "module_function", "memoize":
		if rest := strings.TrimLeft(trimmed[len(word):], " \t"); strings.HasPrefix(rest, "def ") {
			trimmed, word = rest, "def"
		}
	}

	switch word {
	case "class":
		if singletonPattern.MatchString(trimmed) {
			if !oneLiner {
				p.singletonDepths = append(p.singletonDepths, p.depth)
				p.depth++
			}
			return
		}
		if m := classPattern.FindStringSubmatch(trimmed); m != nil {
			p.add(m[1], "class", lineNum)
			if !oneLiner {
				p.openContainer(m[1])
			}
			return
		}

	case "module":
		if m := modulePattern.FindStringSubmatch(trimmed); m != nil {
			p.add(m[1], "module", lineNum)
			if !oneLiner {
				p.openContainer(m[1])
			}
			return
		}

	case "def":
		if m := defPattern.FindStringSubmatch(trimmed); m != nil && !strings.HasPrefix(m[3], ".") {
			kind := "method"
			if m[1] != "" || p.inSingleton() {
				kind = "class_method"
			}
			p.add(m[2], kind, lineNum)
			if endlessDef(m[3]) {
				return
			}
		}
		// Every def opens a block, named or not (`def ==(other)`), unless
		// it closes on the same line.
		if !oneLiner {
			p.depth++
		}
		return

	case "scope":
		if m := scopePattern.FindStringSubmatch(trimmed); m != nil {
			p.add(m[1], "scope", lineNum)
		}

	case "has_many", "has_one", "belongs_to", "has_and_belongs_to_many":
		if m := associationPattern.FindStringSubmatch(trimmed); m != nil {
			p.add(m[1], "association", lineNum)
		}

	case "attr_reader", "attr_writer", "attr_accessor", "attr", "cattr_reader", "cattr_writer", "cattr_accessor",
		"mattr_reader", "mattr_writer", "mattr_accessor", "thread_mattr_accessor", "thread_cattr_accessor", "class_attribute":
		if m := attrPattern.FindStringSubmatch(trimmed); m != nil {
			for _, name := range leadingSymbols(m[1]) {
				p.add(name, "attribute", lineNum)
			}
		}

	case "attribute":
		if m := attributePattern.FindStringSubmatch(trimmed); m != nil {
			p.add(m[1], "attribute", lineNum)
		}

	case "delegate":
		if m := delegatePattern.FindStringSubmatch(trimmed); m != nil {
			prefix := ""
			if pm := delegatePrefix.FindStringSubmatch(m[1]); pm != nil {
				prefix = pm[1]
				if prefix == "" {
					if tm := delegateTo.FindStringSubmatch(m[1]); tm != nil {
						prefix = strings.TrimLeft(tm[1], "@")
					}
				}
				if prefix != "" {
					prefix += "_"
				}
			}
			for _, name := range leadingSymbols(m[1]) {
				p.add(prefix+name, "delegate", lineNum)
			}
		}

	case "alias_method":
		if m := aliasMethodPattern.FindStringSubmatch(trimmed); m != nil {
			p.add(m[1], "alias", lineNum)
		}

	case "alias":
		if m := aliasPattern.FindStringSubmatch(trimmed); m != nil {
			p.add(m[1], "alias", lineNum)
		}

	case "class_methods":
		if trimmed == "class_methods do" {
			// ActiveSupport::Concern: defs in here are class methods.
			p.singletonDepths = append(p.singletonDepths, p.depth)
			p.depth++
			return
		}

	default:
		if strings.Contains(trimmed, "define_method") {
			if m := defineMethodPattern.FindStringSubmatch(trimmed); m != nil {
				kind := "method"
				if p.inSingleton() {
					kind = "class_method"
				}
				p.add(m[1], kind, lineNum)
			}
		} else if c := trimmed[0]; c >= 'A' && c <= 'Z' {
			if m := constantPattern.FindStringSubmatch(trimmed); m != nil {
				kind := "constant"
				rhs := m[2]
				switch {
				case strings.HasPrefix(rhs, "Data.define"), strings.HasPrefix(rhs, "Struct.new"), strings.HasPrefix(rhs, "Class.new"):
					kind = "class"
				case strings.HasPrefix(rhs, "Module.new"):
					kind = "module"
				case constantPath.MatchString(rhs):
					// Overrides = FullPageVisual::OssFacts::Overrides: another
					// name for a class defined elsewhere.
					kind = "alias"
				}
				p.add(m[1], kind, lineNum)
				// `Point = Struct.new(:x, :y) do ... end`: the block is the
				// class body, so the methods in it belong to Point.
				if kind != "constant" && opensBlock(trimmed) && !oneLiner {
					p.openContainer(m[1])
					return
				}
			}
		}
	}

	// ---- Nesting tracking for every line that did not open a container ----

	// `end.each do |x|` closes one block and opens the next, in that order.
	if startsWithEnd(trimmed) {
		p.closeBlock()
	}
	if opensBlock(trimmed) && !oneLiner {
		p.depth++
	}
}

// endsWithEnd reports whether a line also closes what it opens:
// `def a; 1; end`, `class E < StandardError; end`, `if x then y end`.
func endsWithEnd(trimmed string) bool {
	if !strings.HasSuffix(trimmed, "end") {
		return false
	}
	if len(trimmed) == 3 {
		return true
	}
	c := trimmed[len(trimmed)-4]
	return c == ';' || c == ' ' || c == '\t'
}

// endlessDef reports whether what follows a def's name makes it a one-line
// endless method (`def label = "x"`, `def total(a, b) = a + b`), which opens
// no block and has no `end`.
func endlessDef(rest string) bool {
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, "(") {
		depth := 0
		closed := -1
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					closed = i
				}
			}
			if closed >= 0 {
				break
			}
		}
		if closed < 0 {
			return false // parameters run onto the next line
		}
		rest = strings.TrimSpace(rest[closed+1:])
	}
	return strings.HasPrefix(rest, "=") && !strings.HasPrefix(rest, "==") && !strings.HasPrefix(rest, "=~")
}

// leadingSymbols reads the :a, :b, :c a declaration starts with, stopping at
// the first thing that is not a symbol (a keyword option like `to:`).
func leadingSymbols(list string) []string {
	var names []string
	for {
		m := leadingSymbol.FindStringSubmatch(list)
		if m == nil {
			return names
		}
		names = append(names, m[1])
		list = list[len(m[0]):]
	}
}

// startsWithEnd reports whether a line closes a block: `end`, `end.compact`,
// `end)`, `end if x` — but not `end_date = ...`.
func startsWithEnd(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "end") {
		return false
	}
	if len(trimmed) == 3 {
		return true
	}
	c := trimmed[3]
	return !(c == '_' || c == '?' || c == '!' || c == ':' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'))
}

// opensBlock reports whether a line starts a block that will need a
// matching `end`. Kept in sync with the extractor's blockOpeners list
// (rescue/else/when/ensure are continuations, not new blocks).
func opensBlock(trimmed string) bool {
	openers := []string{"if", "unless", "while", "until", "for", "begin", "case", "do"}
	for _, kw := range openers {
		if trimmed == kw || strings.HasPrefix(trimmed, kw+" ") ||
			strings.HasPrefix(trimmed, kw+"(") {
			return true
		}
	}
	// do-block at end of line: "items.each do |x|" or "3.times do"
	if strings.HasSuffix(trimmed, " do") || strings.Contains(trimmed, " do |") {
		return true
	}
	if strings.IndexByte(trimmed, '=') < 0 {
		return false
	}
	return assignedBlock.MatchString(trimmed)
}

var (
	// create_table "images", force: :cascade do |t|
	createTablePattern = regexp.MustCompile(`^create_table\s+"([^"]+)"`)
	// t.string "html_slide", t.references "project"
	columnPattern = regexp.MustCompile(`^t\.([a-z_]+)\s+"([^"]+)"`)
)

// parseSchemaColumns indexes the columns db/schema.rb declares, each under
// its table, as kind "column". Rails turns every column into reader and
// writer methods no def spells out, and they are among the names a session
// looks up and the parser could not otherwise see.
func parseSchemaColumns(path string, source []byte) []Symbol {
	var symbols []Symbol
	table := ""
	scanner := bufio.NewScanner(bytes.NewReader(source))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		trimmed := strings.TrimSpace(scanner.Text())
		if m := createTablePattern.FindStringSubmatch(trimmed); m != nil {
			table = m[1]
			continue
		}
		if trimmed == "end" {
			table = ""
			continue
		}
		if table == "" {
			continue
		}
		if m := columnPattern.FindStringSubmatch(trimmed); m != nil && m[1] != "index" && m[1] != "check_constraint" {
			name := m[2]
			if m[1] == "references" || m[1] == "belongs_to" {
				name += "_id"
			}
			symbols = append(symbols, Symbol{Name: name, Kind: "column", Path: path, Line: lineNum, Container: table})
		}
	}
	return symbols
}
