package mcp

import (
	"reflect"
	"strings"
	"testing"

	"rts/graph"
)

// categorizedProject is graphProject with two maps filed in a small tree:
// "accounts" in Customers, "billing runs" in Billing / Invoices.
func categorizedProject(t *testing.T) string {
	t.Helper()
	root := graphProject(t)
	writeInto(t, root, "app/billing/run.rb", "# billing run\n")

	resultText(t, callTool(t, root, "record_feature", map[string]interface{}{
		"feature": "accounts",
		"summary": "Users belong to an account.",
		"members": []map[string]string{{"ref": "Account"}, {"ref": "User"}},
	}))
	resultText(t, callTool(t, root, "record_feature", map[string]interface{}{
		"feature": "billing runs",
		"summary": "A nightly run bills every account.",
		"members": []map[string]string{{"ref": "app/billing/run.rb"}},
	}))

	cf, err := graph.ParseCategoryFile([]byte(`{
	  "categories": [
	    {"name": "Billing", "description": "Charging customers.", "subcategories": [
	      {"name": "Invoices", "description": "What is billed and when."},
	      {"name": "Coupons", "description": "Discounts."}
	    ]},
	    {"name": "Customers", "description": "Users, sign-in and teams."},
	    {"name": "Platform, auth and deploys", "description": "What runs underneath."}
	  ],
	  "assignments": {
	    "accounts": {"category": "Customers", "subcategory": null, "also": []},
	    "billing runs": {"category": "Billing", "subcategory": "Invoices", "also": [{"category": "Customers", "subcategory": null}]}
	  }
	}`))
	if err != nil {
		t.Fatal(err)
	}
	db, err := graph.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, problems, err := graph.ImportCategories(db, cf, false); err != nil || len(problems) > 0 {
		t.Fatalf("import: %v %v", problems, err)
	}
	return root
}

func newMap(name string) map[string]interface{} {
	return map[string]interface{}{
		"feature": name,
		"summary": "Something new.",
		"members": []map[string]string{{"ref": "app/models/account.rb"}},
		// It shares its one file with "accounts"; that is not the point here.
		"distinct_from": []string{"accounts"},
	}
}

func TestRecordFeature_ANewMapNeedsACategoryWhenTheProjectHasThem(t *testing.T) {
	root := categorizedProject(t)

	out := callTool(t, root, "record_feature", newMap("coupon codes"))
	if !strings.Contains(out, "Nothing was saved") || !strings.Contains(out, "pass category") ||
		!strings.Contains(out, "Billing / Invoices; Billing / Coupons; Customers; Platform, auth and deploys") {
		t.Fatalf("a new map without a category should be refused with the categories listed: %s", out)
	}

	bad := newMap("coupon codes")
	bad["category"] = "Discounts"
	if out := callTool(t, root, "record_feature", bad); !strings.Contains(out, `category \"Discounts\": no such category`) {
		t.Fatalf("an unknown category should be refused: %s", out)
	}

	good := newMap("coupon codes")
	good["category"] = "coupons"
	good["also"] = []string{"Platform, auth and deploys"}
	text := resultText(t, callTool(t, root, "record_feature", good))
	if !strings.Contains(text, `Saved feature "coupon codes"`) || !strings.Contains(text, "Filed under Billing / Coupons (also listed in Platform, auth and deploys).") {
		t.Errorf("the save should say where the map was filed:\n%s", text)
	}

	// An update without a category keeps the one it has.
	update := newMap("coupon codes")
	text = resultText(t, callTool(t, root, "record_feature", update))
	if !strings.Contains(text, "Filed under Billing / Coupons (also listed in Platform, auth and deploys).") {
		t.Errorf("an update without a category should keep it, and its also-listing:\n%s", text)
	}
	update["also"] = []string{}
	if text := resultText(t, callTool(t, root, "record_feature", update)); !strings.Contains(text, "Filed under Billing / Coupons.\n") {
		t.Errorf("an empty also should clear the also-listings:\n%s", text)
	}

	tooMany := newMap("coupon codes")
	tooMany["also"] = []string{"Customers", "Invoices", "Platform, auth and deploys"}
	if out := callTool(t, root, "record_feature", tooMany); !strings.Contains(out, "3 also-listings; at most 2") {
		t.Errorf("more than two also-listings should be refused: %s", out)
	}

	clash := newMap("Invoices")
	clash["category"] = "Customers"
	if out := callTool(t, root, "record_feature", clash); !strings.Contains(out, `\"Invoices\" is the name of a category`) {
		t.Errorf("a map named like a category should be refused: %s", out)
	}
}

