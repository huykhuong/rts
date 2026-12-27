package hook

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"rts/index"
)

// searchDenyMessage answers a Bash search of project code.
const searchDenyMessage = "Bash search of project code is disabled for this project. " +
	"Use search_text (a regex; path and glob narrow it), or find_symbol for a definition, " +
	"then view_file with offset and limit to read around a hit."

// What one command does, as far as the hook cares.
type effect int

const (
	// neutral prints nothing from project code and changes nothing.
	neutral effect = iota
	// readsCode prints project code, as cat or sed -n does.
	readsCode
	// searchesCode prints lines of project code that match, as grep does.
	searchesCode
	// action does anything else: runs tests or the app, edits or writes a
	// file, talks to git or the network. A command line holding one is
	// left alone whole, whatever else it reads.
	action
)

// nonCodeDirs are top-level directories of a project that hold no source:
// logs, scratch, dependencies and generated output. Reading them in Bash is
// allowed, and search_text skips most of them anyway.
var nonCodeDirs = map[string]bool{
	"log": true, "tmp": true, "node_modules": true, "vendor": true, "storage": true,
	"coverage": true, "public": true, "docs": true, "doc": true,
}

// nonCodeExts are files that are not code wherever they sit.
var nonCodeExts = map[string]bool{
	".log": true, ".md": true, ".markdown": true, ".txt": true, ".csv": true, ".tsv": true,
	".lock": true, ".pdf": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".mp4": true, ".zip": true, ".gz": true, ".out": true, ".err": true,
	".sqlite3": true, ".rdb": true,
}

// neutralVerbs print nothing from a file and change nothing, so they never
// make a command line an action.
var neutralVerbs = map[string]bool{
	"echo": true, "printf": true, "pwd": true, "true": true, "false": true, ":": true,
	"test": true, "[": true, "[[": true, "]]": true, "set": true, "unset": true, "local": true,
	"declare": true, "read": true, "sleep": true, "wc": true, "sort": true, "uniq": true,
	"cut": true, "tr": true, "column": true, "fold": true, "fmt": true, "jq": true,
	"basename": true, "dirname": true, "realpath": true, "readlink": true, "stat": true,
	"file": true, "date": true, "which": true, "type": true, "ls": true, "tree": true,
	"du": true, "fd": true, "diff": true, "cmp": true, "comm": true, "paste": true,
	"rev": true, "seq": true, "expr": true, "printenv": true, "whoami": true, "uname": true,
	"done": true, "fi": true, "esac": true, "for": true, "popd": true, "shasum": true, "md5": true,
}

// keywords open a command without being its verb.
var keywords = map[string]bool{
	"do": true, "then": true, "else": true, "elif": true, "if": true, "while": true,
	"until": true, "!": true, "{": true, "}": true,
}

// readOnlyGit are git subcommands that change nothing. Only grep reads the
// working tree's code; the rest show history, which RTS has no tool for.
var readOnlyGit = map[string]bool{
	"status": true, "log": true, "diff": true, "show": true, "ls-files": true,
	"ls-tree": true, "rev-parse": true, "rev-list": true, "blame": true, "cat-file": true,
	"merge-base": true, "describe": true, "shortlog": true, "for-each-ref": true,
	"name-rev": true, "reflog": true, "whatchanged": true, "grep": true, "show-ref": true,
}

// siblingNote joins the reason when the code is in a worktree kept beside the
// main checkout: a relative path would quietly read the session's own copy.
const siblingNote = " That code is in another worktree: give the tools its absolute path, " +
	"or they read this session's own checkout."

type bashScope struct {
	cwd      string // "" once a cd went somewhere unknown
	main     string // the main checkout
	checkout string // the checkout cwd is in
	home     string
	siblings []string // the project's worktrees outside the main checkout
	sibling  bool     // code in one of those was named
	vars     map[string][]string

	// listsCode marks pipelines in which an earlier command names project
	// code, so an `xargs grep` further down is searching it.
	listsCode map[int]bool
	// countOnly marks pipelines whose output ends in wc: a count, not code.
	countOnly map[int]bool
}

