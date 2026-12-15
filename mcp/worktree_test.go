package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rts/index"
	"rts/insight"
)

// asLinkedWorktree makes wtRoot look like a linked git worktree of mainRoot —
// the fixture shape index.ResolveRoot parses: a `.git` file naming a gitdir
// under `<main>/.git/worktrees/<name>`, and a `commondir` file inside it
// pointing back at `<main>/.git`.
func asLinkedWorktree(t *testing.T, mainRoot string) string {
	t.Helper()

	wtRoot := t.TempDir()
	gitdir := filepath.Join(mainRoot, ".git", "worktrees", "wt")
	if err := os.MkdirAll(gitdir, 0755); err != nil {
		t.Fatalf("mkdir gitdir: %v", err)
	}
	writeInto(t, wtRoot, ".git", "gitdir: "+gitdir+"\n")
	if err := os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0644); err != nil {
		t.Fatalf("write commondir: %v", err)
	}
	return wtRoot
}

// TestHandleRecordInsight_WorktreeRootResolvesToMainCheckout is the wiring
// Start does before calling handleRecordInsight: a session whose cwd is a
// linked git worktree records its finding into the main checkout's
// insights.json, so every other worktree (and the main checkout itself) sees
// it too, instead of it being siloed in a .rts/ directory the worktree does
// not have.
func TestHandleRecordInsight_WorktreeRootResolvesToMainCheckout(t *testing.T) {
	mainRoot := knowledgeProject(t)
	// ResolveRoot's signal that redirecting to mainRoot is worthwhile is
	// .rts/symbols.json; knowledgeProject only writes the map.
	writeInto(t, mainRoot, ".rts/symbols.json", `{"version":1,"symbols":[]}`)
	wtRoot := asLinkedWorktree(t, mainRoot)

	resolved := index.ResolveRoot(wtRoot)
	if resolved != mainRoot {
		t.Fatalf("index.ResolveRoot(%s) = %s, want main root %s", wtRoot, resolved, mainRoot)
	}

	captureStdout(t, func() {
		handleRecordInsight(args(t, map[string]interface{}{
			"title": "Findings recorded from a worktree land in the main checkout",
			"body":  "record_insight is called with the resolved root, not the worktree cwd.",
		}), json.RawMessage("1"), resolved, "test-session", NewEventLogger("test-session", resolved))
	})

	store, err := insight.Load(mainRoot)
	if err != nil {
		t.Fatalf("Load(mainRoot): %v", err)
	}
	if len(store.Insights) != 1 {
		t.Fatalf("main checkout holds %d findings, want 1", len(store.Insights))
	}

	if _, err := os.Stat(filepath.Join(wtRoot, ".rts")); !os.IsNotExist(err) {
		t.Errorf("a .rts directory was created in the worktree itself")
	}
}

// branchWorktree is a linked worktree of a graphProject on branch
// "dev-1234-legend", holding a class its branch added and the main checkout
// does not have. The session is placed in it for the length of the test.
func branchWorktree(t *testing.T) (root, wt string) {
	t.Helper()

	root = graphProject(t)
	wt = asLinkedWorktree(t, root)
	writeInto(t, root, ".git/worktrees/wt/HEAD", "ref: refs/heads/dev-1234-legend\n")
	writeInto(t, wt, "app/models/user.rb", "class User\nend\n")
	writeInto(t, wt, "app/components/chart_legend_row.rb", "\nclass ChartLegendRow\nend\n")

	previous := checkoutRoot
	checkoutRoot = wt
	t.Cleanup(func() { checkoutRoot = previous })
	return root, wt
}

// loggedEvents reads back what the logger wrote under a test's HOME.
func loggedEvents(t *testing.T, home string) []Event {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(home, ".rts", "events.jsonl"))
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	var events []Event
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("parse event %q: %v", line, err)
		}
		events = append(events, ev)
	}
	return events
}

