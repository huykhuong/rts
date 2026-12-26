package graph

// Other names (aliases) are the words sessions use for a map that are not
// its name: "proofreading" for a map called "text polish", say. touchpoints
// opens a map by an exact other name as it does by its name, and its word
// search counts an other name like the name.
//
// Like the category tables, the table is created on first use and the
// schema version is left alone, so an older rts sharing the same graph.db
// never meets a version it refuses. An older rts neither reads nor checks
// other names: it may save a map under one, and the map's own name then
// wins, as an exact name is looked up first.

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

const aliasesSchema = `
CREATE TABLE IF NOT EXISTS feature_aliases (
	feature_id INTEGER NOT NULL REFERENCES features(id) ON DELETE CASCADE,
	alias      TEXT NOT NULL UNIQUE COLLATE NOCASE,
	session    TEXT NOT NULL DEFAULT '',
	added_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS feature_aliases_feature ON feature_aliases(feature_id);
`

const (
	// MaxAliases is how many other names one map may carry: enough for the
	// ways people word it, not a keyword list.
	MaxAliases = 10

	// MaxAliasChars keeps an other name to a short phrase.
	MaxAliasChars = 80
)

// ensureAliasTable creates the alias table in a graph that lacks it,
// looking first so that opening a graph that has it takes no write lock.
func ensureAliasTable(db *sql.DB) error {
	if ok, err := hasTable(db, "feature_aliases"); err != nil || ok {
		return err
	}
	_, err := db.Exec(aliasesSchema)
	return err
}

// AliasChange is the other names record_feature is asked to add to a map
// and to remove from it. See CheckAliases.
type AliasChange struct {
	Add    []string
	Remove []string
}

// Empty reports whether the change asks for nothing.
func (c *AliasChange) Empty() bool {
	return c == nil || len(c.Add) == 0 && len(c.Remove) == 0
}

