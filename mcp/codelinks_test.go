package mcp

import (
	"reflect"
	"testing"

	"rts/graph"
	"rts/index"
)

// codeLinkedProject has an index on disk and three maps whose classes
// reference each other: billing's Invoice uses pricing's Pricing, and
// checkout's Checkout uses Invoice.
func codeLinkedProject(t *testing.T) string {
	t.Helper()

	root := knowledgeProject(t)
	var symbols []index.Symbol
	for path, src := range map[string]string{
		"app/models/invoice.rb":  "class Invoice\n  def total = Pricing.for(self)\nend\n",
		"app/models/pricing.rb":  "class Pricing\nend\n",
		"app/models/checkout.rb": "class Checkout\n  def pay = Invoice.create!\nend\n",
	} {
		writeInto(t, root, path, src)
	}
	for _, c := range []struct{ name, path string }{
		{"Invoice", "app/models/invoice.rb"},
		{"Pricing", "app/models/pricing.rb"},
		{"Checkout", "app/models/checkout.rb"},
	} {
		symbols = append(symbols, index.Symbol{Name: c.name, Kind: "class", Path: c.path, Line: 1})
	}
	if err := index.Write(root, symbols); err != nil {
		t.Fatalf("index.Write: %v", err)
	}
	idx, err := index.Load(root)
	if err != nil {
		t.Fatal(err)
	}

	db, err := graph.Open(root)
	if err != nil {
		t.Fatalf("graph.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	for name, class := range map[string]string{"billing": "Invoice", "pricing": "Pricing", "checkout": "Checkout"} {
		f := graph.Feature{Name: name, Summary: name + ".", Members: []graph.Member{{Ref: class}}}
		if problems := graph.Resolve(root, "", idx, &f); len(problems) > 0 {
			t.Fatalf("Resolve %s: %v", name, problems)
		}
		if _, err := graph.Record(db, f); err != nil {
			t.Fatalf("Record %s: %v", name, err)
		}
	}
	return root
}

func TestTouchpoints_LogsCodeLinksAndTheirFollows(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := codeLinkedProject(t)
	logger := NewEventLogger("s1", root)

	first := openMap(t, root, logger, "billing")
	if !reflect.DeepEqual(first.CodeLinksShown, []string{"checkout", "pricing"}) {
		t.Errorf("code_links_shown = %q, want [checkout pricing]", first.CodeLinksShown)
	}
	if first.CodeFilesScanned == 0 {
		t.Errorf("the first call built the code reference cache but logged no files scanned")
	}
	if first.FollowedCodeLink != "" || first.FollowedRelated != "" {
		t.Errorf("a first call followed something: %+v", first)
	}

	ev := openMap(t, root, logger, "Checkout ")
	if ev.FollowedCodeLink != "billing" {
		t.Errorf("followed_code_link = %q, want billing", ev.FollowedCodeLink)
	}
	if ev.FollowedRelated != "" {
		t.Errorf("a code link was counted as a related-maps follow from %q", ev.FollowedRelated)
	}
	if ev.CodeFilesScanned != 0 {
		t.Errorf("a warm call logged %d files scanned", ev.CodeFilesScanned)
	}

	// Another session's pointers are its own.
	other := NewEventLogger("s2", root)
	if ev := openMap(t, root, other, "pricing"); ev.FollowedCodeLink != "" {
		t.Errorf("another session's code link counted as a follow from %q", ev.FollowedCodeLink)
	}
}
