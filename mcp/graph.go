package mcp

// The graph tools: record_feature writes what a session worked out about how
// a feature hangs together, and touchpoints hands it to the next session in
// one call instead of an Explore agent.

import (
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
	if existing, err := graph.OpenExisting(root); err == nil {
		more, err := graph.CheckFiling(existing, &f)
		_ = existing.Close()
		if err != nil {
			sendError(id, fmt.Sprintf("Could not read the categories: %v", err))
			return
		}
		problems = append(problems, more...)
	} else {
		f.Filing = nil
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
	buf.WriteString("Later sessions get it from touchpoints, and see it listed at startup.\n")
	text := buf.String()

	logger.Log(Event{
		Tool:          "record_feature",
		Name:          f.Name,
		Matches:       len(f.Members),
		ResponseChars: len(text),
	})

	sendText(id, text)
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
