package graph

// Removing, renaming and restoring maps: the commands a person runs to tidy
// a project's maps, `rts graph rm`, `rename` and `restore`. A session never
// calls them; record_feature only adds and re-saves.
//
// Each runs in one transaction and hands it back unfinished as a Pending,
// so a dry run is the real change rolled back, and the caller can change
// voices.json, which lives outside the graph, before it commits.
//
// What is keyed by a map's id (members, connections, notes, category
// filings, other names) goes with the map and keeps its id through a rename.
// What is keyed by its name is carried by hand: feature_history, nudges, and
// voices.json in the voice package. A running `rts mcp` opens graph.db and
// reads voices.json on every call, so it sees each change at once.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"rts/index"
)

// Who ended a map's life, as a removal snapshot records it.
const (
	removedByRm    = "rts graph rm"
	removedByIndex = "rts index"

	// removedEarlier closes the versions of a map that went before removals
	// were marked (pruned by an older rts), once its name is taken again.
	removedEarlier = "an earlier rts"
)

// Refused is a change refused before anything was written, with every
// reason at once.
type Refused struct{ Problems []string }

func (r *Refused) Error() string { return strings.Join(r.Problems, "\n") }

// Pending is a change made inside a transaction that is still open: Commit
// keeps it, Rollback (a dry run, or a failure elsewhere) leaves the graph as
// it was. Until one of them is called the graph's write lock is held.
type Pending struct{ tx *sql.Tx }

// Commit stores the change.
func (p *Pending) Commit() error { return p.tx.Commit() }

// Rollback drops the change.
func (p *Pending) Rollback() { _ = p.tx.Rollback() }

// lookupMap finds the map called name, case aside (Unicode included). id is
// 0 when no map has the name; aliasOf is then the map it is another name
// of, if any.
func lookupMap(q querier, name string) (id int64, stored, aliasOf string, err error) {
	name = strings.TrimSpace(name)
	err = q.QueryRow("SELECT id, name FROM features WHERE name = ?", name).Scan(&id, &stored)
	if err == sql.ErrNoRows {
		var ok bool
		if stored, ok, err = mapNamed(q, name); err == nil && ok {
			err = q.QueryRow("SELECT id FROM features WHERE name = ?", stored).Scan(&id)
		}
	}
	if err == sql.ErrNoRows {
		err = nil
	}
	if err != nil || id != 0 {
		return id, stored, "", err
	}
	aliasOf, err = AliasOwner(q, name)
	return 0, "", aliasOf, err
}

func noMapProblem(name, aliasOf string) string {
	if aliasOf != "" {
		return fmt.Sprintf("%q is another name of the map %q, not a map's own name; give the map's name", name, aliasOf)
	}
	return fmt.Sprintf("no map is named %q (`rts graph` lists them)", strings.TrimSpace(name))
}

// checkNewName returns what stops name from naming map self (0 for a map
// that does not exist yet): the checks record_feature holds a new map's name
// to, case ignored. It may not be another map's name or other name, nor a
// category's name or path. ownAlias is set when name is one of self's own
// other names, which the caller drops as the map takes it.
func checkNewName(q querier, name string, self int64) (problems []string, ownAlias string, err error) {
	if name == "" {
		return []string{"the new name is empty"}, "", nil
	}
	if other, ok, err := mapNamed(q, name); err != nil {
		return nil, "", err
	} else if ok {
		var id int64
		if err := q.QueryRow("SELECT id FROM features WHERE name = ?", other).Scan(&id); err != nil {
			return nil, "", err
		}
		if id != self {
			problems = append(problems, fmt.Sprintf("%q is the name of the map %q", name, other))
		}
	}
	if r, ok, err := findAlias(q, name); err != nil {
		return nil, "", err
	} else if ok && r.feature != self {
		problems = append(problems, fmt.Sprintf("%q is another name of the map %q", name, r.name))
	} else if ok {
		ownAlias = r.alias
	}
	tree, err := LoadTree(q)
	if err != nil {
		return nil, "", err
	}
	if tree != nil {
		if tree.names(name) {
			problems = append(problems, fmt.Sprintf("%q is the name of a category; touchpoints could not tell the two apart", name))
		} else if c, ambiguous := tree.Find(name); c != nil || len(ambiguous) > 0 {
			problems = append(problems, fmt.Sprintf("%q is spelled like a category's path; touchpoints could not tell the two apart", name))
		}
	}
	return problems, ownAlias, nil
}