func TestFindSymbol_FindsABranchOnlyClassInTheSessionsWorktree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root, wt := branchWorktree(t)

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "ChartLegendRow"}))
	for _, want := range []string{
		"Found in this worktree's branch (dev-1234-legend); the main checkout does not have it yet.",
		"app/components/chart_legend_row.rb:2",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("find_symbol is missing %q:\n%s", want, text)
		}
	}

	events := loggedEvents(t, home)
	if last := events[len(events)-1]; last.Tool != "find_symbol" || last.Source != "worktree" || last.Matches != 1 {
		t.Errorf("the hit was not logged as coming from the worktree: %+v", last)
	}
	if _, err := os.Stat(filepath.Join(wt, ".rts")); !os.IsNotExist(err) {
		t.Errorf("a .rts directory was created in the worktree")
	}
}

func TestFindSymbol_AMainIndexHitIsAnsweredAsBefore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root, _ := branchWorktree(t)

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "User"}))
	if !strings.HasPrefix(text, `Found 1 symbol(s) named "User":`) || strings.Contains(text, "worktree") {
		t.Errorf("a main-index hit should be answered from the main index alone:\n%s", text)
	}
	events := loggedEvents(t, home)
	if last := events[len(events)-1]; last.Source != "" {
		t.Errorf("a main-index hit was logged with source %q", last.Source)
	}
}

func TestFindSymbol_AMainCheckoutSessionMissesAsBefore(t *testing.T) {
	root, _ := branchWorktree(t)
	checkoutRoot = root
	// On disk in the main checkout but not in its index: only the index
	// answers a main-checkout session, as before.
	writeInto(t, root, "app/components/chart_legend_row.rb", "class ChartLegendRow\nend\n")

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "ChartLegendRow"}))
	if !strings.HasPrefix(text, `No symbols named "ChartLegendRow" found in the index.`) || strings.Contains(text, "worktree") {
		t.Errorf("a session in the main checkout should not look in other worktrees:\n%s", text)
	}
}

func TestFindSymbol_KeepsTheWorktreeIndexUntilTheBranchMoves(t *testing.T) {
	root, wt := branchWorktree(t)

	resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "ChartLegendRow"}))
	built, err := index.CheckoutIndex(wt)
	if err != nil {
		t.Fatal(err)
	}

	// Another miss on an unchanged worktree reuses the index already built.
	resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "ChartLegendRow"}))
	if again, _ := index.CheckoutIndex(wt); again != built {
		t.Errorf("an unchanged worktree was indexed again")
	}

	// A class the session adds afterwards is found on the next lookup.
	writeInto(t, wt, "app/models/add_meeting_screenshot.rb", "class AddMeetingScreenshot\nend\n")
	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "AddMeetingScreenshot"}))
	if !strings.Contains(text, "app/models/add_meeting_screenshot.rb:1") || !strings.Contains(text, "this worktree's branch") {
		t.Errorf("a class added on the branch after the first lookup was not found:\n%s", text)
	}
}

// movedOnBranch is a main checkout indexed from real files, with fingerprints,
// and a linked worktree on branch "dev-3551-publish" that has moved, renamed,
// deleted and added definitions against it. The session is placed in the
// worktree, and every build or reuse of the worktree's index is counted.
func movedOnBranch(t *testing.T) (root, wt string, built *int) {
	t.Helper()

	root = knowledgeProject(t)
	writeInto(t, root, "app/models/report.rb", "class Report\n  def publish\n  end\nend\n")
	writeInto(t, root, "app/models/page.rb", "class Page\n  def render\n  end\nend\n")
	writeInto(t, root, "app/models/legacy_export.rb", "class LegacyExport\nend\n")
	writeInto(t, root, "app/models/obsolete.rb", "class Obsolete\nend\n")
	symbols, err := index.BuildIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.Write(root, symbols); err != nil {
		t.Fatal(err)
	}
	fp, err := index.BuildFingerprints(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := index.WriteFingerprints(root, fp); err != nil {
		t.Fatal(err)
	}

	wt = asLinkedWorktree(t, root)
	writeInto(t, root, ".git/worktrees/wt/HEAD", "ref: refs/heads/dev-3551-publish\n")
	writeInto(t, wt, "app/models/user.rb", "class User\nend\n")
	writeInto(t, wt, "app/models/page.rb", "class Page\n  def render\n  end\nend\n")
	writeInto(t, wt, "app/models/report.rb", "class Report\n  # Published reports are frozen.\n\n\n  def publish\n  end\nend\n")
	writeInto(t, wt, "app/services/publisher.rb", "class Publisher\n  def publish\n  end\nend\n")
	writeInto(t, wt, "app/models/exports/legacy_export.rb", "class LegacyExport\nend\n")

	previous := checkoutRoot
	checkoutRoot = wt
	count := 0
	previousIndex := checkoutIndex
	checkoutIndex = func(dir string) (*index.IndexFile, error) {
		count++
		return index.CheckoutIndex(dir)
	}
	t.Cleanup(func() {
		checkoutRoot = previous
		checkoutIndex = previousIndex
	})
	return root, wt, &count
}

func TestFindSymbol_AMethodTheBranchMovedIsAnsweredFromTheBranch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root, _, built := movedOnBranch(t)

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "publish"}))
	for _, want := range []string{
		"# Lines marked (branch) are from this worktree's branch (dev-3551-publish), where the file differs from the main checkout.",
		`Found 2 symbol(s) named "publish":`,
		"app/models/report.rb:5  (branch)",
		"app/services/publisher.rb:2  (branch)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("find_symbol is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "report.rb:2") {
		t.Errorf("the main checkout's line was given for a method the branch moved:\n%s", text)
	}
	if *built != 1 {
		t.Errorf("the worktree's index was consulted %d times, want 1", *built)
	}

	events := loggedEvents(t, home)
	if last := events[len(events)-1]; last.Source != "worktree" || last.Matches != 2 {
		t.Errorf("a corrected hit was not logged as coming from the worktree: %+v", last)
	}
}

