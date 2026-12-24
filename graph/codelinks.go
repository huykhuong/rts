package graph

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"

	"rts/index"
)

const (
	// hubRefFiles is how many files must reference a class before it stops
	// saying anything about which code belongs together. In steroidd
	// Project and ApplicationRecord are named from well over a thousand
	// files each; a link through them would tie every map to every other.
	hubRefFiles = 150

	// codeMaxMaps, codeMaxNames and codeMaxFiles keep the section to a
	// header and at most five short lines.
	codeMaxMaps  = 3
	codeMaxNames = 2
	codeMaxFiles = 2
	codeLineMax  = 150

	// codeLinksBudget is a hard ceiling on the section, in characters. An
	// opened map is 2.4k to 8.3k characters (median 5.3k in the event log),
	// so this adds at most about a seventh to a typical answer.
	codeLinksBudget = 700

	// codeMinWeight is the weakest map link shown. On steroidd's 163 maps
	// the median link weighs 0.05: one shared utility named from a busy
	// file. A quarter of links weigh 0.14 or more, and reading samples on
	// either side of 0.1 put the useful ones above it.
	codeMinWeight = 0.1
)

// CodeLink is another map the read map's files depend on through the code,
// or that depends on it.
type CodeLink struct {
	Name   string
	Uses   []string // its classes this map's files name, rarest first
	UsedBy []string // this map's classes its files name, rarest first
	Weight float64
}

// CodeLinks is what the code says about a map beyond its own members.
type CodeLinks struct {
	Maps []CodeLink

	// Outside the maps: classes this map's files use that no map holds, and
	// files no map holds that use this map's classes.
	UsesUnmapped []string
	UsedByFiles  []string

	// Scanned is how many files were read to rebuild the reference cache
	// for this answer: 0 when the cache was current.
	Scanned int
}

type codeRef struct {
	class  string
	path   string // the file the reference is in
	test   bool
	fanOut int // how many project classes that file references
}

// ownership says which maps hold a file or class: through a member that is
// the file itself, a class member (by name, and by the file it was found
// in), or a directory above the file.
type ownership struct {
	byPath map[string][]string
	byRef  map[string][]string
	dirs   map[string][]string // directory member -> maps
}

func loadOwnership(q querier) (*ownership, error) {
	o := &ownership{byPath: map[string][]string{}, byRef: map[string][]string{}, dirs: map[string][]string{}}
	rows, err := q.Query("SELECT f.name, m.ref, m.path, m.fingerprint = '' FROM members m JOIN features f ON f.id = m.feature_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name, ref, path string
		var dir bool
		if err := rows.Scan(&name, &ref, &path, &dir); err != nil {
			return nil, err
		}
		switch {
		case dir:
			d := strings.TrimSuffix(path, "/")
			o.dirs[d] = appendUnique(o.dirs[d], name)
		default:
			o.byPath[path] = appendUnique(o.byPath[path], name)
			if ref != path {
				o.byRef[ref] = appendUnique(o.byRef[ref], name)
			}
		}
	}
	return o, rows.Err()
}

// maps lists the maps holding path, or class q defined there when q is
// not "".
func (o *ownership) maps(path, q string) []string {
	var out []string
	for _, n := range o.byPath[path] {
		out = appendUnique(out, n)
	}
	if q != "" {
		for _, n := range o.byRef[q] {
			out = appendUnique(out, n)
		}
	}
	for dir, names := range o.dirs {
		if strings.HasPrefix(path, dir+"/") {
			for _, n := range names {
				out = appendUnique(out, n)
			}
		}
	}
	return out
}

func appendUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

