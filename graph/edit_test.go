package graph

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// mapState is everything a map has, keyed by its id or name, for comparing
// a map before a removal or rename with the map after the undo.
type mapState struct {
	Feature Feature
	Filed   *filedSnapshot
	Refs    map[string]string
}

func stateOf(t *testing.T, db *sql.DB, name string) mapState {
	t.Helper()
	var id int64
	if err := db.QueryRow("SELECT id FROM features WHERE name = ?", name).Scan(&id); err != nil {
		t.Fatalf("no map %q: %v", name, err)
	}
	s, err := takeSnapshot(db, id)
	if err != nil {
		t.Fatal(err)
	}
	f := s.Feature
	f.Aliases = s.Aliases
	return mapState{Feature: f, Filed: s.Filed, Refs: s.Refs}
}

func commit(t *testing.T, p *Pending) {
	t.Helper()
	if err := p.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func refusedWith(t *testing.T, err error, want string) {
	t.Helper()
	var r *Refused
	if !errors.As(err, &r) {
		t.Fatalf("error = %v, want a refusal containing %q", err, want)
	}
	if !strings.Contains(r.Error(), want) {
		t.Errorf("refusal %q lacks %q", r.Error(), want)
	}
}

// rich is categorized() with an other name on two maps, a nudge, and a
// re-save of "board templates" so it has a saved version.
func rich(t *testing.T) (string, *sql.DB) {
	t.Helper()
	root, idx, db := categorized(t)
	f := boardTemplates()
	f.Session = "s0"
	saved(t, db, root, idx, f)
	addAliases(t, db, "board templates", "layout presets")
	addAliases(t, db, "bar charts", "plots")
	if err := MarkNudged(db, "s1", []string{"board templates", "invoices"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return root, db
}

func TestRemove_ThenRestore_GivesBackTheSameMaps(t *testing.T) {
	root, db := rich(t)
	before := map[string]mapState{}
	for _, n := range []string{"board templates", "bar charts"} {
		before[n] = stateOf(t, db, n)
	}
	var oldID int64
	_ = db.QueryRow("SELECT id FROM features WHERE name = 'board templates'").Scan(&oldID)

	removed, p, err := Remove(db, []string{"Board Templates", "bar charts"})
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)

	r := removed[0]
	if r.Name != "board templates" || r.Members != 4 || r.Edges != 3 || r.Notes != 1 || r.Nudges != 1 ||
		!reflect.DeepEqual(r.Aliases, []string{"layout presets"}) || r.Category != "Boards / Templates" {
		t.Errorf("removal = %+v", r)
	}
	if removed[1].Category != "Boards / Charts" || !reflect.DeepEqual(removed[1].Also, []string{"Billing"}) {
		t.Errorf("removal = %+v", removed[1])
	}

	for _, table := range []string{"members", "edges", "notes", "feature_categories", "feature_aliases"} {
		if n := count(t, db, "SELECT count(*) FROM "+table+" WHERE feature_id = ?", oldID); n != 0 {
			t.Errorf("%d %s rows of the removed map are left", n, table)
		}
	}
	if n := count(t, db, "SELECT count(*) FROM features WHERE name IN ('board templates', 'bar charts')"); n != 0 {
		t.Errorf("the maps are still there")
	}
	if n := count(t, db, "SELECT count(*) FROM nudges WHERE feature = 'board templates'"); n != 0 {
		t.Errorf("the removed map's nudges are left")
	}
	if n := count(t, db, "SELECT count(*) FROM nudges WHERE feature = 'invoices'"); n != 1 {
		t.Errorf("another map's nudge went too")
	}
	// Board is named only by the removed map's connections.
	if n := count(t, db, "SELECT count(*) FROM refs WHERE ref IN ('Board', 'BoardTemplate')"); n != 0 {
		t.Errorf("refs only the removed map used are left")
	}
	if text, shown := touch(t, db, root, nil, "board templates"); shown.Map != "" {
		t.Errorf("touchpoints still opens the removed map:\n%s", text)
	}
	if text, shown := touch(t, db, root, nil, "layout presets"); shown.Map != "" {
		t.Errorf("touchpoints still opens the removed map by its other name:\n%s", text)
	}

	for _, n := range []string{"board templates", "bar charts"} {
		res, p, err := Restore(db, nil, n, 0)
		if err != nil {
			t.Fatalf("restore %q: %v", n, err)
		}
		commit(t, p)
		if res.Replaced || len(res.Warnings) > 0 || !res.AliasesKnown || !res.FilingKnown {
			t.Errorf("restore %q = %+v", n, res)
		}
		if got := stateOf(t, db, n); !reflect.DeepEqual(got, before[n]) {
			t.Errorf("restored %q differs:\ngot:  %+v\nwant: %+v", n, got, before[n])
		}
	}
	if text, shown := touch(t, db, root, nil, "layout presets"); shown.Map != "board templates" {
		t.Errorf("the restored map's other name does not open it:\n%s", text)
	}
	if n := count(t, db, "SELECT count(*) FROM refs WHERE ref IN ('Board', 'BoardTemplate')"); n != 2 {
		t.Errorf("refs not restored: %d", n)
	}

	// The removal is undone, so its version is now one of the map's own,
	// and the map can be removed and restored again.
	if _, p, err := Remove(db, []string{"board templates"}); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	if _, p, err := Restore(db, nil, "board templates", 0); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	if got := stateOf(t, db, "board templates"); !reflect.DeepEqual(got, before["board templates"]) {
		t.Errorf("second round trip differs:\ngot:  %+v\nwant: %+v", got, before["board templates"])
	}
}

func TestRemove_RefusesWholeWhenANameIsWrong(t *testing.T) {
	_, db := rich(t)
	_, _, err := Remove(db, []string{"board templates", "nope"})
	refusedWith(t, err, `no map is named "nope"`)
	_, _, err = Remove(db, []string{"plots"})
	refusedWith(t, err, `"plots" is another name of the map "bar charts"`)
	_, _, err = Remove(db, []string{"invoices", "INVOICES"})
	refusedWith(t, err, "are the same map")
	if n := count(t, db, "SELECT count(*) FROM features"); n != 4 {
		t.Errorf("%d maps left, want all 4", n)
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history"); n != 1 {
		t.Errorf("a refused removal wrote history: %d rows", n)
	}

	// A dry run is the real change rolled back.
	removed, p, err := Remove(db, []string{"invoices"})
	if err != nil || len(removed) != 1 {
		t.Fatal(err)
	}
	p.Rollback()
	if n := count(t, db, "SELECT count(*) FROM features WHERE name = 'invoices'"); n != 1 {
		t.Errorf("a rolled-back removal removed the map")
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history"); n != 1 {
		t.Errorf("a rolled-back removal kept its history row")
	}
}

func TestRename_CarriesWhatIsKeyedByNameAndRenamesBack(t *testing.T) {
	root, db := rich(t)
	before := stateOf(t, db, "board templates")
	historyBefore := count(t, db, "SELECT count(*) FROM feature_history WHERE name = 'board templates'")

	r, p, err := Rename(db, nil, "Board Templates", "layout library", false)
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	if r.Old != "board templates" || r.New != "layout library" || r.Nudges != 1 || len(r.Versions) != historyBefore || r.Renumbered {
		t.Errorf("rename = %+v", r)
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history WHERE name = 'layout library'"); n != historyBefore {
		t.Errorf("history not carried: %d rows", n)
	}
	if n := count(t, db, "SELECT count(*) FROM nudges WHERE feature = 'layout library'"); n != 1 {
		t.Errorf("nudge not carried")
	}
	if cat, _, _ := FiledUnder(db, "layout library"); cat != "Boards / Templates" {
		t.Errorf("filing lost: %q", cat)
	}
	after := stateOf(t, db, "layout library")
	after.Feature.Name = before.Feature.Name
	if !reflect.DeepEqual(after, before) {
		t.Errorf("rename changed more than the name:\ngot:  %+v\nwant: %+v", after, before)
	}
	if _, shown := touch(t, db, root, nil, "board templates"); shown.Map != "" {
		t.Errorf("the old name still opens the map without --keep-old-name")
	}

	if _, p, err := Rename(db, nil, "layout library", "board templates", false); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	if got := stateOf(t, db, "board templates"); !reflect.DeepEqual(got, before) {
		t.Errorf("rename back differs:\ngot:  %+v\nwant: %+v", got, before)
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history WHERE name = 'board templates'"); n != historyBefore {
		t.Errorf("history not carried back: %d rows", n)
	}
	// Its saved version still restores under the name it has now.
	if res, p, err := Restore(db, nil, "board templates", 0); err != nil || !res.Replaced {
		t.Fatalf("restore after renames: %+v %v", res, err)
	} else {
		p.Rollback()
	}
}

func TestRename_HoldsTheNewNameToTheNewMapChecks(t *testing.T) {
	_, db := rich(t)
	for name, want := range map[string]string{
		"INVOICES":        `"INVOICES" is the name of the map "invoices"`,
		"Plots":           `"Plots" is another name of the map "bar charts"`,
		"billing":         "is the name of a category",
		"templates":       "is the name of a category",
		"Boards / Charts": "spelled like a category's path",
		"  ":              "the new name is empty",
		"board templates": "already named",
		"not filed yet":   "is the name of a category",
	} {
		_, _, err := Rename(db, nil, "board templates", name, false)
		refusedWith(t, err, want)
	}
	_, _, err := Rename(db, nil, "nope", "x", false)
	refusedWith(t, err, `no map is named "nope"`)

	// The map's own other name may become its name, and stops being an
	// other name.
	r, p, err := Rename(db, nil, "board templates", "Layout Presets", false)
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	if r.DroppedAlias != "layout presets" {
		t.Errorf("dropped alias = %q", r.DroppedAlias)
	}
	if got := stateOf(t, db, "Layout Presets").Feature.Aliases; len(got) != 0 {
		t.Errorf("aliases = %v, want none", got)
	}

	// A change of letter case only is a rename too.
	if _, p, err := Rename(db, nil, "layout presets", "layout presets", false); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history WHERE name = 'layout presets'"); n != 1 {
		t.Errorf("history not carried through a case change")
	}
}

func TestRename_KeepOldNameMakesItAnOtherName(t *testing.T) {
	root, db := rich(t)
	before := stateOf(t, db, "invoices")

	r, p, err := Rename(db, nil, "invoices", "billing documents", true)
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	if !r.KeptOldName {
		t.Errorf("rename = %+v", r)
	}
	if text, shown := touch(t, db, root, nil, "invoices"); shown.Map != "billing documents" || shown.Alias != "invoices" {
		t.Errorf("the old name should open the map as an other name:\n%s", text)
	}

	// Renaming back drops the other name again: the round trip is exact.
	if _, p, err := Rename(db, nil, "billing documents", "invoices", false); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	if got := stateOf(t, db, "invoices"); !reflect.DeepEqual(got, before) {
		t.Errorf("round trip differs:\ngot:  %+v\nwant: %+v", got, before)
	}

	// An old name the alias rules refuse refuses the whole rename.
	long := strings.Repeat("long name ", 9)
	if _, p, err := Rename(db, nil, "invoices", long, false); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	_, _, err = Rename(db, nil, long, "invoices", true)
	refusedWith(t, err, "--keep-old-name: alias")
	if n := count(t, db, "SELECT count(*) FROM features WHERE name = ?", strings.TrimSpace(long)); n != 1 {
		t.Errorf("a refused rename renamed the map")
	}
}

func TestRestore_EarlierVersionOfAMapAndBack(t *testing.T) {
	root, idx, db := categorized(t)
	v1 := stateOf(t, db, "invoices")
	f := Feature{Name: "invoices", Summary: "Rewritten.", Members: []Member{{Ref: "app/billing/invoice.rb"}}, Notes: []string{"new note"},
		Filing: &Filing{Category: "Accounts"}}
	if problems, err := CheckFiling(db, &f); err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	saved(t, db, root, idx, f)
	addAliases(t, db, "invoices", "bills")
	v2 := stateOf(t, db, "invoices")

	res, p, err := Restore(db, nil, "invoices", 0)
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	if !res.Replaced || res.Saved == 0 || len(res.Versions) != 1 {
		t.Errorf("restore = %+v", res)
	}
	if got := stateOf(t, db, "invoices"); !reflect.DeepEqual(got, v1) {
		t.Errorf("restored version differs:\ngot:  %+v\nwant: %+v", got, v1)
	}

	// The version it replaced was saved, so the restore undoes.
	if _, p, err := Restore(db, nil, "invoices", res.Saved); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	if got := stateOf(t, db, "invoices"); !reflect.DeepEqual(got, v2) {
		t.Errorf("undone restore differs:\ngot:  %+v\nwant: %+v", got, v2)
	}

	_, _, err = Restore(db, nil, "invoices", 9999)
	refusedWith(t, err, "no version 9999")
	_, _, err = Restore(db, nil, "sign in", 0)
	refusedWith(t, err, `no saved version of "sign in"`)
}

func TestRestore_RefusesANameAnotherMapHasTaken(t *testing.T) {
	root, idx, db := categorized(t)
	removed, p, err := Remove(db, []string{"invoices"})
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)

	// A new map takes the name.
	f := Feature{Name: "invoices", Summary: "Another map.", Members: []Member{{Ref: "app/auth/session.rb"}}, Filing: &Filing{Category: "Billing"}}
	if problems, err := CheckFiling(db, &f); err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	saved(t, db, root, idx, f)

	_, _, err = Restore(db, nil, "invoices", removed[0].Version)
	refusedWith(t, err, "the name is now taken by another map")
	_, _, err = Restore(db, nil, "invoices", 0)
	refusedWith(t, err, "has no earlier version kept")

	// Nor may a removed map come back under another map's other name.
	if _, p, err := Remove(db, []string{"sign in"}); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	addAliases(t, db, "bar charts", "sign in")
	_, _, err = Restore(db, nil, "sign in", 0)
	refusedWith(t, err, `"sign in" is now another name of the map "bar charts"`)
}