func TestFindSymbol_AFileTheBranchRenamedIsAnsweredAtItsNewPath(t *testing.T) {
	root, _, _ := movedOnBranch(t)

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "LegacyExport"}))
	if !strings.Contains(text, "app/models/exports/legacy_export.rb:1  (branch)") || strings.Contains(text, "app/models/legacy_export.rb") {
		t.Errorf("a class whose file the branch renamed was not answered at its new path:\n%s", text)
	}
}

func TestFindSymbol_AClassTheBranchDeletedIsAMissThatSaysSo(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root, _, _ := movedOnBranch(t)

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "Obsolete"}))
	if !strings.HasPrefix(text, `# This worktree's branch (dev-3551-publish) has no "Obsolete"; the main checkout has it in app/models/obsolete.rb, which the branch changed or removed.`) {
		t.Errorf("a class the branch deleted was not reported as gone from the branch:\n%s", text)
	}
	if strings.Contains(text, "obsolete.rb:1") {
		t.Errorf("a class the branch deleted was still given a line:\n%s", text)
	}
	events := loggedEvents(t, home)
	if last := events[len(events)-1]; last.Source != "worktree" || last.Matches != 0 {
		t.Errorf("a hit the branch removed was not logged as a worktree answer: %+v", last)
	}
}

func TestFindSymbol_AnIdenticalFileKeepsTheMainAnswerWithoutIndexingTheWorktree(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root, _, built := movedOnBranch(t)

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "render"}))
	if !strings.HasPrefix(text, `Found 1 symbol(s) named "render":`) || !strings.Contains(text, "app/models/page.rb:2\n") || strings.Contains(text, "branch") {
		t.Errorf("a hit in a file the branch left alone should be the main index's answer:\n%s", text)
	}
	if *built != 0 {
		t.Errorf("the worktree's index was consulted for a hit in an identical file")
	}
	events := loggedEvents(t, home)
	if last := events[len(events)-1]; last.Source != "" {
		t.Errorf("an unchanged main-index hit was logged with source %q", last.Source)
	}
}

func TestFindSymbol_AMainCheckoutSessionIsNotCorrected(t *testing.T) {
	root, _, built := movedOnBranch(t)
	checkoutRoot = root

	text := resultText(t, callTool(t, root, "find_symbol", map[string]interface{}{"name": "publish"}))
	if !strings.HasPrefix(text, `Found 1 symbol(s) named "publish":`) || !strings.Contains(text, "app/models/report.rb:2\n") || strings.Contains(text, "branch") {
		t.Errorf("a main-checkout session should be answered from the main index alone:\n%s", text)
	}
	if *built != 0 {
		t.Errorf("a main-checkout session consulted a worktree's index")
	}
}
