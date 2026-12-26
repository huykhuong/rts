package doctor

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rts/graph"
	"rts/internal/logsafe"
)

func TestMain(m *testing.M) { os.Exit(logsafe.Main(m.Run)) }

// fixture builds a synthetic graph.db in a temp project: categories are
// added top-level or under a parent, maps are filed or left unfiled.
type fixture struct {
	t    *testing.T
	root string
	db   *sql.DB
	ids  map[string]int64
	maps int64
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	db, err := graph.Open(root)
	if err != nil {
		t.Fatalf("graph.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &fixture{t: t, root: root, db: db, ids: map[string]int64{}}
}

// category adds a category; parent "" makes it top-level.
func (f *fixture) category(name, parent string) {
	f.t.Helper()
	var p any
	if parent != "" {
		p = f.ids[parent]
	}
	res, err := f.db.Exec("INSERT INTO categories (name, parent_id, description, ord) VALUES (?, ?, 'scope', ?)", name, p, len(f.ids))
	if err != nil {
		f.t.Fatalf("insert category %s: %v", name, err)
	}
	f.ids[name], _ = res.LastInsertId()
}

// feature adds a map and files it: listing "primary", "also" or "" for none.
func (f *fixture) feature(name, category, listing string) {
	f.t.Helper()
	res, err := f.db.Exec("INSERT INTO features (name, summary, updated_at) VALUES (?, 'summary', '2026-01-01T00:00:00Z')", name)
	if err != nil {
		f.t.Fatalf("insert feature %s: %v", name, err)
	}
	id, _ := res.LastInsertId()
	if listing == "" {
		return
	}
	if _, err := f.db.Exec("INSERT INTO feature_categories (feature_id, category_id, listing) VALUES (?, ?, ?)", id, f.ids[category], listing); err != nil {
		f.t.Fatalf("file feature %s: %v", name, err)
	}
}

// many files n maps named prefix1..prefixN under a category.
func (f *fixture) many(prefix string, n int, category, listing string) {
	for i := 1; i <= n; i++ {
		f.feature(fmt.Sprintf("%s%d", prefix, i), category, listing)
	}
}

// render runs the categories check on the fixture and renders it as doctor
// would print it.
func (f *fixture) render() (check, string, bool) {
	f.t.Helper()
	_ = f.db.Close()
	c, ok := checkCategories(f.root)
	var buf bytes.Buffer
	if ok {
		report(&buf, []check{c})
	}
	return c, buf.String(), ok
}

// healthy files two or more maps under every category that can hold any.
func (f *fixture) healthy() {
	f.category("Boards", "")
	f.category("Templates", "Boards")
	f.category("Charts", "Boards")
	f.category("Billing", "")
	f.many("template", 3, "Templates", "primary")
	f.many("chart", 2, "Charts", "primary")
	f.many("invoice", 4, "Billing", "primary")
}

func TestCheckCategories_Healthy(t *testing.T) {
	f := newFixture(t)
	f.healthy()
	c, out, ok := f.render()
	if !ok {
		t.Fatal("check did not run")
	}
	if c.status != statusPass {
		t.Fatalf("status = %s, want PASS:\n%s", c.status, out)
	}
	if want := "2 (2 subcategories), 9 maps filed"; c.detail != want {
		t.Errorf("detail = %q, want %q", c.detail, want)
	}
	if strings.Contains(c.detail, "\n") {
		t.Errorf("a healthy tree should print one line, got:\n%s", out)
	}
}

func TestCheckCategories_Oversized(t *testing.T) {
	f := newFixture(t)
	f.category("Boards", "")
	f.category("Charts", "Boards")
	f.category("Templates", "Boards")
	f.category("Billing", "")
	f.many("chart", 26, "Charts", "primary")
	f.many("template", 25, "Templates", "primary") // at the limit: fine
	f.many("invoice", 30, "Billing", "primary")
	// Also-listings are mentioned, not counted as primary: these maps are
	// filed in Other and listed in Billing too.
	f.category("Other", "")
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("extra%d", i)
		f.feature(name, "Other", "primary")
		if _, err := f.db.Exec("INSERT INTO feature_categories (feature_id, category_id, listing) SELECT id, ?, 'also' FROM features WHERE name = ?", f.ids["Billing"], name); err != nil {
			t.Fatal(err)
		}
	}
	f.category("Misc", "")
	f.many("misc", 32, "Misc", "primary")
	c, out, _ := f.render()
	if c.status != statusWarn {
		t.Fatalf("status = %s, want WARN:\n%s", c.status, out)
	}
	for _, want := range []string{
		`"Boards / Charts" holds 26 maps; consider splitting it`,
		`"Billing" holds 30 maps (plus 3 also-listed); consider splitting it`,
		`"Misc" holds 32 maps`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Templates") && strings.Contains(out, "Templates\" holds") {
		t.Errorf("a category at exactly 25 maps was flagged:\n%s", out)
	}
}

func TestCheckCategories_AlsoListingsAloneDoNotWarn(t *testing.T) {
	f := newFixture(t)
	f.category("Boards", "")
	f.category("Billing", "")
	f.many("board", 3, "Boards", "primary")
	for i := 1; i <= 27; i++ {
		f.feature(fmt.Sprintf("b%d", i), "Boards", "primary")
		_, err := f.db.Exec("INSERT INTO feature_categories (feature_id, category_id, listing) SELECT id, ?, 'also' FROM features WHERE name = ?", f.ids["Billing"], fmt.Sprintf("b%d", i))
		if err != nil {
			t.Fatal(err)
		}
	}
	c, out, _ := f.render()
	if strings.Contains(out, `"Billing" holds`) {
		t.Errorf("27 also-listings were treated as primary filings:\n%s", out)
	}
	if !strings.Contains(out, `"Boards" holds 30 maps`) {
		t.Errorf("Boards (30 primary) not flagged:\n%s", out)
	}
	_ = c
}

func TestCheckCategories_MapsOnTopLevelWithSubcategories(t *testing.T) {
	f := newFixture(t)
	f.healthy()
	f.feature("stray", "Boards", "primary")
	c, out, _ := f.render()
	if c.status != statusWarn {
		t.Fatalf("status = %s, want WARN:\n%s", c.status, out)
	}
	if !strings.Contains(out, `"Boards" has subcategories yet 1 map filed on it directly (stray)`) {
		t.Errorf("stray filing not reported:\n%s", out)
	}
}

func TestCheckCategories_Unfiled(t *testing.T) {
	f := newFixture(t)
	f.healthy()
	for _, n := range []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf"} {
		f.feature(n, "", "")
	}
	c, out, _ := f.render()
	if c.status != statusWarn {
		t.Fatalf("status = %s, want WARN:\n%s", c.status, out)
	}
	for _, want := range []string{
		"7 maps not filed yet (alpha, bravo, charlie, delta, echo, +2 more)",
		"record_feature",
		"9 maps filed", // unfiled maps are not counted as filed
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "foxtrot") {
		t.Errorf("more than 5 names listed:\n%s", out)
	}
}

