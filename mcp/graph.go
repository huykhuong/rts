package mcp

// The graph tools: record_feature writes what a session worked out about how
// a feature hangs together, and touchpoints hands it to the next session in
// one call instead of an Explore agent.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"rts/graph"
	"rts/index"
)

// handleRecordFeature resolves a feature map against the index and stores it.
//
// Every name is checked before anything is written, and a map with a single
// unresolvable name is refused whole: half a map stored silently would read
// back as the complete one. The refusal lists every problem at once so the
// fix is one resend.
func handleRecordFeature(args map[string]json.RawMessage, id json.RawMessage, root string, session string, indexCache *IndexCache, logger *EventLogger) {
	var f graph.Feature
	var err error

	change, err := aliasArgs(args)
	if err != nil {
		sendError(id, err.Error())
		return
	}
	_, hasSummary := args["summary"]
	_, hasMembers := args["members"]
	if !hasSummary && !hasMembers && !change.Empty() {
		// Without summary and members the call only changes other names, so
		// anything else it carries would be dropped: say so instead.
		var dropped []string
		for _, k := range []string{"category", "also", "edges", "notes", "distinct_from"} {
			if _, ok := args[k]; ok {
				dropped = append(dropped, k)
			}
		}
		if len(dropped) > 0 {
			sendError(id, fmt.Sprintf("Nothing was saved. Without summary and members, record_feature only changes other names, and this call also carries %s. "+
				"Send the whole map (summary and members too) to change those, or send feature with only aliases or remove_aliases.", strings.Join(dropped, ", ")))
			return
		}
		handleAliasesOnly(args, id, root, session, change, indexCache, logger)
		return
	}
	f.AliasChange = change

	if f.Name, err = stringArg(args, "feature"); err != nil {
		sendError(id, err.Error())
		return
	}
	if f.Summary, err = stringArg(args, "summary"); err != nil {
		sendError(id, err.Error())
		return
	}
	if raw, ok := args["members"]; ok {
		if err := json.Unmarshal(raw, &f.Members); err != nil {
			sendError(id, fmt.Sprintf(`"members" must be an array of {"ref", "role"} objects: %v`, err))
			return
		}
	}
	if raw, ok := args["edges"]; ok {
		if err := json.Unmarshal(raw, &f.Edges); err != nil {
			sendError(id, fmt.Sprintf(`"edges" must be an array of {"src", "dst", "kind"} objects: %v`, err))
			return
		}
	}
	f.Notes = stringListArg(args, "notes")
	f.Session = session
	f.Branch = index.CurrentBranch(checkoutOrRoot(root))

	idx, err := indexCache.Get()
	if err != nil {
		sendError(id, fmt.Sprintf("record_feature checks every name against the symbol index, and there isn't one: %v", err))
		return
	}

	filing, err := filingArgs(args)
	if err != nil {
		sendError(id, err.Error())
		return
	}
	f.Filing = filing

	problems := graph.Resolve(root, checkoutRoot, idx, &f)
	// Where the map is filed is checked with its names, so one refusal lists
	// both. A project with no graph yet has no categories to check against,
	// and a refused map must not leave an empty graph behind.
	// Other names are checked the same way, against every map's names and
	// other names and the categories.
	if existing, err := graph.OpenExisting(root); err == nil {
		more, err := graph.CheckFiling(existing, &f)
		if err != nil {
			_ = existing.Close()
			sendError(id, fmt.Sprintf("Could not read the categories: %v", err))
			return
		}
		problems = append(problems, more...)
		more, err = graph.CheckAliases(existing, idx, f.Name, f.AliasChange)
		_ = existing.Close()
		if err != nil {
			sendError(id, fmt.Sprintf("Could not read the other names: %v", err))
			return
		}
		problems = append(problems, more...)
	} else {
		f.Filing = nil
		more, err := graph.CheckAliases(nil, idx, f.Name, f.AliasChange)
		if err != nil {
			sendError(id, fmt.Sprintf("Could not check the other names: %v", err))
			return
		}
		problems = append(problems, more...)
	}
	if len(problems) > 0 {
		var buf strings.Builder
		fmt.Fprintf(&buf, "Nothing was saved. Fix these and send the whole map again:\n")
		for _, p := range problems {
			fmt.Fprintf(&buf, "  - %s\n", p)
		}
		sendError(id, buf.String())
		return
	}

	db, err := graph.Open(root)
	if err != nil {
		sendError(id, fmt.Sprintf("Could not open the graph: %v", err))
		return
	}
	defer func() { _ = db.Close() }()

	// A map that mostly repeats another feature under a new name is the
	// usual way the graph fills with near-duplicates: a session maps what it
	// explored without knowing a map of it exists. It is refused with the
	// feature it overlaps, so the session re-saves that one instead — or
	// says, through distinct_from, that it really is a different feature.
	overlaps, err := graph.Overlaps(db, f)
	if err != nil {
		sendError(id, fmt.Sprintf("Could not check for overlapping features: %v", err))
		return
	}
	if overlaps = graph.Distinct(overlaps, stringListArg(args, "distinct_from")); len(overlaps) > 0 {
		var buf strings.Builder
		fmt.Fprintf(&buf, "Nothing was saved. This map repeats an existing feature:\n")
		for _, o := range overlaps {
			fmt.Fprintf(&buf, "  - %q already has %d of this map's %d files\n", o.Name, o.Shared, o.Of)
		}
		fmt.Fprintf(&buf, "If it is the same feature, call touchpoints with that name and save your additions under it "+
			"(saving a name replaces its map, so send the whole map). If it really is a different feature, "+
			"send this map again with distinct_from set to %q.\n", overlaps[0].Name)
		sendError(id, buf.String())
		return
	}

	replaced, err := graph.Record(db, f)
	if err != nil {
		sendError(id, fmt.Sprintf("Could not save the feature map: %v", err))
		return
	}

	var buf strings.Builder
	verb := "Saved"
	if replaced {
		verb = "Replaced"
	}
	fmt.Fprintf(&buf, "%s feature %q: %d members, %d edges, %d notes.\n", verb, f.Name, len(f.Members), len(f.Edges), len(f.Notes))
	if replaced {
		buf.WriteString("The previous map was kept in history.\n")
	}
	if primary, also, err := graph.FiledUnder(db, f.Name); err == nil && primary != "" {
		fmt.Fprintf(&buf, "Filed under %s", primary)
		if len(also) > 0 {
			fmt.Fprintf(&buf, " (also listed in %s)", strings.Join(also, "; "))
		}
		buf.WriteString(".\n")
	} else if has, err := graph.HasCategories(db); err == nil && has {
		// An update to a map saved before categories keeps having none.
		fmt.Fprintf(&buf, "It is listed under %q: save it again with a category to file it.\n", graph.UnfiledName)
	}
	if aliases, err := graph.Aliases(db, f.Name); err == nil && len(aliases) > 0 {
		fmt.Fprintf(&buf, "Other names: %s.\n", strings.Join(aliases, "; "))
	}
	buf.WriteString("Later sessions get it from touchpoints, and see it listed at startup.\n")
	note, seen := missedQueriesNote(db, idx, missesOf(logger).list(), f.Name)
	buf.WriteString(note)
	missesOf(logger).forget(seen)
	text := buf.String()

	var added []string
	if f.AliasChange != nil {
		added = f.AliasChange.Add
	}
	logger.Log(Event{
		Tool:          "record_feature",
		Name:          f.Name,
		Matches:       len(f.Members),
		ResponseChars: len(text),
		AliasesAdded:  added,
	})

	sendText(id, text)
}

