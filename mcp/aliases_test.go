package mcp

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestRecordFeature_SavesOtherNamesAndTouchpointsOpensByThem(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := categorizedProject(t)
	logger := NewEventLogger("s1", root)

	m := newMap("coupon codes")
	m["category"] = "Billing / Coupons"
	m["aliases"] = []string{"discount codes", "promo, voucher"}
	saved := resultText(t, sessionCall(t, root, logger, "record_feature", m))
	if !strings.Contains(saved, "Other names: discount codes; promo, voucher.") {
		t.Errorf("the reply should list the other names:\n%s", saved)
	}
	events := loggedEvents(t, os.Getenv("HOME"))
	if ev := events[len(events)-1]; !reflect.DeepEqual(ev.AliasesAdded, []string{"discount codes", "promo, voucher"}) {
		t.Errorf("aliases_added = %v", ev.AliasesAdded)
	}

	text := resultText(t, sessionCall(t, root, logger, "touchpoints", map[string]interface{}{"name": "Discount Codes"}))
	if !strings.Contains(text, `Matched other name "discount codes" of the map "coupon codes".`) || !strings.Contains(text, "Feature: coupon codes") {
		t.Errorf("an exact other name should open the map:\n%s", text)
	}
	events = loggedEvents(t, os.Getenv("HOME"))
	if ev := events[len(events)-1]; ev.Answer != "hit" || ev.AliasOf != "coupon codes" || ev.Name != "Discount Codes" {
		t.Errorf("event = %+v, want a hit with alias_of", ev)
	}
}

func TestRecordFeature_OtherNamesAloneLeaveTheMapAsItIs(t *testing.T) {
	root := categorizedProject(t)

	out := resultText(t, callTool(t, root, "record_feature", map[string]interface{}{
		"feature": "Accounts",
		"aliases": "user accounts",
	}))
	if !strings.Contains(out, `Updated the other names of "accounts"; the map itself is unchanged.`) || !strings.Contains(out, "Other names: user accounts.") {
		t.Errorf("reply:\n%s", out)
	}
	text := resultText(t, callTool(t, root, "touchpoints", map[string]interface{}{"name": "accounts"}))
	if !strings.Contains(text, "Other names: user accounts") || !strings.Contains(text, "Account  app/models/account.rb") {
		t.Errorf("the map should keep its members and show its other name:\n%s", text)
	}

	out = resultText(t, callTool(t, root, "record_feature", map[string]interface{}{
		"feature":        "accounts",
		"remove_aliases": []string{"user accounts"},
	}))
	if !strings.Contains(out, "It has no other names now.") {
		t.Errorf("reply:\n%s", out)
	}

	for args, want := range map[string]map[string]interface{}{
		"No map is named \"coupons\"":          {"feature": "coupons", "aliases": []string{"discounts"}},
		"is the name of a category":            {"feature": "accounts", "aliases": []string{"Billing"}},
		"is not one of this map's other names": {"feature": "accounts", "remove_aliases": []string{"nope"}},
		`"aliases" must be an array of names`:  {"feature": "accounts", "aliases": 3},
	} {
		if got := errorText(t, callTool(t, root, "record_feature", want)); !strings.Contains(got, args) {
			t.Errorf("%v: error %q lacks %q", want, got, args)
		}
	}
}

func TestRecordFeature_ARefusedAliasRefusesTheWholeMap(t *testing.T) {
	root := categorizedProject(t)
	m := newMap("coupon codes")
	m["category"] = "Billing / Coupons"
	m["aliases"] = []string{"accounts"}
	got := errorText(t, callTool(t, root, "record_feature", m))
	if !strings.Contains(got, "Nothing was saved") || !strings.Contains(got, `alias "accounts" is the name of the map "accounts"`) {
		t.Errorf("error:\n%s", got)
	}
}

func TestRecordFeature_ListsTheSessionsMissedQueriesAsOtherNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := categorizedProject(t)
	logger := NewEventLogger("s1", root)

	for _, q := range []string{"promo codes", "billing runs", "voucher redemption", "Promo Codes"} {
		sessionCall(t, root, logger, "touchpoints", map[string]interface{}{"name": q})
	}
	m := newMap("coupon codes")
	m["category"] = "Billing / Coupons"
	saved := resultText(t, sessionCall(t, root, logger, "record_feature", m))
	for _, want := range []string{
		`Earlier in this session touchpoints found no map, or only loose matches, for: "Promo Codes", "voucher redemption".`,
		`call record_feature with only feature "coupon codes" and aliases (e.g. ["Promo Codes"])`,
	} {
		if !strings.Contains(saved, want) {
			t.Errorf("reply lacks %q:\n%s", want, saved)
		}
	}
	// "billing runs" opened a map: it was found, not missed.
	if strings.Contains(saved, `"billing runs"`) {
		t.Errorf("a query that opened a map is not a miss:\n%s", saved)
	}

	// Once it is another name, it is no longer offered, even when searched
	// for again.
	resultText(t, sessionCall(t, root, logger, "record_feature", map[string]interface{}{"feature": "coupon codes", "aliases": []string{"promo codes"}}))
	sessionCall(t, root, logger, "touchpoints", map[string]interface{}{"name": "gift cards"})
	missesOf(logger).note("promo codes")
	again := resultText(t, sessionCall(t, root, logger, "record_feature", m))
	if strings.Contains(again, `"promo codes"`) || !strings.Contains(again, `for: "gift cards".`) {
		t.Errorf("an other name already given is not offered again:\n%s", again)
	}

	// Another session's misses are its own.
	other := resultText(t, sessionCall(t, root, NewEventLogger("s2", root), "record_feature", m))
	if strings.Contains(other, "Earlier in this session") {
		t.Errorf("a session with no misses gets no list:\n%s", other)
	}
}

