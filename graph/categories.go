package graph

// Categories are the index library of the feature maps: a fixed, closed tree
// of topics each project's maps are filed in, a few top-level categories,
// some with one level of subcategories, each with a one-line scope note.
//
// They exist because touchpoints finds a map by its words, and a session
// rarely words a task the way the map's author worded the map: on 116 real
// queries the right map was in word search's top three 48% of the time. A
// session that reads the tree, picks a category by meaning and then picks a
// map from that category's short list found it 76% of the time.
//
// The tree is written whole by `rts categories import`, never piecemeal by a
// session, so it stays the one a person agreed to. A session files each new
// map in it through record_feature. Like the code reference cache, its
// tables are created on first use and the schema version is left alone, so
// an older rts sharing the same graph.db never meets a version it refuses;
// the maps an older rts saves simply show as "Not filed yet".

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const categoriesSchema = `
CREATE TABLE IF NOT EXISTS categories (
	id          INTEGER PRIMARY KEY,
	name        TEXT NOT NULL COLLATE NOCASE,
	parent_id   INTEGER REFERENCES categories(id) ON DELETE CASCADE,
	description TEXT NOT NULL DEFAULT '',
	ord         INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS categories_name ON categories(ifnull(parent_id, 0), name);
CREATE TABLE IF NOT EXISTS feature_categories (
	feature_id  INTEGER NOT NULL REFERENCES features(id) ON DELETE CASCADE,
	category_id INTEGER NOT NULL REFERENCES categories(id) ON DELETE CASCADE,
	listing     TEXT NOT NULL,
	ord         INTEGER NOT NULL DEFAULT 0,
	reason      TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (feature_id, category_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS feature_categories_primary ON feature_categories(feature_id) WHERE listing = 'primary';
`

// ensureCategoryTables creates the category tables in a graph that lacks
// them. It looks before it creates, so opening a graph that has them takes
// no write lock.
func ensureCategoryTables(db *sql.DB) error {
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('categories', 'feature_categories')").Scan(&n); err != nil {
		return err
	}
	if n == 2 {
		return nil
	}
	_, err := db.Exec(categoriesSchema)
	return err
}

const (
	// MaxAlso is how many categories a map may be listed in besides its own.
	MaxAlso = 2

	// UnfiledName is the pseudo-category the maps without a category are
	// listed under, so a map an older rts saved is never out of reach.
	UnfiledName = "Not filed yet"

	// categorySummaryChars is how much of each map's summary a category
	// listing shows: enough to pick the map by, not to replace it.
	categorySummaryChars = 140
)

// Category is one node of the tree.
type Category struct {
	Name        string
	Description string
	Parent      *Category
	Subs        []*Category
	Maps        []FiledMap // only a category without subcategories holds maps

	id int64
}

// Path is how a category is named everywhere a session sees one:
// "Category / Subcategory", or the name alone at the top level.
func (c *Category) Path() string {
	if c.Parent != nil {
		return c.Parent.Name + " / " + c.Name
	}
	return c.Name
}

// Leaf reports whether maps can be filed here: a category with
// subcategories files its maps in them.
func (c *Category) Leaf() bool { return len(c.Subs) == 0 }

// Count is how many maps are listed at or under c, each once.
func (c *Category) Count() int {
	return len(c.mapNames())
}

// mapNames lists the maps at or under c, each once, subcategory by
// subcategory, primary listings before also-listings.
func (c *Category) mapNames() []string {
	var out []string
	seen := map[string]bool{}
	add := func(maps []FiledMap) {
		for _, m := range maps {
			if k := strings.ToLower(m.Name); !seen[k] {
				seen[k] = true
				out = append(out, m.Name)
			}
		}
	}
	add(c.Maps)
	for _, s := range c.Subs {
		add(s.Maps)
	}
	return out
}

// FiledMap is a map as a category lists it.
type FiledMap struct {
	Name    string
	Summary string

	// Also marks a map listed here in addition to its own category, which
	// Primary names.
	Also    bool
	Primary string

	// Reason is why an import filed the map here, for export.
	Reason string

	// Aliases are the map's other names.
	Aliases []string

	ord int // an also-listing's place among the map's others
}

// Tree is a project's categories with every map filed in them.
type Tree struct {
	Top     []*Category
	Unfiled []FiledMap // maps with no category, by name
	Total   int        // every map in the project
}

