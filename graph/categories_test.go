package graph

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"rts/index"
)

// categoryJSON is a small category file in the shape `rts categories import`
// reads: one category with subcategories, two without, and a filing for
// every map categorized() saves.
const categoryJSON = `{
  "categories": [
    {"name": "Boards", "description": "Everything drawn on a board.", "subcategories": [
      {"name": "Templates", "description": "Saved layouts new boards are made from."},
      {"name": "Charts", "description": "Boards that plot figures."}
    ]},
    {"name": "Billing", "description": "Invoices, coupons and payments.", "subcategories": []},
    {"name": "Accounts", "description": "Users, sign-in and teams.", "subcategories": []}
  ],
  "assignments": {
    "board templates": {"category": "Boards", "subcategory": "Templates", "also": [], "reason": "Templates are saved layouts."},
    "bar charts": {"category": "Boards", "subcategory": "Charts", "also": [{"category": "Billing", "subcategory": null}]},
    "invoices": {"category": "Billing", "subcategory": null, "also": []},
    "sign in": {"category": "Accounts", "subcategory": null, "also": []}
  },
  "duplicates": [],
  "misleading_names": []
}`

func parseCategories(t *testing.T, data string) *CategoryFile {
	t.Helper()
	cf, err := ParseCategoryFile([]byte(data))
	if err != nil {
		t.Fatalf("ParseCategoryFile: %v", err)
	}
	return cf
}

// uncategorized saves the four maps categoryJSON files, and nothing else.
func uncategorized(t *testing.T) (string, *index.IndexFile, *sql.DB) {
	t.Helper()
	root, idx := project(t)
	db := open_(t, root)
	saved(t, db, root, idx, boardTemplates())
	fileMap(t, db, root, idx, "bar charts", "app/charts/bar.rb")
	fileMap(t, db, root, idx, "invoices", "app/billing/invoice.rb")
	fileMap(t, db, root, idx, "sign in", "app/auth/session.rb")
	return root, idx, db
}

// categorized is uncategorized with categoryJSON imported.
func categorized(t *testing.T) (string, *index.IndexFile, *sql.DB) {
	t.Helper()
	root, idx, db := uncategorized(t)
	if _, problems, err := ImportCategories(db, parseCategories(t, categoryJSON), false); err != nil || len(problems) > 0 {
		t.Fatalf("import: %v %v", problems, err)
	}
	return root, idx, db
}

func touch(t *testing.T, db *sql.DB, root string, idx *index.IndexFile, query string) (string, Shown) {
	t.Helper()
	text, shown, err := TouchpointsShowing(db, root, "", idx, query, 1)
	if err != nil {
		t.Fatalf("Touchpoints(%q): %v", query, err)
	}
	return text, shown
}

func TestImportCategories_StoresTheTreeAndExportsItBack(t *testing.T) {
	_, _, db := uncategorized(t)

	res, problems, err := ImportCategories(db, parseCategories(t, categoryJSON), false)
	if err != nil || len(problems) > 0 {
		t.Fatalf("a valid file was refused: %v %v", problems, err)
	}
	if res.Categories != 3 || res.Subcategories != 2 || res.Maps != 4 || res.Also != 1 {
		t.Errorf("summary = %+v, want 3 categories, 2 subcategories, 4 maps, 1 also-listing", res)
	}

	exported, err := ExportCategories(db)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(exported)
	want, _ := json.Marshal(parseCategories(t, categoryJSON))
	if string(got) != string(want) {
		t.Errorf("export does not round-trip the import:\ngot:  %s\nwant: %s", got, want)
	}

	// What export prints imports again unchanged into another project.
	_, _, other := uncategorized(t)
	again, err := ParseCategoryFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if _, problems, err := ImportCategories(other, again, false); err != nil || len(problems) > 0 {
		t.Fatalf("an exported file was refused: %v %v", problems, err)
	}
	second, _ := ExportCategories(other)
	if b, _ := json.Marshal(second); string(b) != string(got) {
		t.Errorf("a second round trip changed the file:\n%s\n%s", b, got)
	}
}

