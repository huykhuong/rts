package hook

import "strings"

// shellCommand is one simple command out of a Bash command line: its words
// after quote removal, with redirections taken out and recorded apart.
type shellCommand struct {
	words []string

	// pipeline numbers the pipelines of a command line in order; stage is
	// the command's place within its pipeline, 0 for the first.
	pipeline int
	stage    int

	// stdin says the command reads a pipe, a heredoc or a here-string
	// rather than a terminal, so a grep or rg given no path searches that.
	stdin bool

	// heredoc is the body of a `<<` heredoc fed to the command.
	heredoc string

	// stdout is where a `>` or `>>` sends the command's output, "" when it
	// reaches the session.
	stdout string

	// inputs are the files `<` feeds the command.
	inputs []string
}

// Inside a word, a substituted command's output is unknown and is marked
// with unknownMark; a `$` that single quotes kept literal is marked with
// literalDollar so variable expansion leaves it alone.
const (
	unknownMark   = "\x00"
	literalDollar = "\x01"
)

type pendingHeredoc struct {
	cmd   *shellCommand
	delim string
	strip bool
}

type shellLexer struct {
	src      string
	i        int
	out      *[]*shellCommand
	pipeline *int

	cur      *shellCommand
	word     strings.Builder
	inWord   bool
	redirect string
	pending  []pendingHeredoc
}

// parseShell splits a Bash command line into its simple commands. It is a
// reader of real usage, not a shell: it follows quotes, escapes, pipes,
// lists, redirections, heredocs, here-strings and command and process
// substitution (whose commands come out as pipelines of their own), and
// gives up quietly on anything stranger, which can only make a command
// look less like a read.
func parseShell(src string) []*shellCommand {
	var out []*shellCommand
	pipeline := 0
	lexShell(src, &out, &pipeline)
	return out
}

func lexShell(src string, out *[]*shellCommand, pipeline *int) {
	l := &shellLexer{src: src, out: out, pipeline: pipeline}
	l.cur = &shellCommand{pipeline: *pipeline}
	l.run()
	l.endCommand(false)
	*pipeline++
}

func (l *shellLexer) run() {
	for l.i < len(l.src) {
		c := l.src[l.i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			l.endWord()
			l.i++
		case c == '\n':
			l.endCommand(false)
			l.i++
			l.readHeredocs()
		case c == ';':
			l.endCommand(false)
			l.i++
			if l.peek(";") || l.peek("&") {
				l.i++
			}
		case c == '&':
			switch {
			case l.peek("&&"):
				l.endCommand(false)
				l.i += 2
			case l.peek("&>"):
				l.endWord()
				l.i += 2
				if l.peek(">") {
					l.i++
				}
				l.redirect = ">"
			default:
				l.endCommand(false)
				l.i++
			}
		case c == '|':
			switch {
			case l.peek("||"):
				l.endCommand(false)
				l.i += 2
			case l.peek("|&"):
				l.endCommand(true)
				l.i += 2
			default:
				l.endCommand(true)
				l.i++
			}
		case c == '>':
			l.lexOutputRedirect()
		case c == '<':
			l.lexInputRedirect()
		case c == '(' || c == ')':
			l.endCommand(false)
			l.i++
		case c == '#' && !l.inWord:
			for l.i < len(l.src) && l.src[l.i] != '\n' {
				l.i++
			}
		case c == '\\':
			if l.i+1 < len(l.src) {
				if l.src[l.i+1] != '\n' {
					l.add(string(l.src[l.i+1]))
				}
				l.i += 2
			} else {
				l.i++
			}
		case c == '\'':
			end := strings.IndexByte(l.src[l.i+1:], '\'')
			if end < 0 {
				end = len(l.src) - l.i - 1
			}
			l.add(strings.ReplaceAll(l.src[l.i+1:l.i+1+end], "$", literalDollar))
			l.i += end + 2
		case c == '"':
			l.lexDoubleQuoted()
		case c == '$' && l.peek("$(("):
			end := matchingParen(l.src, l.i+1)
			l.add(unknownMark)
			l.i = end + 1
		case c == '$' && l.peek("$("):
			l.substitute(l.i+2, matchingParen(l.src, l.i+1))
		case c == '`':
			l.backtick()
		default:
			l.add(string(c))
			l.i++
		}
	}
}

func (l *shellLexer) peek(s string) bool { return strings.HasPrefix(l.src[l.i:], s) }

func (l *shellLexer) add(s string) {
	l.word.WriteString(s)
	l.inWord = true
}

// substitute lexes src[from:end] as commands of their own and leaves an
// unknown value in the word being built.
func (l *shellLexer) substitute(from, end int) {
	if end > len(l.src) {
		end = len(l.src)
	}
	if from < end {
		lexShell(l.src[from:end], l.out, l.pipeline)
	}
	l.add(unknownMark)
	l.i = end + 1
}

func (l *shellLexer) backtick() {
	end := l.i + 1
	for end < len(l.src) && l.src[end] != '`' {
		if l.src[end] == '\\' {
			end++
		}
		end++
	}
	l.substitute(l.i+1, end)
}