// Leaves lists the categories a map can be filed in, in tree order.
func (t *Tree) Leaves() []*Category {
	var out []*Category
	for _, c := range t.Top {
		if c.Leaf() {
			out = append(out, c)
			continue
		}
		out = append(out, c.Subs...)
	}
	return out
}

// Find resolves a category reference: a top-level name, "Category /
// Subcategory", or a subcategory name alone when only one category has it,
// all case-insensitively. A subcategory name that several categories share
// returns nil and the candidates.
func (t *Tree) Find(ref string) (*Category, []*Category) {
	ref = strings.Join(strings.Fields(ref), " ")
	if ref == "" {
		return nil, nil
	}
	for _, c := range t.Top {
		if strings.EqualFold(c.Name, ref) {
			return c, nil
		}
	}
	// Splitting at each slash in turn, rather than at the first, still finds
	// a category whose own name holds one.
	for i := 0; i < len(ref); i++ {
		if ref[i] != '/' {
			continue
		}
		top, sub := strings.TrimSpace(ref[:i]), strings.TrimSpace(ref[i+1:])
		for _, c := range t.Top {
			if !strings.EqualFold(c.Name, top) {
				continue
			}
			for _, s := range c.Subs {
				if strings.EqualFold(s.Name, sub) {
					return s, nil
				}
			}
		}
	}
	var found []*Category
	for _, c := range t.Top {
		for _, s := range c.Subs {
			if strings.EqualFold(s.Name, ref) {
				found = append(found, s)
			}
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	return nil, found
}

// names reports whether name is a category's, a subcategory's or the
// pseudo-category's name: a map may not take one, or touchpoints could not
// tell which was meant.
func (t *Tree) names(name string) bool {
	name = strings.TrimSpace(name)
	if strings.EqualFold(name, UnfiledName) {
		return true
	}
	for _, c := range t.Top {
		if strings.EqualFold(c.Name, name) {
			return true
		}
		for _, s := range c.Subs {
			if strings.EqualFold(s.Name, name) {
				return true
			}
		}
	}
	return false
}

// filing returns the category a map is filed in and those it is also
// listed in, or nil when it has none.
func (t *Tree) filing(name string) (*Category, []*Category) {
	var primary *Category
	var also []*Category
	for _, leaf := range t.Leaves() {
		for _, m := range leaf.Maps {
			if !strings.EqualFold(m.Name, name) {
				continue
			}
			if m.Also {
				also = append(also, leaf)
			} else {
				primary = leaf
			}
		}
	}
	return primary, also
}

func joinPaths(cs []*Category) string {
	paths := make([]string, len(cs))
	for i, c := range cs {
		paths[i] = c.Path()
	}
	return strings.Join(paths, "; ")
}

// loadCategories reads the tree without its maps, or nil when the project
// has no categories.
func loadCategories(q querier) (*Tree, map[int64]*Category, error) {
	rows, err := q.Query("SELECT id, name, ifnull(parent_id, 0), description FROM categories ORDER BY parent_id IS NOT NULL, ord, id")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()

	tree := &Tree{}
	byID := map[int64]*Category{}
	for rows.Next() {
		c := &Category{}
		var parent int64
		if err := rows.Scan(&c.id, &c.Name, &parent, &c.Description); err != nil {
			return nil, nil, err
		}
		byID[c.id] = c
		if parent == 0 {
			tree.Top = append(tree.Top, c)
			continue
		}
		// Parents sort first, so a subcategory's parent is already read.
		if p := byID[parent]; p != nil {
			c.Parent = p
			p.Subs = append(p.Subs, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(tree.Top) == 0 {
		return nil, nil, nil
	}
	return tree, byID, nil
}

// LoadTree reads the project's categories with every map filed in them, or
// nil when the project has none: everything categories add is then left out.
func LoadTree(q querier) (*Tree, error) {
	tree, byID, err := loadCategories(q)
	if err != nil || tree == nil {
		return nil, err
	}

	aliases, err := allAliases(q)
	if err != nil {
		return nil, err
	}

	rows, err := q.Query(`
		SELECT f.name, f.summary, ifnull(fc.category_id, 0), ifnull(fc.listing, ''), ifnull(fc.reason, ''), ifnull(fc.ord, 0)
		FROM features f LEFT JOIN feature_categories fc ON fc.feature_id = f.id
		ORDER BY f.name COLLATE NOCASE, fc.listing DESC, fc.ord`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	primaryOf := map[string]*Category{}
	type listing struct {
		m  FiledMap
		at *Category
	}
	var alsos []listing
	seen := map[string]bool{}
	for rows.Next() {
		var m FiledMap
		var catID int64
		var kind string
		if err := rows.Scan(&m.Name, &m.Summary, &catID, &kind, &m.Reason, &m.ord); err != nil {
			return nil, err
		}
		m.Aliases = aliases[m.Name]
		if !seen[m.Name] {
			seen[m.Name] = true
			tree.Total++
		}
		c := byID[catID]
		switch {
		case c == nil && kind == "":
			tree.Unfiled = append(tree.Unfiled, m)
		case c == nil:
			// A filing in a category that is gone: a later import removed
			// it. The map is unfiled unless another listing places it.
		case kind == "primary":
			c.Maps = append(c.Maps, m)
			primaryOf[strings.ToLower(m.Name)] = c
		default:
			m.Also, m.Reason = true, ""
			alsos = append(alsos, listing{m, c})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Also-listings follow a category's own maps, each naming where the map
	// is really filed. One whose map has no primary category is the only
	// way it can be found, so it is listed as if primary.
	for _, l := range alsos {
		if p := primaryOf[strings.ToLower(l.m.Name)]; p != nil {
			l.m.Primary = p.Path()
		} else {
			l.m.Also = false
		}
		l.at.Maps = append(l.at.Maps, l.m)
	}
	return tree, nil
}

// HasCategories reports whether the project files its maps in categories.
func HasCategories(q querier) (bool, error) {
	var n int
	err := q.QueryRow("SELECT count(*) FROM categories").Scan(&n)
	return n > 0, err
}

// FiledUnder returns the category a map is filed in and those it is also
// listed in, as paths; "" when it has none.
func FiledUnder(q querier, name string) (string, []string, error) {
	tree, err := LoadTree(q)
	if err != nil || tree == nil {
		return "", nil, err
	}
	primary, also := tree.filing(name)
	var alsoPaths []string
	for _, c := range also {
		alsoPaths = append(alsoPaths, c.Path())
	}
	if primary == nil {
		return "", alsoPaths, nil
	}
	return primary.Path(), alsoPaths, nil
}

// Filing is where record_feature is asked to file a map.
type Filing struct {
	// Category is a category reference; "" keeps the map's current one.
	Category string

	// Also lists the categories the map is listed in besides its own. It
	// replaces the current ones only when SetAlso is true, even when empty,
	// so an update that does not mention them keeps them.
	Also    []string
	SetAlso bool

	// The categories CheckFiling resolved, by id, so Record files the map
	// exactly where the check said rather than resolving a name again.
	checked    bool
	categoryID int64
	alsoIDs    []int64
}

// CheckFiling returns what is wrong with where f is to be filed, every
// problem at once, and on success rewrites f.Filing's references as
// category paths. In a project without categories filing is neither asked
// for nor stored, and f.Filing is dropped.
func CheckFiling(db *sql.DB, f *Feature) ([]string, error) {
	tree, err := LoadTree(db)
	if err != nil {
		return nil, err
	}
	if tree == nil {
		f.Filing = nil
		return nil, nil
	}
	if f.Filing == nil {
		f.Filing = &Filing{}
	}
	filing := f.Filing
	name := strings.TrimSpace(f.Name)

	current, _ := tree.filing(name)
	exists := false
	if err := db.QueryRow("SELECT 1 FROM features WHERE name = ?", name).Scan(new(int)); err == nil {
		exists = true
	} else if err != sql.ErrNoRows {
		return nil, err
	}

	// Only a new name is held to this: a map an older rts saved under a
	// category's name can still be updated, and touchpoints answers its name
	// with the map.
	var problems []string
	if !exists && tree.names(name) {
		problems = append(problems, fmt.Sprintf("%q is the name of a category; call the map something else, so touchpoints can tell the two apart", name))
	}

	leaves := joinPaths(tree.Leaves())
	resolve := func(what, ref string) *Category {
		c, ambiguous := tree.Find(ref)
		switch {
		case c == nil && len(ambiguous) > 0:
			problems = append(problems, fmt.Sprintf("%s %q is a subcategory of more than one category; name one: %s", what, ref, joinPaths(ambiguous)))
		case c == nil:
			problems = append(problems, fmt.Sprintf("%s %q: no such category; the categories are %s", what, ref, leaves))
		case !c.Leaf():
			problems = append(problems, fmt.Sprintf("%s %q has subcategories; file the map in one of them: %s", what, ref, joinPaths(c.Subs)))
			return nil
		}
		return c
	}

	primary := current
	switch {
	case strings.TrimSpace(filing.Category) != "":
		primary = resolve("category", filing.Category)
		if primary != nil {
			filing.Category = primary.Path()
		}
	case !exists:
		problems = append(problems, "this project files every map in a category: pass category, one of "+leaves)
	case current == nil && len(filing.Also) > 0:
		// Without a primary category the also-listings would be the map's
		// only ones, and read back as if each were its own category.
		problems = append(problems, fmt.Sprintf("%q is not filed yet, so also needs a category to go with it: pass category, one of %s", name, leaves))
	}

	if len(filing.Also) > MaxAlso {
		problems = append(problems, fmt.Sprintf("%d also-listings; at most %d", len(filing.Also), MaxAlso))
	}
	seen := map[*Category]bool{}
	var alsoIDs []int64
	for i, ref := range filing.Also {
		c := resolve("also", ref)
		if c == nil {
			continue
		}
		switch {
		case c == primary:
			problems = append(problems, fmt.Sprintf("also %q is the map's own category", ref))
		case seen[c]:
			problems = append(problems, fmt.Sprintf("also %q is listed twice", ref))
		}
		seen[c] = true
		filing.Also[i] = c.Path()
		alsoIDs = append(alsoIDs, c.id)
	}
	if len(problems) == 0 {
		filing.checked, filing.alsoIDs = true, alsoIDs
		filing.categoryID = 0
		if strings.TrimSpace(filing.Category) != "" && primary != nil {
			filing.categoryID = primary.id
		}
	}
	return problems, nil
}

// applyFiling stores a filing for feature id inside Record's transaction.
// A filing CheckFiling passed carries the ids it resolved, and only their
// existence is checked again: resolving its names a second time could pick
// a different category than the check did.
func applyFiling(tx *sql.Tx, id int64, filing Filing) error {
	tree, byID, err := loadCategories(tx)
	if err != nil || tree == nil {
		return err
	}
	resolved := map[string]int64{}
	if filing.checked {
		if filing.categoryID != 0 {
			resolved[filing.Category] = filing.categoryID
		}
		for i, cid := range filing.alsoIDs {
			if i < len(filing.Also) {
				resolved[filing.Also[i]] = cid
			}
		}
	}
	idOf := func(path string) (int64, error) {
		if cid, ok := resolved[path]; ok {
			if c := byID[cid]; c != nil && c.Leaf() {
				return cid, nil
			}
			return 0, fmt.Errorf("category %q is gone", path)
		}
		c, _ := tree.Find(path)
		if c == nil || !c.Leaf() {
			return 0, fmt.Errorf("category %q is gone", path)
		}
		return c.id, nil
	}

	var primary int64
	_ = tx.QueryRow("SELECT category_id FROM feature_categories WHERE feature_id = ? AND listing = 'primary'", id).Scan(&primary)

	if filing.Category != "" {
		next, err := idOf(filing.Category)
		if err != nil {
			return err
		}
		if next != primary {
			// The reason an import gave was for the old category.
			if _, err := tx.Exec("DELETE FROM feature_categories WHERE feature_id = ? AND (listing = 'primary' OR category_id = ?)", id, next); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO feature_categories (feature_id, category_id, listing) VALUES (?, ?, 'primary')", id, next); err != nil {
				return err
			}
			primary = next
		}
	}

	if filing.SetAlso {
		if _, err := tx.Exec("DELETE FROM feature_categories WHERE feature_id = ? AND listing = 'also'", id); err != nil {
			return err
		}
		for i, path := range filing.Also {
			cid, err := idOf(path)
			if err != nil {
				return err
			}
			if cid == primary {
				continue
			}
			if _, err := tx.Exec("INSERT OR IGNORE INTO feature_categories (feature_id, category_id, listing, ord) VALUES (?, ?, 'also', ?)", id, cid, i); err != nil {
				return err
			}
		}
	}
	return nil
}

// CategoryFile is the JSON `rts categories import` reads and `rts
// categories export` writes. A proposal may carry more (lists of duplicate
// and misleadingly named maps, for the person reviewing it); import ignores
// what it does not store.
type CategoryFile struct {
	Categories  []CategorySpec        `json:"categories"`
	Assignments map[string]Assignment `json:"assignments"`
}

// CategorySpec is one category, with its subcategories at the top level.
type CategorySpec struct {
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	Subcategories []CategorySpec `json:"subcategories,omitempty"`
}

// Assignment files one map: its category, and up to MaxAlso more it is
// listed in. Aliases, when present, replace the map's other names; absent,
// they keep them, and [] clears them.
type Assignment struct {
	Category    string      `json:"category"`
	Subcategory *string     `json:"subcategory"`
	Also        []Placement `json:"also"`
	Reason      string      `json:"reason,omitempty"`
	Aliases     []string    `json:"aliases,omitempty"`
}

// Placement names a category, or a subcategory of one.
type Placement struct {
	Category    string  `json:"category"`
	Subcategory *string `json:"subcategory"`
}

func (p Placement) sub() string {
	if p.Subcategory == nil {
		return ""
	}
	return strings.TrimSpace(*p.Subcategory)
}

func (p Placement) String() string {
	if s := p.sub(); s != "" {
		return p.Category + " / " + s
	}
	return p.Category
}

// ParseCategoryFile reads a category file.
func ParseCategoryFile(data []byte) (*CategoryFile, error) {
	var cf CategoryFile
	if err := json.Unmarshal(data, &cf); err != nil {
		return nil, fmt.Errorf("not a category file: %w", err)
	}
	return &cf, nil
}

// ImportResult says what an import stored, or would store.
type ImportResult struct {
	Categories    int // top-level
	Subcategories int
	Maps          int
	Also          int
	PerCategory   []CategoryCount
}

// CategoryCount is one top-level category's share of the maps.
type CategoryCount struct {
	Name string
	Maps int
}

// ImportCategories replaces the project's category tree and every map's
// filing with cf's. Everything is checked first and nothing is written
// unless all of it is valid; the problems come back together, so the file
// is fixed in one pass. A dry run checks and summarizes without writing.
func ImportCategories(db *sql.DB, cf *CategoryFile, dryRun bool) (ImportResult, []string, error) {
	var res ImportResult
	tx, err := db.Begin()
	if err != nil {
		return res, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	features := map[string]int64{} // lower-cased name -> id
	names := map[string]string{}   // lower-cased name -> stored name
	var order []string
	rows, err := tx.Query("SELECT id, name FROM features ORDER BY name COLLATE NOCASE")
	if err != nil {
		return res, nil, err
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			_ = rows.Close()
			return res, nil, err
		}
		k := strings.ToLower(name)
		features[k], names[k] = id, name
		order = append(order, k)
	}
	_ = rows.Close()

	var problems []string
	add := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	// The tree.
	if len(cf.Categories) == 0 {
		add("the file has no categories")
	}
	top := map[string]*CategorySpec{}
	for i := range cf.Categories {
		c := &cf.Categories[i]
		c.Name, c.Description = clean(c.Name), clean(c.Description)
		if c.Name == "" {
			add("category %d has no name", i+1)
			continue
		}
		k := strings.ToLower(c.Name)
		if top[k] != nil {
			add("category %q is listed twice", c.Name)
			continue
		}
		top[k] = c
	}
	for i := range cf.Categories {
		c := &cf.Categories[i]
		if c.Name == "" {
			continue
		}
		if c.Description == "" {
			add("category %q has no description: give it a one-line scope note", c.Name)
		}
		subs := map[string]bool{}
		for j := range c.Subcategories {
			s := &c.Subcategories[j]
			s.Name, s.Description = clean(s.Name), clean(s.Description)
			k := strings.ToLower(s.Name)
			switch {
			case s.Name == "":
				add("%q: subcategory %d has no name", c.Name, j+1)
				continue
			case subs[k]:
				add("%q has the subcategory %q twice", c.Name, s.Name)
			case top[k] != nil:
				add("subcategory %q has the same name as a top-level category", c.Name+" / "+s.Name)
			}
			subs[k] = true
			if s.Description == "" {
				add("subcategory %q has no description: give it a one-line scope note", c.Name+" / "+s.Name)
			}
			if len(s.Subcategories) > 0 {
				add("subcategory %q has subcategories of its own; the tree is two levels deep at most", c.Name+" / "+s.Name)
			}
		}
	}
	// A name spelled like another category's "Category / Subcategory" path
	// would make that path mean two categories wherever one is named.
	paths := map[string]string{}
	for _, c := range cf.Categories {
		for _, s := range c.Subcategories {
			if c.Name != "" && s.Name != "" {
				p := c.Name + " / " + s.Name
				paths[pathKey(p)] = p
			}
		}
	}
	for _, c := range cf.Categories {
		if p, ok := paths[pathKey(c.Name)]; ok && c.Name != "" {
			add("category %q is spelled like the path of %q; rename one", c.Name, p)
		}
		for _, s := range c.Subcategories {
			if p, ok := paths[pathKey(s.Name)]; ok && s.Name != "" {
				add("subcategory %q is spelled like the path of %q; rename one", c.Name+" / "+s.Name, p)
			}
		}
	}

	for _, k := range order {
		if top[k] != nil || subcategoryNamed(cf, k) {
			add("%q is the name of a map and of a category; rename one, so touchpoints can tell them apart", names[k])
		}
	}

	// The filings.
	place := func(p Placement) (*CategorySpec, *CategorySpec, string) {
		c := top[strings.ToLower(clean(p.Category))]
		if c == nil {
			return nil, nil, "no such category"
		}
		sub := p.sub()
		if len(c.Subcategories) == 0 {
			if sub != "" {
				return nil, nil, fmt.Sprintf("%q has no subcategories", c.Name)
			}
			return c, nil, ""
		}
		if sub == "" {
			return nil, nil, fmt.Sprintf("%q has subcategories; name one of them", c.Name)
		}
		for j := range c.Subcategories {
			if strings.EqualFold(c.Subcategories[j].Name, sub) {
				return c, &c.Subcategories[j], ""
			}
		}
		return nil, nil, fmt.Sprintf("%q has no subcategory %q", c.Name, sub)
	}

	type filed struct {
		feature int64
		primary [2]*CategorySpec
		also    [][2]*CategorySpec
		reason  string
	}
	var filings []filed
	assigned := map[string]string{}
	keys := make([]string, 0, len(cf.Assignments))
	for name := range cf.Assignments {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		a := cf.Assignments[name]
		k := strings.ToLower(strings.TrimSpace(name))
		id, ok := features[k]
		if !ok {
			add("assignment %q: no map has this name", name)
			continue
		}
		if other, dup := assigned[k]; dup {
			add("assignments %q and %q are the same map", other, name)
			continue
		}
		assigned[k] = name

		f := filed{feature: id, reason: clean(a.Reason)}
		c, s, problem := place(Placement{Category: a.Category, Subcategory: a.Subcategory})
		if problem != "" {
			add("assignment %q: %s", name, problem)
		}
		f.primary = [2]*CategorySpec{c, s}
		if len(a.Also) > MaxAlso {
			add("assignment %q: %d also-listings; at most %d", name, len(a.Also), MaxAlso)
		}
		seen := map[[2]*CategorySpec]bool{f.primary: true}
		for _, p := range a.Also {
			c, s, problem := place(p)
			switch {
			case problem != "":
				add("assignment %q: also-listing %q: %s", name, p.String(), problem)
				continue
			case seen[[2]*CategorySpec{c, s}] && [2]*CategorySpec{c, s} == f.primary:
				add("assignment %q: also-listing %q is the map's own category", name, p.String())
				continue
			case seen[[2]*CategorySpec{c, s}]:
				add("assignment %q: also-listing %q is listed twice", name, p.String())
				continue
			}
			seen[[2]*CategorySpec{c, s}] = true
			f.also = append(f.also, [2]*CategorySpec{c, s})
		}
		filings = append(filings, f)
	}
	for _, k := range order {
		if _, ok := assigned[k]; !ok {
			add("map %q has no assignment: file every map", names[k])
		}
	}
	aliases, err := importAliases(tx, cf, features, add)
	if err != nil {
		return res, nil, err
	}

	if len(problems) > 0 {
		return res, problems, nil
	}

	// The summary, from the checked file.
	res.Categories = len(cf.Categories)
	perTop := map[*CategorySpec]int{}
	for _, f := range filings {
		res.Maps++
		res.Also += len(f.also)
		perTop[f.primary[0]]++
	}
	for i := range cf.Categories {
		c := &cf.Categories[i]
		res.Subcategories += len(c.Subcategories)
		res.PerCategory = append(res.PerCategory, CategoryCount{Name: c.Name, Maps: perTop[c]})
	}
	if dryRun {
		return res, nil, nil
	}

	for _, stmt := range []string{"DELETE FROM feature_categories", "DELETE FROM categories"} {
		if _, err := tx.Exec(stmt); err != nil {
			return res, nil, err
		}
	}
	ids := map[*CategorySpec]int64{}
	insert := func(c *CategorySpec, parent any, ord int) error {
		r, err := tx.Exec("INSERT INTO categories (name, parent_id, description, ord) VALUES (?, ?, ?, ?)", c.Name, parent, c.Description, ord)
		if err != nil {
			return err
		}
		ids[c], err = r.LastInsertId()
		return err
	}
	for i := range cf.Categories {
		c := &cf.Categories[i]
		if err := insert(c, nil, i); err != nil {
			return res, nil, err
		}
		for j := range c.Subcategories {
			if err := insert(&c.Subcategories[j], ids[c], j); err != nil {
				return res, nil, err
			}
		}
	}
	leaf := func(p [2]*CategorySpec) int64 {
		if p[1] != nil {
			return ids[p[1]]
		}
		return ids[p[0]]
	}
	for _, f := range filings {
		if _, err := tx.Exec("INSERT INTO feature_categories (feature_id, category_id, listing, reason) VALUES (?, ?, 'primary', ?)", f.feature, leaf(f.primary), f.reason); err != nil {
			return res, nil, err
		}
		for i, p := range f.also {
			if _, err := tx.Exec("INSERT INTO feature_categories (feature_id, category_id, listing, ord) VALUES (?, ?, 'also', ?)", f.feature, leaf(p), i); err != nil {
				return res, nil, err
			}
		}
	}
	if err := storeImportedAliases(tx, aliases); err != nil {
		return res, nil, err
	}
	return res, nil, tx.Commit()
}

// pathKey is a category path as Find compares it: case and the spaces
// around each slash ignored.
func pathKey(s string) string {
	parts := strings.Split(strings.ToLower(clean(s)), "/")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return strings.Join(parts, "/")
}

func subcategoryNamed(cf *CategoryFile, lower string) bool {
	for _, c := range cf.Categories {
		for _, s := range c.Subcategories {
			if strings.ToLower(s.Name) == lower {
				return true
			}
		}
	}
	return false
}

// clean collapses a name's or note's whitespace: a scope note is one line.
func clean(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// ExportCategories returns the stored tree and filings in the shape import
// reads. Maps not filed yet have no assignment and are left out; Unfiled
// says which they are.
func ExportCategories(db *sql.DB) (*CategoryFile, error) {
	cf := &CategoryFile{Categories: []CategorySpec{}, Assignments: map[string]Assignment{}}
	tree, err := LoadTree(db)
	if err != nil || tree == nil {
		return cf, err
	}

	placement := func(c *Category) Placement {
		if c.Parent == nil {
			return Placement{Category: c.Name}
		}
		sub := c.Name
		return Placement{Category: c.Parent.Name, Subcategory: &sub}
	}
	type listed struct {
		p   Placement
		ord int
	}
	also := map[string][]listed{}
	for _, c := range tree.Top {
		spec := CategorySpec{Name: c.Name, Description: c.Description}
		for _, s := range c.Subs {
			spec.Subcategories = append(spec.Subcategories, CategorySpec{Name: s.Name, Description: s.Description})
		}
		cf.Categories = append(cf.Categories, spec)
	}
	for _, leaf := range tree.Leaves() {
		for _, m := range leaf.Maps {
			if m.Also {
				also[m.Name] = append(also[m.Name], listed{placement(leaf), m.ord})
				continue
			}
			p := placement(leaf)
			cf.Assignments[m.Name] = Assignment{Category: p.Category, Subcategory: p.Subcategory, Also: []Placement{}, Reason: m.Reason, Aliases: m.Aliases}
		}
	}
	for name, ls := range also {
		a, ok := cf.Assignments[name]
		if !ok {
			continue
		}
		sort.SliceStable(ls, func(i, j int) bool { return ls[i].ord < ls[j].ord })
		for _, l := range ls {
			a.Also = append(a.Also, l.p)
		}
		cf.Assignments[name] = a
	}
	return cf, nil
}

// answer is touchpoints' answer to a category or subcategory name, or to
// UnfiledName; ok is false when query names none of them.
func (t *Tree) answer(query string) (string, Shown, bool) {
	var buf strings.Builder
	if strings.EqualFold(strings.Join(strings.Fields(query), " "), UnfiledName) {
		names := make([]string, 0, len(t.Unfiled))
		fmt.Fprintf(&buf, "Category: %s (%s)\n", UnfiledName, plural(len(t.Unfiled), "map"))
		buf.WriteString("Maps saved without a category. Save one again with record_feature and a category to file it.\n\n")
		for _, m := range t.Unfiled {
			names = append(names, m.Name)
			renderFiledMap(&buf, m)
		}
		if len(t.Unfiled) == 0 {
			buf.WriteString("  Every map is filed.\n")
		} else {
			buf.WriteString("\nCall touchpoints with the map's name to open it.\n")
		}
		return buf.String(), Shown{Category: UnfiledName, CategoryMaps: names}, true
	}

	c, ambiguous := t.Find(query)
	if c == nil && len(ambiguous) == 0 {
		return "", Shown{}, false
	}
	if c == nil {
		fmt.Fprintf(&buf, "%q is a subcategory of more than one category: %s.\n", strings.TrimSpace(query), joinPaths(ambiguous))
		buf.WriteString("Call touchpoints with the one you mean.\n")
		return buf.String(), Shown{Category: strings.TrimSpace(query)}, true
	}

	names := c.mapNames()
	fmt.Fprintf(&buf, "Category: %s (%s)\n%s\n", c.Path(), plural(len(names), "map"), c.Description)

	if !c.Leaf() {
		// A whole top-level category lists its maps by name only: the
		// subcategory a session picks next gives the summaries.
		buf.WriteString("\nSubcategories:\n")
		for _, s := range c.Subs {
			fmt.Fprintf(&buf, "  %s (%d) — %s\n", s.Name, s.Count(), s.Description)
			for _, m := range s.Maps {
				line := "    " + m.Name
				if m.Also {
					line += " (also listed here)"
				}
				buf.WriteString(line + "\n")
			}
		}
		buf.WriteString("\nCall touchpoints with a subcategory name for each map's one-line summary, or with a map's name to open it.\n")
		return buf.String(), Shown{Category: c.Path(), CategoryMaps: names}, true
	}

	buf.WriteString("\n")
	for _, m := range c.Maps {
		renderFiledMap(&buf, m)
	}
	if len(c.Maps) == 0 {
		buf.WriteString("  No maps are filed here yet.\n")
	} else {
		buf.WriteString("\nCall touchpoints with the map's name to open it.\n")
	}
	return buf.String(), Shown{Category: c.Path(), CategoryMaps: names}, true
}

func renderFiledMap(buf *strings.Builder, m FiledMap) {
	name := m.Name
	if m.Also {
		name += " (also listed here; filed under " + m.Primary + ")"
	}
	fmt.Fprintf(buf, "  %s — %s\n", name, oneLine(m.Summary, categorySummaryChars))
}

// insertFiling adds where a map is filed under its "Feature:" line, so a
// session that opened it by name learns where its neighbours are.
func insertFiling(buf *strings.Builder, t *Tree, name string) {
	primary, also := t.filing(name)
	line := "Filed under: " + UnfiledName
	if primary != nil {
		line = "Filed under: " + primary.Path()
	}
	if len(also) > 0 {
		line += " (also listed in " + joinPaths(also) + ")"
	}
	text := buf.String()
	i := strings.Index(text, "\n") + 1
	buf.Reset()
	buf.WriteString(text[:i] + line + "\n" + text[i:])
}

// renderCategoryNames ends a search that found little with the top-level
// categories, names only: their scope notes are in the session's brief, and
// each name answers with its maps.
func renderCategoryNames(buf *strings.Builder, t *Tree) {
	names := make([]string, 0, len(t.Top)+1)
	for _, c := range t.Top {
		names = append(names, c.Name)
	}
	if len(t.Unfiled) > 0 {
		names = append(names, UnfiledName)
	}
	fmt.Fprintf(buf, "\nBrowse by category instead: call touchpoints with one of these to list its maps.\n  %s\n", strings.Join(names, "; "))
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