func TestCheckCategories_NotesForEmptyAndSingle(t *testing.T) {
	f := newFixture(t)
	f.category("Boards", "")
	f.category("Charts", "Boards")
	f.category("Empty sub", "Boards")
	f.category("Archive", "")
	f.category("Reports", "")
	f.many("chart", 3, "Charts", "primary")
	f.feature("quarterly", "Reports", "primary")
	c, out, _ := f.render()
	if c.status != statusPass {
		t.Fatalf("notes must not warn; status = %s:\n%s", c.status, out)
	}
	for _, want := range []string{
		"note: no maps in Boards / Empty sub, Archive",
		"note: only one map in Reports",
		"3 (2 subcategories), 4 maps filed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestCheckCategories_EmptyTree(t *testing.T) {
	f := newFixture(t)
	f.category("Boards", "")
	f.category("Billing", "")
	c, out, ok := f.render()
	if !ok {
		t.Fatal("check did not run")
	}
	if c.status != statusPass {
		t.Fatalf("status = %s, want PASS:\n%s", c.status, out)
	}
	if !strings.Contains(out, "2, 0 maps filed") || !strings.Contains(out, "note: no maps in Boards, Billing") {
		t.Errorf("empty tree not summarised:\n%s", out)
	}
}

func TestCheckCategories_NoCategoriesLeavesOutputUnchanged(t *testing.T) {
	f := newFixture(t)
	f.feature("unfiled map", "", "")
	if _, out, ok := f.render(); ok {
		t.Errorf("a project without categories got a categories line:\n%s", out)
	}

	// No graph at all.
	if _, ok := checkCategories(t.TempDir()); ok {
		t.Error("a project without a graph got a categories line")
	}

	// And collect adds nothing: same checks as with no graph file.
	home := t.TempDir()
	bare := t.TempDir()
	with := collect("unknown", f.root, home, fixedNow)
	without := collect("unknown", bare, home, fixedNow)
	if len(with) != len(without) {
		t.Errorf("collect returned %d checks with an uncategorized graph, %d without", len(with), len(without))
	}
	for _, c := range with {
		if c.name == "categories" {
			t.Error("collect added a categories check to a project without categories")
		}
	}
}

func TestCollect_AddsCategoriesCheck(t *testing.T) {
	f := newFixture(t)
	f.healthy()
	_ = f.db.Close()
	checks := collect("unknown", f.root, t.TempDir(), fixedNow)
	findCheck(t, checks, "categories")
}

func TestCheckCategories_NeverWritesTheGraph(t *testing.T) {
	f := newFixture(t)
	f.healthy()
	_ = f.db.Close()
	path := graph.Path(f.root)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	checkCategories(f.root)
	after, _ := os.Stat(path)
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Error("checkCategories changed graph.db")
	}
	if _, err := os.Stat(filepath.Join(f.root, ".rts", "graph.db")); err != nil {
		t.Error(err)
	}
}

func TestReport_IndentsExtraLines(t *testing.T) {
	var buf bytes.Buffer
	report(&buf, []check{{"categories", statusWarn, "1, 0 maps filed\nwarn: x"}})
	if !strings.Contains(buf.String(), "  [WARN] categories  1, 0 maps filed\n                     warn: x\n") {
		t.Errorf("continuation line not aligned:\n%s", buf.String())
	}
}
