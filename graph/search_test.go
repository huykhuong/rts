package graph

import (
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"rts/index"
)

func TestStem_MergesTheFormsOfAWord(t *testing.T) {
	for _, group := range [][]string{
		{"draft", "drafts", "drafted", "drafting"},
		{"proofread", "proofreads", "proofreading"},
		{"annotation", "annotations", "annotate", "annotated", "annotating"},
		{"visualization", "visualizations", "visualize", "visualizing"},
		{"generate", "generated", "generating", "generation"},
		{"size", "sizes", "sized", "sizing"},
		{"state", "states", "stated"},
		{"format", "formatted", "formatting"},
		{"padded", "padding"},
		{"drop", "dropped", "dropping"},
		{"entry", "entries"},
		{"copy", "copies", "copied"},
		{"box", "boxes"},
		{"match", "matches"},
		{"status", "statuses"},
		{"alias", "aliases"},
		{"image", "images", "imaging"},
		{"style", "styled", "styling"},
		{"connect", "connected", "connection"},
		{"unite", "united", "uniting"},
		{"evening", "evenings"},
	} {
		want := stem(group[0])
		for _, w := range group[1:] {
			if got := stem(w); got != want {
				t.Errorf("stem(%q) = %q, want %q, the stem of %q", w, got, want, group[0])
			}
		}
	}
}

func TestStem_KeepsLookalikesApart(t *testing.T) {
	for _, pair := range [][2]string{
		{"set", "setting"},
		{"head", "header"},
		{"rend", "render"},
		{"page", "pager"},
		{"bar", "bare"},
		{"not", "note"},
		{"sit", "site"},
		{"stat", "state"},
		{"them", "theme"},
		{"plan", "plane"},
		{"past", "paste"},
		{"port", "portion"},
		{"stat", "station"},
		{"miss", "mission"},
		{"product", "production"},
		{"project", "projection"},
		{"assign", "assignee"},
		{"data", "date"},
		{"copied", "pied"},
		{"unit", "united"},
		{"even", "evening"},
	} {
		if stem(pair[0]) == stem(pair[1]) {
			t.Errorf("stem merges %q and %q into %q", pair[0], pair[1], stem(pair[0]))
		}
	}
}

// searchFixture saves a map for each name with the given summary, each with
// one file of its own.
func searchFixture(t *testing.T, maps map[string]string) (*sql.DB, string, *index.IndexFile) {
	t.Helper()
	root, idx := project(t)
	db := open_(t, root)
	i := 0
	for name, summary := range maps {
		i++
		file := fmt.Sprintf("app/search/m%d.rb", i)
		write(t, root, file, "# "+file+"\n")
		saved(t, db, root, idx, Feature{Name: name, Summary: summary, Members: []Member{{Ref: file}}})
	}
	return db, root, idx
}

func search(t *testing.T, db *sql.DB, q string) []SearchHit {
	t.Helper()
	hits, err := Search(db, q, maxSearchHits)
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

func hitNames(hits []SearchHit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, h.Name)
	}
	return out
}

func TestSearch_MatchesWordFormsBothWays(t *testing.T) {
	db, _, _ := searchFixture(t, map[string]string{
		"draft review":  "Reviewers comment on a draft.",
		"text polish":   "Proofreading suggestions for a page.",
		"chart sizing":  "Charts are sized to their slot.",
		"coupon wheels": "A spinning wheel hands out coupons.",
	})

	for q, want := range map[string]string{
		"drafting":     "draft review", // the map has the shorter form
		"proofread":    "text polish",  // the map has the longer form
		"chart size":   "chart sizing",
		"coupon":       "coupon wheels",
		"wheel":        "coupon wheels",
		"temp":         "", // a cut-off word needs a word that begins with it
		"draft polish": "",
	} {
		got := search(t, db, q)
		switch {
		case want == "" && len(got) > 0 && !got[0].Partial():
			t.Errorf("%q matched %v", q, hitNames(got))
		case want != "" && (len(got) == 0 || got[0].Name != want || got[0].Partial()):
			t.Errorf("%q = %v, want %q first and whole", q, hitNames(got), want)
		}
	}
}