// codeLinksFor works out the code links of feature f. Its own files are
// scanned as they are on disk now; what the rest of the code references
// comes from the cache, rebuilt first if it predates idx.
func codeLinksFor(db *sql.DB, projectRoot, checkout string, idx *index.IndexFile, f Feature) (CodeLinks, error) {
	var out CodeLinks
	if idx == nil {
		return out, nil
	}
	scanned, err := RefreshCodeRefs(db, projectRoot, idx)
	if err != nil {
		return out, err
	}
	out.Scanned = scanned
	ci := codeIndexOf(idx)

	own, err := loadOwnership(db)
	if err != nil {
		return out, err
	}

	files := map[string]bool{}
	for _, m := range f.Members {
		if m.Fingerprint != "" {
			files[m.Path] = true
		}
	}
	defined := map[string]bool{}
	for p := range files {
		for _, q := range ci.definedIn(p) {
			defined[q] = true
		}
	}
	for _, m := range f.Members {
		if m.Ref != m.Path {
			defined[m.Ref] = true
		}
	}

	// What this map's files use, read fresh: these are the files the
	// session is about to work in.
	var uses []codeRef
	for p := range files {
		data, err := readIn(projectRoot, checkout, p)
		if err != nil {
			continue
		}
		refs := ci.fileRefs(p, data)
		for _, q := range refs {
			if defined[q] || files[ci.canonical(q)] {
				continue
			}
			uses = append(uses, codeRef{class: q, path: p, test: isTestPath(p), fanOut: len(refs)})
		}
	}

	// What uses this map's classes, from the cache.
	var usedBy []codeRef
	if len(defined) > 0 {
		names := make([]string, 0, len(defined))
		for q := range defined {
			names = append(names, q)
		}
		err := inChunks(names, func(chunk []any, marks string) error {
			rows, err := db.Query("SELECT path, ref FROM code_refs WHERE ref IN ("+marks+")", chunk...)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var r codeRef
				if err := rows.Scan(&r.path, &r.class); err != nil {
					return err
				}
				if files[r.path] {
					continue
				}
				r.test = isTestPath(r.path)
				usedBy = append(usedBy, r)
			}
			return rows.Err()
		})
		if err != nil {
			return out, err
		}
	}

	classes := map[string]bool{}
	for _, r := range uses {
		classes[r.class] = true
	}
	users := map[string]bool{}
	for _, r := range usedBy {
		classes[r.class] = true
		users[r.path] = true
	}
	fanIn, err := countBy(db, "ref", "path", classes)
	if err != nil {
		return out, err
	}
	fanOut, err := countBy(db, "path", "ref", users)
	if err != nil {
		return out, err
	}
	for i := range usedBy {
		usedBy[i].fanOut = fanOut[usedBy[i].path]
	}
	isHub := func(q string) bool { return fanIn[q] >= hubRefFiles }

	// A reference from file f to class c counts 1/sqrt(in(c) × out(f)),
	// where in(c) is how many files name c and out(f) how many classes f
	// names. A class few files use, named from a file that names few
	// classes, is a dependency; a registry naming forty classes, or a class
	// everything names, is plumbing, and says little about which two maps
	// belong together. A test file's reference counts half: tests build
	// whatever records they need.
	weight := func(r codeRef) float64 {
		w := 1 / math.Sqrt(float64(max(fanIn[r.class], 1)*max(r.fanOut, 1)))
		if r.test {
			w /= 2
		}
		return w
	}

	type acc struct {
		link   CodeLink
		uses   map[string]float64
		usedBy map[string]float64
	}
	byMap := map[string]*acc{}
	get := func(name string) *acc {
		a := byMap[name]
		if a == nil {
			a = &acc{link: CodeLink{Name: name}, uses: map[string]float64{}, usedBy: map[string]float64{}}
			byMap[name] = a
		}
		return a
	}
	unmappedUses := map[string]float64{}
	unmappedUsers := map[string]float64{}

	for _, r := range uses {
		if isHub(r.class) {
			continue
		}
		owners := own.maps(ci.canonical(r.class), r.class)
		if len(owners) == 0 {
			unmappedUses[r.class] += weight(r)
			continue
		}
		if len(owners) >= hubMaps {
			continue // shared plumbing: in too many maps to point at one
		}
		// A file several maps hold links to each of them, so its weight is
		// shared between them, as related.go shares a member's.
		for _, name := range owners {
			if strings.EqualFold(name, f.Name) {
				continue
			}
			a := get(name)
			a.uses[r.class] += weight(r) / float64(len(owners))
		}
	}
	for _, r := range usedBy {
		if isHub(r.class) {
			continue
		}
		owners := own.maps(r.path, "")
		if len(owners) == 0 {
			unmappedUsers[r.path] += weight(r)
			continue
		}
		if len(owners) >= hubMaps {
			continue
		}
		for _, name := range owners {
			if strings.EqualFold(name, f.Name) {
				continue
			}
			a := get(name)
			a.usedBy[r.class] += weight(r) / float64(len(owners))
		}
	}

	for _, a := range byMap {
		a.link.Uses = rankedKeys(a.uses)
		a.link.UsedBy = rankedKeys(a.usedBy)
		for _, w := range a.uses {
			a.link.Weight += w
		}
		for _, w := range a.usedBy {
			a.link.Weight += w
		}
		out.Maps = append(out.Maps, a.link)
	}
	sort.Slice(out.Maps, func(i, j int) bool {
		a, b := out.Maps[i], out.Maps[j]
		if math.Abs(a.Weight-b.Weight) > 1e-9 {
			return a.Weight > b.Weight
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})

	out.UsesUnmapped = rankedKeys(unmappedUses)
	out.UsedByFiles = rankedKeys(unmappedUsers)
	return out, nil
}