func TestRestore_LeavesOutWhatHasBeenTakenOrIsGone(t *testing.T) {
	_, db := rich(t)
	if _, p, err := Remove(db, []string{"bar charts"}); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	addAliases(t, db, "invoices", "plots")
	// The Charts subcategory the map was filed in is gone.
	if _, problems, err := ImportCategories(db, parseCategories(t, `{
	  "categories": [
	    {"name": "Boards", "description": "Boards.", "subcategories": [{"name": "Templates", "description": "Layouts."}]},
	    {"name": "Billing", "description": "Money."},
	    {"name": "Accounts", "description": "Users."}
	  ],
	  "assignments": {
	    "board templates": {"category": "Boards", "subcategory": "Templates", "also": []},
	    "invoices": {"category": "Billing", "subcategory": null, "also": []},
	    "sign in": {"category": "Accounts", "subcategory": null, "also": []}
	  }
	}`), false); err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}

	res, p, err := Restore(db, nil, "bar charts", 0)
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	w := strings.Join(res.Warnings, "\n")
	if !strings.Contains(w, `other name "plots" not restored`) || !strings.Contains(w, `not filed under "Boards / Charts"`) || !strings.Contains(w, `not listed in "Billing"`) {
		t.Errorf("warnings = %v", res.Warnings)
	}
	if res.Members != 1 || res.Category != "" || len(res.Aliases) != 0 {
		t.Errorf("restore = %+v", res)
	}
}

