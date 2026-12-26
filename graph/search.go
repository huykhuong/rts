package graph

import (
	"database/sql"
	"math"
	"sort"
	"strings"
	"unicode"
)

// SearchHit is a feature that matches a search, with what to show for it.
type SearchHit struct {
	Name    string
	Summary string
	Members int

	// Missing lists the query's words this map does not hold, in query
	// order; empty when it holds every one.
	Missing []string

	score  float64 // the weight of each word it holds, times where it holds it
	weight float64 // the weight of every query word some map holds
}

// Partial reports whether the hit lacks some of the query's words.
func (h SearchHit) Partial() bool { return len(h.Missing) > 0 }

// searchStopwords are words too common to say which feature a search means.
var searchStopwords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true, "that": true,
	"this": true, "into": true, "what": true, "how": true, "does": true, "are": true,
	"anything": true, "about": true, "feature": true, "features": true, "map": true,
}

// Where a word is found in a map, and what that is worth: an other name
// counts as the name.
const (
	inName    = 5
	inSummary = 3
	inMembers = 2
	inNotes   = 1
)

// The floor a hit that lacks some words must clear to be listed at all:
//   - it holds at least half the words;
//   - it holds the rarest of them and half the query's weight, or 70% of
//     the weight without it;
//   - the words it holds are found, on average, in member names and paths
//     or better, not only in notes;
//   - at least one of them is telling: one map, or no more than 15% of
//     maps, holds it;
//   - it scores at least 60% of the best hit.
//
// "security one-pager maturity wheel" still finds the map that lacks only
// "maturity", while a map that shares only "report" or "board" with a query,
// holds its words only in a note, or trails far behind the best hit is left
// out. Tuned on 285 real queries; see FINDINGS.md.
const (
	partialMinShare    = 0.5
	partialMinNoRarest = 0.7
	partialMinField    = inMembers
	partialMaxHeld     = 0.15
	partialMinOfBest   = 0.6
)