func TestImportCategories_ListsEveryProblemAndWritesNothing(t *testing.T) {
	_, _, db := categorized(t)
	before, _ := ExportCategories(db)

	bad := `{
	  "categories": [
	    {"name": "Boards", "description": "Drawn things.", "subcategories": [
	      {"name": "Charts", "description": "Plots."},
	      {"name": "charts", "description": "Plots again."},
	      {"name": "Billing", "description": "Shares a top-level name."}
	    ]},
	    {"name": "BOARDS", "description": "Twice."},
	    {"name": "Billing", "description": ""},
	    {"name": "sign in", "description": "Shares a map's name."}
	  ],
	  "assignments": {
	    "board templates": {"category": "Boards", "subcategory": null},
	    "bar charts": {"category": "Boards", "subcategory": "Pies"},
	    "invoices": {"category": "Billing", "subcategory": "Charts", "also": [
	      {"category": "Billing", "subcategory": null},
	      {"category": "Boards", "subcategory": "Charts"},
	      {"category": "Nowhere", "subcategory": null}
	    ]},
	    "ghost map": {"category": "Billing", "subcategory": null}
	  }
	}`
	_, problems, err := ImportCategories(db, parseCategories(t, bad), false)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{
		`category "BOARDS" is listed twice`,
		`"Boards" has the subcategory "charts" twice`,
		`subcategory "Boards / Billing" has the same name as a top-level category`,
		`category "Billing" has no description`,
		`"sign in" is the name of a map and of a category`,
		`"board templates": "Boards" has subcategories; name one of them`,
		`"bar charts": "Boards" has no subcategory "Pies"`,
		`"invoices": "Billing" has no subcategories`,
		`"invoices": 3 also-listings; at most 2`,
		`"invoices": also-listing "Nowhere": no such category`,
		`"ghost map": no map has this name`,
		`"sign in" has no assignment`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("problems do not include %q:\n%s", want, joined)
		}
	}

	after, _ := ExportCategories(db)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("a refused import changed the stored tree")
	}
}

func TestImportCategories_DryRunValidatesButWritesNothing(t *testing.T) {
	_, _, db := uncategorized(t)

	res, problems, err := ImportCategories(db, parseCategories(t, categoryJSON), true)
	if err != nil || len(problems) > 0 {
		t.Fatalf("dry run refused a valid file: %v %v", problems, err)
	}
	if res.Maps != 4 {
		t.Errorf("a dry run should still summarize what it would file: %+v", res)
	}
	if tree, err := LoadTree(db); err != nil || tree != nil {
		t.Errorf("a dry run stored categories: %+v %v", tree, err)
	}
}

func TestImportCategories_ReplacesAnEarlierTree(t *testing.T) {
	_, _, db := categorized(t)

	flat := `{
	  "categories": [{"name": "Everything", "description": "The whole app."}],
	  "assignments": {
	    "board templates": {"category": "Everything"},
	    "bar charts": {"category": "Everything"},
	    "invoices": {"category": "everything"},
	    "Sign In": {"category": "Everything"}
	  }
	}`
	if _, problems, err := ImportCategories(db, parseCategories(t, flat), false); err != nil || len(problems) > 0 {
		t.Fatalf("re-import refused: %v %v", problems, err)
	}
	tree, err := LoadTree(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Top) != 1 || tree.Top[0].Name != "Everything" || tree.Top[0].Count() != 4 || len(tree.Unfiled) != 0 {
		t.Errorf("the new tree did not replace the old one: %+v", tree.Top)
	}
}

