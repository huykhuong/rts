package index

import (
	"sort"
	"strings"
	"sync"
)

// Nearest returns up to limit definitions whose names are closest to a name
// Find could not answer, best first, for a miss to offer instead of nothing.
//
// The query's last segment is what is compared ("Recorder" in
// "VisualizationVersion::Recorder", "to_markdown" in "ReportChapter#to_markdown"),
// with case and underscores ignored, so board_edit and BoardEdit compare equal.
// In order of preference a candidate:
//
//  0. has the same name under another namespace or owner: the usual wrong guess
//     (the same letters as a different sort of name, proofread for Proofread,
//     only rank with the next group);
//  1. starts or ends with the query, or the query with it (Proofread, Proofreader);
//  2. is a typo away: an edit distance of 1 for a short name, up to 3 for a long one;
//  3. contains the query (5 letters or more).
//
// Among equals, one whose namespace shares more with the query's comes first,
// then one of the same sort (a class for a CamelCase query, a method for a
// snake_case one), then the closer length. Nothing else is offered: a miss
// with no near name says so rather than listing unrelated ones.
func Nearest(idx *IndexFile, query string, limit int) []Symbol {
	if idx == nil || limit <= 0 {
		return nil
	}
	query = strings.TrimSpace(query)
	namespace, last := splitQuery(query)
	want := normalizeName(last)
	if len(want) < 2 {
		return nil
	}
	wantClass := last != "" && last[0] >= 'A' && last[0] <= 'Z'
	maxDist := 1
	switch {
	case len(want) > 10:
		maxDist = 3
	case len(want) > 5:
		maxDist = 2
	}

	type candidate struct {
		sym        Symbol
		score      int
		shared     int
		dist       int
		sameSort   bool
		lengthDiff int
		qualified  string
	}
	var found []candidate
	names := normalizedNames(idx)
	for i, sym := range idx.Symbols {
		got := names[i]
		score, dist := -1, 0
		switch {
		case got == want && Mappable(sym) == wantClass:
			score = 0
		case got == want:
			score = 1 // the same letters, but a method for a class query or the reverse
		case len(want) >= 4 && (strings.HasPrefix(got, want) || strings.HasSuffix(got, want)):
			score = 1
		case len(got) >= 4 && len(got)*5 >= len(want)*3 && (strings.HasPrefix(want, got) || strings.HasSuffix(want, got)):
			score = 1
		case abs(len(got)-len(want)) <= maxDist:
			if dist = editDistance(got, want, maxDist); dist <= maxDist {
				score = 2
			}
		case len(want) >= 5 && strings.Contains(got, want):
			score = 3
		}
		if score < 0 {
			continue
		}
		q := qualifiedName(sym)
		found = append(found, candidate{
			sym:        sym,
			score:      score,
			shared:     sharedNamespace(namespace, q),
			dist:       dist,
			sameSort:   Mappable(sym) == wantClass,
			lengthDiff: abs(len(got) - len(want)),
			qualified:  q,
		})
	}

	sort.SliceStable(found, func(i, j int) bool {
		a, b := found[i], found[j]
		if a.score != b.score {
			return a.score < b.score
		}
		if a.shared != b.shared {
			return a.shared > b.shared
		}
		if a.dist != b.dist {
			return a.dist < b.dist
		}
		if a.sameSort != b.sameSort {
			return a.sameSort
		}
		if a.lengthDiff != b.lengthDiff {
			return a.lengthDiff < b.lengthDiff
		}
		if a.qualified != b.qualified {
			return a.qualified < b.qualified
		}
		return a.sym.Path < b.sym.Path
	})

	var out []Symbol
	seen := map[string]bool{}
	for _, c := range found {
		key := c.qualified + "\x00" + c.sym.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c.sym)
		if len(out) == limit {
			break
		}
	}
	return out
}

// splitQuery separates a query's last name from what qualifies it:
// "A::B#c" is ("A::B", "c"), "A::B" is ("A", "B"), "c" is ("", "c").
func splitQuery(query string) (namespace, last string) {
	if owner, member, ok := splitMember(query); ok {
		return owner, member
	}
	if i := strings.LastIndex(query, "::"); i >= 0 {
		return query[:i], query[i+2:]
	}
	return "", query
}

// normalizeName folds the spellings a guess gets wrong: letter case,
// underscores and a trailing ? ! or =.
func normalizeName(name string) string {
	name = strings.TrimRight(name, "?!=")
	return strings.ToLower(strings.ReplaceAll(name, "_", ""))
}

// sharedNamespace scores how much a candidate's namespace resembles the
// query's: for each segment of the query's namespace, the longest common
// prefix (3 letters or more, case-blind) with any of the candidate's
// segments. VisualizationSource::Recorder scores 13 against
// VisualizationVersion ("visualization"); CspViolation::Recorder scores 0.
func sharedNamespace(namespace, qualified string) int {
	if namespace == "" {
		return 0
	}
	have := strings.Split(strings.ToLower(qualified), "::")
	have = have[:len(have)-1] // the candidate's own name is not its namespace
	n := 0
	for _, seg := range strings.FieldsFunc(strings.ToLower(namespace), func(r rune) bool { return r == ':' || r == '#' || r == '.' }) {
		best := 0
		for _, h := range have {
			if l := commonPrefix(seg, h); l > best {
				best = l
			}
		}
		if best >= 3 {
			n += best
		}
	}
	return n
}

func commonPrefix(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// normalizedNames is every symbol's normalized last segment, computed once
// per loaded index: a miss compares against all of them, and an index is
// some 95,000 symbols.
func normalizedNames(idx *IndexFile) []string {
	normalized.mu.Lock()
	defer normalized.mu.Unlock()
	if normalized.idx == idx && len(normalized.names) == len(idx.Symbols) {
		return normalized.names
	}
	names := make([]string, len(idx.Symbols))
	for i, sym := range idx.Symbols {
		names[i] = normalizeName(lastSegment(sym.Name))
	}
	normalized.idx, normalized.names = idx, names
	return names
}

var normalized struct {
	mu    sync.Mutex
	idx   *IndexFile
	names []string
}

// editDistance is the Levenshtein distance between a and b, or max+1 as soon
// as it is certain to exceed max.
func editDistance(a, b string, max int) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		best := cur[0]
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			best = min(best, cur[j])
		}
		if best > max {
			return max + 1
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
