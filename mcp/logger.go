package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rts/graph"
)

// Event type describes one RTS tool invocation.
type Event struct {
	Time    string `json:"time"` // RFC3339 timestamp
	Session string `json:"session,omitempty"`

	// Root is the absolute project root the call was made in. The log is a
	// single global file, and a relative path is not unique across projects:
	// two Rails apps both hold "config/application.rb". Without this, any
	// per-project reading of the log silently attributes one repo's reads to
	// another. See index.rankHot, which is that reading.
	Root          string `json:"root,omitempty"`
	Tool          string `json:"tool"`                  // "view_bionic_skeleton" etc.
	Path          string `json:"path,omitempty"`        // file the tool acted on
	Name          string `json:"name,omitempty"`        // for find_symbol
	Matches       int    `json:"matches,omitempty"`     // for find_symbol
	Source        string `json:"source,omitempty"`      // find_symbol answer drawn at least partly from the session's worktree index: "worktree" (see handleFindSymbol)
	ResponseChars int    `json:"response_chars"`        // size of what we returned
	NaiveChars    int    `json:"naive_chars,omitempty"` // size of the full-file alternative
	SavedChars    int    `json:"saved_chars,omitempty"` // NaiveChars - ResponseChars, when applicable

	// view_file only: the line range asked for, and whether the output was
	// cut short by the view cap (tool.ViewLineCap / tool.ViewCharCap).
	Offset int  `json:"offset,omitempty"`
	Limit  int  `json:"limit,omitempty"`
	Capped bool `json:"capped,omitempty"`

	// touchpoints only: the maps named in the answer's "Related maps"
	// section, and, when this call asked for a map an earlier call in the
	// same session had named as related, the map that named it.
	RelatedShown    []string `json:"related_shown,omitempty"`
	FollowedRelated string   `json:"followed_related,omitempty"`

	// touchpoints only: the maps named in the answer's "Code links" section
	// (links read from the code, not saved by a session); when this call
	// asked for a map an earlier call in the same session named there, the
	// map that named it; how many files were read to rebuild the code
	// reference cache for this answer (0 when it was current); and how long
	// the whole call took.
	CodeLinksShown   []string `json:"code_links_shown,omitempty"`
	FollowedCodeLink string   `json:"followed_code_link,omitempty"`
	CodeFilesScanned int      `json:"code_files_scanned,omitempty"`
	ElapsedMs        int      `json:"elapsed_ms,omitempty"`

	// find_symbol only: the tier a hit came from (index.FindResult.MatchKind:
	// exact, member, segment, suffix, namespace, case), so the log can tell
	// which kinds of lookup the looser tiers rescue.
	Match string `json:"match,omitempty"`
}

// EventLogger writes JSONL events to ~/.rts/events.jsonl. It's safe for
// concurrent use, and it fails silently — a broken log file must never
// break the tool call it was trying to record.
type EventLogger struct {
	mu       sync.Mutex
	path     string
	disabled bool
	session  string
	root     string

	// asked and pointedAt follow touchpoints through one session, keyed by
	// foldName. asked holds every name the session has asked for; pointedAt
	// holds the maps it was shown as related and has not asked for since,
	// each with the map that showed it. Memory is enough: Serve makes one
	// logger per server process, and Claude Code starts one stdio server
	// process per session, so the process ends when the session does.
	asked     map[string]bool
	pointedAt map[string]string
}

// NewEventLogger creates a logger writing to ~/.rts/events.jsonl.
// If RTS_LOG=0 is set in the environment, the logger is disabled and
// Log() becomes a no-op. If the home directory can't be determined,
// the logger is also disabled (fail-safe).
// NewEventLogger creates a logger for one session in one project. `root` is
// stamped on every event so the log can later be read back per-project — see
// Event.Root. An empty root is allowed and simply leaves the field off; those
// events are invisible to any per-project reading, which is the safe failure.
func NewEventLogger(session, root string) *EventLogger {
	if os.Getenv("RTS_LOG") == "0" {
		return &EventLogger{disabled: true, session: session, root: root}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return &EventLogger{disabled: true, session: session, root: root}
	}

	return &EventLogger{
		path:    filepath.Join(home, ".rts", "events.jsonl"),
		session: session,
		root:    root,
	}
}

func (l *EventLogger) Log(ev Event) {
	if l.disabled {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if ev.Time == "" {
		ev.Time = time.Now().UTC().Format(time.RFC3339)
	}

	if ev.Session == "" {
		ev.Session = l.session
	}

	if ev.Root == "" {
		ev.Root = l.root
	}

	if ev.NaiveChars > 0 {
		ev.SavedChars = ev.NaiveChars - ev.ResponseChars
	}

	// Ensure the directory of the log exists
	_ = os.MkdirAll(filepath.Dir(l.path), 0755)

	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()

	line, err := json.Marshal(ev)
	if err != nil {
		return
	}

	// The log is a plain file on disk, so it gets the same scrubbing as the
	// MCP output: a search pattern or path is never written with a key in it.
	_, _ = f.Write(append([]byte(redactor.Redact(string(line))), '\n'))
}

// followTouchpoints notes a touchpoints call that asked for query and was
// answered with shown, and returns the map that showed query as related
// earlier in this session, or "".
//
// Only the first ask after a map is shown counts as following it, and a map
// the session had already asked for before it was shown is not counted when
// it is asked for again: the pointer did not send the session there.
func (l *EventLogger) followTouchpoints(query string, shown graph.Shown) string {
	if l.disabled {
		return ""
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.asked == nil {
		l.asked = map[string]bool{}
		l.pointedAt = map[string]string{}
	}

	key := foldName(query)
	from := l.pointedAt[key]
	delete(l.pointedAt, key)
	l.asked[key] = true

	for _, name := range shown.Related {
		if k := foldName(name); !l.asked[k] {
			l.pointedAt[k] = shown.Map
		}
	}
	return from
}

// foldName is a feature name as the graph matches it: trimmed as Touchpoints
// trims a query, and case-folded for ASCII only, as SQLite's NOCASE is.
func foldName(name string) string {
	b := []byte(strings.TrimSpace(name))
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
