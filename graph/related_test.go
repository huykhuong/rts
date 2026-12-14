package graph

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"rts/index"
)

// fileMap saves a map whose members are the given files, writing each one
// first so it resolves.
func fileMap(t *testing.T, db *sql.DB, root string, idx *index.IndexFile, name string, files ...string) {
	t.Helper()

	f := Feature{Name: name, Summary: name + "."}
	for _, file := range files {
		write(t, root, file, "# "+file+"\n")
		f.Members = append(f.Members, Member{Ref: file})
	}
	saved(t, db, root, idx, f)
}

// relatedSection returns the "Related maps" part of a map's answer, or "".
func relatedSection(t *testing.T, db *sql.DB, root string, idx *index.IndexFile, name string) string {
	t.Helper()

	text, err := Touchpoints(db, root, "", idx, name, 1)
	if err != nil {
		t.Fatalf("Touchpoints: %v", err)
	}
	i := strings.Index(text, "\nRelated maps")
	if i < 0 {
		return ""
	}
	return text[i:]
}

func TestRelated_IgnoresHubs(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)

	// lib/hub.rb is in exactly hubMaps maps; lib/a.rb and lib/b.rb in two.
	fileMap(t, db, root, idx, "one", "lib/hub.rb", "lib/a.rb", "lib/b.rb", "lib/only_one.rb")
	fileMap(t, db, root, idx, "two", "lib/hub.rb", "lib/a.rb", "lib/b.rb")
	for i := 3; i <= hubMaps; i++ {
		fileMap(t, db, root, idx, fmt.Sprintf("hubby %d", i), "lib/hub.rb", fmt.Sprintf("lib/own_%d.rb", i))
	}
	// Shares one file: one non-hub ref is not enough.
	fileMap(t, db, root, idx, "three", "lib/only_one.rb")

	got := relatedSection(t, db, root, idx, "one")
	want := "\nRelated maps (they share code with this one; call touchpoints with a name to open it):\n" +
		"  two: lib/a.rb, lib/b.rb\n"
	if got != want {
		t.Errorf("only the pair sharing two non-hub files should be listed, without the hub:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestRelated_RarityBeatsRawCount(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)

	// "rare" shares two files only it and "core" hold (weight 1 + 1 = 2).
	// "common" shares three files that "core", "common" and "other" all hold
	// (weight 3 × 1/2 = 1.5): more files, but each says less.
	fileMap(t, db, root, idx, "core", "lib/x.rb", "lib/y.rb", "lib/p.rb", "lib/q.rb", "lib/r.rb")
	fileMap(t, db, root, idx, "common", "lib/p.rb", "lib/q.rb", "lib/r.rb")
	fileMap(t, db, root, idx, "other", "lib/p.rb", "lib/q.rb", "lib/r.rb")
	fileMap(t, db, root, idx, "rare", "lib/x.rb", "lib/y.rb")

	got := relatedSection(t, db, root, idx, "core")
	if !strings.Contains(got, "  rare: lib/x.rb, lib/y.rb\n  common: lib/p.rb, lib/q.rb, lib/r.rb\n  other: ") {
		t.Errorf("two rare shared files should outrank three common ones:\n%s", got)
	}
}

func TestRelated_ListsRarestRefsFirst(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)

	fileMap(t, db, root, idx, "core", "lib/a_common.rb", "lib/z_rare.rb")
	fileMap(t, db, root, idx, "near", "lib/a_common.rb", "lib/z_rare.rb")
	fileMap(t, db, root, idx, "far", "lib/a_common.rb")

	if got := relatedSection(t, db, root, idx, "core"); !strings.Contains(got, "  near: lib/z_rare.rb, lib/a_common.rb\n") {
		t.Errorf("the file only these two maps hold should lead the line:\n%s", got)
	}
}

func TestRelated_CapsMapsAndTruncatesRefs(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)

	fileMap(t, db, root, idx, "core", "lib/a.rb", "lib/b.rb", "lib/c.rb", "lib/d.rb", "lib/e.rb",
		"lib/f.rb", "lib/g.rb", "lib/h.rb",
		"lib/i.rb", "lib/j.rb", "lib/k.rb", "lib/l.rb", "lib/m.rb", "lib/n.rb")
	fileMap(t, db, root, idx, "five", "lib/a.rb", "lib/b.rb", "lib/c.rb", "lib/d.rb", "lib/e.rb")
	fileMap(t, db, root, idx, "three", "lib/f.rb", "lib/g.rb", "lib/h.rb")
	fileMap(t, db, root, idx, "pair one", "lib/i.rb", "lib/j.rb")
	fileMap(t, db, root, idx, "pair two", "lib/k.rb", "lib/l.rb")
	fileMap(t, db, root, idx, "pair three", "lib/m.rb", "lib/n.rb")

	got := relatedSection(t, db, root, idx, "core")
	want := "\nRelated maps (they share code with this one; call touchpoints with a name to open it):\n" +
		"  five: lib/a.rb, lib/b.rb, +3\n" +
		"  three: lib/f.rb, lib/g.rb, lib/h.rb\n" +
		"  pair one: lib/i.rb, lib/j.rb\n"
	if got != want {
		t.Errorf("want three maps, at most three names a line:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestRelated_OrderIsDeterministic(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)

	// "wide" and the two pairs all weigh 2; "wide" shares more files, and
	// the pairs fall back to their names.
	fileMap(t, db, root, idx, "core", "lib/a.rb", "lib/b.rb", "lib/c.rb", "lib/d.rb",
		"lib/e.rb", "lib/f.rb", "lib/g.rb", "lib/h.rb")
	fileMap(t, db, root, idx, "zeta", "lib/a.rb", "lib/b.rb")
	fileMap(t, db, root, idx, "Alpha", "lib/g.rb", "lib/h.rb")
	fileMap(t, db, root, idx, "wide", "lib/c.rb", "lib/d.rb", "lib/e.rb", "lib/f.rb")
	fileMap(t, db, root, idx, "wide too", "lib/c.rb", "lib/d.rb", "lib/e.rb", "lib/f.rb")

	first := relatedSection(t, db, root, idx, "core")
	if !strings.Contains(first, "  wide: lib/c.rb, lib/d.rb, +2\n  wide too: lib/c.rb, lib/d.rb, +2\n  Alpha: lib/g.rb, lib/h.rb\n") {
		t.Errorf("ties should break on shared count, then name:\n%s", first)
	}
	for i := 0; i < 20; i++ {
		if again := relatedSection(t, db, root, idx, "core"); again != first {
			t.Fatalf("order changed between reads:\n%s\nthen:\n%s", first, again)
		}
	}
}

func TestRelated_AMapWithNoneReadsAsBefore(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)
	saved(t, db, root, idx, boardTemplates())
	// Shares one member: below the minimum, so not related.
	saved(t, db, root, idx, Feature{Name: "boards", Summary: "s", Members: []Member{{Ref: "BoardTemplate"}, {Ref: "Board"}}})

	text, err := Touchpoints(db, root, "", idx, "board templates", 1)
	if err != nil {
		t.Fatalf("Touchpoints: %v", err)
	}

	var id int64
	if err := db.QueryRow("SELECT id FROM features WHERE name = 'board templates'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	f, err := load(db, id)
	if err != nil {
		t.Fatal(err)
	}
	var before strings.Builder
	renderFeature(&before, root, "", f)
	if text != before.String() {
		t.Errorf("a map with no related maps changed:\ngot:\n%s\nwant:\n%s", text, before.String())
	}
}