func TestRemoveThenRenameIntoTheName(t *testing.T) {
	// The proposal's merge order: remove the absorbed map, then give the
	// survivor its name.
	root, idx, db := categorized(t)
	fileMap(t, db, root, idx, "sign in", "app/auth/session.rb") // a saved version of "sign in"
	removed, p, err := Remove(db, []string{"invoices"})
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)

	r, p, err := Rename(db, nil, "sign in", "invoices", false)
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	if !r.Renumbered || len(r.Versions) != 1 || r.Versions[0] <= removed[0].Version {
		t.Errorf("rename = %+v; its versions must follow the removed map's", r)
	}

	// Two maps have had the name, so a bare restore could mean either: it
	// is refused with both listed, and --version picks.
	_, _, err = Restore(db, nil, "invoices", 0)
	refusedWith(t, err, "pass --version")
	refusedWith(t, err, fmt.Sprintf("This map's earlier versions: %d", r.Versions[0]))
	refusedWith(t, err, fmt.Sprintf("%d (removed by rts graph rm", removed[0].Version))
	res, p, err := Restore(db, nil, "invoices", r.Versions[0])
	if err != nil {
		t.Fatal(err)
	}
	p.Rollback()
	if res.From.ID != r.Versions[0] {
		t.Errorf("restore chose version %d, want the carried %d", res.From.ID, r.Versions[0])
	}
	_, _, err = Restore(db, nil, "invoices", removed[0].Version)
	refusedWith(t, err, "taken by another map")

	// Saving the map again many times never trims the removed map's version.
	for i := 0; i < 5; i++ {
		fileMap(t, db, root, idx, "invoices", "app/auth/session.rb")
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history WHERE id = ?", removed[0].Version); n != 1 {
		t.Errorf("a re-save trimmed the removed map's version")
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history WHERE name = 'invoices' AND id > ?", removed[0].Version); n != maxHistory {
		t.Errorf("the current map keeps %d versions, want %d", n, maxHistory)
	}
}

