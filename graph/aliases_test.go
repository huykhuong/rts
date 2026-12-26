package graph

import (
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// addAliases checks and saves other names for an existing map, failing the
// test on any problem.
func addAliases(t *testing.T, db *sql.DB, name string, aliases ...string) {
	t.Helper()
	change := &AliasChange{Add: aliases}
	problems, err := CheckAliases(db, nil, name, change)
	if err != nil || len(problems) > 0 {
		t.Fatalf("CheckAliases(%q, %v): %v %v", name, aliases, problems, err)
	}
	if _, err := UpdateAliases(db, name, "s1", change); err != nil {
		t.Fatalf("UpdateAliases: %v", err)
	}
}

func TestAliases_AnExactOtherNameOpensTheMap(t *testing.T) {
	root, idx, db := categorized(t)
	addAliases(t, db, "invoices", "monthly billing run", "Dunning")

	text, shown := touch(t, db, root, idx, "dunning")
	for _, want := range []string{
		`Matched other name "Dunning" of the map "invoices".`,
		"Feature: invoices\nFiled under: Billing\nOther names: monthly billing run; Dunning\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("answer lacks %q:\n%s", want, text)
		}
	}
	if shown.Map != "invoices" || shown.Alias != "Dunning" {
		t.Errorf("shown = %+v", shown)
	}

	// By its own name the map says nothing about a match, but still shows
	// its other names.
	text, shown = touch(t, db, root, idx, "invoices")
	if strings.Contains(text, "Matched other name") || !strings.Contains(text, "Other names: monthly billing run; Dunning") || shown.Alias != "" {
		t.Errorf("opened by name:\n%s", text)
	}
}

func TestAliases_CountLikeTheNameInWordSearch(t *testing.T) {
	root, idx, db := categorized(t)
	addAliases(t, db, "sign in", "login wall")

	hits := search(t, db, "login")
	if len(hits) != 1 || hits[0].Name != "sign in" || hits[0].score != hits[0].weight*inName {
		t.Errorf("hits = %+v, want sign in with the word counted as in its name", hits)
	}
	if text, _ := touch(t, db, root, idx, "login walls"); !strings.Contains(text, "sign in (1 files)") {
		t.Errorf("a search by the other name's words should list the map:\n%s", text)
	}
}

func TestCheckAliases_RefusesNamesTouchpointsCouldNotTellApart(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "dunning")

	change := &AliasChange{Add: []string{
		" dunning ",      // another map's other name
		"Bar Charts",     // a map's name
		"billing",        // a category's name
		"templates",      // a subcategory's name
		"not filed yet",  // the pseudo-category
		"Sign In",        // the map's own name
		"login", "LOGIN", // twice
		"", // empty
		strings.Repeat("x", MaxAliasChars+1),
	}, Remove: []string{"sso"}}
	problems, err := CheckAliases(db, nil, "sign in", change)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(problems, "\n")
	for _, want := range []string{
		`alias "dunning" is already another name of the map "invoices"`,
		`alias "Bar Charts" is the name of the map "bar charts"`,
		`alias "billing" is the name of a category`,
		`alias "templates" is the name of a category`,
		`alias "not filed yet" is the name of a category`,
		`alias "Sign In" is the map's own name`,
		`alias "LOGIN" is listed twice`,
		"aliases holds an empty name",
		"characters; keep it under",
		`remove_aliases "sso" is not one of this map's other names; it has none`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("problems lack %q:\n%s", want, all)
		}
	}
}

func TestCheckAliases_ANewMapMayNotTakeAnotherMapsOtherName(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "dunning")

	problems, err := CheckAliases(db, nil, "Dunning", nil)
	if err != nil || len(problems) != 1 || !strings.Contains(problems[0], `"Dunning" is another name of the map "invoices"`) {
		t.Errorf("problems = %v %v", problems, err)
	}
}

func TestCheckAliases_CapsHowManyAMapCarries(t *testing.T) {
	_, _, db := categorized(t)
	var many []string
	for i := 0; i <= MaxAliases; i++ {
		many = append(many, "other name "+string(rune('a'+i)))
	}
	problems, err := CheckAliases(db, nil, "invoices", &AliasChange{Add: many})
	if err != nil || len(problems) != 1 || !strings.Contains(problems[0], "at most 10") {
		t.Errorf("problems = %v %v", problems, err)
	}
}

func TestAliases_RemoveAndReAdd(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "dunning", "payment reminders")

	change := &AliasChange{Remove: []string{"DUNNING"}}
	if problems, err := CheckAliases(db, nil, "invoices", change); err != nil || len(problems) > 0 {
		t.Fatalf("%v %v", problems, err)
	}
	after, err := UpdateAliases(db, "invoices", "s1", change)
	if err != nil || !reflect.DeepEqual(after, []string{"payment reminders"}) {
		t.Fatalf("after = %v %v", after, err)
	}
	// Free again, the name can go to another map.
	addAliases(t, db, "sign in", "dunning")
	if owner, _ := AliasOwner(db, "Dunning"); owner != "sign in" {
		t.Errorf("owner = %q", owner)
	}
}

