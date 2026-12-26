package hook

// Logging edits, so the event log can say how far into a session the first
// edit came and whether the session had a map by then.
//
// The log records what Claude read through RTS, never what it changed, and
// the RTS server numbers its own sessions: nothing tied the two together, so
// "does a session that gets a map from touchpoints reach its first edit
// sooner?" could not be answered, and the transcripts that could answer it
// are deleted with the worker. Each edit now appends one event, and the hook
// that sees it also works out which RTS server session it belongs to.

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"rts/index"
	"rts/mcp"
	"rts/secrets"
)

// editSkipDirs are directories whose files are not the project's work: a
// scratch directory, Claude's own files, RTS's stores, dependencies.
var editSkipDirs = map[string]bool{
	"tmp": true, ".claude": true, ".rts": true, ".git": true, "node_modules": true,
}

// markerKeep is how long a session's first-edit marker is kept.
const markerKeep = 14 * 24 * time.Hour

// maxAncestors bounds the walk from the hook up to Claude Code. The tool
// shell and one wrapper sit between them, so a handful is plenty.
const maxAncestors = 8

var safeName = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// parentPID is the parent of a process, 0 when unknown. A variable so tests
// can describe a process tree.
var parentPID = func(pid int) int {
	out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return n
}

// editMarker is what a session leaves behind for its first edit in a
// project: the file's existence is the "first", and its content is the join
// to the RTS server session, kept so later edits do not look again once it
// is known.
type editMarker struct {
	RTSSession string `json:"rts_session,omitempty"`
	Join       string `json:"join,omitempty"`
}

// RecordEdit appends an "edit" event for an Edit, Write, MultiEdit or
// NotebookEdit call. It reads no index and no map: the cost is a few stats
// and one small file, plus, once per session, a walk up the process tree.
func RecordEdit(input PreToolUseInput, now time.Time) {
	if os.Getenv("RTS_DISABLE") == "1" || mcp.LoggingDisabled() ||
		!editTools[input.ToolName] || input.Cwd == "" || input.SessionID == "" {
		return
	}

	var args struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
	}
	_ = json.Unmarshal(input.ToolInput, &args)
	p := args.FilePath
	if p == "" {
		p = args.NotebookPath
	}

	checkout := index.CheckoutRoot(input.Cwd)
	rel, ok := editRelative(p, input.Cwd, checkout)
	if !ok || secrets.IsProtected(p) {
		return
	}
	root := index.ResolveRoot(input.Cwd)

	first, marker := touchMarker(input.SessionID, root, now)
	servers := mcp.LiveServers()
	if !serving(servers, marker.RTSSession) {
		// Not joined yet, or the server it joined to has gone (a resumed
		// session starts a new one): look again.
		marker.RTSSession, marker.Join = joinRTSSession(input.SessionID, servers)
		if marker.RTSSession != "" {
			writeMarker(markerPath(input.SessionID, root), marker)
		}
	}

	mcp.AppendEvent(mcp.Event{
		Time:       now.UTC().Format(time.RFC3339),
		Session:    input.SessionID,
		Root:       root,
		Tool:       "edit",
		Path:       rel,
		FirstEdit:  first,
		Agent:      input.AgentID,
		RTSSession: marker.RTSSession,
		Join:       marker.Join,
	})
}

// editRelative is the project-relative path of an edited file, or false for
// one outside the checkout or under a directory that is not the project's.
func editRelative(p, cwd, checkout string) (string, bool) {
	if p == "" {
		return "", false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	rel, err := filepath.Rel(checkout, filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		if editSkipDirs[part] {
			return "", false
		}
	}
	return rel, true
}

func markerDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".rts", "edits")
}

func markerPath(session, root string) string {
	dir := markerDir()
	if dir == "" {
		return ""
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(root))
	return filepath.Join(dir, fmt.Sprintf("%s-%08x", safeName.ReplaceAllString(session, "_"), h.Sum32()))
}

// touchMarker reports whether this call is the session's first edit in the
// project, creating the marker if so, and returns what the marker holds.
// O_EXCL decides a race between two edits made at once. When the marker
// cannot be made the edit is logged as not first: a first edit that is
// missing from the log is a gap the recipe can see, a wrong one is not.
func touchMarker(session, root string, now time.Time) (bool, editMarker) {
	path := markerPath(session, root)
	if path == "" {
		return false, editMarker{}
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err == nil {
		_ = f.Close()
		pruneMarkers(filepath.Dir(path), now)
		return true, editMarker{}
	}

	var m editMarker
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &m)
	}
	return false, m
}

func writeMarker(path string, m editMarker) {
	if path == "" {
		return
	}
	if data, err := json.Marshal(m); err == nil {
		_ = os.WriteFile(path, data, 0644)
	}
}

// pruneMarkers removes the markers of sessions that ended long ago. It runs
// when a session's first marker is made, which is once per session.
func pruneMarkers(dir string, now time.Time) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > markerKeep {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// serving reports whether a running server has this RTS session.
func serving(servers []mcp.LiveServer, session string) bool {
	if session == "" {
		return false
	}
	for _, s := range servers {
		if s.Session == session {
			return true
		}
	}
	return false
}

// joinRTSSession finds the RTS server session that serves this Claude Code
// session, and how it was matched. Claude Code never tells the server its
// session id, so:
//
//   - "env": a running server that was handed this session id.
//   - "pid": a running server whose parent process, Claude Code, is the
//     nearest ancestor this hook has in common with any server. One Claude
//     Code process runs one server for all its subagents, and subagent hooks
//     carry the parent's session id, so a subagent's edits join to the same
//     RTS session as the parent's, and a session nested inside another one's
//     Bash tool joins to its own server, not the outer one.
//
// A session with no server (RTS disabled, or not yet started) joins to
// nothing. There is no guess from the project or the time: with two sessions
// open in one project it would give one session the other's calls.
func joinRTSSession(claudeSession string, servers []mcp.LiveServer) (session, how string) {
	if len(servers) == 0 {
		return "", ""
	}
	for _, s := range servers {
		if s.ClaudeSession != "" && s.ClaudeSession == claudeSession {
			return s.Session, "env"
		}
	}

	byParent := map[int]string{}
	for _, s := range servers {
		byParent[s.PPID] = s.Session
	}
	pid := os.Getppid()
	for i := 0; i < maxAncestors && pid > 1; i++ {
		if session, ok := byParent[pid]; ok {
			return session, "pid"
		}
		pid = parentPID(pid)
	}
	return "", ""
}