func TestSearch_AStrayWordGivesAPartialHitNotNothing(t *testing.T) {
	db, root, idx := searchFixture(t, map[string]string{
		"security one-pager wheel scores": "A wheel of security scores on one page.",
		"open-source one-pager":           "License counts on one page.",
		"invoices":                        "Monthly invoices.",
	})

	hits := search(t, db, "security one-pager maturity wheel")
	if len(hits) == 0 || hits[0].Name != "security one-pager wheel scores" {
		t.Fatalf("hits = %v, want the wheel scores map first", hitNames(hits))
	}
	if !reflect.DeepEqual(hits[0].Missing, []string{"maturity"}) {
		t.Errorf("missing = %v, want [maturity]", hits[0].Missing)
	}

	text, shown := touch(t, db, root, idx, "security one-pager maturity wheel")
	for _, want := range []string{
		`No feature is named "security one-pager maturity wheel", and no map holds all of its words. Partial matches:`,
		`security one-pager wheel scores (1 files; partial, no "maturity") — A wheel of security scores`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("answer lacks %q:\n%s", want, text)
		}
	}
	if !shown.Partial || !shown.Weak {
		t.Errorf("shown = %+v, want a partial, weak answer", shown)
	}
}

func TestSearch_AFullHitComesBeforeAStrongerPartialOne(t *testing.T) {
	db, root, idx := searchFixture(t, map[string]string{
		"assignee filter": "Filter the rail by assignee.",
		"report assignee": "Which report rail sections an assignee owns.",
		"assignee badges": "Badges show who is assigned.",
	})
	hits := search(t, db, "rail assignee")
	if len(hits) < 2 || hits[0].Partial() || hits[1].Partial() {
		t.Fatalf("hits = %v, want the two maps with both words first", hitNames(hits))
	}
	for _, h := range hits[2:] {
		if !h.Partial() {
			t.Errorf("%q lacks a word but is not marked partial", h.Name)
		}
	}

	text, _ := touch(t, db, root, idx, "rail assignee")
	if !strings.Contains(text, "Mapped features that match it:") {
		t.Errorf("full hits keep the usual heading:\n%s", text)
	}
	if strings.Contains(text, "assignee badges") && !strings.Contains(text, "Partial matches, without some of the words:") {
		t.Errorf("a partial hit after full ones is listed under its own heading:\n%s", text)
	}
}

func TestSearch_ACommonWordAloneIsNoPartialHit(t *testing.T) {
	maps := map[string]string{"assignee filter": "Filter the report rail by assignee."}
	for i := 0; i < 8; i++ {
		maps[fmt.Sprintf("report part %d", i)] = "One part of the report."
	}
	db, _, _ := searchFixture(t, maps)

	hits := search(t, db, "report assignee")
	if !reflect.DeepEqual(hitNames(hits), []string{"assignee filter"}) {
		t.Errorf("hits = %v: a map that shares only the common word is not a partial hit", hitNames(hits))
	}

	// With the telling word missing everywhere, the common one alone finds
	// nothing.
	if hits := search(t, db, "report maturity"); len(hits) != 0 {
		t.Errorf("hits = %v, want none", hitNames(hits))
	}
}

func TestSearch_RareWordsOutweighCommonOnes(t *testing.T) {
	maps := map[string]string{
		"board assignee": "Assign a board to a person.",
		"board layout":   "Where things sit on a board.",
	}
	for i := 0; i < 6; i++ {
		maps[fmt.Sprintf("board kind %d", i)] = "Another board."
	}
	db, _, _ := searchFixture(t, maps)

	// Both words are in "board assignee"'s name; "board layout" is not even a
	// partial hit, though it holds the word half the query is.
	if got := hitNames(search(t, db, "board assignee")); !reflect.DeepEqual(got, []string{"board assignee"}) {
		t.Errorf("hits = %v", got)
	}
}

func TestWeakHits_FollowsTheWeightOfWhereWordsAreFound(t *testing.T) {
	if !weakHits(nil) {
		t.Error("no hits is weak")
	}
	if !weakHits([]SearchHit{{score: 50, weight: 5, Missing: []string{"x"}}}) {
		t.Error("a partial best hit is weak")
	}
	if !weakHits([]SearchHit{{score: 2 * 5, weight: 5}}) {
		t.Error("words found only in members (2 a word) are weak")
	}
	if weakHits([]SearchHit{{score: 3 * 5, weight: 5}}) {
		t.Error("words found in the summary (3 a word) are not weak")
	}
}