// handleAliasesOnly is record_feature called with a map's name and other
// names to add or remove, and nothing else: the map is left as it is, so a
// session adding a name it searched by need not send the whole map again.
func handleAliasesOnly(args map[string]json.RawMessage, id json.RawMessage, root, session string, change *graph.AliasChange, indexCache *IndexCache, logger *EventLogger) {
	name, err := stringArg(args, "feature")
	if err != nil {
		sendError(id, err.Error())
		return
	}
	db, err := graph.OpenExisting(root)
	if err != nil {
		sendError(id, fmt.Sprintf("No map is named %q: no features are mapped in this project yet. Send the whole map, with summary and members, to save one.", name))
		return
	}
	defer func() { _ = db.Close() }()

	stored, ok, err := graph.StoredName(db, name)
	if err != nil {
		sendError(id, fmt.Sprintf("Could not read the graph: %v", err))
		return
	}
	if !ok {
		sendError(id, fmt.Sprintf("No map is named %q. Other names alone can only be given to an existing map; send the whole map, with summary and members, to save a new one.", name))
		return
	}
	idx, _ := indexCache.Get() // without one, only the graph's own code names are refused
	problems, err := graph.CheckAliases(db, idx, stored, change)
	if err != nil {
		sendError(id, fmt.Sprintf("Could not read the other names: %v", err))
		return
	}
	if len(problems) > 0 {
		var buf strings.Builder
		buf.WriteString("Nothing was saved. Fix these and send them again:\n")
		for _, p := range problems {
			fmt.Fprintf(&buf, "  - %s\n", p)
		}
		sendError(id, buf.String())
		return
	}
	after, err := graph.UpdateAliases(db, stored, session, change)
	if err != nil {
		sendError(id, fmt.Sprintf("Could not save the other names: %v", err))
		return
	}

	var buf strings.Builder
	fmt.Fprintf(&buf, "Updated the other names of %q; the map itself is unchanged.\n", stored)
	if len(after) == 0 {
		buf.WriteString("It has no other names now.\n")
	} else {
		fmt.Fprintf(&buf, "Other names: %s.\n", strings.Join(after, "; "))
		buf.WriteString("touchpoints opens the map by any of them, and its word search counts them like the name.\n")
	}
	text := buf.String()
	logger.Log(Event{
		Tool:          "record_feature",
		Name:          stored,
		ResponseChars: len(text),
		AliasesAdded:  change.Add,
	})
	sendText(id, text)
}