func TestTouchpoints_LogsAPartialSearch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := categorizedProject(t)
	logger := NewEventLogger("s1", root)

	text := resultText(t, sessionCall(t, root, logger, "touchpoints", map[string]interface{}{"name": "nightly billing reconciliation"}))
	if !strings.Contains(text, "billing runs (1 files; partial, no \"reconciliation\")") {
		t.Fatalf("answer:\n%s", text)
	}
	events := loggedEvents(t, os.Getenv("HOME"))
	if ev := events[len(events)-1]; ev.Answer != "suggest" || !ev.Partial {
		t.Errorf("event = %+v, want a partial suggest", ev)
	}
}

func TestProjectMap_ShowsOtherNames(t *testing.T) {
	root := categorizedProject(t)
	resultText(t, callTool(t, root, "record_feature", map[string]interface{}{"feature": "accounts", "aliases": []string{"user accounts", "teams"}}))

	text := resultText(t, callTool(t, root, "project_map", map[string]interface{}{}))
	if !strings.Contains(text, "    accounts (also called user accounts; teams)\n") {
		t.Errorf("project_map should show each map's other names:\n%s", text)
	}
}

func TestToolDescriptions_TellSessionsAboutOtherNames(t *testing.T) {
	out := captureStdout(t, func() { handleToolsList([]byte("1")) })
	for _, want := range []string{`"aliases":`, `"remove_aliases":`, "other names (aliases)"} {
		if !strings.Contains(out, want) {
			t.Errorf("tools/list does not mention %s", want)
		}
	}
	if !strings.Contains(serverInstructions, "aliases") {
		t.Errorf("the MCP instructions should say when to add other names")
	}
}

func TestRecordFeature_OtherNamesAloneRefuseOtherMapFields(t *testing.T) {
	root := categorizedProject(t)
	got := errorText(t, callTool(t, root, "record_feature", map[string]interface{}{
		"feature": "accounts", "aliases": []string{"teams"}, "category": "Customers", "notes": []string{"x"},
	}))
	if !strings.Contains(got, "category, notes") || !strings.Contains(got, "Nothing was saved") {
		t.Errorf("error should name the fields it would drop: %s", got)
	}
}

func TestRecordFeature_LogsOnlyOtherNamesNewToTheMap(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := categorizedProject(t)
	logger := NewEventLogger("s1", root)
	resultText(t, sessionCall(t, root, logger, "record_feature", map[string]interface{}{"feature": "accounts", "aliases": []string{"teams"}}))
	resultText(t, sessionCall(t, root, logger, "record_feature", map[string]interface{}{"feature": "accounts", "aliases": []string{"Teams", "orgs"}}))
	events := loggedEvents(t, os.Getenv("HOME"))
	if ev := events[len(events)-1]; !reflect.DeepEqual(ev.AliasesAdded, []string{"orgs"}) {
		t.Errorf("aliases_added = %v, want [orgs]", ev.AliasesAdded)
	}
}

func TestRecordFeature_ListsMissedQueriesOnceAndNeverCode(t *testing.T) {
	root := categorizedProject(t)
	logger := NewEventLogger("s1", root)
	for _, q := range []string{"promo codes", "app/billing/unmapped.rb"} {
		sessionCall(t, root, logger, "touchpoints", map[string]interface{}{"name": q})
	}
	m := newMap("coupon codes")
	m["category"] = "Billing / Coupons"
	first := resultText(t, sessionCall(t, root, logger, "record_feature", m))
	if !strings.Contains(first, `for: "promo codes".`) {
		t.Errorf("the miss should be listed, and the path left out:\n%s", first)
	}
	again := resultText(t, sessionCall(t, root, logger, "record_feature", m))
	if strings.Contains(again, "Earlier in this session") {
		t.Errorf("queries already shown are not shown again:\n%s", again)
	}
}