// aliasesOf lists a map's other names in the order they were added.
func aliasesOf(q querier, id int64) ([]string, error) {
	if ok, err := hasTable(q, "feature_aliases"); err != nil || !ok {
		return nil, err
	}
	rows, err := q.Query("SELECT alias FROM feature_aliases WHERE feature_id = ? ORDER BY rowid", id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// allAliases maps each map's name to its other names, for listings.
func allAliases(q querier) (map[string][]string, error) {
	if ok, err := hasTable(q, "feature_aliases"); err != nil || !ok {
		return nil, err
	}
	rows, err := q.Query("SELECT f.name, a.alias FROM feature_aliases a JOIN features f ON f.id = a.feature_id ORDER BY a.rowid")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var name, alias string
		if err := rows.Scan(&name, &alias); err != nil {
			return nil, err
		}
		out[name] = append(out[name], alias)
	}
	return out, rows.Err()
}

// AliasOwner returns the map an exact other name belongs to, by its stored
// name, or "" when it is no map's other name.
func AliasOwner(q querier, alias string) (string, error) {
	if ok, err := hasTable(q, "feature_aliases"); err != nil || !ok {
		return "", err
	}
	var name string
	err := q.QueryRow("SELECT f.name FROM feature_aliases a JOIN features f ON f.id = a.feature_id WHERE a.alias = ?", clean(alias)).Scan(&name)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return name, err
}

// aliasFeature returns the map an exact other name opens, and the other
// name as stored; sql.ErrNoRows when it is no map's other name.
func aliasFeature(q querier, alias string) (int64, string, error) {
	if ok, err := hasTable(q, "feature_aliases"); err != nil {
		return 0, "", err
	} else if !ok {
		return 0, "", sql.ErrNoRows
	}
	var id int64
	var stored string
	err := q.QueryRow("SELECT feature_id, alias FROM feature_aliases WHERE alias = ?", clean(alias)).Scan(&id, &stored)
	return id, stored, err
}

// StoredName returns a map's name as stored, and whether a map has it.
func StoredName(q querier, name string) (string, bool, error) {
	var stored string
	err := q.QueryRow("SELECT name FROM features WHERE name = ?", strings.TrimSpace(name)).Scan(&stored)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return stored, err == nil, err
}

// NamesExactly reports whether touchpoints answers s by name rather than by
// search: it is a map's name, an other name, or a category's name.
func NamesExactly(q querier, s string) (bool, error) {
	if _, ok, err := StoredName(q, s); err != nil || ok {
		return ok, err
	}
	if owner, err := AliasOwner(q, s); err != nil || owner != "" {
		return owner != "", err
	}
	tree, err := LoadTree(q)
	if err != nil || tree == nil {
		return false, err
	}
	if tree.names(s) {
		return true, nil
	}
	c, ambiguous := tree.Find(s)
	return c != nil || len(ambiguous) > 0, nil
}

// Aliases lists a map's other names, or none when no map has that name.
func Aliases(q querier, name string) ([]string, error) {
	var id int64
	err := q.QueryRow("SELECT id FROM features WHERE name = ?", strings.TrimSpace(name)).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return aliasesOf(q, id)
}

// CheckAliases returns what is wrong with the other names a map called name
// is to gain and lose, every problem at once, and on success cleans
// change's names. An other name must be unique among every map's other
// names, and may not be any map's name or any category's, case ignored:
// touchpoints must be able to tell what an exact name means. It also
// refuses a new map whose name is already another map's other name.
//
// db is nil in a project with no graph yet, which has no names to clash
// with.
func CheckAliases(db *sql.DB, name string, change *AliasChange) ([]string, error) {
	name = strings.TrimSpace(name)
	var problems []string

	var id int64
	exists := db != nil
	if db != nil {
		if err := db.QueryRow("SELECT id FROM features WHERE name = ?", name).Scan(&id); err == sql.ErrNoRows {
			exists = false
		} else if err != nil {
			return nil, err
		}
	}
	if !exists && db != nil {
		owner, err := AliasOwner(db, name)
		if err != nil {
			return nil, err
		}
		if owner != "" {
			problems = append(problems, fmt.Sprintf("%q is another name of the map %q; save your additions under that map, or call this one something else", name, owner))
		}
	}
	if change.Empty() {
		return problems, nil
	}

	current := []string{}
	if exists {
		var err error
		if current, err = aliasesOf(db, id); err != nil {
			return nil, err
		}
	}
	has := map[string]bool{}
	for _, a := range current {
		has[strings.ToLower(a)] = true
	}

	var tree *Tree
	if db != nil {
		var err error
		if tree, err = LoadTree(db); err != nil {
			return nil, err
		}
	}

	removing := map[string]bool{}
	for i, a := range change.Remove {
		a = clean(a)
		change.Remove[i] = a
		k := strings.ToLower(a)
		switch {
		case a == "":
			problems = append(problems, "remove_aliases holds an empty name")
		case !has[k]:
			problems = append(problems, fmt.Sprintf("remove_aliases %q is not one of this map's other names%s", a, currentNames(current)))
		default:
			removing[k] = true
		}
	}

	adding := map[string]bool{}
	for i, a := range change.Add {
		a = clean(a)
		change.Add[i] = a
		k := strings.ToLower(a)
		switch {
		case a == "":
			problems = append(problems, "aliases holds an empty name")
			continue
		case len(a) > MaxAliasChars:
			problems = append(problems, fmt.Sprintf("alias %q is %d characters; keep it under %d", a, len(a), MaxAliasChars))
			continue
		case strings.EqualFold(a, name):
			problems = append(problems, fmt.Sprintf("alias %q is the map's own name", a))
			continue
		case adding[k]:
			problems = append(problems, fmt.Sprintf("alias %q is listed twice", a))
			continue
		case removing[k]:
			problems = append(problems, fmt.Sprintf("alias %q is both added and removed", a))
			continue
		case tree != nil && tree.names(a):
			problems = append(problems, fmt.Sprintf("alias %q is the name of a category; touchpoints answers it with the category", a))
			continue
		}
		adding[k] = true
		if has[k] {
			continue // already this map's: adding it again changes nothing
		}
		if db == nil {
			continue
		}
		var other string
		if err := db.QueryRow("SELECT name FROM features WHERE name = ?", a).Scan(&other); err == nil {
			problems = append(problems, fmt.Sprintf("alias %q is the name of the map %q", a, other))
			continue
		} else if err != sql.ErrNoRows {
			return nil, err
		}
		owner, err := AliasOwner(db, a)
		if err != nil {
			return nil, err
		}
		if owner != "" {
			problems = append(problems, fmt.Sprintf("alias %q is already another name of the map %q; remove it there first", a, owner))
		}
	}

	after := len(current) - len(removing)
	for k := range adding {
		if !has[k] {
			after++
		}
	}
	if after > MaxAliases {
		problems = append(problems, fmt.Sprintf("the map would have %d other names; at most %d", after, MaxAliases))
	}
	return problems, nil
}

func currentNames(current []string) string {
	if len(current) == 0 {
		return "; it has none"
	}
	return ": " + quoteAll(current)
}

// applyAliases stores an alias change for feature id inside a transaction.
// The table's unique index is the last word: two sessions adding the same
// other name at once cannot both succeed.
func applyAliases(tx *sql.Tx, id int64, session string, change *AliasChange) error {
	if change.Empty() {
		return nil
	}
	for _, a := range change.Remove {
		if _, err := tx.Exec("DELETE FROM feature_aliases WHERE feature_id = ? AND alias = ?", id, a); err != nil {
			return err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, a := range change.Add {
		var owner int64
		err := tx.QueryRow("SELECT feature_id FROM feature_aliases WHERE alias = ?", a).Scan(&owner)
		if err == nil && owner == id {
			continue
		}
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if _, err := tx.Exec("INSERT INTO feature_aliases (feature_id, alias, session, added_at) VALUES (?, ?, ?, ?)", id, a, session, now); err != nil {
			return fmt.Errorf("adding other name %q: %w", a, err)
		}
	}
	return nil
}

// UpdateAliases changes only a map's other names, for a record_feature call
// that sends nothing else. The map itself, its history and its updated time
// are left as they are. change must have passed CheckAliases.
func UpdateAliases(db *sql.DB, name, session string, change *AliasChange) ([]string, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var id int64
	if err := tx.QueryRow("SELECT id FROM features WHERE name = ?", strings.TrimSpace(name)).Scan(&id); err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("no map is named %q", name)
		}
		return nil, err
	}
	if err := applyAliases(tx, id, session, change); err != nil {
		return nil, err
	}
	after, err := aliasesOf(tx, id)
	if err != nil {
		return nil, err
	}
	return after, tx.Commit()
}

// importAliases checks the other names a category file gives its maps,
// adding to problems, and returns them by feature id. A map whose
// assignment has no aliases key keeps the ones it has, so a file written
// before other names existed imports without losing any; a kept one is
// still checked against the file's category names.
func importAliases(tx *sql.Tx, cf *CategoryFile, features map[string]int64, add func(string, ...any)) (map[int64][]string, error) {
	categoryNamed := func(lower string) bool {
		if lower == strings.ToLower(UnfiledName) || subcategoryNamed(cf, lower) {
			return true
		}
		for _, c := range cf.Categories {
			if strings.ToLower(clean(c.Name)) == lower {
				return true
			}
		}
		return false
	}

	set := map[int64][]string{}
	var keys []string
	for name, a := range cf.Assignments {
		if a.Aliases == nil {
			continue
		}
		if _, ok := features[strings.ToLower(strings.TrimSpace(name))]; ok {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	replaced := map[int64]bool{}
	for _, name := range keys {
		replaced[features[strings.ToLower(strings.TrimSpace(name))]] = true
	}

	// Every other name the graph will hold after the import: those kept on
	// maps the file gives no aliases for, then those the file gives.
	owner := map[string]string{} // lower-cased alias -> map name
	if ok, err := hasTable(tx, "feature_aliases"); err != nil {
		return nil, err
	} else if ok {
		rows, err := tx.Query("SELECT a.feature_id, a.alias, f.name FROM feature_aliases a JOIN features f ON f.id = a.feature_id ORDER BY f.name COLLATE NOCASE, a.rowid")
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var alias, name string
			if err := rows.Scan(&id, &alias, &name); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if replaced[id] {
				continue
			}
			owner[strings.ToLower(alias)] = name
			if categoryNamed(strings.ToLower(alias)) {
				add("%q is another name of the map %q and the name of a category; rename the category, or give the map's assignment aliases without it", alias, name)
			}
		}
		_ = rows.Close()
	}

	for _, name := range keys {
		id := features[strings.ToLower(strings.TrimSpace(name))]
		aliases := cf.Assignments[name].Aliases
		if len(aliases) > MaxAliases {
			add("assignment %q: %d aliases; at most %d", name, len(aliases), MaxAliases)
		}
		list := []string{}
		mine := map[string]bool{}
		for _, a := range aliases {
			a = clean(a)
			k := strings.ToLower(a)
			if _, isMap := features[k]; isMap && a != "" {
				add("assignment %q: alias %q is the name of a map", name, a)
				continue
			}
			other, taken := owner[k]
			switch {
			case a == "":
				add("assignment %q: an alias is empty", name)
			case len(a) > MaxAliasChars:
				add("assignment %q: alias %q is %d characters; keep it under %d", name, a, len(a), MaxAliasChars)
			case mine[k]:
				add("assignment %q: alias %q is listed twice", name, a)
			case categoryNamed(k):
				add("assignment %q: alias %q is the name of a category", name, a)
			case taken:
				add("assignment %q: alias %q is already another name of %q", name, a, other)
			default:
				mine[k] = true
				owner[k] = name
				list = append(list, a)
			}
		}
		set[id] = list
	}
	return set, nil
}

// storeImportedAliases replaces the other names of each map in set.
func storeImportedAliases(tx *sql.Tx, set map[int64][]string) error {
	if len(set) == 0 {
		return nil
	}
	if _, err := tx.Exec(aliasesSchema); err != nil {
		return err
	}
	ids := make([]int64, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if _, err := tx.Exec("DELETE FROM feature_aliases WHERE feature_id = ?", id); err != nil {
			return err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, id := range ids {
		for _, a := range set[id] {
			if _, err := tx.Exec("INSERT INTO feature_aliases (feature_id, alias, session, added_at) VALUES (?, ?, 'import', ?)", id, a, now); err != nil {
				return fmt.Errorf("adding other name %q: %w", a, err)
			}
		}
	}
	return nil
}