func TestTree_FindAcceptsPathsAndUniqueSubcategoryNames(t *testing.T) {
	_, _, db := categorized(t)
	tree, err := LoadTree(db)
	if err != nil {
		t.Fatal(err)
	}

	for ref, want := range map[string]string{
		"Boards":            "Boards",
		"boards":            "Boards",
		"Boards / Charts":   "Boards / Charts",
		"  boards/CHARTS  ": "Boards / Charts",
		"charts":            "Boards / Charts",
		"Billing":           "Billing",
	} {
		c, _ := tree.Find(ref)
		if c == nil || c.Path() != want {
			t.Errorf("Find(%q) = %v, want %s", ref, c, want)
		}
	}
	for _, ref := range []string{"Pies", "Billing / Charts", "Boards / "} {
		if c, _ := tree.Find(ref); c != nil {
			t.Errorf("Find(%q) = %s, want nothing", ref, c.Path())
		}
	}
}

func TestTouchpoints_TopCategoryListsItsSubcategoriesAndTheirMaps(t *testing.T) {
	root, idx, db := categorized(t)

	text, shown := touch(t, db, root, idx, "boards")
	for _, want := range []string{
		"Category: Boards (2 maps)",
		"Everything drawn on a board.",
		"Templates (1) — Saved layouts new boards are made from.",
		"    board templates\n",
		"Charts (1) — Boards that plot figures.",
		"    bar charts\n",
		"Call touchpoints with a subcategory name",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("answer is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Admins save a board layout") {
		t.Errorf("a top-level category lists names, not summaries:\n%s", text)
	}
	if shown.Category != "Boards" || !reflect.DeepEqual(shown.CategoryMaps, []string{"board templates", "bar charts"}) || shown.Map != "" {
		t.Errorf("shown = %+v", shown)
	}
}

func TestTouchpoints_LeafListsMapsWithSummariesAndMarksAlsoListings(t *testing.T) {
	root, idx, db := categorized(t)
	if _, err := db.Exec("UPDATE features SET summary = ? WHERE name = 'invoices'", strings.Repeat("Invoices are sent monthly. ", 10)); err != nil {
		t.Fatal(err)
	}

	text, shown := touch(t, db, root, idx, "Billing")
	for _, want := range []string{
		"Category: Billing (2 maps)",
		"Invoices, coupons and payments.",
		"  invoices — Invoices are sent monthly.",
		"  bar charts (also listed here; filed under Boards / Charts) — bar charts.",
		"Call touchpoints with the map's name to open it.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("answer is missing %q:\n%s", want, text)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "  invoices — ") && len(line) > len("  invoices — ")+145 {
			t.Errorf("a summary should be cut to about 140 characters: %d\n%s", len(line), line)
		}
	}
	if shown.Category != "Billing" || !reflect.DeepEqual(shown.CategoryMaps, []string{"invoices", "bar charts"}) {
		t.Errorf("shown = %+v", shown)
	}

	sub, shown := touch(t, db, root, idx, "boards / charts")
	if !strings.Contains(sub, "Category: Boards / Charts (1 map)") || !strings.Contains(sub, "  bar charts — bar charts.") || shown.Category != "Boards / Charts" {
		t.Errorf("a subcategory lists its maps:\n%s", sub)
	}
}

func TestTouchpoints_ResolvesAMapNameBeforeACategory(t *testing.T) {
	root, idx, db := categorized(t)

	// A map saved before categories existed may share a name with one;
	// the map wins, and the category stays reachable by its full path.
	fileMap(t, db, root, idx, "Charts", "app/charts/pie.rb")
	text, shown := touch(t, db, root, idx, "charts")
	if shown.Map != "Charts" || shown.Category != "" {
		t.Errorf("an exact map name should answer first: %+v\n%s", shown, text)
	}
	if _, shown := touch(t, db, root, idx, "Boards / Charts"); shown.Category != "Boards / Charts" {
		t.Errorf("the full path still reaches the subcategory: %+v", shown)
	}

	// A class name and a topic word are answered as before.
	if text, _ := touch(t, db, root, idx, "BoardTemplate"); !strings.Contains(text, "Part of: board templates") {
		t.Errorf("a class name should still answer with its maps:\n%s", text)
	}
}