func TestRecordFeature_AnUnfiledMapCanBeUpdatedAndIsToldSo(t *testing.T) {
	root := categorizedProject(t)
	db, err := graph.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM feature_categories WHERE feature_id = (SELECT id FROM features WHERE name = 'accounts')"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	text := resultText(t, callTool(t, root, "record_feature", map[string]interface{}{
		"feature": "accounts",
		"summary": "Users belong to an account.",
		"members": []map[string]string{{"ref": "Account"}, {"ref": "User"}},
	}))
	if !strings.Contains(text, `Replaced feature "accounts"`) || !strings.Contains(text, `listed under "Not filed yet"`) {
		t.Errorf("an unfiled map's update should save and say how to file it:\n%s", text)
	}
}

func TestRecordFeature_WithoutCategoriesIgnoresThem(t *testing.T) {
	root := graphProject(t)

	m := newMap("accounts")
	m["category"] = "Anything"
	text := resultText(t, callTool(t, root, "record_feature", m))
	if !strings.Contains(text, `Saved feature "accounts"`) || strings.Contains(text, "Filed") {
		t.Errorf("a project without categories saves maps as before:\n%s", text)
	}
}

func TestTouchpoints_LogsTheCategoryBrowsedAndTheMapOpenedFromIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := categorizedProject(t)
	logger := NewEventLogger("s1", root)

	ev := openMap(t, root, logger, "Customers")
	if ev.Answer != "category" || ev.Category != "Customers" || ev.Matches != 2 {
		t.Errorf("a category answer should log as one, with what it browsed: %+v", ev)
	}

	ev = openMap(t, root, logger, "Billing runs")
	if ev.Answer != "hit" || ev.FollowedCategory != "Customers" {
		t.Errorf("opening a map a category listed should log the follow: %+v", ev)
	}
	if again := openMap(t, root, logger, "billing runs"); again.FollowedCategory != "" {
		t.Errorf("a repeat ask counted as a second follow: %+v", again)
	}

	other := NewEventLogger("s2", root)
	if ev := openMap(t, root, other, "accounts"); ev.FollowedCategory != "" {
		t.Errorf("another session's listing counted as a follow: %+v", ev)
	}

	if ev := openMap(t, root, logger, "Billing"); ev.Category != "Billing" || ev.Answer != "category" ||
		!reflect.DeepEqual(ev.RelatedShown, []string(nil)) {
		t.Errorf("a top-level category should log as a category answer: %+v", ev)
	}
}

func TestProjectMap_GroupsMapsByCategory(t *testing.T) {
	root := categorizedProject(t)

	text := resultText(t, callTool(t, root, "project_map", map[string]interface{}{}))
	for _, want := range []string{
		"  Billing (1) — Charging customers.\n    Invoices (1) — What is billed and when.\n      billing runs\n",
		"  Customers (2) — Users, sign-in and teams.\n    accounts\n    billing runs (also listed here)\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("project_map should group the maps by category, missing %q:\n%s", want, text)
		}
	}
}

func TestToolDescriptions_TellSessionsAboutCategories(t *testing.T) {
	out := captureStdout(t, func() { handleToolsList([]byte("1")) })
	for _, want := range []string{`"category":`, `"also":`, "a category name"} {
		if !strings.Contains(out, want) {
			t.Errorf("tools/list does not mention %s", want)
		}
	}
	if !strings.Contains(serverInstructions, "category") {
		t.Errorf("the MCP instructions should say how to browse by category")
	}
}