// Search finds the features a few words are about, best first.
//
// Each word weighs by how few maps hold it, so "assignee" says far more
// than "report" or "board", which dozens of maps hold. A word counts most in
// a map's name or other names, then its summary, then its member names and
// paths, then its notes. Word forms match both ways ("draft" and "drafting",
// "annotation" and "annotate"), through a small suffix stemmer.
//
// Maps that hold every word come first. Maps that lack some follow, marked
// by Missing, when they clear the floor above: one stray word in a query no
// longer finds nothing.
//
// It is how a session looks for a map it does not know the name of, so the
// startup list can stay short however many maps a project holds.
func Search(db *sql.DB, query string, limit int) ([]SearchHit, error) {
	words := searchWords(query)
	if len(words) == 0 {
		return nil, nil
	}

	aliases := "''"
	if ok, err := hasTable(db, "feature_aliases"); err != nil {
		return nil, err
	} else if ok {
		aliases = "coalesce((SELECT group_concat(alias, ' ') FROM feature_aliases a WHERE a.feature_id = f.id), '')"
	}
	rows, err := db.Query(`
		SELECT f.name, f.summary,
		       (SELECT count(*) FROM members m WHERE m.feature_id = f.id),
		       ` + aliases + `,
		       coalesce((SELECT group_concat(body, ' ') FROM notes n WHERE n.feature_id = f.id), ''),
		       coalesce((SELECT group_concat(ref || ' ' || path, ' ') FROM members m WHERE m.feature_id = f.id), '')
		FROM features f`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	type candidate struct {
		hit   SearchHit
		found []int // per word: the field weight it was found at, or 0
	}
	var all []candidate
	held := make([]int, len(words)) // how many maps hold each word
	for rows.Next() {
		var h SearchHit
		var aliasText, notes, members string
		if err := rows.Scan(&h.Name, &h.Summary, &h.Members, &aliasText, &notes, &members); err != nil {
			return nil, err
		}
		fields := []struct {
			terms  fieldTerms
			weight int
		}{
			{newFieldTerms(h.Name + " " + aliasText), inName},
			{newFieldTerms(h.Summary), inSummary},
			{newFieldTerms(members), inMembers},
			{newFieldTerms(notes), inNotes},
		}
		c := candidate{hit: h, found: make([]int, len(words))}
		for i, w := range words {
			for _, f := range fields {
				if f.terms.has(w) {
					c.found[i] = f.weight
					held[i]++
					break
				}
			}
		}
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// A word no map holds says nothing about which map is meant: it is
	// missing from every hit and left out of the weights.
	weights := make([]float64, len(words))
	var total float64
	rarest := -1
	for i := range words {
		if held[i] == 0 {
			continue
		}
		weights[i] = math.Log(1 + float64(len(all))/float64(held[i]))
		total += weights[i]
		if rarest < 0 || weights[i] > weights[rarest] {
			rarest = i
		}
	}
	if total == 0 {
		return nil, nil
	}

	var hits []SearchHit
	for _, c := range all {
		h := c.hit
		h.weight = total
		var share float64
		matched := 0
		for i, w := range words {
			if c.found[i] == 0 {
				h.Missing = append(h.Missing, w.text)
				continue
			}
			matched++
			share += weights[i]
			h.score += weights[i] * float64(c.found[i])
		}
		if matched == 0 {
			continue
		}
		share /= total
		if h.Partial() {
			if 2*matched < len(words) {
				continue
			}
			if c.found[rarest] == 0 && share < partialMinNoRarest || share < partialMinShare {
				continue
			}
			if h.score < partialMinField*share*total {
				continue
			}
			telling := false
			for i := range words {
				if c.found[i] > 0 && (held[i] == 1 || float64(held[i]) <= partialMaxHeld*float64(len(all))) {
					telling = true
				}
			}
			if !telling {
				continue
			}
		}
		hits = append(hits, h)
	}

	// A partial hit far weaker than the best one is the tail of a loose
	// search, not a candidate.
	var best float64
	for _, h := range hits {
		best = math.Max(best, h.score)
	}
	kept := hits[:0]
	for _, h := range hits {
		if !h.Partial() || h.score >= partialMinOfBest*best {
			kept = append(kept, h)
		}
	}
	hits = kept

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Partial() != hits[j].Partial() {
			return !hits[i].Partial()
		}
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		// Of two maps the words fit equally, the one with the shorter name
		// is the closer fit: "board editor" is more nearly all of "board
		// editor advice" than of "area chart board editor".
		if ni, nj := len(tokens(hits[i].Name)), len(tokens(hits[j].Name)); ni != nj {
			return ni < nj
		}
		return hits[i].Name < hits[j].Name
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// searchWord is one word of a query, as typed and as stemmed.
type searchWord struct {
	text, stem string
}

// searchWords splits a query into lower-cased words worth matching: two
// letters or more, not a stopword, each once by its stem.
func searchWords(query string) []searchWord {
	var out []searchWord
	seen := map[string]bool{}
	for _, w := range tokens(query) {
		s := stem(w)
		if len(w) < 2 || searchStopwords[w] || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, searchWord{w, s})
	}
	return out
}

// fieldTerms is one field of a map, ready to match words against.
type fieldTerms struct {
	words []string
	stems map[string]bool
}

func newFieldTerms(text string) fieldTerms {
	f := fieldTerms{stems: map[string]bool{}}
	seen := map[string]bool{}
	for _, t := range tokens(text) {
		if seen[t] {
			continue
		}
		seen[t] = true
		f.words = append(f.words, t)
		f.stems[stem(t)] = true
	}
	return f
}

// has reports whether the field holds w: a word with the same stem
// ("drafting" finds "draft", "draft" finds "drafting"), or one that begins
// with w as typed, so a cut-off word still finds its whole ("temp" finds
// "template"; "pied" does not find "copied"). A two-letter w ("ai", "ui",
// "db") must be a whole word, since as a prefix it would match half the
// dictionary.
func (f fieldTerms) has(w searchWord) bool {
	if f.stems[w.stem] {
		return true
	}
	if len(w.text) <= 2 {
		return false
	}
	for _, t := range f.words {
		if strings.HasPrefix(t, w.text) {
			return true
		}
	}
	return false
}

// stem cuts a lower-cased word down to what its forms share, so that
// "annotations", "annotated" and "annotating" all become "annotat", and
// "sizes", "sized" and "sizing" all "size". It is deliberately small: a
// plural, then one of -ing, -ed, -tion or -ization, or else a final e, with
// the e put back or kept where the plain word has one (after Porter).
//
// Two words that only look alike must stay apart, and every rule here was
// checked against the words of a real project's 163 maps for that:
//   - a final e stays on a short word that needs it, so "bare" stays apart
//     from "bar", "note" from "not", "state" from "stat", "theme" from
//     "them" and "plane" from "plan";
//   - a doubled letter is undone only when four letters are left, so
//     "setting" stays apart from "set";
//   - -ion goes only after a t with five letters left ("connection",
//     "generation"), so "station" stays apart from "stat", "portion" from
//     "port" and "mission" from "miss", and a few words that mean
//     something else are never cut ("production" is not "product");
//   - -er, -al, -ment and -ly are never cut: "header" is not "head",
//     "render" not "rend".
func stem(w string) string {
	if len(w) <= 3 || !isLetters(w) {
		return w
	}

	switch {
	case strings.HasSuffix(w, "ies") && len(w) > 4:
		w = w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "sses"):
		w = w[:len(w)-2]
	case strings.HasSuffix(w, "xes"), strings.HasSuffix(w, "ches"), strings.HasSuffix(w, "shes"),
		strings.HasSuffix(w, "ses") && len(w)-2 >= 5:
		w = w[:len(w)-2]
	case strings.HasSuffix(w, "ss"), strings.HasSuffix(w, "us"), strings.HasSuffix(w, "is"), strings.HasSuffix(w, "ias"):
	case strings.HasSuffix(w, "s"):
		w = w[:len(w)-1]
	}
	if s, ok := stemKept[w]; ok {
		return s
	}

	switch {
	case strings.HasSuffix(w, "ization") || strings.HasSuffix(w, "isation"):
		return w[:len(w)-len("ation")]
	case strings.HasSuffix(w, "tion") && len(w)-3 >= 5:
		return w[:len(w)-3]
	case strings.HasSuffix(w, "ied") && len(w) > 4:
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "ing") && len(w)-3 >= 3:
		return restore(w[:len(w)-3])
	case strings.HasSuffix(w, "ed") && len(w)-2 >= 3:
		return restore(w[:len(w)-2])
	}

	// A final e goes unless the word is a short one that needs it: "image"
	// and "generate" lose it, as "imaging" and "generating" did; "size",
	// "state" and "theme" keep it, as restore gives it back to "sizing".
	if strings.HasSuffix(w, "e") {
		if base := w[:len(w)-1]; measure(base) > 1 || measure(base) == 1 && !endsCVC(base) {
			return base
		}
	}
	return w
}