func TestRecord_KeepsOtherNamesAcrossAReplaceAndDropsThemWithTheMap(t *testing.T) {
	root, idx, db := categorized(t)
	f := Feature{Name: "coupons", Summary: "Coupons.", Members: []Member{{Ref: "app/billing/invoice.rb"}},
		AliasChange: &AliasChange{Add: []string{"discount codes"}}}
	saved(t, db, root, idx, f)

	f.AliasChange = nil
	saved(t, db, root, idx, f)
	if got, _ := Aliases(db, "coupons"); !reflect.DeepEqual(got, []string{"discount codes"}) {
		t.Errorf("a replaced map lost its other names: %v", got)
	}

	if _, err := db.Exec("DELETE FROM features WHERE name = 'coupons'"); err != nil {
		t.Fatal(err)
	}
	if owner, _ := AliasOwner(db, "discount codes"); owner != "" {
		t.Errorf("a deleted map's other name still resolves to %q", owner)
	}
}

func TestCategories_AliasesRoundTripThroughExportAndImport(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "dunning")
	addAliases(t, db, "sign in", "login")

	cf, err := ExportCategories(db)
	if err != nil {
		t.Fatal(err)
	}
	if got := cf.Assignments["invoices"].Aliases; !reflect.DeepEqual(got, []string{"dunning"}) {
		t.Fatalf("exported aliases = %v", got)
	}
	if got := cf.Assignments["board templates"].Aliases; got != nil {
		t.Errorf("a map without other names exports none: %v", got)
	}
	data, _ := json.Marshal(cf)
	if strings.Count(string(data), `"aliases"`) != 2 {
		t.Errorf("only maps with other names carry the key: %s", data)
	}

	// Moving an other name between maps in one file, and clearing one.
	a := cf.Assignments["invoices"]
	a.Aliases = []string{}
	cf.Assignments["invoices"] = a
	a = cf.Assignments["bar charts"]
	a.Aliases = []string{"dunning"}
	cf.Assignments["bar charts"] = a
	if _, problems, err := ImportCategories(db, cf, false); err != nil || len(problems) > 0 {
		t.Fatalf("import: %v %v", problems, err)
	}
	for name, want := range map[string][]string{"invoices": nil, "bar charts": {"dunning"}, "sign in": {"login"}} {
		if got, _ := Aliases(db, name); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: aliases = %v, want %v", name, got, want)
		}
	}
}

func TestImportCategories_AFileWithoutAliasesKeepsThem(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "dunning")
	if _, problems, err := ImportCategories(db, parseCategories(t, categoryJSON), false); err != nil || len(problems) > 0 {
		t.Fatalf("import: %v %v", problems, err)
	}
	if got, _ := Aliases(db, "invoices"); !reflect.DeepEqual(got, []string{"dunning"}) {
		t.Errorf("aliases = %v", got)
	}
}

func TestImportCategories_RefusesAliasesThatClash(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "Payments")

	cf := parseCategories(t, strings.Replace(categoryJSON,
		`"sign in": {"category": "Accounts", "subcategory": null, "also": []}`,
		`"sign in": {"category": "Accounts", "subcategory": null, "also": [], "aliases": ["login", "Login", "accounts", "bar charts", "payments"]}`, 1))
	// A new category named like a kept other name.
	cf.Categories = append(cf.Categories, CategorySpec{Name: "Payments", Description: "Money in."})

	_, problems, err := ImportCategories(db, cf, true)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(problems, "\n")
	for _, want := range []string{
		`assignment "sign in": alias "Login" is listed twice`,
		`assignment "sign in": alias "accounts" is the name of a category`,
		`assignment "sign in": alias "bar charts" is the name of a map`,
		`"Payments" is another name of the map "invoices" and the name of a category`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("problems lack %q:\n%s", want, all)
		}
	}
}

func TestLoadTree_ListsEachMapsOtherNames(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "dunning")
	tree, err := LoadTree(db)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := tree.Find("Billing")
	for _, m := range c.Maps {
		if m.Name == "invoices" && !reflect.DeepEqual(m.Aliases, []string{"dunning"}) {
			t.Errorf("aliases = %v", m.Aliases)
		}
	}
}