func TestTouchpoints_AMapSaysWhereItIsFiled(t *testing.T) {
	root, idx, db := categorized(t)

	text, _ := touch(t, db, root, idx, "bar charts")
	if !strings.Contains(text, "Filed under: Boards / Charts (also listed in Billing)\n") {
		t.Errorf("a map in a categorized project should say where it is filed:\n%s", text)
	}

	proot, pidx, plain := uncategorized(t)
	if text, _ := touch(t, plain, proot, pidx, "bar charts"); strings.Contains(text, "Filed under") {
		t.Errorf("a project without categories shows maps as before:\n%s", text)
	}
}

func TestTouchpoints_UnfiledMapsStayReachable(t *testing.T) {
	root, idx, db := categorized(t)
	fileMap(t, db, root, idx, "coupons", "app/billing/coupon.rb")

	text, shown := touch(t, db, root, idx, "not filed yet")
	if !strings.Contains(text, "Category: Not filed yet (1 map)") || !strings.Contains(text, "  coupons — coupons.") {
		t.Errorf("a map with no category should be listed under Not filed yet:\n%s", text)
	}
	if shown.Category != UnfiledName || !reflect.DeepEqual(shown.CategoryMaps, []string{"coupons"}) {
		t.Errorf("shown = %+v", shown)
	}
}

func TestTouchpoints_ASearchMissOffersTheCategories(t *testing.T) {
	root, idx, db := categorized(t)

	miss, _ := touch(t, db, root, idx, "webhooks")
	if !strings.HasPrefix(miss, `Nothing mapped matches "webhooks"`) ||
		!strings.Contains(miss, "Browse by category instead") ||
		!strings.Contains(miss, "Boards; Billing; Accounts") {
		t.Errorf("a miss in a categorized project should offer the categories:\n%s", miss)
	}

	// A hit whose words are only in a map's files is weak: offer them too.
	weak, _ := touch(t, db, root, idx, "app billing")
	if !strings.HasPrefix(weak, "No feature is named") || !strings.Contains(weak, "Browse by category instead") {
		t.Errorf("a weak search hit should offer the categories:\n%s", weak)
	}

	// A hit on a map's name is not.
	strong, _ := touch(t, db, root, idx, "invoice")
	if !strings.HasPrefix(strong, "No feature is named") || strings.Contains(strong, "Browse by category") {
		t.Errorf("a strong hit needs no category list:\n%s", strong)
	}

	proot, pidx, plain := uncategorized(t)
	if text, _ := touch(t, plain, proot, pidx, "webhooks"); strings.Contains(text, "category") {
		t.Errorf("a project without categories answers a miss as before:\n%s", text)
	}
}

func TestCheckFiling_RequiresACategoryForANewMapOnly(t *testing.T) {
	root, idx, db := categorized(t)

	f := Feature{Name: "coupons", Summary: "Coupons.", Members: []Member{{Ref: "app/billing/invoice.rb"}}}
	problems, err := CheckFiling(db, &f)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "pass category") || !strings.Contains(problems[0], "Boards / Templates; Boards / Charts; Billing; Accounts") {
		t.Errorf("a new map with no category should be refused listing the categories: %v", problems)
	}

	// Updating a filed map keeps its category when none is given.
	existing := Feature{Name: "Invoices", Summary: "Invoices.", Members: []Member{{Ref: "app/billing/invoice.rb"}}}
	if problems, _ := CheckFiling(db, &existing); len(problems) > 0 {
		t.Errorf("an update without a category should keep the current one: %v", problems)
	}
	saved(t, db, root, idx, existing)
	if primary, _, _ := FiledUnder(db, "invoices"); primary != "Billing" {
		t.Errorf("the update lost the category: %q", primary)
	}
}