// Removal is what Remove took out for one map.
type Removal struct {
	Name     string
	Version  int64 // the saved version restore brings it back from
	Members  int
	Edges    int
	Notes    int
	Nudges   int
	Aliases  []string
	Category string // "" when it was not filed
	Also     []string
}

// Remove deletes the named maps, each first saved to feature_history as a
// removal so `rts graph restore` can bring it back. It takes everything that
// belongs to a map alone: its members, connections, notes, category filings,
// other names, the nudges that named it, and the code-name paths (refs) no
// other map uses. Voices are not in the graph; the caller decides about
// them. Every name must be a map's own name, or nothing is removed.
func Remove(db *sql.DB, names []string) ([]Removal, *Pending, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) ([]Removal, *Pending, error) {
		_ = tx.Rollback()
		return nil, nil, err
	}

	type target struct {
		id   int64
		name string
	}
	var targets []target
	var problems []string
	if len(names) == 0 {
		problems = append(problems, "name at least one map to remove")
	}
	seen := map[int64]string{}
	for _, n := range names {
		id, stored, aliasOf, err := lookupMap(tx, n)
		if err != nil {
			return fail(err)
		}
		if id == 0 {
			problems = append(problems, noMapProblem(n, aliasOf))
			continue
		}
		if first, dup := seen[id]; dup {
			problems = append(problems, fmt.Sprintf("%q and %q are the same map", first, n))
			continue
		}
		seen[id] = n
		targets = append(targets, target{id, stored})
	}
	if len(problems) > 0 {
		return fail(&Refused{problems})
	}

	now := time.Now().UTC().Format(time.RFC3339)
	var out []Removal
	for _, t := range targets {
		s, err := takeSnapshot(tx, t.id)
		if err != nil {
			return fail(err)
		}
		s.RemovedBy = removedByRm
		v, err := addHistory(tx, t.name, s, now)
		if err != nil {
			return fail(err)
		}
		r := Removal{Name: t.name, Version: v, Members: len(s.Members), Edges: len(s.Edges), Notes: len(s.Notes),
			Aliases: s.Aliases, Category: s.Filed.Category, Also: s.Filed.Also}

		res, err := tx.Exec("DELETE FROM nudges WHERE feature = ? COLLATE NOCASE", t.name)
		if err != nil {
			return fail(err)
		}
		n, _ := res.RowsAffected()
		r.Nudges = int(n)

		for _, stmt := range []string{
			"DELETE FROM members WHERE feature_id = ?",
			"DELETE FROM edges WHERE feature_id = ?",
			"DELETE FROM notes WHERE feature_id = ?",
			"DELETE FROM feature_categories WHERE feature_id = ?",
			"DELETE FROM feature_aliases WHERE feature_id = ?",
			"DELETE FROM features WHERE id = ?",
		} {
			if _, err := tx.Exec(stmt, t.id); err != nil {
				return fail(err)
			}
		}
		for ref := range s.Refs {
			if _, err := tx.Exec(`DELETE FROM refs WHERE ref = ?1
				AND NOT EXISTS (SELECT 1 FROM members WHERE ref = ?1)
				AND NOT EXISTS (SELECT 1 FROM edges WHERE src = ?1 OR dst = ?1)`, ref); err != nil {
				return fail(err)
			}
		}
		out = append(out, r)
	}
	return out, &Pending{tx}, nil
}

// Renamed is what Rename changed.
type Renamed struct {
	Old, New     string
	Versions     []int64 // the saved versions carried to the new name, as numbered now
	Renumbered   bool    // they had to be renumbered to sort after the new name's own
	Nudges       int
	DroppedAlias string // the new name was one of the map's other names
	KeptOldName  bool
}

