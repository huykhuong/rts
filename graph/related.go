package graph

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

const (
	// hubMaps is how many maps a ref must belong to before it stops saying
	// anything about which maps belong together. In steroidd's graph a
	// handful of refs (ContentElement::Template in 28 maps, Image in 19) sit
	// in nearly every board map; counted, they made every board map "related"
	// to every other, which is no help in choosing one.
	hubMaps = 8

	// relatedMinShared is the fewest shared non-hub refs that make two maps
	// worth pointing at each other. One shared class is often a coincidence
	// of a utility both happen to touch.
	relatedMinShared = 2

	// relatedMaxMaps and relatedMaxRefs keep the section to a header and three
	// short lines: a session should see where to go next, not a second map.
	relatedMaxMaps = 3
	relatedMaxRefs = 3
)

// Related is another map that shares code with the one being read.
type Related struct {
	Name   string
	Shared []string // shared non-hub refs, rarest first
	Weight float64
}

// relatedMaps returns up to relatedMaxMaps other maps that share members
// with feature id, strongest link first.
//
// Each shared ref adds 1/(n-1), where n is the number of maps it belongs to.
// A ref in n maps links each of them to n-1 others, so it has one unit of
// evidence to spread across those pairings: a class only these two maps hold
// counts fully, one in five maps counts a quarter. Unlike an IDF-style
// log(total/n), the weight does not move as unrelated maps are added, and it
// lets two rare shared classes outrank three common ones, which a raw count
// gets backwards.
func relatedMaps(q querier, id int64) ([]Related, error) {
	rows, err := q.Query(`
		WITH spread AS (
			SELECT ref, count(DISTINCT feature_id) AS n FROM members
			WHERE ref IN (SELECT ref FROM members WHERE feature_id = ?1)
			GROUP BY ref
		)
		SELECT f.name, m.ref, s.n
		FROM spread s
		JOIN members m ON m.ref = s.ref AND m.feature_id <> ?1
		JOIN features f ON f.id = m.feature_id
		WHERE s.n > 1 AND s.n < ?2`, id, hubMaps)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	type shared struct {
		ref string
		n   int
	}
	byMap := map[string][]shared{}
	for rows.Next() {
		var name string
		var s shared
		if err := rows.Scan(&name, &s.ref, &s.n); err != nil {
			return nil, err
		}
		byMap[name] = append(byMap[name], s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var out []Related
	for name, refs := range byMap {
		if len(refs) < relatedMinShared {
			continue
		}
		// Rarest first, so the line leads with what most sets the pair apart;
		// sorted before summing so the weight never depends on row order.
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].n != refs[j].n {
				return refs[i].n < refs[j].n
			}
			return refs[i].ref < refs[j].ref
		})
		r := Related{Name: name}
		for _, s := range refs {
			r.Shared = append(r.Shared, s.ref)
			r.Weight += 1 / float64(s.n-1)
		}
		out = append(out, r)
	}

	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if math.Abs(a.Weight-b.Weight) > 1e-9 {
			return a.Weight > b.Weight
		}
		if len(a.Shared) != len(b.Shared) {
			return len(a.Shared) > len(b.Shared)
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	if len(out) > relatedMaxMaps {
		out = out[:relatedMaxMaps]
	}
	return out, nil
}

// renderRelated prints the related maps, or nothing when there are none, so
// a map with no neighbours reads exactly as it did before they were shown.
func renderRelated(buf *strings.Builder, related []Related) {
	if len(related) == 0 {
		return
	}
	buf.WriteString("\nRelated maps (they share code with this one; call touchpoints with a name to open it):\n")
	for _, r := range related {
		fmt.Fprintf(buf, "  %s: %s\n", r.Name, sharedList(r.Shared))
	}
}

// sharedList names up to relatedMaxRefs refs. Past that it names two and
// counts the rest, since "+1" would take as much room as the name it hides.
func sharedList(refs []string) string {
	if len(refs) <= relatedMaxRefs {
		return strings.Join(refs, ", ")
	}
	shown := relatedMaxRefs - 1
	return strings.Join(refs[:shown], ", ") + fmt.Sprintf(", +%d", len(refs)-shown)
}