func TestCheckFiling_RefusesWhatCannotBeFiled(t *testing.T) {
	_, _, db := categorized(t)

	for _, tc := range []struct {
		name   string
		filing Filing
		want   string
	}{
		{"coupons", Filing{Category: "Coupons"}, `category "Coupons": no such category; the categories are Boards / Templates; Boards / Charts; Billing; Accounts`},
		{"coupons", Filing{Category: "Boards"}, `category "Boards" has subcategories; file the map in one of them: Boards / Templates; Boards / Charts`},
		{"coupons", Filing{Category: "Billing", Also: []string{"Accounts", "Charts", "Templates"}, SetAlso: true}, "3 also-listings; at most 2"},
		{"coupons", Filing{Category: "Billing", Also: []string{"billing"}, SetAlso: true}, `also "billing" is the map's own category`},
		{"Templates", Filing{Category: "Billing"}, `"Templates" is the name of a category`},
		{"not filed yet", Filing{Category: "Billing"}, `"not filed yet" is the name of a category`},
	} {
		f := Feature{Name: tc.name, Filing: &tc.filing}
		problems, err := CheckFiling(db, &f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
			t.Errorf("%+v: problems %v do not include %q", tc.filing, problems, tc.want)
		}
	}

	// A valid filing comes back in canonical form.
	f := Feature{Name: "coupons", Filing: &Filing{Category: "charts", Also: []string{"billing"}, SetAlso: true}}
	if problems, _ := CheckFiling(db, &f); len(problems) > 0 || f.Filing.Category != "Boards / Charts" || f.Filing.Also[0] != "Billing" {
		t.Errorf("filing = %+v, problems %v", f.Filing, problems)
	}
}

func TestCheckFiling_ChangesNothingWithoutCategories(t *testing.T) {
	_, _, db := uncategorized(t)

	f := Feature{Name: "coupons", Filing: &Filing{Category: "Anything"}}
	if problems, err := CheckFiling(db, &f); err != nil || len(problems) > 0 || f.Filing != nil {
		t.Errorf("a project without categories should ignore filing: %v %v %+v", problems, err, f.Filing)
	}
}

func TestRecord_FilesTheMap(t *testing.T) {
	root, idx, db := categorized(t)

	f := Feature{Name: "coupons", Summary: "Coupons.", Members: []Member{{Ref: "app/billing/invoice.rb"}},
		Filing: &Filing{Category: "Billing", Also: []string{"Accounts"}, SetAlso: true}}
	if problems, _ := CheckFiling(db, &f); len(problems) > 0 {
		t.Fatal(problems)
	}
	saved(t, db, root, idx, f)
	if primary, also, _ := FiledUnder(db, "coupons"); primary != "Billing" || !reflect.DeepEqual(also, []string{"Accounts"}) {
		t.Errorf("filed under %q also %q", primary, also)
	}

	// Moving it to the category it was also listed in drops that listing.
	f.Filing = &Filing{Category: "Accounts"}
	if problems, _ := CheckFiling(db, &f); len(problems) > 0 {
		t.Fatal(problems)
	}
	saved(t, db, root, idx, f)
	if primary, also, _ := FiledUnder(db, "coupons"); primary != "Accounts" || len(also) != 0 {
		t.Errorf("after the move: filed under %q also %q", primary, also)
	}

	// The reason an import gave goes with a change of category.
	g := boardTemplates()
	g.Filing = &Filing{Category: "Boards / Charts"}
	if problems, _ := CheckFiling(db, &g); len(problems) > 0 {
		t.Fatal(problems)
	}
	saved(t, db, root, idx, g)
	exported, _ := ExportCategories(db)
	if a := exported.Assignments["board templates"]; a.Reason != "" || *a.Subcategory != "Charts" {
		t.Errorf("after a move the old reason should be gone: %+v", a)
	}

	// Deleting a map deletes its filing.
	if _, err := db.Exec("DELETE FROM features WHERE name = 'coupons'"); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = db.QueryRow("SELECT count(*) FROM feature_categories WHERE feature_id NOT IN (SELECT id FROM features)").Scan(&n)
	if n != 0 {
		t.Errorf("%d filing(s) outlived their map", n)
	}
}