func TestPrune_SavesAMapItRemoves(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)
	fileMap(t, db, root, idx, "gone soon", "app/gone/a.rb", "app/gone/b.rb")
	fileMap(t, db, root, idx, "stays", "app/gone/a.rb", "app/models/board.rb")
	before := stateOf(t, db, "gone soon")

	for _, f := range []string{"app/gone/a.rb", "app/gone/b.rb"} {
		if err := os.Remove(filepath.Join(root, f)); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Prune(db, root, idx)
	if err != nil || res.Features != 1 {
		t.Fatalf("prune = %+v %v", res, err)
	}
	rows, err := historyOf(db, "gone soon")
	if err != nil || len(rows) != 1 || rows[0].snap.RemovedBy != removedByIndex {
		t.Fatalf("history = %+v %v", rows, err)
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history WHERE name = 'stays'"); n != 0 {
		t.Errorf("a map that kept a member was saved as removed")
	}

	if _, p, err := Restore(db, nil, "gone soon", 0); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	if got := stateOf(t, db, "gone soon"); !reflect.DeepEqual(got.Feature, before.Feature) {
		t.Errorf("restored pruned map differs:\ngot:  %+v\nwant: %+v", got.Feature, before.Feature)
	}
}

func TestRecord_ANewMapDoesNotInheritAGoneMapsVersions(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)
	// Versions of a map an older rts pruned without marking it.
	if _, err := db.Exec(`INSERT INTO feature_history (name, snapshot, replaced_at) VALUES ('ghost', '{"Name":"ghost","Summary":"old"}', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	fileMap(t, db, root, idx, "ghost", "app/ghost.rb")

	_, _, err := Restore(db, nil, "ghost", 0)
	refusedWith(t, err, "has no earlier version kept")
	rows, _ := historyOf(db, "ghost")
	if len(rows) != 1 || rows[0].snap.RemovedBy != removedEarlier {
		t.Errorf("history = %+v", rows)
	}
}

// oldTrim is the history trim of rts builds before removals were kept,
// which every session started before an upgrade still runs on each re-save.
const oldTrim = `DELETE FROM feature_history WHERE name = ?1 COLLATE NOCASE AND id NOT IN (
	SELECT id FROM feature_history WHERE name = ?1 COLLATE NOCASE ORDER BY id DESC LIMIT ?2)`

func TestRemovalVersionsSurviveTheOldTrim(t *testing.T) {
	root, idx, db := categorized(t)
	fileMap(t, db, root, idx, "sign in", "app/auth/session.rb")
	removed, p, err := Remove(db, []string{"invoices"})
	if err != nil {
		t.Fatal(err)
	}
	commit(t, p)
	if _, p, err := Rename(db, nil, "sign in", "invoices", false); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}

	// Re-saves of "invoices" by an older rts: its own row, then its trim.
	for i := 0; i < 5; i++ {
		if _, err := db.Exec(`INSERT INTO feature_history (name, snapshot, replaced_at) VALUES ('invoices', '{"Name":"invoices","Summary":"old build"}', '2026-12-26T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(oldTrim, "invoices", 3); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, "SELECT count(*) FROM feature_history WHERE id = ?", removed[0].Version); n != 1 {
		t.Fatalf("the old trim deleted the removed map's version")
	}

	// It still restores, once the name is free again.
	if _, p, err := Remove(db, []string{"invoices"}); err != nil {
		t.Fatal(err)
	} else {
		commit(t, p)
	}
	rows, err := historyOf(db, "invoices")
	if err != nil {
		t.Fatal(err)
	}
	var removals int
	for _, r := range rows {
		if r.removal() {
			removals++
		}
		if r.Name != "invoices" {
			t.Errorf("a version reads back under the name %q", r.Name)
		}
	}
	if removals != 2 {
		t.Errorf("%d removal versions, want 2", removals)
	}
}