func TestNamesExactly(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "dunning")
	for q, want := range map[string]bool{
		"Invoices": true, "dunning": true, "billing": true, "Boards / Charts": true, "charts": true,
		"not filed yet": true, "coupon codes": false,
	} {
		if got, err := NamesExactly(db, q); err != nil || got != want {
			t.Errorf("NamesExactly(%q) = %v %v, want %v", q, got, err, want)
		}
	}
}

func TestCheckAliases_RefusesANameThatIsCode(t *testing.T) {
	root, idx, db := categorized(t)
	change := &AliasChange{Add: []string{
		"app/billing/invoice.rb",   // a member's path
		"boardtemplatescontroller", // a member class, case aside
		"BoardTemplate",            // a class the index knows
		"lib/nowhere.rb",           // shaped like a path
		"template gallery",         // fine
	}}
	problems, err := CheckAliases(db, idx, "sign in", change)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(problems, "\n")
	for _, want := range []string{
		`alias "app/billing/invoice.rb" names code`,
		`alias "boardtemplatescontroller" names code`,
		`alias "BoardTemplate" names code`,
		`alias "lib/nowhere.rb" names code`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("problems lack %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "template gallery") || len(problems) != 4 {
		t.Errorf("problems = %v", problems)
	}

	// So a path still gets the class answer, not a map.
	if text, shown := touch(t, db, root, idx, "app/billing/invoice.rb"); shown.Map != "" || !strings.Contains(text, "Part of: invoices") {
		t.Errorf("a path should answer with the maps it is part of:\n%s", text)
	}

	// An import is held to the same rule, against the graph's own refs.
	cf := parseCategories(t, strings.Replace(categoryJSON,
		`"sign in": {"category": "Accounts", "subcategory": null, "also": []}`,
		`"sign in": {"category": "Accounts", "subcategory": null, "also": [], "aliases": ["app/billing/invoice.rb", "BoardTemplatesController"]}`, 1))
	_, problems, err = ImportCategories(db, cf, true)
	if err != nil {
		t.Fatal(err)
	}
	all = strings.Join(problems, "\n")
	for _, want := range []string{`alias "app/billing/invoice.rb" names code`, `alias "BoardTemplatesController" names code`} {
		if !strings.Contains(all, want) {
			t.Errorf("import problems lack %q:\n%s", want, all)
		}
	}
}

func TestNamesCode(t *testing.T) {
	_, idx, db := categorized(t)
	for q, want := range map[string]bool{
		"app/billing/invoice.rb": true, "BoardTemplate": true, "lib/x.rb": true, "Board": true,
		"invoices": false, "template gallery": false,
	} {
		if got, err := NamesCode(db, idx, q); err != nil || got != want {
			t.Errorf("NamesCode(%q) = %v %v, want %v", q, got, err, want)
		}
	}
}

func TestAliases_CaseIsFoldedBeyondASCII(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "Über billing")

	// Adding it again in another case changes nothing.
	change := &AliasChange{Add: []string{"über billing"}}
	if problems, err := CheckAliases(db, nil, "invoices", change); err != nil || len(problems) > 0 {
		t.Fatalf("%v %v", problems, err)
	}
	if len(change.Add) != 0 {
		t.Errorf("a re-add is not new: %v", change.Add)
	}
	if after, _ := UpdateAliases(db, "invoices", "s1", change); !reflect.DeepEqual(after, []string{"Über billing"}) {
		t.Errorf("after = %v", after)
	}

	// Another map may not take it in another case.
	if problems, _ := CheckAliases(db, nil, "sign in", &AliasChange{Add: []string{"ÜBER BILLING"}}); len(problems) != 1 ||
		!strings.Contains(problems[0], `already another name of the map "invoices"`) {
		t.Errorf("problems = %v", problems)
	}
	if owner, _ := AliasOwner(db, "über billing"); owner != "invoices" {
		t.Errorf("owner = %q", owner)
	}

	// Removing it in another case removes the stored one.
	change = &AliasChange{Remove: []string{"über billing"}}
	if problems, err := CheckAliases(db, nil, "invoices", change); err != nil || len(problems) > 0 {
		t.Fatalf("%v %v", problems, err)
	}
	if after, _ := UpdateAliases(db, "invoices", "s1", change); len(after) != 0 {
		t.Errorf("after = %v, want none", after)
	}
}

func TestCheckAliases_KeepsOnlyNamesNewToTheMap(t *testing.T) {
	_, _, db := categorized(t)
	addAliases(t, db, "invoices", "dunning")
	change := &AliasChange{Add: []string{"Dunning", "payment reminders"}}
	if problems, err := CheckAliases(db, nil, "invoices", change); err != nil || len(problems) > 0 {
		t.Fatalf("%v %v", problems, err)
	}
	if !reflect.DeepEqual(change.Add, []string{"payment reminders"}) {
		t.Errorf("add = %v", change.Add)
	}
}
