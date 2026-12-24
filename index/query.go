package index

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Load reads and parses .rts/symbols.json from projectRoot. Returns a friendly error if the file doesn't exist.
func Load(projectRoot string) (*IndexFile, error) {
	path := filepath.Join(projectRoot, ".rts", "symbols.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("no symbol index found at %s - run `rts index` in your project root first.", path)
	}
	if err != nil {
		return nil, err
	}

	var idx IndexFile
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("parsing %s (index may be corrupted, try re-running `rts index`): %w", path, err)
	}

	return &idx, nil
}

type FindResult struct {
	Symbols []Symbol
	// MatchKind is the tier that answered: "exact", "member" (A#b, A.b),
	// "segment", "suffix", "namespace" (a name only ever used as the
	// namespace of other classes) or "case" (the same name in other case).
	MatchKind string
}

// maxNamespaceMatches bounds a namespace answer: it lists what is inside a
// name, and a big namespace would otherwise come back whole.
const maxNamespaceMatches = 50

// Find looks up symbols by name using progressively looser matching.
// It returns the FIRST tier that produces any results, so exact matches
// never get diluted by fuzzy ones:
//
//  1. exact     — sym.Name == query or its full qualified name == query
//  2. member    — "Report#to_markdown" or "Report.active": the member,
//     defined in that class or in a concern namespaced under it
//  3. segment   — the last "::" segment of the symbol's qualified name ==
//     query (handles both `class ReportPage::PageFinder` and a nested
//     `class PageFinder` inside `ReportPage` when searching "PageFinder")
//  4. suffix    — qualified name ends with "::query" (handles multi-segment
//     queries like "Report::PageFinder")
//  5. namespace — no definition of its own, but classes are named under it:
//     "PriorityCard" for `class Pdf::PriorityCard::Component`
//  6. case      — any of the above but for letter case: "HTMLGenerator"
//
// Some symbols only stand in for a definition (isStandIn): a db/schema.rb
// column answers only when nothing else of that name is defined, and a
// constant aliasing a class or a Stimulus controller named after its file
// follows what the looser tiers find rather than hiding it.
//
// If nothing matches at any tier, returns an empty result.
func Find(idx *IndexFile, name string) FindResult {
	name = strings.TrimSpace(name)
	if r := findCased(idx, name, func(a, b string) bool { return a == b }); len(r.Symbols) > 0 {
		return r
	}
	// Letter case only counts when both spellings are names of the same
	// shape: "Dataset" should not answer with a constant DATASET.
	r := findCased(idx, name, func(a, b string) bool {
		return strings.EqualFold(a, b) && sameShape(a, b)
	})
	if len(r.Symbols) > 0 {
		r.MatchKind = "case"
	}
	return r
}

func findCased(idx *IndexFile, name string, eq func(a, b string) bool) FindResult {
	var exact []Symbol
	for _, sym := range idx.Symbols {
		// Either spelling counts as exact: the bare name a lookup usually
		// uses, or the fully-qualified one.
		//
		// The qualified case was missing, and it made the most confident
		// possible query fail. Searching "Projects::Reports::PdfDownloads\
		// Controller" — the class's real, complete name — matched nothing:
		// tier 1 compared it against the bare name, tier 2 against the last
		// segment, and tier 3 wanted the qualified name to end with
		// "::" + the query, which a name that IS the query does not. So
		// knowing exactly what you were looking for was the one way to be
		// told it did not exist.
		if eq(sym.Name, name) || eq(qualifiedName(sym), name) {
			exact = append(exact, sym)
		}
	}
	// An exact match that only stands in for something — a column, a constant
	// aliasing a class (`Overrides = FullPageVisual::OssFacts::Overrides` in
	// a test), a Stimulus controller — must not hide the classes the looser
	// tiers would find; those come first and it follows.
	if hasDefinition(exact) {
		return FindResult{Symbols: preferDefinitions(exact), MatchKind: "exact"}
	}
	pointers := exact
	answer := func(found []Symbol, kind string) FindResult {
		var defs, standIns []Symbol
		seen := map[Symbol]bool{}
		for _, sym := range append(append([]Symbol{}, found...), pointers...) {
			if seen[sym] || sym.Kind == "column" {
				continue
			}
			seen[sym] = true
			if isStandIn(sym) {
				standIns = append(standIns, sym)
			} else {
				defs = append(defs, sym)
			}
		}
		return FindResult{Symbols: append(defs, standIns...), MatchKind: kind}
	}

	if owner, member, ok := splitMember(name); ok {
		if found := findMember(idx, owner, member, eq); len(found) > 0 {
			return FindResult{Symbols: found, MatchKind: "member"}
		}
	}

	// Tier 2: last-segment match on the qualified name
	var segment []Symbol
	for _, sym := range idx.Symbols {
		if eq(lastSegment(qualifiedName(sym)), name) {
			segment = append(segment, sym)
		}
	}
	if hasDefinition(segment) {
		return answer(segment, "segment")
	}

	// Tier 3: suffix match ("::name") on the qualified name.
	var suffix []Symbol
	for _, sym := range idx.Symbols {
		q := qualifiedName(sym)
		if len(q) > len(name)+2 && eq(q[len(q)-len(name)-2:], "::"+name) {
			suffix = append(suffix, sym)
		}
	}
	if hasDefinition(suffix) {
		return answer(suffix, "suffix")
	}
	switch {
	case len(pointers) > 0:
		return FindResult{Symbols: pointers, MatchKind: "exact"}
	case len(segment) > 0:
		return FindResult{Symbols: segment, MatchKind: "segment"}
	case len(suffix) > 0:
		return FindResult{Symbols: suffix, MatchKind: "suffix"}
	}

	// Tier 4: a namespace that only exists as part of other names. Only
	// the classes and modules inside it are listed, not their methods.
	var inside []Symbol
	for _, sym := range idx.Symbols {
		if !Mappable(sym) {
			continue
		}
		if inNamespace(qualifiedName(sym), name, eq) {
			inside = append(inside, sym)
			if len(inside) == maxNamespaceMatches {
				break
			}
		}
	}
	if len(inside) > 0 {
		return FindResult{Symbols: inside, MatchKind: "namespace"}
	}

	return FindResult{Symbols: nil, MatchKind: "exact"}
}