func newBashScope(cwd string) *bashScope {
	s := &bashScope{cwd: filepath.Clean(cwd), vars: map[string][]string{}, listsCode: map[int]bool{}, countOnly: map[int]bool{}}
	s.home, _ = os.UserHomeDir()
	s.checkout = index.CheckoutRoot(s.cwd)
	s.main = s.checkout
	if i := strings.Index(s.checkout, string(filepath.Separator)+filepath.Join(".claude", "worktrees")+string(filepath.Separator)); i >= 0 {
		s.main = s.checkout[:i]
	} else {
		s.main = index.ResolveRoot(s.checkout)
	}
	for _, dir := range index.Checkouts(s.main) {
		if !isUnderCwd(dir, s.main) {
			s.siblings = append(s.siblings, dir)
		}
	}
	return s
}

// bashDenyReason returns why a Bash command line should be denied, or ""
// to allow it. It denies a command line only when everything in it is
// inspection — reads, searches, listings, echoes — and something in it
// prints project code that an RTS tool would have answered. A command that
// edits, writes, runs tests or the app, or does anything the hook does not
// recognize is allowed whole.
func bashDenyReason(command, cwd string) string {
	if cwd == "" {
		return ""
	}
	s := newBashScope(cwd)
	cmds := parseShell(command)

	// A pipeline that ends in wc prints a count of the code it read, not
	// the code.
	last := map[int]*shellCommand{}
	for _, c := range cmds {
		last[c.pipeline] = c
	}
	for p, c := range last {
		s.countOnly[p] = len(c.words) > 0 && verbOf(c.words) == "wc"
	}

	reads, searches := false, false
	for _, c := range cmds {
		e := s.classify(c)
		if e == action {
			return ""
		}
		if (e == readsCode || e == searchesCode) && (s.countOnly[c.pipeline] || isDevNull(c.stdout)) {
			continue
		}
		reads = reads || e == readsCode
		searches = searches || e == searchesCode
	}
	reason := ""
	switch {
	case searches:
		reason = searchDenyMessage
	case reads:
		reason = denyMessage
	}
	if reason != "" && s.sibling {
		reason += siblingNote
	}
	return reason
}