// stemKept are the words whose cut form is another word: "production" is
// not "product", "projection" not "project", "paste" not "past", "united"
// not "unit", "evening" not "even".
var stemKept = map[string]string{
	"production": "production", "projection": "projection", "exception": "exception", "question": "question",
	"paste": "paste", "pasted": "paste", "pasting": "paste",
	"unite": "unite", "united": "unite", "uniting": "unite",
	"evening": "evening",
}

// restore turns what is left after -ing or -ed into the stem the plain word
// has. A doubled letter is undone when four letters are left ("formatt" to
// "format", "dropp" to "drop"; "sett", from "setting", stays apart from
// "set"). A short remainder that ends consonant-vowel-consonant gets back
// the e the plain word ends in: "siz" from "sizing" is "size", and "stat"
// from "stated" is "state".
func restore(w string) string {
	n := len(w)
	if n >= 5 && w[n-1] == w[n-2] && !strings.ContainsRune("aeiouls", rune(w[n-1])) {
		return w[:n-1]
	}
	if measure(w) == 1 && endsCVC(w) {
		return w + "e"
	}
	return w
}

// measure counts a word's vowel-consonant sequences, Porter's m: 1 for
// "siz" and "stat", 2 for "edit" and "imag", 3 for "generat".
func measure(w string) int {
	m := 0
	for i := 1; i < len(w); i++ {
		if !vowelAt(w, i) && vowelAt(w, i-1) {
			m++
		}
	}
	return m
}

// endsCVC reports whether w ends consonant-vowel-consonant, the last not w,
// x or y: the shape of "size" without its e.
func endsCVC(w string) bool {
	n := len(w)
	return n >= 3 && !vowelAt(w, n-3) && vowelAt(w, n-2) && !vowelAt(w, n-1) && !strings.ContainsRune("wxy", rune(w[n-1]))
}

// vowelAt reports whether w[i] is a vowel; y is one after a consonant.
func vowelAt(w string, i int) bool {
	switch w[i] {
	case 'a', 'e', 'i', 'o', 'u':
		return true
	case 'y':
		return i > 0 && !vowelAt(w, i-1)
	}
	return false
}

func isLetters(w string) bool {
	for _, r := range w {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

// tokens splits text into lower-cased words, breaking on anything that is
// not a letter or digit, so a path or snake_case name yields its parts.
func tokens(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// hasTable reports whether the graph has the named table. A graph opened
// read-only from outside this package (an offline evaluation, say) may
// predate a table Open adds.
func hasTable(q querier, name string) (bool, error) {
	var n int
	err := q.QueryRow("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?", name).Scan(&n)
	return n > 0, err
}
