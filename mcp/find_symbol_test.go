package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rts/index"
)

// rebuildingIndex stands in for the forked `rts index`, counting its runs.
func rebuildingIndex(t *testing.T) *int {
	t.Helper()
	calls := 0
	previous := reindexNow
	reindexNow = func(dir string) error {
		calls++
		syms, err := index.BuildIndex(dir)
		if err != nil {
			return err
		}
		if err := index.Write(dir, syms); err != nil {
			return err
		}
		fp, err := index.BuildFingerprints(dir)
		if err != nil {
			return err
		}
		return index.WriteFingerprints(dir, fp)
	}
	t.Cleanup(func() { reindexNow = previous })
	return &calls
}

func TestFindSymbol_AnIndexBuiltByAnOlderRtsIsRebuiltOnAMiss(t *testing.T) {
	// Sessions run against .rts directories an older rts wrote. Their
	// index lacks associations, so `included_report_chapters` missed; the
	// miss now rebuilds it, as a miss on a stale index already did.
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := knowledgeProject(t)
	writeInto(t, root, "app/models/report.rb", "class Report\n  has_many :included_report_chapters\nend\n")
	if err := index.Write(root, []index.Symbol{{Name: "Report", Kind: "class", Path: "app/models/report.rb", Line: 1}}); err != nil {
		t.Fatal(err)
	}
	writeInto(t, root, ".rts/fingerprints.json", `{"version":1,"generated_at":"2026-12-01T00:00:00Z","files":{}}`)
	calls := rebuildingIndex(t)

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "included_report_chapters"}))

	if *calls != 1 || !strings.Contains(text, "built by an older rts") || !strings.Contains(text, "Report#included_report_chapters") {
		t.Errorf("an outdated index should be rebuilt and then answer (calls=%d):\n%s", *calls, text)
	}
	if last := loggedEvents(t, home); last[len(last)-1].Match != "exact" {
		t.Errorf("the hit's tier was not logged: %+v", last[len(last)-1])
	}
}

func TestFindSymbol_AGemsClassIsFoundInTheGem(t *testing.T) {
	// Schematist missed six times in steroidd: it is the schematist gem's.
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := graphProject(t)
	gemDir := t.TempDir()
	writeInto(t, gemDir, "lib/schematist/schema.rb", "module Schematist\n  class Schema\n  end\nend\n")

	previous := gemFor
	gemFor = func(dir, name string) (index.Gem, bool) {
		if strings.HasPrefix(name, "Schematist") {
			return index.Gem{Name: "schematist", Version: "1.1.0", Dir: gemDir}, true
		}
		return index.Gem{}, false
	}
	t.Cleanup(func() { gemFor = previous })

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "Schematist::Schema"}))
	for _, want := range []string{"from the gem schematist 1.1.0", filepath.Join(gemDir, "lib/schematist/schema.rb") + ":2"} {
		if !strings.Contains(text, want) {
			t.Errorf("gem answer lacks %q:\n%s", want, text)
		}
	}
	events := loggedEvents(t, home)
	if last := events[len(events)-1]; last.Source != "gem" || last.Matches != 1 {
		t.Errorf("the gem hit was not logged as one: %+v", last)
	}

	// A gem that is locked but not installed is named, not searched.
	gemFor = func(dir, name string) (index.Gem, bool) {
		return index.Gem{Name: "positioning", Version: "0.5.0"}, true
	}
	text = resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "Positioning"}))
	if !strings.Contains(text, "the gem positioning 0.5.0") || !strings.Contains(text, "No symbols named") {
		t.Errorf("an uninstalled gem should be named in the miss:\n%s", text)
	}
}

func TestFindSymbol_AMissNamesTheNearestDefinitionsWithTheirLines(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := knowledgeProject(t)
	writeInto(t, root, "app/services/proofreader.rb", "class Proofreader\nend\n")
	syms, err := index.BuildIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.Write(root, syms); err != nil {
		t.Fatal(err)
	}
	fp, _ := index.BuildFingerprints(root)
	if err := index.WriteFingerprints(root, fp); err != nil {
		t.Fatal(err)
	}

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "Proofread"}))
	if !strings.Contains(text, "app/services/proofreader.rb:1") {
		t.Errorf("the miss did not point at Proofreader:\n%s", text)
	}
	if len(text) > 600 {
		t.Errorf("a miss answer should stay short, got %d chars:\n%s", len(text), text)
	}
	if _, err := os.Stat(filepath.Join(home, ".rts", "events.jsonl")); err != nil {
		t.Errorf("the miss was not logged: %v", err)
	}
}