func (l *shellLexer) lexDoubleQuoted() {
	l.inWord = true
	l.i++
	for l.i < len(l.src) && l.src[l.i] != '"' {
		switch {
		case l.src[l.i] == '\\' && l.i+1 < len(l.src):
			l.word.WriteByte(l.src[l.i+1])
			l.i += 2
		case l.peek("$(("):
			l.word.WriteString(unknownMark)
			l.i = matchingParen(l.src, l.i+1) + 1
		case l.peek("$("):
			l.substitute(l.i+2, matchingParen(l.src, l.i+1))
		case l.src[l.i] == '`':
			l.backtick()
		default:
			l.word.WriteByte(l.src[l.i])
			l.i++
		}
	}
	l.i++
}

func (l *shellLexer) lexOutputRedirect() {
	fd := ""
	if l.inWord && isDigits(l.word.String()) {
		fd = l.word.String()
		l.word.Reset()
		l.inWord = false
	}
	l.endWord()
	l.i++
	if l.peek(">") || l.peek("|") {
		l.i++
	}
	if l.peek("(") {
		l.substitute(l.i+1, matchingParen(l.src, l.i))
		l.word.Reset()
		l.inWord = false
		return
	}
	if l.peek("&") {
		// A duplication like 2>&1 names a descriptor, not a file.
		l.i++
		for l.i < len(l.src) && (l.src[l.i] >= '0' && l.src[l.i] <= '9' || l.src[l.i] == '-') {
			l.i++
		}
		return
	}
	if fd == "" || fd == "1" {
		l.redirect = ">"
	} else {
		l.redirect = "ignore"
	}
}

func (l *shellLexer) lexInputRedirect() {
	if l.inWord && isDigits(l.word.String()) {
		l.word.Reset()
		l.inWord = false
	}
	l.endWord()
	switch {
	case l.peek("<<<"):
		l.i += 3
		l.cur.stdin = true
		l.redirect = "ignore"
	case l.peek("<<"):
		l.i += 2
		strip := false
		if l.peek("-") {
			strip = true
			l.i++
		}
		for l.i < len(l.src) && (l.src[l.i] == ' ' || l.src[l.i] == '\t') {
			l.i++
		}
		start := l.i
		for l.i < len(l.src) && !strings.ContainsRune(" \t\n;|&<>()", rune(l.src[l.i])) {
			l.i++
		}
		delim := strings.NewReplacer(`'`, "", `"`, "", `\`, "").Replace(l.src[start:l.i])
		l.cur.stdin = true
		if delim != "" {
			l.pending = append(l.pending, pendingHeredoc{cmd: l.cur, delim: delim, strip: strip})
		}
	case l.peek("<("):
		l.substitute(l.i+2, matchingParen(l.src, l.i+1))
		l.word.Reset()
		l.inWord = false
	default:
		l.i++
		if l.peek("&") {
			l.i++
			return
		}
		l.cur.stdin = true
		l.redirect = "<"
	}
}

// readHeredocs consumes the bodies of the heredocs opened on the line just
// ended, each up to its delimiter line.
func (l *shellLexer) readHeredocs() {
	for _, h := range l.pending {
		var body strings.Builder
		for l.i < len(l.src) {
			end := strings.IndexByte(l.src[l.i:], '\n')
			var line string
			if end < 0 {
				line = l.src[l.i:]
				l.i = len(l.src)
			} else {
				line = l.src[l.i : l.i+end]
				l.i += end + 1
			}
			check := line
			if h.strip {
				check = strings.TrimLeft(line, "\t")
			}
			if strings.TrimRight(check, " \r") == h.delim {
				break
			}
			body.WriteString(line)
			body.WriteByte('\n')
		}
		h.cmd.heredoc += body.String()
	}
	l.pending = nil
}

func (l *shellLexer) endWord() {
	if !l.inWord {
		return
	}
	w := l.word.String()
	l.word.Reset()
	l.inWord = false

	switch l.redirect {
	case "":
		l.cur.words = append(l.cur.words, w)
	case ">":
		l.cur.stdout = w
	case "<":
		l.cur.inputs = append(l.cur.inputs, w)
	}
	l.redirect = ""
}

// endCommand closes the current command. piped says a `|` follows, so the
// next command reads this one's output in the same pipeline.
func (l *shellLexer) endCommand(piped bool) {
	l.endWord()
	l.redirect = ""
	c := l.cur
	if len(c.words) > 0 || c.stdout != "" || len(c.inputs) > 0 || c.heredoc != "" || len(l.pending) > 0 {
		*l.out = append(*l.out, c)
	}
	next := &shellCommand{}
	if piped {
		next.pipeline = c.pipeline
		next.stage = c.stage + 1
		next.stdin = true
	} else {
		*l.pipeline++
		next.pipeline = *l.pipeline
	}
	l.cur = next
}

// matchingParen returns the index of the `)` closing the `(` at open,
// skipping quoted text and nested parentheses, or len(s) when there is none.
func matchingParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\'':
			if end := strings.IndexByte(s[i+1:], '\''); end >= 0 {
				i += end + 1
			}
		case '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(s)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