// Rename gives a map a new name. Everything keyed by its id stays with it;
// its saved versions and nudges move to the new name. The new name is held
// to the checks a new map's name passes. With keepOld the old name becomes
// one of the map's other names, under the usual rules for other names, so
// sessions that still use it reach the map. idx may be nil.
func Rename(db *sql.DB, idx *index.IndexFile, oldName, newName string, keepOld bool) (Renamed, *Pending, error) {
	var out Renamed
	tx, err := db.Begin()
	if err != nil {
		return out, nil, err
	}
	fail := func(err error) (Renamed, *Pending, error) {
		_ = tx.Rollback()
		return Renamed{}, nil, err
	}

	id, stored, aliasOf, err := lookupMap(tx, oldName)
	if err != nil {
		return fail(err)
	}
	if id == 0 {
		return fail(&Refused{[]string{noMapProblem(oldName, aliasOf)}})
	}
	newName = strings.TrimSpace(newName)
	if newName == stored {
		return fail(&Refused{[]string{fmt.Sprintf("the map is already named %q", stored)}})
	}
	problems, ownAlias, err := checkNewName(tx, newName, id)
	if err != nil {
		return fail(err)
	}
	if len(problems) > 0 {
		return fail(&Refused{problems})
	}
	out.Old, out.New, out.DroppedAlias = stored, newName, ownAlias
	caseOnly := foldKey(stored) == foldKey(newName)

	// The new name may hold the versions of a map that went before removals
	// were marked; they are not this map's.
	if !caseOnly {
		if err := closeLife(tx, newName); err != nil {
			return fail(err)
		}
	}

	if _, err := tx.Exec("UPDATE features SET name = ? WHERE id = ?", newName, id); err != nil {
		return fail(err)
	}
	if ownAlias != "" {
		if _, err := tx.Exec("DELETE FROM feature_aliases WHERE feature_id = ? AND alias = ?", id, ownAlias); err != nil {
			return fail(err)
		}
	}

	res, err := tx.Exec("UPDATE OR REPLACE nudges SET feature = ? WHERE feature = ? COLLATE NOCASE", newName, stored)
	if err != nil {
		return fail(err)
	}
	n, _ := res.RowsAffected()
	out.Nudges = int(n)

	if out.Versions, out.Renumbered, err = carryHistory(tx, stored, newName, caseOnly); err != nil {
		return fail(err)
	}

	if keepOld {
		change := &AliasChange{Add: []string{stored}}
		problems, err := checkAliases(tx, idx, newName, change)
		if err != nil {
			return fail(err)
		}
		if len(problems) > 0 {
			for i, p := range problems {
				problems[i] = "--keep-old-name: " + p
			}
			return fail(&Refused{problems})
		}
		if err := applyAliases(tx, id, "rts graph rename", change); err != nil {
			return fail(err)
		}
		out.KeptOldName = true
	}
	return out, &Pending{tx}, nil
}