// aliasArgs reads record_feature's aliases and remove_aliases. Like also,
// each is an array or one name, never split on commas: an other name is a
// phrase, and may hold one.
func aliasArgs(args map[string]json.RawMessage) (*graph.AliasChange, error) {
	change := &graph.AliasChange{}
	for key, into := range map[string]*[]string{"aliases": &change.Add, "remove_aliases": &change.Remove} {
		raw, ok := args[key]
		if !ok {
			continue
		}
		if err := json.Unmarshal(raw, into); err != nil {
			var one string
			if err := json.Unmarshal(raw, &one); err != nil {
				return nil, fmt.Errorf("%q must be an array of names: %v", key, err)
			}
			*into = nil
			if strings.TrimSpace(one) != "" {
				*into = []string{one}
			}
		}
	}
	if change.Empty() {
		return nil, nil
	}
	return change, nil
}

// filingArgs reads record_feature's category and also. Both are category
// references, and a category's name may hold a comma, so also is taken as
// an array, or as one name, never split on commas the way other list
// arguments are. An absent also keeps the map's current also-listings; an
// empty one clears them.
func filingArgs(args map[string]json.RawMessage) (*graph.Filing, error) {
	filing := &graph.Filing{}
	if raw, ok := args["category"]; ok {
		if err := json.Unmarshal(raw, &filing.Category); err != nil {
			return nil, fmt.Errorf(`"category" must be a string, a category name like "Billing" or "Billing / Invoices": %v`, err)
		}
	}
	if raw, ok := args["also"]; ok {
		filing.SetAlso = true
		if err := json.Unmarshal(raw, &filing.Also); err != nil {
			var one string
			if err := json.Unmarshal(raw, &one); err != nil {
				return nil, fmt.Errorf(`"also" must be an array of category names: %v`, err)
			}
			filing.Also = nil
			if strings.TrimSpace(one) != "" {
				filing.Also = []string{one}
			}
		}
	}
	return filing, nil
}

