package doctor

import (
	"database/sql"
	"fmt"
	"os"
	"strings"

	"rts/graph"
)

// maxMapsPerCategory is how many maps a category may hold as primary filings
// before doctor suggests splitting it. A session picks a map from a
// category's list by reading it, so past a screenful the list stops
// narrowing anything down.
const maxMapsPerCategory = 25

// maxNamed is how many map or category names a line spells out before it
// says "+N more".
const maxNamed = 5

// checkCategories reports on the health of the project's category tree. It
// returns false when there is nothing to report: no graph, or a graph whose
// project has no categories, which leaves doctor's output as it was.
//
// The graph is opened read-only and its schema is never touched, unlike
// graph.Open, which creates what is missing. Doctor must not change what it
// inspects.
func checkCategories(projectRoot string) (check, bool) {
	path := graph.Path(projectRoot)
	if _, err := os.Stat(path); err != nil {
		return check{}, false
	}

	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return check{"categories", statusWarn, fmt.Sprintf("cannot open %s: %v", path, err)}, true
	}
	defer func() { _ = db.Close() }()

	var tables int
	err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('categories', 'feature_categories', 'features')").Scan(&tables)
	if err != nil {
		return check{"categories", statusWarn, fmt.Sprintf("cannot read %s: %v", path, err)}, true
	}
	if tables < 3 {
		return check{}, false
	}

	tree, err := graph.LoadTree(db)
	if err != nil {
		return check{"categories", statusWarn, fmt.Sprintf("cannot read the tree: %v", err)}, true
	}
	if tree == nil {
		return check{}, false
	}
	return assessTree(tree), true
}

// assessTree turns a loaded tree into one check: the counts on its line,
// and below it a "warn:" line for each problem and a "note:" line for each
// thing worth knowing. Only a warn line makes the check a WARN.
func assessTree(tree *graph.Tree) check {
	subs := 0
	for _, c := range tree.Top {
		subs += len(c.Subs)
	}
	filed := tree.Total - len(tree.Unfiled)

	c := check{"categories", statusPass, ""}
	var extra []string
	c.detail = fmt.Sprintf("%d (%d subcategories), %s filed", len(tree.Top), subs, plural(filed, "map"))
	if subs == 1 {
		c.detail = fmt.Sprintf("%d (1 subcategory), %s filed", len(tree.Top), plural(filed, "map"))
	}
	if subs == 0 {
		c.detail = fmt.Sprintf("%d, %s filed", len(tree.Top), plural(filed, "map"))
	}
	warn := func(format string, a ...any) {
		c.status = statusWarn
		extra = append(extra, "warn: "+fmt.Sprintf(format, a...))
	}

	// Primary filings are the maps a category is the home of; the
	// also-listings are counted apart because they cost a reader a line in
	// the list too, but do not say the category has grown too broad.
	var empty, single []string
	for _, leaf := range tree.Leaves() {
		primary, also := 0, 0
		for _, m := range leaf.Maps {
			if m.Also {
				also++
			} else {
				primary++
			}
		}
		if primary > maxMapsPerCategory {
			msg := fmt.Sprintf("%q holds %d maps", leaf.Path(), primary)
			if also > 0 {
				msg += fmt.Sprintf(" (plus %d also-listed)", also)
			}
			warn("%s; consider splitting it", msg)
		}
		switch primary + also {
		case 0:
			empty = append(empty, leaf.Path())
		case 1:
			single = append(single, leaf.Path())
		}
	}

	for _, top := range tree.Top {
		if top.Leaf() || len(top.Maps) == 0 {
			continue
		}
		var names []string
		for _, m := range top.Maps {
			names = append(names, m.Name)
		}
		warn("%q has subcategories yet %s filed on it directly (%s); they belong in a subcategory",
			top.Name, plural(len(top.Maps), "map"), nameList(names))
	}

	if n := len(tree.Unfiled); n > 0 {
		var names []string
		for _, m := range tree.Unfiled {
			names = append(names, m.Name)
		}
		warn("%s not filed yet (%s); file each with record_feature and its category",
			plural(n, "map"), nameList(names))
	}

	if len(empty) > 0 {
		extra = append(extra, fmt.Sprintf("note: no maps in %s", nameList(empty)))
	}
	if len(single) > 0 {
		extra = append(extra, fmt.Sprintf("note: only one map in %s", nameList(single)))
	}
	if len(extra) > 0 {
		c.detail += "\n" + strings.Join(extra, "\n")
	}
	return c
}

// nameList spells out up to maxNamed names and counts the rest.
func nameList(names []string) string {
	if len(names) <= maxNamed {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s, +%d more", strings.Join(names[:maxNamed], ", "), len(names)-maxNamed)
}
