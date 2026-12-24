package index

import (
	"os"
	"path/filepath"
	"testing"
)

// gemProject lays out a project whose Gemfile.lock pins two gems, with one
// installed in vendor/bundle.
func gemProject(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // no machine gem directories leak in
	root := t.TempDir()
	write := func(rel, content string) {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Gemfile.lock", `GEM
  remote: https://rubygems.org/
  specs:
    positioning (0.5.0)
      activerecord (>= 6.1)
    ruby_ui (1.6.0)
    schematist (1.1.0)

PLATFORMS
  arm64-darwin

DEPENDENCIES
  schematist
`)
	write("vendor/bundle/ruby/4.0.0/gems/schematist-1.1.0/lib/schematist.rb", "module Schematist\n  class Schema\n    def self.field\n    end\n  end\nend\n")
	write("vendor/bundle/ruby/4.0.0/gems/ruby_ui-1.6.0/lib/ruby_ui/hover_card.rb", "module RubyUI\n  class HoverCard\n  end\nend\n")
	return root
}

func TestGemFor_FindsTheGemAConstantComesFrom(t *testing.T) {
	root := gemProject(t)

	g, ok := GemFor(root, "Schematist::Schema")
	if !ok || g.Name != "schematist" || g.Version != "1.1.0" || g.Dir == "" {
		t.Fatalf("Schematist::Schema: got %+v, %v", g, ok)
	}
	got := Find(GemIndex(g), "Schematist::Schema")
	if len(got.Symbols) != 1 || got.Symbols[0].Path != filepath.Join("lib", "schematist.rb") || got.Symbols[0].Line != 2 {
		t.Errorf("the gem's class was not found in its source: %+v", got)
	}

	if g, ok := GemFor(root, "RubyUI::HoverCard"); !ok || g.Name != "ruby_ui" {
		t.Errorf("RubyUI should be the ruby_ui gem: %+v, %v", g, ok)
	}
	if g, ok := GemFor(root, "Positioning"); !ok || g.Dir != "" {
		t.Errorf("a locked gem that is not installed should come back without a directory: %+v, %v", g, ok)
	}
	for _, name := range []string{"positioning", "Report", "schematist_field"} {
		if g, ok := GemFor(root, name); ok {
			t.Errorf("%s was taken for the gem %+v", name, g)
		}
	}
	if _, ok := GemFor(t.TempDir(), "Schematist"); ok {
		t.Error("a project without a Gemfile.lock has no gems")
	}
}