// carryHistory moves the versions of the map now called oldName (its current
// life) to newName. They keep their numbers unless the new name already
// holds a later one, from a removed map of that name: they are then copied
// after it in order, so they still read as the current life.
func carryHistory(tx *sql.Tx, oldName, newName string, caseOnly bool) ([]int64, bool, error) {
	rows, err := historyOf(tx, oldName)
	if err != nil {
		return nil, false, err
	}
	floor := lastRemoval(rows)
	var ids []int64
	for _, r := range rows {
		if r.ID > floor {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil, false, nil
	}

	var newest int64
	if !caseOnly {
		theirs, err := historyOf(tx, newName)
		if err != nil {
			return nil, false, err
		}
		if len(theirs) > 0 {
			newest = theirs[len(theirs)-1].ID
		}
	}
	if newest < ids[0] {
		for _, id := range ids {
			if _, err := tx.Exec("UPDATE feature_history SET name = ? WHERE id = ?", newName, id); err != nil {
				return nil, false, err
			}
		}
		return ids, false, nil
	}

	var moved []int64
	for _, id := range ids {
		res, err := tx.Exec("INSERT INTO feature_history (name, snapshot, replaced_at) SELECT ?, snapshot, replaced_at FROM feature_history WHERE id = ?", newName, id)
		if err != nil {
			return nil, false, err
		}
		next, err := res.LastInsertId()
		if err != nil {
			return nil, false, err
		}
		if _, err := tx.Exec("DELETE FROM feature_history WHERE id = ?", id); err != nil {
			return nil, false, err
		}
		moved = append(moved, next)
	}
	return moved, true, nil
}

// closeLife marks the newest version after a name's last removal as a
// removal. The caller has made sure no map has the name, so those versions
// are of a map that went without a mark, and the map that takes the name
// next must not read them as its own.
func closeLife(tx *sql.Tx, name string) error {
	rows, err := historyOf(tx, name)
	if err != nil || len(rows) == 0 {
		return err
	}
	last := rows[len(rows)-1]
	if last.removal() {
		return nil
	}
	return setRemovedBy(tx, last, removedEarlier)
}

func setRemovedBy(tx *sql.Tx, r historyRow, by string) error {
	s := r.snap
	s.RemovedBy = by
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE feature_history SET name = ?, snapshot = ? WHERE id = ?", storedName(r.Name, by != ""), string(data), r.ID)
	return err
}

// Restored is what Restore put back.
type Restored struct {
	Name     string
	From     Version
	Replaced bool  // the map existed: its version before the restore is kept as Saved
	Saved    int64 // 0 when the map did not exist
	Members  int
	Edges    int
	Notes    int

	// Aliases and the filing as restored. AliasesKnown and FilingKnown are
	// false when the version was saved before rts kept them: the map then
	// keeps what it has (nothing, if it was removed).
	Aliases      []string
	AliasesKnown bool
	Category     string
	Also         []string
	FilingKnown  bool

	// Warnings are the parts of the version that could not be put back: an
	// other name another map has taken since, a category that is gone.
	Warnings []string

	// Versions lists every version this restore could have chosen, newest
	// first.
	Versions []Version
}

// Restore brings back a saved version of the map called name: a removed map,
// or an earlier version of one that exists, whose current version is saved
// first so the restore can itself be undone. version is a feature_history
// id; 0 takes the newest that fits. A removed map's name must be free: not
// another map's name or other name, nor a category's. An other name or
// category that cannot be restored is left out and reported in Warnings.
// idx may be nil.
func Restore(db *sql.DB, idx *index.IndexFile, name string, version int64) (Restored, *Pending, error) {
	var out Restored
	tx, err := db.Begin()
	if err != nil {
		return out, nil, err
	}
	fail := func(err error) (Restored, *Pending, error) {
		_ = tx.Rollback()
		return Restored{}, nil, err
	}

	id, stored, aliasOf, err := lookupMap(tx, name)
	if err != nil {
		return fail(err)
	}
	name = strings.TrimSpace(name)
	if id == 0 && aliasOf != "" {
		return fail(&Refused{[]string{fmt.Sprintf("%q is now another name of the map %q; remove that other name first, or restore under another name by renaming afterwards", name, aliasOf)}})
	}
	if id == 0 {
		if err := closeLife(tx, name); err != nil {
			return fail(err)
		}
	}
	key := name
	if id != 0 {
		key = stored
	}
	rows, err := historyOf(tx, key)
	if err != nil {
		return fail(err)
	}
	if len(rows) == 0 {
		return fail(&Refused{[]string{fmt.Sprintf("no saved version of %q is kept", name)}})
	}

	// The versions this restore may choose from: for a map that exists, its
	// own (those after the name's last removal); for a removed one, the last
	// life, which its removal ended.
	last := lastRemoval(rows)
	var low, high int64
	if id != 0 {
		low, high = last, 1<<62
	} else {
		var before []historyRow
		for _, r := range rows {
			if r.ID < last {
				before = append(before, r)
			}
		}
		low, high = lastRemoval(before), last
	}
	var candidates []historyRow
	for _, r := range rows {
		if r.ID > low && r.ID <= high {
			candidates = append(candidates, r)
		}
	}
	for i := len(candidates) - 1; i >= 0; i-- {
		out.Versions = append(out.Versions, candidates[i].version())
	}

	// Another map has had this name: a bare restore could mean an earlier
	// version of this map or the removed one, so it must be said which.
	if id != 0 && version == 0 && last != 0 && len(candidates) > 0 {
		return fail(&Refused{[]string{twoLives(name, rows, last)}})
	}

	var chosen *historyRow
	for i := range candidates {
		if version == 0 || candidates[i].ID == version {
			chosen = &candidates[i]
		}
	}
	if chosen == nil {
		return fail(&Refused{[]string{versionProblem(name, id != 0, version, rows, candidates)}})
	}
	out.From = chosen.version()
	s := chosen.snap

	now := time.Now().UTC().Format(time.RFC3339)
	updated := now
	if !s.UpdatedAt.IsZero() {
		updated = s.UpdatedAt.UTC().Format(time.RFC3339)
	}

	if id != 0 {
		out.Name, out.Replaced = stored, true
		cur, err := takeSnapshot(tx, id)
		if err != nil {
			return fail(err)
		}
		if out.Saved, err = addHistory(tx, stored, cur, now); err != nil {
			return fail(err)
		}
		for _, stmt := range []string{
			"DELETE FROM members WHERE feature_id = ?",
			"DELETE FROM edges WHERE feature_id = ? AND origin = 'claude'",
			"DELETE FROM notes WHERE feature_id = ?",
		} {
			if _, err := tx.Exec(stmt, id); err != nil {
				return fail(err)
			}
		}
		if _, err := tx.Exec("UPDATE features SET summary = ?, updated_at = ?, session = ?, branch = ? WHERE id = ?", s.Summary, updated, s.Session, s.Branch, id); err != nil {
			return fail(err)
		}
	} else {
		out.Name = chosen.Name
		problems, _, err := checkNewName(tx, out.Name, 0)
		if err != nil {
			return fail(err)
		}
		if len(problems) > 0 {
			return fail(&Refused{problems})
		}
		res, err := tx.Exec("INSERT INTO features (name, summary, updated_at, session, branch) VALUES (?, ?, ?, ?, ?)", out.Name, s.Summary, updated, s.Session, s.Branch)
		if err != nil {
			return fail(err)
		}
		if id, err = res.LastInsertId(); err != nil {
			return fail(err)
		}
		// The map is back, so its life goes on: the removal that ended it
		// is now one of its versions.
		for _, r := range rows {
			if r.ID == last {
				if err := setRemovedBy(tx, r, ""); err != nil {
					return fail(err)
				}
			}
		}
	}

	for _, m := range s.Members {
		if _, err := tx.Exec("INSERT OR IGNORE INTO members (feature_id, ref, role, path, fingerprint) VALUES (?, ?, ?, ?, ?)", id, m.Ref, m.Role, m.Path, m.Fingerprint); err != nil {
			return fail(err)
		}
		if _, err := tx.Exec("INSERT INTO refs (ref, path) VALUES (?, ?) ON CONFLICT(ref) DO NOTHING", m.Ref, m.Path); err != nil {
			return fail(err)
		}
	}
	for _, e := range s.Edges {
		origin, session := e.Origin, ""
		if origin == "" {
			origin = "claude"
		}
		if origin == "claude" {
			session = s.Session
		} else if out.Replaced {
			continue // edges read off the code belong to the code, as in Record
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO edges (feature_id, src, dst, kind, origin, session) VALUES (?, ?, ?, ?, ?, ?)", id, e.Src, e.Dst, e.Kind, origin, session); err != nil {
			return fail(err)
		}
	}
	for i, n := range s.Notes {
		if _, err := tx.Exec("INSERT INTO notes (feature_id, ord, body) VALUES (?, ?, ?)", id, i, n); err != nil {
			return fail(err)
		}
	}
	refs := make([]string, 0, len(s.Refs))
	for ref := range s.Refs {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		if _, err := tx.Exec("INSERT INTO refs (ref, path) VALUES (?, ?) ON CONFLICT(ref) DO NOTHING", ref, s.Refs[ref]); err != nil {
			return fail(err)
		}
	}
	out.Members, out.Edges, out.Notes = len(s.Members), len(s.Edges), len(s.Notes)

	if s.Aliases != nil {
		out.AliasesKnown = true
		if _, err := tx.Exec("DELETE FROM feature_aliases WHERE feature_id = ?", id); err != nil {
			return fail(err)
		}
		for _, a := range s.Aliases {
			change := &AliasChange{Add: []string{a}}
			problems, err := checkAliases(tx, idx, out.Name, change)
			if err != nil {
				return fail(err)
			}
			if len(problems) > 0 {
				out.Warnings = append(out.Warnings, fmt.Sprintf("other name %q not restored: %s", a, strings.Join(problems, "; ")))
				continue
			}
			if err := applyAliases(tx, id, "rts graph restore", change); err != nil {
				return fail(err)
			}
		}
	}
	if out.Aliases, err = aliasesOf(tx, id); err != nil {
		return fail(err)
	}

	if s.Filed != nil {
		out.FilingKnown = true
		warnings, err := restoreFiling(tx, id, s.Filed)
		if err != nil {
			return fail(err)
		}
		out.Warnings = append(out.Warnings, warnings...)
	} else if !out.Replaced {
		if has, err := HasCategories(tx); err != nil {
			return fail(err)
		} else if has {
			out.Warnings = append(out.Warnings, "this version was saved before filings were kept, so the map is "+UnfiledName+"; file it with record_feature's category")
		}
	}
	filed, err := filingOf(tx, id)
	if err != nil {
		return fail(err)
	}
	out.Category, out.Also = filed.Category, filed.Also

	return out, &Pending{tx}, nil
}

// twoLives refuses a bare restore of a map whose name an earlier, removed
// map also had, listing the versions of each.
func twoLives(name string, rows []historyRow, last int64) string {
	describe := func(rs []historyRow) string {
		if len(rs) == 0 {
			return "none"
		}
		parts := make([]string, 0, len(rs))
		for i := len(rs) - 1; i >= 0; i-- {
			r := rs[i]
			kind := "saved"
			if r.removal() {
				kind = "removed by " + r.snap.RemovedBy
			}
			parts = append(parts, fmt.Sprintf("%d (%s %s)", r.ID, kind, r.ReplacedAt.Local().Format("2006-01-02 15:04")))
		}
		return strings.Join(parts, ", ")
	}
	var mine, earlier []historyRow
	for _, r := range rows {
		if r.ID > last {
			mine = append(mine, r)
		} else {
			earlier = append(earlier, r)
		}
	}
	return fmt.Sprintf("more than one map has been called %q, so say which version to restore: pass --version. This map's earlier versions: %s. Versions of a removed map of that name: %s; restoring one of those needs the name free, so rename or remove this map first",
		name, describe(mine), describe(earlier))
}

// versionProblem says why no version fits a restore.
func versionProblem(name string, exists bool, version int64, rows, candidates []historyRow) string {
	var inRows *historyRow
	for i := range rows {
		if rows[i].ID == version {
			inRows = &rows[i]
		}
	}
	switch {
	case version != 0 && inRows == nil:
		return fmt.Sprintf("no version %d of %q is kept%s", version, name, versionList(candidates))
	case exists && version != 0:
		return fmt.Sprintf("version %d is of a map called %q that was removed, and the name is now taken by another map: rename or remove that one first%s", version, name, versionList(candidates))
	case exists && len(rows) > 0:
		return fmt.Sprintf("the map %q has no earlier version kept; its saved versions are of a map of that name that was removed, and the name is now taken by another map: rename or remove that one first", name)
	case exists:
		return fmt.Sprintf("the map %q has no earlier version kept", name)
	default:
		return fmt.Sprintf("version %d is of an earlier map called %q, not the one removed last; restore that one first%s", version, name, versionList(candidates))
	}
}

func versionList(rows []historyRow) string {
	if len(rows) == 0 {
		return ""
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = fmt.Sprint(r.ID)
	}
	return " (versions that can be restored: " + strings.Join(ids, ", ") + ")"
}

// restoreFiling files map id where a snapshot says, replacing its current
// filing, and reports each category that no longer exists.
func restoreFiling(tx *sql.Tx, id int64, filed *filedSnapshot) ([]string, error) {
	tree, _, err := loadCategories(tx)
	if err != nil {
		return nil, err
	}
	if tree == nil {
		if filed.Category != "" {
			return []string{fmt.Sprintf("not filed under %q: the project has no categories now", filed.Category)}, nil
		}
		return nil, nil
	}
	if _, err := tx.Exec("DELETE FROM feature_categories WHERE feature_id = ?", id); err != nil {
		return nil, err
	}
	if filed.Category == "" {
		return nil, nil
	}
	leaf := func(path string) *Category {
		c, _ := tree.Find(path)
		if c == nil || !c.Leaf() {
			return nil
		}
		return c
	}
	primary := leaf(filed.Category)
	if primary == nil {
		w := []string{fmt.Sprintf("not filed under %q: no such category now, so the map is %s", filed.Category, UnfiledName)}
		for _, a := range filed.Also {
			w = append(w, fmt.Sprintf("not listed in %q: the map has no category to go with it", a))
		}
		return w, nil
	}
	if _, err := tx.Exec("INSERT INTO feature_categories (feature_id, category_id, listing, reason) VALUES (?, ?, 'primary', ?)", id, primary.id, filed.Reason); err != nil {
		return nil, err
	}
	var warnings []string
	for i, a := range filed.Also {
		c := leaf(a)
		switch {
		case c == nil:
			warnings = append(warnings, fmt.Sprintf("not listed in %q: no such category now", a))
		case c != primary:
			if _, err := tx.Exec("INSERT OR IGNORE INTO feature_categories (feature_id, category_id, listing, ord) VALUES (?, ?, 'also', ?)", id, c.id, i); err != nil {
				return nil, err
			}
		}
	}
	return warnings, nil
}