// verbOf is a rough first word, for spotting wc before scopes are known.
func verbOf(words []string) string {
	for _, w := range words {
		if strings.Contains(w, "=") || keywords[w] {
			continue
		}
		return filepath.Base(strings.TrimPrefix(w, `\`))
	}
	return ""
}

func isDevNull(target string) bool {
	return target == "/dev/null"
}

var varRef = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*|[0-9@*#?$!-])\}?`)

// expand substitutes known variables into a word. A variable bound by a
// for loop expands to each of its values; an unknown one leaves the
// unknown mark, so the word never counts as a path.
func (s *bashScope) expand(w string) []string {
	if strings.HasPrefix(w, "~/") || w == "~" {
		w = s.home + w[1:]
	}
	if !strings.Contains(w, "$") {
		return []string{strings.ReplaceAll(w, literalDollar, "$")}
	}
	out := []string{w}
	for {
		loc := varRef.FindStringSubmatchIndex(out[0])
		if loc == nil {
			break
		}
		name := out[0][loc[2]:loc[3]]
		var values []string
		switch {
		case name == "HOME":
			values = []string{s.home}
		case name == "PWD":
			values = []string{s.cwd}
		default:
			values = s.vars[name]
		}
		if len(values) == 0 {
			values = []string{unknownMark}
		}
		var next []string
		for _, o := range out {
			l := varRef.FindStringSubmatchIndex(o)
			if l == nil {
				next = append(next, o)
				continue
			}
			for _, v := range values {
				next = append(next, o[:l[0]]+v+o[l[1]:])
			}
		}
		out = next
		if len(out) > 64 {
			return []string{unknownMark}
		}
	}
	for i := range out {
		out[i] = strings.ReplaceAll(out[i], literalDollar, "$")
	}
	return out
}

func (s *bashScope) expandAll(words []string) []string {
	var out []string
	for _, w := range words {
		out = append(out, s.expand(w)...)
	}
	return out
}

var assignment = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)

func (s *bashScope) classify(c *shellCommand) effect {
	if c.stdout != "" && !isDevNull(c.stdout) && !strings.HasPrefix(c.stdout, "/dev/") {
		return action
	}
	words := c.words
	for len(words) > 0 && keywords[words[0]] {
		words = words[1:]
	}
	// Leading assignments: on their own they set a variable for what
	// follows; before a command they only set its environment.
	i := 0
	for i < len(words) {
		m := assignment.FindStringSubmatch(words[i])
		if m == nil {
			break
		}
		s.vars[m[1]] = []string{strings.Join(s.expand(m[2]), " ")}
		i++
	}
	words = words[i:]
	if len(words) == 0 {
		return neutral
	}
	return s.classifyWords(c, words, false)
}

func (s *bashScope) classifyWords(c *shellCommand, words []string, viaXargs bool) effect {
	for len(words) > 0 {
		switch filepath.Base(strings.TrimPrefix(words[0], `\`)) {
		case "command", "builtin", "exec", "nice", "nohup", "sudo", "time":
			words = words[1:]
			if len(words) > 0 && strings.HasPrefix(words[0], "-") {
				if words[0] == "-v" || words[0] == "-V" {
					return neutral
				}
				words = words[1:]
			}
			continue
		case "env":
			words = words[1:]
			for len(words) > 0 && (strings.HasPrefix(words[0], "-") || assignment.MatchString(words[0])) {
				words = words[1:]
			}
			continue
		case "timeout":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
			if len(words) > 0 {
				words = words[1:]
			}
			continue
		case "rtk":
			words = words[1:]
			if len(words) > 0 && words[0] == "proxy" {
				words = words[1:]
				continue
			}
			if len(words) == 0 {
				return neutral
			}
			switch words[0] {
			case "read":
				return s.reader(c, "rtk-read", s.expandAll(words[1:]), viaXargs)
			case "grep":
				return s.search(c, "rtk-grep", s.expandAll(words[1:]), viaXargs)
			case "git", "ls", "find", "tree", "wc", "diff", "rg", "head", "tail", "cat", "sed", "awk", "jq":
				continue
			}
			return action
		case "xargs":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				flag := words[0]
				words = words[1:]
				if len(flag) == 2 && strings.ContainsRune("IiLnPsdEa", rune(flag[1])) && len(words) > 0 {
					words = words[1:]
				}
			}
			if len(words) == 0 {
				return neutral
			}
			viaXargs = true
			continue
		}
		break
	}
	if len(words) == 0 {
		return neutral
	}

	verb := filepath.Base(strings.TrimPrefix(words[0], `\`))
	args := words[1:]

	switch verb {
	case "cd", "pushd":
		s.cd(args)
		return neutral
	case "export":
		for _, a := range args {
			if m := assignment.FindStringSubmatch(a); m != nil {
				s.vars[m[1]] = []string{strings.Join(s.expand(m[2]), " ")}
			}
		}
		return neutral
	case "for":
		if len(args) >= 2 && args[1] == "in" {
			s.vars[args[0]] = s.expandAll(args[2:])
		}
		return neutral
	case "cat", "bat", "less", "more", "view", "nl", "tac", "strings", "head", "tail", "sed", "awk", "gawk", "mawk":
		return s.reader(c, verb, s.expandAll(args), viaXargs)
	case "grep", "egrep", "fgrep", "rg", "ag", "ack":
		return s.search(c, verb, s.expandAll(args), viaXargs)
	case "git":
		return s.git(c, s.expandAll(args))
	case "find":
		return s.find(c, s.expandAll(args))
	case "python", "python3", "ruby", "node", "perl":
		return s.script(c, verb, args)
	}
	if strings.HasPrefix(verb, "python3.") {
		return s.script(c, "python3", args)
	}
	if neutralVerbs[verb] {
		if verb == "ls" || verb == "tree" || verb == "du" || verb == "fd" {
			s.noteListing(c, s.expandAll(args))
		}
		return neutral
	}
	return action
}

func (s *bashScope) cd(args []string) {
	if len(args) == 0 {
		s.cwd = s.home
		return
	}
	dirs := s.expand(args[len(args)-1])
	if len(dirs) != 1 || strings.Contains(dirs[0], unknownMark) || dirs[0] == "-" {
		s.cwd = ""
		return
	}
	if s.cwd == "" && !filepath.IsAbs(dirs[0]) {
		return
	}
	s.cwd = s.resolve(dirs[0])
}

func (s *bashScope) resolve(p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(s.cwd, p)
}

// codePath reports whether a word names project source: a file or
// directory (or glob of them) inside this checkout, the main checkout or
// one of its worktrees, outside the directories and file kinds that hold
// no code.
func (s *bashScope) codePath(p string) bool {
	if p == "" || strings.ContainsAny(p, unknownMark+"$\n") || strings.HasPrefix(p, "-") {
		return false
	}
	if strings.HasPrefix(p, "~") {
		if !strings.HasPrefix(p, "~/") || s.home == "" {
			return false
		}
		p = s.home + p[1:]
	}
	if s.cwd == "" && !filepath.IsAbs(p) {
		return false
	}
	abs := s.resolve(p)
	rel, ok := s.projectRel(abs)
	if !ok {
		return false
	}
	if rel != "." {
		first := strings.SplitN(rel, string(filepath.Separator), 2)[0]
		if strings.HasPrefix(first, ".") || nonCodeDirs[first] {
			return false
		}
		if nonCodeExts[strings.ToLower(filepath.Ext(abs))] {
			return false
		}
	}
	// A bare word with no slash, extension or glob is as likely an option
	// value or a pattern as a path: it counts only if it exists.
	base := filepath.Base(p)
	if !strings.ContainsAny(p, "/*?[{") && filepath.Ext(base) == "" && p != "." {
		if _, err := os.Stat(abs); err != nil {
			return false
		}
	}
	s.sibling = s.sibling || s.inSibling(abs)
	return true
}

// onDisk reports whether a path, or a glob, names something that exists,
// which tells a git pathspec from a revision such as origin/dev.
func (s *bashScope) onDisk(p string) bool {
	abs := s.resolve(p)
	if strings.ContainsAny(p, "*?[") {
		matches, _ := filepath.Glob(abs)
		return len(matches) > 0
	}
	_, err := os.Stat(abs)
	return err == nil
}

// projectRel returns abs relative to the checkout it is in, looking
// through .claude/worktrees/<name>/ to the worktree's own paths, and into
// the worktrees kept beside the main checkout.
func (s *bashScope) projectRel(abs string) (string, bool) {
	for _, root := range []string{s.checkout, s.main} {
		if !isUnderCwd(abs, root) {
			continue
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			continue
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) >= 3 && parts[0] == ".claude" && parts[1] == "worktrees" {
			if len(parts) == 3 {
				return ".", true
			}
			return filepath.Join(parts[3:]...), true
		}
		return rel, true
	}
	for _, root := range s.siblings {
		if !isUnderCwd(abs, root) {
			continue
		}
		if rel, err := filepath.Rel(root, abs); err == nil {
			return rel, true
		}
	}
	return "", false
}

// inSibling reports whether abs is in a worktree outside the main checkout.
func (s *bashScope) inSibling(abs string) bool {
	for _, root := range s.siblings {
		if isUnderCwd(abs, root) {
			return true
		}
	}
	return false
}

func (s *bashScope) anyCode(paths []string) bool {
	for _, p := range paths {
		if s.codePath(p) {
			return true
		}
	}
	return false
}

// options splits args into flags and positionals. Short flags in valued
// take a value, attached (-A3) or as the next word (-A 3); long options in
// longValued take one as --opt=value or --opt value. A bare -NUM, as in
// head -20, is a flag. After `--` everything is positional.
func options(args []string, valued string, longValued map[string]bool) (flags map[string]string, positionals []string) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			positionals = append(positionals, args[i+1:]...)
			return flags, positionals
		case strings.HasPrefix(a, "--"):
			name, value, has := strings.Cut(a[2:], "=")
			if !has && longValued[name] && i+1 < len(args) {
				i++
				value = args[i]
			}
			flags["--"+name] = value
		case strings.HasPrefix(a, "-") && len(a) > 1 && !isDigits(a[1:]):
			for j := 1; j < len(a); j++ {
				f := string(a[j])
				if strings.Contains(valued, f) {
					value := a[j+1:]
					if value == "" && i+1 < len(args) {
						i++
						value = args[i]
					}
					flags["-"+f] = value
					break
				}
				flags["-"+f] = ""
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			flags["-NUM"] = a[1:]
		default:
			positionals = append(positionals, a)
		}
	}
	return flags, positionals
}

func has(flags map[string]string, names ...string) bool {
	for _, n := range names {
		if _, ok := flags[n]; ok {
			return true
		}
	}
	return false
}

func (s *bashScope) reader(c *shellCommand, verb string, args []string, viaXargs bool) effect {
	var files []string
	switch verb {
	case "head", "tail":
		_, files = options(args, "nc", map[string]bool{"lines": true, "bytes": true})
	case "sed":
		flags, pos := options(args, "efl", map[string]bool{"expression": true, "file": true, "line-length": true})
		if has(flags, "-i", "--in-place") {
			return action
		}
		files = pos
		if !has(flags, "-e", "-f", "--expression", "--file") && len(pos) > 0 {
			files = pos[1:]
		}
	case "awk", "gawk", "mawk":
		flags, pos := options(args, "Fvfi", nil)
		if v, ok := flags["-i"]; ok && strings.Contains(v, "inplace") {
			return action
		}
		if !has(flags, "-f") && len(pos) > 0 {
			pos = pos[1:]
		}
		for _, p := range pos {
			if !strings.Contains(p, "=") {
				files = append(files, p)
			}
		}
	case "bat":
		_, files = options(args, "rlHm", map[string]bool{"line-range": true, "language": true, "style": true, "highlight-line": true, "theme": true})
	case "rtk-read":
		_, files = options(args, "lm", map[string]bool{"level": true, "max-lines": true, "tail-lines": true})
	case "nl":
		_, files = options(args, "bdfhilnsvw", nil)
	default:
		_, files = options(args, "", nil)
	}

	if s.anyCode(files) || s.anyCode(c.inputs) {
		s.listsCode[c.pipeline] = true
		return readsCode
	}
	if viaXargs && len(files) == 0 && s.listsCode[c.pipeline] {
		return readsCode
	}
	return neutral
}

var (
	grepValued = map[string]bool{"regexp": true, "file": true, "max-count": true, "after-context": true, "before-context": true, "context": true, "include": true, "exclude": true, "exclude-dir": true, "exclude-from": true, "label": true, "binary-files": true, "devices": true, "directories": true}
	rgValued   = map[string]bool{"regexp": true, "file": true, "glob": true, "iglob": true, "type": true, "type-not": true, "max-count": true, "after-context": true, "before-context": true, "context": true, "max-columns": true, "threads": true, "replace": true, "encoding": true, "max-depth": true, "type-add": true, "pre": true, "sort": true, "sortr": true, "max-filesize": true, "ignore-file": true, "engine": true, "context-separator": true, "path-separator": true, "colors": true, "max-len": true, "max": true, "file-type": true}
)

// search classifies grep, rg and their kin. A count, a quiet test or a
// list of matching files prints no code; a search with no path searches the current directory
// when it recurses and its input otherwise.
func (s *bashScope) search(c *shellCommand, verb string, args []string, viaXargs bool) effect {
	var flags map[string]string
	var pos []string
	recursive := false
	switch verb {
	case "grep", "egrep", "fgrep":
		flags, pos = options(args, "efmABCdD", grepValued)
		recursive = has(flags, "-r", "-R", "--recursive", "--dereference-recursive")
		if has(flags, "-c", "-q", "-l", "-L", "--count", "--quiet", "--silent", "--files-with-matches", "--files-without-match") {
			return s.noteSearch(c, flags, pos, recursive)
		}
	case "rtk-grep":
		flags, pos = options(args, "lmtefgABCM", rgValued)
		recursive = true
		if len(pos) > 2 {
			pos = pos[:2]
		}
	default: // rg, ag, ack
		flags, pos = options(args, "efgtTmABCMjrEdG", rgValued)
		recursive = true
		if has(flags, "--files") {
			s.noteListing(c, pos)
			return neutral
		}
		if has(flags, "-c", "-q", "-l", "--count", "--count-matches", "--quiet", "--files-with-matches", "--files-without-match") {
			return s.noteSearch(c, flags, pos, recursive)
		}
	}

	targets := pos
	if !has(flags, "-e", "-f", "--regexp", "--file") && len(targets) > 0 {
		targets = targets[1:]
	}
	if len(targets) == 0 {
		if viaXargs && s.listsCode[c.pipeline] {
			return searchesCode
		}
		if viaXargs || !recursive || c.stdin {
			return neutral
		}
		targets = []string{"."}
	}
	if s.anyCode(targets) || s.anyCode(c.inputs) {
		s.listsCode[c.pipeline] = true
		return searchesCode
	}
	return neutral
}

// noteSearch records that a count, a test or a file list touched code,
// for a later xargs stage, and prints nothing of it.
func (s *bashScope) noteSearch(c *shellCommand, flags map[string]string, pos []string, recursive bool) effect {
	targets := pos
	if !has(flags, "-e", "-f", "--regexp", "--file") && len(targets) > 0 {
		targets = targets[1:]
	}
	if len(targets) == 0 && recursive && !c.stdin {
		targets = []string{"."}
	}
	if s.anyCode(targets) {
		s.listsCode[c.pipeline] = true
	}
	return neutral
}

func (s *bashScope) noteListing(c *shellCommand, args []string) {
	_, pos := options(args, "", nil)
	if len(pos) == 0 {
		pos = []string{"."}
	}
	if s.anyCode(pos) {
		s.listsCode[c.pipeline] = true
	}
}

// git allows everything but `git grep` over the working tree: history has
// no RTS equivalent, and any other subcommand is an action.
func (s *bashScope) git(c *shellCommand, args []string) effect {
	saved := s.cwd
	defer func() { s.cwd = saved }()
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "-C":
			if len(args) > 1 {
				s.cd(args[1:2])
				args = args[1:]
			}
		case "-c":
			if len(args) > 1 {
				args = args[1:]
			}
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return neutral
	}
	sub, rest := args[0], args[1:]
	if !readOnlyGit[sub] {
		return action
	}
	switch sub {
	case "ls-files":
		s.noteListing(c, rest)
		return neutral
	case "grep":
	default:
		return neutral
	}

	pre, post, dashdash := rest, []string(nil), false
	for i, a := range rest {
		if a == "--" {
			pre, post, dashdash = rest[:i], rest[i+1:], true
			break
		}
	}
	flags, pos := options(pre, "efmABCO", map[string]bool{"max-depth": true, "threads": true, "open-files-in-pager": true})
	if has(flags, "-c", "-q", "-l", "-L", "--count", "--quiet", "-O", "--open-files-in-pager") {
		return neutral
	}
	if !has(flags, "-e", "-f") && len(pos) > 0 {
		pos = pos[1:]
	}
	// What follows the pattern is a revision unless it is a code path, and
	// searching a revision has no RTS equivalent.
	paths := post
	for _, p := range pos {
		if dashdash || !s.codePath(p) || !s.onDisk(p) {
			return neutral
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	if s.anyCode(paths) {
		s.listsCode[c.pipeline] = true
		return searchesCode
	}
	return neutral
}

// find is a listing unless it executes something: a reader or a search
// run on what it finds reads that code, and anything else is an action.
func (s *bashScope) find(c *shellCommand, args []string) effect {
	var roots []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") || a == "(" || a == "!" {
			break
		}
		roots = append(roots, a)
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	code := s.anyCode(roots)
	if code {
		s.listsCode[c.pipeline] = true
	}
	for i, a := range args {
		switch a {
		case "-delete", "-fprint", "-fprintf", "-fls", "-ok", "-okdir":
			return action
		case "-exec", "-execdir":
			var inner []string
			for _, w := range args[i+1:] {
				if w == ";" || w == "+" || w == `\;` {
					break
				}
				inner = append(inner, w)
			}
			if len(inner) == 0 {
				return action
			}
			verb := filepath.Base(inner[0])
			switch verb {
			case "grep", "egrep", "fgrep", "rg":
				fl, _ := options(inner[1:], "efmABCdD", grepValued)
				if !code || has(fl, "-c", "-q", "--count", "--quiet") {
					return neutral
				}
				return searchesCode
			case "cat", "bat", "less", "more", "nl", "head", "tail", "sed", "awk":
				fl, _ := options(inner[1:], "efnc", nil)
				if has(fl, "-i", "--in-place") {
					return action
				}
				if code {
					return readsCode
				}
				return neutral
			case "wc", "ls", "stat", "basename", "dirname", "echo", "file", "du", "printf":
				return neutral
			}
			return action
		}
	}
	return neutral
}

var (
	// scriptReads are the calls by which a Python, Ruby or Node one-liner
	// reads a file.
	scriptReads = regexp.MustCompile(`open\(|\.read\(|read_text|readlines|File\.(read|readlines|foreach|open)|IO\.(read|readlines|foreach)|readFileSync|ARGF|fileinput|Pathname`)
	// scriptActs are the calls by which one writes a file or runs
	// something. A script holding one is an edit or an action, and allowed.
	scriptActs = regexp.MustCompile(`open\([^)]*['"][wax]b?\+?['"]|['"][wax]b?\+?['"]\s*\)|\.write\(|write_text|write_bytes|File\.write|IO\.write|writeFileSync|appendFileSync|subprocess|os\.system|os\.popen|Popen|system\(|\bexec\(|spawn|execSync|child_process|shutil|os\.(remove|unlink|rename|replace|makedirs|mkdir)|FileUtils|\.unlink|\.rename|%x|require\(['"]https?|urllib|requests\.|Net::HTTP|fetch\(|json\.dump\(|\.dump\(`)
	// printWrites are writes to the session's own output, which read like
	// a print, not a file write.
	printWrites = regexp.MustCompile(`(sys\.stdout|sys\.stderr|\$stdout|\$stderr|STDOUT|STDERR|process\.stdout|process\.stderr)\.write\(`)
	// quoted finds the string literals of a script.
	quoted = regexp.MustCompile(`'([^'\n]*)'|"([^"\n]*)"`)
)

// script classifies an interpreter one-liner or heredoc. One that reads a
// project source file and writes nothing is a read; one that writes or
// runs anything is an action; running a script file is an action.
func (s *bashScope) script(c *shellCommand, verb string, args []string) effect {
	var body, files []string
	inline, loops := false, false
	valued := map[string]string{"python": "XW", "ruby": "rICE", "node": "r", "perl": "MIx"}[strings.TrimRight(verb, "0123456789.")]
	inlineFlags := map[string]string{"python": "c", "ruby": "e", "node": "ep", "perl": "e"}[strings.TrimRight(verb, "0123456789.")]
args:
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-":
			inline = true
			files = s.expandAll(args[i+1:])
			break args
		case !strings.HasPrefix(a, "-"):
			if !inline {
				// A script file: it may do anything.
				return action
			}
			files = s.expandAll(args[i:])
			break args
		case a == "--eval" || a == "--print":
			if i+1 < len(args) {
				body = append(body, s.expand(args[i+1])...)
				i++
			}
			inline = true
		case strings.HasPrefix(a, "--"):
		default:
			for j := 1; j < len(a); j++ {
				f := a[j]
				switch {
				case f == 'm' && verb != "perl", f == 'c' && verb == "ruby", f == 'i' && (verb == "perl" || verb == "ruby"):
					// A module run, a syntax check or an in-place edit.
					return action
				case (f == 'n' || f == 'p') && (verb == "perl" || verb == "ruby"):
					loops = true
				case strings.IndexByte(inlineFlags, f) >= 0:
					if j == len(a)-1 && i+1 < len(args) {
						i++
						body = append(body, s.expand(args[i])...)
					} else {
						body = append(body, s.expand(a[j+1:])...)
					}
					inline = true
					if strings.HasPrefix(verb, "python") {
						files = s.expandAll(args[i+1:])
						break args
					}
					j = len(a)
				case strings.IndexByte(valued, f) >= 0:
					if j == len(a)-1 {
						i++
					}
					j = len(a)
				}
			}
		}
	}
	if !inline {
		if c.heredoc == "" {
			return action
		}
	}
	if c.heredoc != "" {
		body = append(body, c.heredoc)
	}
	code := strings.Join(body, "\n")
	cleaned := printWrites.ReplaceAllString(code, "print(")
	if scriptActs.MatchString(cleaned) {
		return action
	}
	if loops && s.anyCode(files) {
		return readsCode
	}
	if !scriptReads.MatchString(code) {
		return neutral
	}
	if s.anyCode(files) {
		return readsCode
	}
	for _, m := range quoted.FindAllStringSubmatch(code, -1) {
		if s.literalPath(m[1] + m[2]) {
			return readsCode
		}
	}
	return neutral
}

// pathLiteral is the shape of a string literal that can be a file path,
// interpolations included; a regex or a sentence is not.
var pathLiteral = regexp.MustCompile(`^[A-Za-z0-9_./~{}#-]+/[A-Za-z0-9_./~{}#-]+$`)

// literalPath reports whether a string literal in a script names project
// source. It must look like a path with a directory in it, and a relative
// one must start at a directory that exists, so that a message or a key
// with a slash in it is not taken for one.
func (s *bashScope) literalPath(lit string) bool {
	if !pathLiteral.MatchString(lit) {
		return false
	}
	// An f-string or interpolation is still the path it starts with.
	if i := strings.IndexAny(lit, "{#"); i >= 0 {
		lit = lit[:i] + "x"
	}
	if !filepath.IsAbs(lit) && !strings.HasPrefix(lit, "~") {
		if s.cwd == "" {
			return false
		}
		first := strings.SplitN(lit, "/", 2)[0]
		if info, err := os.Stat(filepath.Join(s.cwd, first)); err != nil || !info.IsDir() {
			return false
		}
	}
	return s.codePath(lit)
}