func checkoutOrRoot(root string) string {
	if checkoutRoot != "" {
		return checkoutRoot
	}
	return root
}

// handleTouchpoints answers a feature or class name from the graph.
func handleTouchpoints(args map[string]json.RawMessage, id json.RawMessage, root string, indexCache *IndexCache, logger *EventLogger) {
	name, err := stringArg(args, "name")
	if err != nil {
		sendError(id, err.Error())
		return
	}
	start := time.Now()

	depth := 1
	if raw, ok := args["depth"]; ok {
		_ = json.Unmarshal(raw, &depth)
	}

	db, err := graph.OpenExisting(root)
	if err != nil {
		text := "No features are mapped in this project yet.\n" +
			"Explore it as usual, then save what you found with record_feature.\n"
		logger.Log(Event{Tool: "touchpoints", Name: name, Answer: "unmapped", ResponseChars: len(text)})
		missesOf(logger).note(name)
		sendText(id, text)
		return
	}
	defer func() { _ = db.Close() }()

	// A missing index only costs the class-name lookup its fuzzy matching;
	// a feature name still answers.
	idx, _ := indexCache.Get()

	text, shown, err := graph.TouchpointsShowing(db, root, checkoutRoot, idx, name, depth)
	if err != nil {
		sendError(id, fmt.Sprintf("Could not read the graph: %v", err))
		return
	}
	if shown.Map != "" {
		text += voicesLine(root, shown.Map)
	}
	if shown.Weak {
		missesOf(logger).note(name)
	}
	aliasOf := ""
	if shown.Alias != "" {
		aliasOf = shown.Map
	}

	logger.Log(Event{
		Tool:             "touchpoints",
		Name:             name,
		Answer:           touchpointsAnswer(text, shown),
		Matches:          len(shown.CategoryMaps),
		ResponseChars:    len(text),
		RelatedShown:     shown.Related,
		FollowedRelated:  logger.followTouchpoints(name, shown),
		CodeLinksShown:   shown.CodeLinks,
		FollowedCodeLink: codeFollowsOf(logger).follow(logger, name, shown.CodeLinks, shown.Map),
		CodeFilesScanned: shown.CodeScanned,
		Category:         shown.Category,
		FollowedCategory: categoryFollowsOf(logger).follow(logger, name, shown.CategoryMaps, shown.Category),
		AliasOf:          aliasOf,
		Partial:          shown.Partial,
		ElapsedMs:        int(time.Since(start).Milliseconds()),
	})

	sendText(id, text)
}

// codeFollows follows the "Code links" section through a session the way
// EventLogger.followTouchpoints follows "Related maps", and categoryFollows
// the maps a category listing named, each kept apart so each kind of
// pointer is counted on its own. They are keyed by the session's logger:
// Serve makes one per server process, and one process is one session.
var codeFollows, categoryFollows sync.Map // *EventLogger -> *linkFollows

func codeFollowsOf(logger *EventLogger) *linkFollows {
	l, _ := codeFollows.LoadOrStore(logger, &linkFollows{})
	return l.(*linkFollows)
}

func categoryFollowsOf(logger *EventLogger) *linkFollows {
	l, _ := categoryFollows.LoadOrStore(logger, &linkFollows{})
	return l.(*linkFollows)
}

type linkFollows struct {
	mu        sync.Mutex
	asked     map[string]bool
	pointedAt map[string]string
}

