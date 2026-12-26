package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"rts/graph"
)

// A running server keeps its caches and logger for the whole session, and
// `rts graph rm`, `rename` and `restore` run in another process. The server
// must see each change on its next call, with no restart.
func TestRunningServer_SeesMapsRemovedRenamedAndRestoredElsewhere(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := categorizedProject(t)

	logger := NewEventLogger("s1", root)
	files, indexCache := NewFileCache(), NewIndexCache(root)
	touchpoints := func(name string) string {
		return resultText(t, captureStdout(t, func() {
			handleToolsCall(toolCall(t, "touchpoints", map[string]interface{}{"name": name}), json.RawMessage("1"), root, "s1", files, indexCache, logger)
		}))
	}
	if text := touchpoints("accounts"); !strings.Contains(text, "Feature: accounts") {
		t.Fatalf("before: %s", text)
	}
	if text := touchpoints("billing runs"); !strings.Contains(text, "Feature: billing runs") {
		t.Fatalf("before: %s", text)
	}

	db, err := graph.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	_, p, err := graph.Rename(db, nil, "accounts", "customer accounts", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	_, p, err = graph.Remove(db, []string{"billing runs"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	if text := touchpoints("customer accounts"); !strings.Contains(text, "Feature: customer accounts") || !strings.Contains(text, "Filed under: Customers") {
		t.Errorf("the renamed map is not seen under its new name:\n%s", text)
	}
	if text := touchpoints("accounts"); strings.Contains(text, "Feature: accounts") {
		t.Errorf("the old name still opens the map:\n%s", text)
	}
	if text := touchpoints("billing runs"); strings.Contains(text, "Feature: billing runs") {
		t.Errorf("the removed map is still served:\n%s", text)
	}

	db, err = graph.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	_, p, err = graph.Restore(db, nil, "billing runs", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if text := touchpoints("billing runs"); !strings.Contains(text, "Feature: billing runs") {
		t.Errorf("the restored map is not served:\n%s", text)
	}
}