func TestCategories_AddedToAnExistingGraphWithoutChangingItsVersion(t *testing.T) {
	root, idx := project(t)
	db := open_(t, root)
	saved(t, db, root, idx, boardTemplates())
	if _, err := db.Exec("DROP TABLE feature_categories; DROP TABLE categories"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	reopened := open_(t, root)
	if tree, err := LoadTree(reopened); err != nil || tree != nil {
		t.Fatalf("a graph without the category tables should gain them on open: %v %v", tree, err)
	}
	var v int
	_ = reopened.QueryRow("PRAGMA user_version").Scan(&v)
	if v != SchemaVersion || SchemaVersion != 5 {
		t.Errorf("user_version = %d: an older rts sharing this graph would refuse it", v)
	}
}

func TestImportCategories_RefusesANameThatSpellsAnotherCategorysPath(t *testing.T) {
	_, _, db := uncategorized(t)

	clash := `{
	  "categories": [
	    {"name": "Boards", "description": "Drawn things.", "subcategories": [
	      {"name": "Charts", "description": "Plots."}
	    ]},
	    {"name": "Boards / Charts", "description": "Reads like the subcategory's path."},
	    {"name": "Billing", "description": "Money.", "subcategories": [
	      {"name": "Boards / Charts", "description": "So does this."}
	    ]}
	  ],
	  "assignments": {}
	}`
	_, problems, err := ImportCategories(db, parseCategories(t, clash), true)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{
		`category "Boards / Charts" is spelled like the path of "Boards / Charts"`,
		`subcategory "Billing / Boards / Charts" is spelled like the path of "Boards / Charts"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("problems do not include %q:\n%s", want, joined)
		}
	}
}

func TestRecord_FilesInTheCategoryTheCheckResolved(t *testing.T) {
	root, idx, db := uncategorized(t)

	// A tree import now refuses, written directly: a top-level category
	// whose name is another's "Category / Subcategory" path.
	for _, stmt := range []string{
		"INSERT INTO categories (id, name, parent_id, description, ord) VALUES (1, 'A / B', NULL, 'Top-level.', 0)",
		"INSERT INTO categories (id, name, parent_id, description, ord) VALUES (2, 'A', NULL, 'Parent.', 1)",
		"INSERT INTO categories (id, name, parent_id, description, ord) VALUES (3, 'B', 2, 'The subcategory.', 0)",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	f := Feature{Name: "coupons", Summary: "Coupons.", Members: []Member{{Ref: "app/billing/invoice.rb"}}, Filing: &Filing{Category: "B"}}
	if problems, _ := CheckFiling(db, &f); len(problems) > 0 {
		t.Fatal(problems)
	}
	saved(t, db, root, idx, f)

	var got int64
	if err := db.QueryRow("SELECT category_id FROM feature_categories WHERE listing = 'primary' AND feature_id = (SELECT id FROM features WHERE name = 'coupons')").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 3 {
		t.Errorf("the map was filed in category %d, want the subcategory B (3) the check resolved", got)
	}
}

func TestCheckFiling_AnUnfiledMapNeedsACategoryWithItsAlsoListings(t *testing.T) {
	root, idx, db := categorized(t)
	fileMap(t, db, root, idx, "coupons", "app/billing/coupon.rb") // saved unfiled

	f := Feature{Name: "coupons", Filing: &Filing{Also: []string{"Billing"}, SetAlso: true}}
	problems, err := CheckFiling(db, &f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(problems, "\n"), "is not filed yet, so also needs a category to go with it: pass category") {
		t.Errorf("also without a category on an unfiled map should be refused: %v", problems)
	}

	// Clearing them needs none.
	f.Filing = &Filing{Also: []string{}, SetAlso: true}
	if problems, _ := CheckFiling(db, &f); len(problems) > 0 {
		t.Errorf("an empty also on an unfiled map should pass: %v", problems)
	}
}