// follow notes a touchpoints call that asked for query and was answered
// with an answer that named the maps in names, and returns what named query
// earlier in this session (the map whose code links did, or the category
// whose listing did), or "". from is what this answer was: the map or the
// category. As with related maps, only the first ask after a map is named
// counts, and a map asked for before it was named never does.
func (l *linkFollows) follow(logger *EventLogger, query string, names []string, from string) string {
	if logger.disabled {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.asked == nil {
		l.asked = map[string]bool{}
		l.pointedAt = map[string]string{}
	}

	key := foldName(query)
	pointer := l.pointedAt[key]
	delete(l.pointedAt, key)
	l.asked[key] = true

	for _, name := range names {
		if k := foldName(name); !l.asked[k] {
			l.pointedAt[k] = from
		}
	}
	return pointer
}

// sessionMisses holds, per session, the touchpoints queries that found no
// map or only weak or partial matches, keyed by the session's logger like
// codeFollows. When the session then saves a map, record_feature lists them
// back, since the words a session searched by before it explored are the
// words the next one will use. Memory only: one server process is one
// session.
var sessionMisses sync.Map // *EventLogger -> *missedQueries

// maxMissesListed bounds the list record_feature shows, most recent first.
const maxMissesListed = 8

type missedQueries struct {
	mu      sync.Mutex
	queries []string // oldest first, each once by foldName
}

func missesOf(logger *EventLogger) *missedQueries {
	m, _ := sessionMisses.LoadOrStore(logger, &missedQueries{})
	return m.(*missedQueries)
}

func (m *missedQueries) note(query string) {
	query = strings.Join(strings.Fields(query), " ")
	if query == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, q := range m.queries {
		if foldName(q) == foldName(query) {
			m.queries = append(m.queries[:i], m.queries[i+1:]...)
			break
		}
	}
	m.queries = append(m.queries, query)
}

// forget drops queries, as foldName matches them.
func (m *missedQueries) forget(queries []string) {
	drop := map[string]bool{}
	for _, q := range queries {
		drop[foldName(q)] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.queries[:0]
	for _, q := range m.queries {
		if !drop[foldName(q)] {
			kept = append(kept, q)
		}
	}
	m.queries = kept
}

// list returns the queries, most recent first.
func (m *missedQueries) list() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.queries))
	for i := len(m.queries) - 1; i >= 0; i-- {
		out = append(out, m.queries[i])
	}
	return out
}

// missedQueriesNote is what record_feature adds after saving a map when
// earlier touchpoints queries in the session found nothing much: those
// queries, and how to make the ones that mean this map its other names.
// Queries that now name something exactly (this map, another map, an other
// name or a category) or that name code (a class or path, which may not be
// an other name) are left out. Nothing is added by itself: only the session
// knows which of its searches meant this map.
//
// It also returns every query it looked at, shown or left out, so the
// caller can forget them: a later save in the session lists only what was
// missed since, and queries past the cap are kept for it.
func missedQueriesNote(db *sql.DB, idx *index.IndexFile, queries []string, mapName string) (string, []string) {
	var keep, seen []string
	for _, q := range queries {
		if len(keep) == maxMissesListed {
			break
		}
		seen = append(seen, q)
		if named, err := graph.NamesExactly(db, q); err != nil || named {
			continue
		}
		if code, err := graph.NamesCode(db, idx, q); err != nil || code {
			continue
		}
		keep = append(keep, q)
	}
	if len(keep) == 0 {
		return "", seen
	}
	quoted := make([]string, len(keep))
	for i, q := range keep {
		quoted[i] = fmt.Sprintf("%q", q)
	}
	example, _ := json.Marshal([]string{keep[0]})
	return fmt.Sprintf("\nEarlier in this session touchpoints found no map, or only loose matches, for: %s. "+
		"If any of them means this map, make it another name of it, so the next session that words it that way opens this map directly: "+
		"call record_feature with only feature %q and aliases (e.g. %s). Leave out any that meant something else.\n",
		strings.Join(quoted, ", "), mapName, example), seen
}