// inNamespace reports whether qualified sits under namespace: starts with
// "namespace::" or contains "::namespace::".
func inNamespace(qualified, namespace string, eq func(a, b string) bool) bool {
	segs := strings.Split(qualified, "::")
	want := strings.Split(namespace, "::")
	for i := 0; i+len(want) < len(segs); i++ {
		match := true
		for j, w := range want {
			if !eq(segs[i+j], w) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// splitMember reads "Owner#member" and "Owner.member", the way Ruby
// documentation names an instance and a class method.
func splitMember(name string) (owner, member string, ok bool) {
	i := strings.LastIndexAny(name, "#.")
	if i <= 0 || i == len(name)-1 {
		return "", "", false
	}
	owner, member = name[:i], name[i+1:]
	if c := owner[0]; c < 'A' || c > 'Z' {
		return "", "", false
	}
	return owner, member, true
}

// findMember finds member defined in owner: in the class itself first,
// then in what is namespaced under it (Report::ToMarkdown, a concern
// Report includes).
func findMember(idx *IndexFile, owner, member string, eq func(a, b string) bool) []Symbol {
	var direct, nested []Symbol
	for _, sym := range idx.Symbols {
		if !eq(sym.Name, member) || sym.Container == "" || Mappable(sym) {
			continue
		}
		c := sym.Container
		switch {
		case eq(c, owner), len(c) > len(owner)+2 && eq(c[len(c)-len(owner)-2:], "::"+owner):
			direct = append(direct, sym)
		case inNamespace(c+"::x", owner, eq):
			nested = append(nested, sym)
		}
	}
	if len(direct) > 0 {
		return direct
	}
	return nested
}

// hasDefinition reports whether symbols holds anything but stand-ins for a
// definition elsewhere or of another sort: columns, constants aliasing a
// class, and Stimulus controllers. A Stimulus controller is named after its
// file (proofreads_controller.js is ProofreadsController), and so is the
// Rails controller it usually sits beside, which as
// ContentElements::ProofreadsController only matches a looser tier; the
// script's name alone must not answer for both.
func hasDefinition(symbols []Symbol) bool {
	for _, sym := range symbols {
		if !isStandIn(sym) {
			return true
		}
	}
	return false
}

func isStandIn(sym Symbol) bool {
	switch {
	case sym.Kind == "column":
		return true
	case sym.Kind == "alias" && isConstantName(sym.Name):
		return true
	case sym.Kind == "class" && IsScript(sym.Path) && strings.HasSuffix(sym.Name, "Controller") && sym.Name == classNameFromFile(sym.Path):
		return true
	}
	return false
}

func isConstantName(name string) bool {
	return name != "" && name[0] >= 'A' && name[0] <= 'Z'
}

// preferDefinitions drops db/schema.rb columns from an answer that has
// anything else: `title` the method is the answer; `title` the column is
// the fallback when no method spells it out.
func preferDefinitions(symbols []Symbol) []Symbol {
	var defs []Symbol
	for _, sym := range symbols {
		if sym.Kind != "column" {
			defs = append(defs, sym)
		}
	}
	if len(defs) == 0 {
		return symbols
	}
	return defs
}

// sameShape reports whether two names that differ only in case are the
// same sort of name: both classes (HtmlGenerator, HTMLGenerator), both
// methods, both constants. A class query is not answered with a method of
// the same letters, nor Dataset with a constant DATASET.
func sameShape(a, b string) bool {
	a, b = strings.TrimLeft(a, ":"), strings.TrimLeft(b, ":")
	if a == "" || b == "" {
		return a == b
	}
	upper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	return upper(a[0]) == upper(b[0]) && (strings.ToUpper(a) == a) == (strings.ToUpper(b) == b)
}

func qualifiedName(sym Symbol) string {
	if sym.Container != "" {
		return sym.Container + "::" + sym.Name
	}
	return sym.Name
}

func lastSegment(qualified string) string {
	if idx := strings.LastIndex(qualified, "::"); idx >= 0 {
		return qualified[idx+2:]
	}
	return qualified
}

// QualifiedName is a symbol's full "A::B::C" name, however the definition
// spelled it.
func QualifiedName(sym Symbol) string {
	return qualifiedName(sym)
}

// Mappable reports whether a symbol can stand for a member of a feature map:
// a class, module, interface, type or enum, or a function or constant at
// file scope. A method is part of something else, and the map names that.
func Mappable(sym Symbol) bool {
	switch sym.Kind {
	case "class", "module", "interface", "type", "enum":
		return true
	case "function", "const":
		return sym.Container == ""
	}
	return false
}
