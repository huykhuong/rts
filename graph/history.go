package graph

// feature_history keeps earlier versions of maps, so a bad re-save, a
// removal or a prune can be undone with `rts graph restore`.
//
// A name's rows read as a series of lives: the versions of one map, each
// life ended by the row its removal wrote (marked removed_by). The rows
// after a name's last removal are the versions of the map that has the name
// now. That is how restore tells an earlier version of a map from a removed
// map whose name another map has since taken, and why a trim keeps the last
// few rows of the current life and never touches an earlier life.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// snapshot is one row of feature_history: a map as it was, with its filing,
// its other names and the files its code names were found in, everything
// restore needs to put it back.
//
// Rows written before filings and refs were kept have no "filed" or "refs",
// and their "aliases" is absent when the map had none; Aliases and Filed are
// nil for them, which restore reads as "not known" rather than "none".
type snapshot struct {
	Feature

	// Aliases shadows Feature's omitempty field, so a map with no other
	// names is written as [] and read back as known to have none.
	Aliases []string          `json:"aliases"`
	Filed   *filedSnapshot    `json:"filed,omitempty"`
	Refs    map[string]string `json:"refs,omitempty"`

	// RemovedBy marks the row a removal wrote, and so the end of a life:
	// "rts graph rm", or "rts index" for a map pruned because its code is
	// gone. Restoring the removed map clears it.
	RemovedBy string `json:"removed_by,omitempty"`
}

// filedSnapshot is where a map was filed, by category path. Category is ""
// for a map that was not filed, or in a project without categories.
type filedSnapshot struct {
	Category string   `json:"category"`
	Reason   string   `json:"reason,omitempty"`
	Also     []string `json:"also"`
}

// takeSnapshot reads map id whole, inside the caller's transaction.
func takeSnapshot(q querier, id int64) (snapshot, error) {
	f, err := load(q, id)
	if err != nil {
		return snapshot{}, err
	}
	s := snapshot{Feature: f, Aliases: f.Aliases}
	s.Feature.Aliases = nil
	if s.Aliases == nil {
		s.Aliases = []string{}
	}
	if s.Filed, err = filingOf(q, id); err != nil {
		return snapshot{}, err
	}

	refs := map[string]bool{}
	for _, m := range f.Members {
		refs[m.Ref] = true
	}
	for _, e := range f.Edges {
		refs[e.Src], refs[e.Dst] = true, true
	}
	rows, err := q.Query("SELECT ref, path FROM refs")
	if err != nil {
		return snapshot{}, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ref, path string
		if err := rows.Scan(&ref, &path); err != nil {
			return snapshot{}, err
		}
		if refs[ref] {
			if s.Refs == nil {
				s.Refs = map[string]string{}
			}
			s.Refs[ref] = path
		}
	}
	return s, rows.Err()
}

// filingOf returns where map id is filed, as category paths.
func filingOf(q querier, id int64) (*filedSnapshot, error) {
	out := &filedSnapshot{Also: []string{}}
	tree, byID, err := loadCategories(q)
	if err != nil || tree == nil {
		return out, err
	}
	rows, err := q.Query("SELECT category_id, listing, reason FROM feature_categories WHERE feature_id = ? ORDER BY listing = 'primary' DESC, ord, category_id", id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int64
		var listing, reason string
		if err := rows.Scan(&cid, &listing, &reason); err != nil {
			return nil, err
		}
		c := byID[cid]
		if c == nil {
			continue
		}
		if listing == "primary" {
			out.Category, out.Reason = c.Path(), reason
		} else {
			out.Also = append(out.Also, c.Path())
		}
	}
	return out, rows.Err()
}

// removalKey prefixes the name column of a removal's row. A build of rts
// from before removals were kept trims a map's history on every re-save
// with `name = ? COLLATE NOCASE`, keeping the newest three rows; under the
// plain name, a removed map's only version would be deleted by a few
// re-saves of a map that took its name. Under this key that query never
// matches it. The row stays in feature_history rather than a table of its
// own so every version shares one sequence of numbers, which is the order
// lives are read in. Older builds never read history, so they lose nothing.
// The unit separators keep it from being any name a person would type.
const removalKey = "\x1fremoved\x1f"

// storedName is the name column a version of name is kept under.
func storedName(name string, removal bool) string {
	if removal {
		return removalKey + name
	}
	return name
}

// historyRow is one stored version.
type historyRow struct {
	ID         int64
	Name       string
	ReplacedAt time.Time
	snap       snapshot
}

// removal reports whether the row ended a life.
func (r historyRow) removal() bool { return r.snap.RemovedBy != "" }

// historyOf lists a name's versions, oldest first. A row whose snapshot
// cannot be read is an error: restore must not guess which life it was in.
func historyOf(q querier, name string) ([]historyRow, error) {
	name = strings.TrimSpace(name)
	rows, err := q.Query("SELECT id, name, snapshot, replaced_at FROM feature_history WHERE name = ?1 COLLATE NOCASE OR name = ?2 COLLATE NOCASE ORDER BY id", name, removalKey+name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []historyRow
	for rows.Next() {
		var r historyRow
		var raw, at string
		if err := rows.Scan(&r.ID, &r.Name, &raw, &at); err != nil {
			return nil, err
		}
		r.Name = strings.TrimPrefix(r.Name, removalKey)
		if err := json.Unmarshal([]byte(raw), &r.snap); err != nil {
			return nil, fmt.Errorf("saved version %d of %q cannot be read: %w", r.ID, r.Name, err)
		}
		r.ReplacedAt, _ = time.Parse(time.RFC3339, at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// lastRemoval is the id of the newest row in rows that ended a life, or 0.
func lastRemoval(rows []historyRow) int64 {
	var id int64
	for _, r := range rows {
		if r.removal() && r.ID > id {
			id = r.ID
		}
	}
	return id
}

// addHistory stores s as the newest version of name and trims the current
// life to its last maxHistory rows. Earlier lives are left whole: each is a
// removed map's only way back.
func addHistory(tx *sql.Tx, name string, s snapshot, now string) (int64, error) {
	rows, err := historyOf(tx, name)
	if err != nil {
		return 0, err
	}
	floor := lastRemoval(rows)

	data, err := json.Marshal(s)
	if err != nil {
		return 0, err
	}
	res, err := tx.Exec("INSERT INTO feature_history (name, snapshot, replaced_at) VALUES (?, ?, ?)", storedName(name, s.RemovedBy != ""), string(data), now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM feature_history WHERE name = ?1 COLLATE NOCASE AND id > ?2 AND id NOT IN (
		SELECT id FROM feature_history WHERE name = ?1 COLLATE NOCASE AND id > ?2 ORDER BY id DESC LIMIT ?3)`, name, floor, maxHistory); err != nil {
		return 0, err
	}
	return id, nil
}

// Version is one saved version of a map, as restore lists it.
type Version struct {
	ID         int64
	Name       string
	ReplacedAt time.Time
	Summary    string
	Members    int
	RemovedBy  string // set on the version a removal saved
}

func (r historyRow) version() Version {
	return Version{ID: r.ID, Name: r.Name, ReplacedAt: r.ReplacedAt, Summary: r.snap.Summary, Members: len(r.snap.Members), RemovedBy: r.snap.RemovedBy}
}
