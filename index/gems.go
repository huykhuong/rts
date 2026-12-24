package index

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Gem is a gem the project's Gemfile.lock pins. Dir is where its source is
// installed on this machine, "" when it could not be found.
type Gem struct {
	Name    string
	Version string
	Dir     string
}

// GemFor names the gem a constant most likely comes from, by the convention
// gems follow: Schematist is the schematist gem, RubyUI is ruby_ui,
// ActiveRecord is activerecord. It reads the project's Gemfile.lock, so only
// gems the project actually uses are considered, and looks for each one's
// installed source (see gemDirs). ok is false when no locked gem matches.
//
// Sessions look up a gem's classes as if they were the project's own
// (Schematist and Positioning together missed 11 times in steroidd), and a
// project index can never hold them.
func GemFor(root, name string) (Gem, bool) {
	segs := strings.Split(strings.TrimLeft(name, ":"), "::")
	if i := strings.IndexAny(segs[len(segs)-1], "#."); i >= 0 {
		segs[len(segs)-1] = segs[len(segs)-1][:i]
	}
	if len(segs) == 0 || segs[0] == "" || segs[0][0] < 'A' || segs[0][0] > 'Z' {
		return Gem{}, false
	}

	locked := lockedGems(root)
	if len(locked) == 0 {
		return Gem{}, false
	}
	// Longest namespace first: Foo::Bar is the foo-bar gem before foo.
	for n := min(len(segs), 2); n >= 1; n-- {
		key := normalizeGemName(strings.Join(segs[:n], ""))
		for _, g := range locked {
			if normalizeGemName(g.Name) != key {
				continue
			}
			g.Dir = gemDir(root, g)
			return g, true
		}
	}
	return Gem{}, false
}

// GemIndex is the symbol index of an installed gem's lib/ and app/, built
// once per process: an installed gem version does not change.
func GemIndex(g Gem) *IndexFile {
	gemIndexes.mu.Lock()
	defer gemIndexes.mu.Unlock()
	if idx, ok := gemIndexes.byDir[g.Dir]; ok {
		return idx
	}
	var symbols []Symbol
	for _, sub := range []string{"lib", "app"} {
		_ = filepath.WalkDir(filepath.Join(g.Dir, sub), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".rb" {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(g.Dir, path)
			symbols = append(symbols, ParseFile(rel, data)...)
			return nil
		})
	}
	idx := &IndexFile{Version: IndexVersion, Symbols: symbols}
	if gemIndexes.byDir == nil {
		gemIndexes.byDir = map[string]*IndexFile{}
	}
	gemIndexes.byDir[g.Dir] = idx
	return idx
}

var gemIndexes struct {
	mu    sync.Mutex
	byDir map[string]*IndexFile
}

func normalizeGemName(s string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(s))
}

// lockedSpec is one "    name (version)" line of a Gemfile.lock specs list.
var lockedSpec = regexp.MustCompile(`^    ([A-Za-z0-9_.-]+) \(([^)\s]+)\)$`)

func lockedGems(root string) []Gem {
	data, err := os.ReadFile(filepath.Join(root, "Gemfile.lock"))
	if err != nil {
		return nil
	}
	var gems []Gem
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		if m := lockedSpec.FindStringSubmatch(scanner.Text()); m != nil {
			gems = append(gems, Gem{Name: m[1], Version: m[2]})
		}
	}
	return gems
}

// gemDir finds where a locked gem is installed: the project's own
// vendor/bundle, then the Ruby installs version managers keep under the
// home directory (the project's .ruby-version first), then system gem
// directories. The MCP server runs with an empty environment, so GEM_HOME
// and `gem env` are not there to ask.
func gemDir(root string, g Gem) string {
	want := g.Name + "-" + g.Version
	for _, dir := range gemDirs(root) {
		candidate := filepath.Join(dir, want)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}

func gemDirs(root string) []string {
	var patterns []string
	patterns = append(patterns, filepath.Join(root, "vendor", "bundle", "ruby", "*", "gems"))

	home, _ := os.UserHomeDir()
	if home != "" {
		managers := []string{
			filepath.Join(home, ".local", "share", "mise", "installs", "ruby", "%s", "lib", "ruby", "gems", "*", "gems"),
			filepath.Join(home, ".rbenv", "versions", "%s", "lib", "ruby", "gems", "*", "gems"),
			filepath.Join(home, ".asdf", "installs", "ruby", "%s", "lib", "ruby", "gems", "*", "gems"),
			filepath.Join(home, ".rubies", "ruby-%s", "lib", "ruby", "gems", "*", "gems"),
		}
		if v := rubyVersion(root); v != "" {
			for _, m := range managers {
				patterns = append(patterns, strings.Replace(m, "%s", v, 1))
			}
		}
		for _, m := range managers {
			patterns = append(patterns, strings.Replace(m, "%s", "*", 1))
		}
		patterns = append(patterns, filepath.Join(home, ".gem", "ruby", "*", "gems"))
	}
	patterns = append(patterns,
		"/opt/homebrew/lib/ruby/gems/*/gems",
		"/usr/local/lib/ruby/gems/*/gems",
		"/Library/Ruby/Gems/*/gems",
		"/var/lib/gems/*/gems",
	)

	var dirs []string
	seen := map[string]bool{}
	for _, p := range patterns {
		matches, _ := filepath.Glob(p)
		// Newest Ruby first when the version is not pinned.
		sort.Sort(sort.Reverse(sort.StringSlice(matches)))
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				dirs = append(dirs, m)
			}
		}
	}
	return dirs
}

// rubyVersion is the Ruby the project pins, from .ruby-version or
// .tool-versions, or "".
func rubyVersion(root string) string {
	if data, err := os.ReadFile(filepath.Join(root, ".ruby-version")); err == nil {
		return strings.TrimPrefix(strings.TrimSpace(string(data)), "ruby-")
	}
	if data, err := os.ReadFile(filepath.Join(root, ".tool-versions")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == "ruby" {
				return f[1]
			}
		}
	}
	return ""
}