// rankedKeys orders keys by weight, heaviest first, then by name.
func rankedKeys(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if math.Abs(m[out[i]]-m[out[j]]) > 1e-9 {
			return m[out[i]] > m[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}

// countBy counts cached references per key: per class, how many files name
// it (key "ref"), or per file, how many classes it names (key "path").
func countBy(db *sql.DB, key, other string, keys map[string]bool) (map[string]int, error) {
	out := map[string]int{}
	if len(keys) == 0 {
		return out, nil
	}
	names := make([]string, 0, len(keys))
	for q := range keys {
		names = append(names, q)
	}
	err := inChunks(names, func(chunk []any, marks string) error {
		rows, err := db.Query("SELECT "+key+", count(DISTINCT "+other+") FROM code_refs WHERE "+key+" IN ("+marks+") GROUP BY "+key, chunk...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var q string
			var n int
			if err := rows.Scan(&q, &n); err != nil {
				return err
			}
			out[q] = n
		}
		return rows.Err()
	})
	return out, err
}

// inChunks runs fn over names in groups small enough for SQLite's limit on
// bound parameters.
func inChunks(names []string, fn func(chunk []any, marks string) error) error {
	sort.Strings(names)
	const size = 500
	for start := 0; start < len(names); start += size {
		end := min(start+size, len(names))
		chunk := make([]any, 0, end-start)
		for _, n := range names[start:end] {
			chunk = append(chunk, n)
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		if err := fn(chunk, marks); err != nil {
			return err
		}
	}
	return nil
}

// renderCodeLinks prints the code links that the related maps section does
// not already cover, within codeLinksBudget, and returns the maps it named.
// Nothing is printed when there is nothing to add.
func renderCodeLinks(buf *strings.Builder, links CodeLinks, already []string) []string {
	skip := map[string]bool{}
	for _, n := range already {
		skip[strings.ToLower(n)] = true
	}

	type line struct{ text, mapName string }
	var lines []line
	for _, l := range links.Maps {
		if len(lines) == codeMaxMaps || l.Weight < codeMinWeight {
			break // sorted heaviest first
		}
		if skip[strings.ToLower(l.Name)] {
			continue
		}
		// Two class names a side, or one when two would run the line long.
		text := mapLine(l, codeMaxNames)
		if len(text) > codeLineMax {
			text = mapLine(l, 1)
		}
		lines = append(lines, line{text, l.Name})
	}
	if len(links.UsesUnmapped) > 0 {
		lines = append(lines, line{"in no map, used by this map: " + nameList(links.UsesUnmapped, codeMaxNames, ""), ""})
	}
	if len(links.UsedByFiles) > 0 {
		lines = append(lines, line{"in no map, uses this map: " + nameList(links.UsedByFiles, codeMaxFiles, " files"), ""})
	}

	const header = "\nCode links (read from the code, not saved by a session; call touchpoints with a map name to open it):\n"
	size := len(header)
	var out []string
	var shown []string
	for _, l := range lines {
		text := "  " + oneLine(l.text, codeLineMax) + "\n"
		if size+len(text) > codeLinksBudget {
			break
		}
		size += len(text)
		out = append(out, text)
		if l.mapName != "" {
			shown = append(shown, l.mapName)
		}
	}
	if len(out) == 0 {
		return nil
	}
	buf.WriteString(header)
	for _, text := range out {
		buf.WriteString(text)
	}
	return shown
}

// mapLine says what links the read map and l, naming up to max classes a
// direction.
func mapLine(l CodeLink, max int) string {
	var parts []string
	if len(l.Uses) > 0 {
		parts = append(parts, "this map uses "+nameList(l.Uses, max, ""))
	}
	if len(l.UsedBy) > 0 {
		parts = append(parts, "it uses "+nameList(l.UsedBy, max, ""))
	}
	return l.Name + ": " + strings.Join(parts, "; ")
}

// nameList names up to max items and counts the rest, as sharedList does.
func nameList(items []string, max int, unit string) string {
	if len(items) <= max {
		return strings.Join(items, ", ")
	}
	shown := max - 1
	if shown < 1 {
		shown = 1
	}
	return strings.Join(items[:shown], ", ") + fmt.Sprintf(", +%d%s", len(items)-shown, unit)
}
