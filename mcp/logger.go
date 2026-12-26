package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"rts/graph"
	"rts/internal/logsafe"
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
	Matches       int    `json:"matches,omitempty"`     // for find_symbol; maps listed, for a touchpoints category answer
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

	// touchpoints only: what kind of answer this was. "hit" is a map that
	// was opened, by its name or by an other name (AliasOf then says which
	// map); "category" is a category's list of maps; "suggest" is "No
	// feature is named ... Mapped features that match it"; "miss" is
	// "Nothing mapped matches"; "class" is a class name answered with the
	// maps it belongs to and its connections; "unmapped" is a project with
	// no maps at all.
	Answer string `json:"answer,omitempty"`

	// touchpoints only: the category a "category" answer listed, as
	// "Category / Subcategory" (Matches is then how many maps it named);
	// and, when this call opened a map an earlier category answer in the
	// same session had listed, that category.
	Category         string `json:"category,omitempty"`
	FollowedCategory string `json:"followed_category,omitempty"`

	// touchpoints only: the map a "hit" opened when the query was one of its
	// other names rather than its name; and, for a "suggest", whether even
	// its best hit lacked some of the query's words (a partial match).
	AliasOf string `json:"alias_of,omitempty"`
	Partial bool   `json:"partial,omitempty"`

	// record_feature only: the other names the call added to the map.
	AliasesAdded []string `json:"aliases_added,omitempty"`

	// edit only (see hook.RecordEdit): Session is then the Claude Code
	// session id, Path the project-relative file, FirstEdit whether this is
	// that session's first edit in the project (absent when false), Agent the
	// subagent that made it when Claude Code says so, and RTSSession the
	// session of the RTS server process that served the same Claude session,
	// with Join saying how the two were matched: "pid" (the server's parent
	// process is an ancestor of the hook) or "env" (the server was handed
	// the Claude session id).
	FirstEdit  bool   `json:"first_edit,omitempty"`
	Agent      string `json:"agent,omitempty"`
	RTSSession string `json:"rts_session,omitempty"`
	Join       string `json:"join,omitempty"`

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

	path := LogPath()
	if path == "" {
		return &EventLogger{disabled: true, session: session, root: root}
	}

	return &EventLogger{
		path:    path,
		session: session,
		root:    root,
	}
}

// LogPath is the event log: $HOME/.rts/events.jsonl, or "" when there is no
// home directory. Every writer and reader of the log goes through here, so a
// test that points HOME at a temp directory redirects all of them.
func LogPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".rts", "events.jsonl")
}

// LoggingDisabled reports RTS_LOG=0.
func LoggingDisabled() bool { return os.Getenv("RTS_LOG") == "0" }

// IsTempRoot reports whether root is under a temporary directory. Events
// rooted there are not work in a real project, and readers of the log leave
// them out.
func IsTempRoot(root string) bool { return logsafe.IsTempRoot(root) }

// AppendEvent writes one event to the log from outside an MCP server, as the
// edit hook does. It fails silently, like Log.
func AppendEvent(ev Event) {
	path := LogPath()
	if path == "" || LoggingDisabled() {
		return
	}
	if ev.Time == "" {
		ev.Time = time.Now().UTC().Format(time.RFC3339)
	}
	appendEvent(path, ev)
}

func appendEvent(path string, ev Event) {
	// Ensure the directory of the log exists
	_ = os.MkdirAll(filepath.Dir(path), 0755)

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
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

// touchpointsAnswer names the kind of answer a touchpoints call gave, from
// what graph returned: a map opened is a hit, and the rest is told apart by
// the sentence each answer starts with.
func touchpointsAnswer(text string, shown graph.Shown) string {
	switch {
	case shown.Map != "":
		return "hit"
	case shown.Category != "":
		return "category"
	case strings.HasPrefix(text, "No feature is named"):
		return "suggest"
	case strings.HasPrefix(text, "Nothing mapped matches"):
		return "miss"
	case strings.HasPrefix(text, "No features are mapped"):
		return "unmapped"
	}
	return "class"
}

// LiveServer is an RTS MCP server process that is running now, as it
// registered itself in ~/.rts/live.
type LiveServer struct {
	PID           int    `json:"pid"`
	PPID          int    `json:"ppid"` // the process that started it: Claude Code
	Session       string `json:"session"`
	ClaudeSession string `json:"claude_session,omitempty"`
	Root          string `json:"root,omitempty"`
	Started       string `json:"started"`
}

func liveDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".rts", "live")
}

// Register records this server process so the edit hook can tell which RTS
// session a Claude Code session is. Claude Code starts one stdio server per
// session and subagents share it, but never tells it the session id (the
// config's env block is fixed text), so the two are matched by process: this
// server's parent is the Claude Code process, which is an ancestor of every
// hook that session runs. CLAUDE_CODE_SESSION_ID is recorded too, for the
// day a Claude Code passes it to servers. Unregister removes it; one left by
// a killed process is removed by the next LiveServers.
func (l *EventLogger) Register() {
	dir := liveDir()
	if l.disabled || dir == "" {
		return
	}
	data, err := json.Marshal(LiveServer{
		PID:           os.Getpid(),
		PPID:          os.Getppid(),
		Session:       l.session,
		ClaudeSession: os.Getenv("CLAUDE_CODE_SESSION_ID"),
		Root:          l.root,
		Started:       time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return
	}
	_ = os.MkdirAll(dir, 0755)
	tmp := filepath.Join(dir, fmt.Sprintf(".%d.tmp", os.Getpid()))
	if os.WriteFile(tmp, data, 0644) == nil {
		_ = os.Rename(tmp, l.livePath())
	}
}

// Unregister removes what Register wrote.
func (l *EventLogger) Unregister() {
	if l.disabled || liveDir() == "" {
		return
	}
	_ = os.Remove(l.livePath())
}

func (l *EventLogger) livePath() string {
	return filepath.Join(liveDir(), fmt.Sprintf("%d.json", os.Getpid()))
}

// LiveServers lists the registered servers whose process is still running,
// and removes the registrations of those that are not.
func LiveServers() []LiveServer { return liveServers(true) }

// RunningServers lists the registered servers whose process is still
// running, as LiveServers does, but removes nothing.
func RunningServers() []LiveServer { return liveServers(false) }

func liveServers(prune bool) []LiveServer {
	dir := liveDir()
	if dir == "" {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	var out []LiveServer
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var s LiveServer
		if json.Unmarshal(data, &s) != nil || s.PID <= 0 {
			continue
		}
		if !processAlive(s.PID) {
			if prune {
				_ = os.Remove(path)
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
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

	appendEvent(l.path, ev)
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
