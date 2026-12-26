package hook

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rts/internal/logsafe"
	"rts/mcp"
)

func TestTestsDoNotTouchRealEventLog(t *testing.T) {
	// An edit logged by a test that does not set HOME.
	dir := t.TempDir()
	raw, _ := json.Marshal(map[string]string{"file_path": filepath.Join(dir, "a.rb")})
	RecordEdit(PreToolUseInput{ToolName: "Edit", SessionID: "guard", Cwd: dir, ToolInput: raw}, time.Now())

	logsafe.Check(t, mcp.LogPath())
}

// editProject is a checkout with a .git directory, so its root is itself.
func editProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func editInput(t *testing.T, tool, session, cwd string, args map[string]string) PreToolUseInput {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return PreToolUseInput{HookEventName: "PostToolUse", ToolName: tool, SessionID: session, Cwd: cwd, ToolInput: raw}
}

func loggedEdits(t *testing.T) []mcp.Event {
	t.Helper()
	data, err := os.ReadFile(mcp.LogPath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []mcp.Event
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var ev mcp.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad event line %q: %v", line, err)
		}
		out = append(out, ev)
	}
	return out
}

// useHome points HOME at a fresh directory with logging on.
func useHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RTS_LOG", "")
	t.Setenv("RTS_DISABLE", "")
	return home
}

func TestRecordEdit_LogsTheFirstEditOfASession(t *testing.T) {
	useHome(t)
	root := editProject(t)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

	RecordEdit(editInput(t, "Edit", "claude-1", root, map[string]string{"file_path": filepath.Join(root, "app/models/user.rb")}), now)
	RecordEdit(editInput(t, "Write", "claude-1", root, map[string]string{"file_path": "app/models/post.rb"}), now.Add(time.Minute))
	RecordEdit(editInput(t, "NotebookEdit", "claude-1", root, map[string]string{"notebook_path": filepath.Join(root, "n.ipynb")}), now.Add(2*time.Minute))
	RecordEdit(editInput(t, "Edit", "claude-2", root, map[string]string{"file_path": filepath.Join(root, "app/models/user.rb")}), now.Add(3*time.Minute))

	got := loggedEdits(t)
	if len(got) != 4 {
		t.Fatalf("want 4 events, got %d: %+v", len(got), got)
	}
	want := []struct {
		session, path string
		first         bool
	}{
		{"claude-1", "app/models/user.rb", true},
		{"claude-1", "app/models/post.rb", false},
		{"claude-1", "n.ipynb", false},
		{"claude-2", "app/models/user.rb", true}, // another session has its own first
	}
	for i, w := range want {
		ev := got[i]
		if ev.Tool != "edit" || ev.Session != w.session || ev.Path != w.path || ev.FirstEdit != w.first || ev.Root != root {
			t.Errorf("event %d = %+v, want session %s path %s first %v root %s", i, ev, w.session, w.path, w.first, root)
		}
	}
	if got[0].Time != "2026-12-24T10:00:00Z" {
		t.Errorf("time = %q", got[0].Time)
	}
}

func TestRecordEdit_FirstEditIsPerProject(t *testing.T) {
	useHome(t)
	a, b := editProject(t), editProject(t)

	RecordEdit(editInput(t, "Edit", "claude-1", a, map[string]string{"file_path": filepath.Join(a, "x.rb")}), time.Now())
	RecordEdit(editInput(t, "Edit", "claude-1", b, map[string]string{"file_path": filepath.Join(b, "x.rb")}), time.Now())

	got := loggedEdits(t)
	if len(got) != 2 || !got[0].FirstEdit || !got[1].FirstEdit {
		t.Errorf("each project has its own first edit: %+v", got)
	}
}

func TestRecordEdit_SkipsWhatIsNotTheProjects(t *testing.T) {
	useHome(t)
	root := editProject(t)
	outside := t.TempDir()

	for _, p := range []string{
		filepath.Join(outside, "notes.md"),                  // outside the project
		filepath.Join(root, "tmp", "scratch.rb"),            // tmp/
		filepath.Join(root, "app", "tmp", "scratch.rb"),     // a nested tmp/
		filepath.Join(root, ".claude", "settings.json"),     // Claude's own
		filepath.Join(root, ".claude", "worktrees", "x.rb"), // a worktree's files
		"/private/tmp/claude-501/s/abc/scratchpad/probe.go", // a scratchpad
		filepath.Join(root, ".env"),                         // a protected file
		filepath.Join(root, "node_modules", "x", "i.js"),
		"",
	} {
		RecordEdit(editInput(t, "Edit", "claude-1", root, map[string]string{"file_path": p}), time.Now())
	}
	if got := loggedEdits(t); len(got) != 0 {
		t.Errorf("logged edits that are not the project's: %+v", got)
	}

	// A file named tmp is a file, not a directory.
	RecordEdit(editInput(t, "Edit", "claude-1", root, map[string]string{"file_path": filepath.Join(root, "lib", "tmp")}), time.Now())
	if got := loggedEdits(t); len(got) != 1 {
		t.Errorf("a file called tmp was skipped: %+v", got)
	}
}

func TestRecordEdit_IgnoresOtherToolsAndSwitches(t *testing.T) {
	useHome(t)
	root := editProject(t)
	args := map[string]string{"file_path": filepath.Join(root, "a.rb")}

	RecordEdit(editInput(t, "Read", "claude-1", root, args), time.Now())
	RecordEdit(editInput(t, "Edit", "", root, args), time.Now())

	t.Setenv("RTS_LOG", "0")
	RecordEdit(editInput(t, "Edit", "claude-1", root, args), time.Now())
	t.Setenv("RTS_LOG", "")
	t.Setenv("RTS_DISABLE", "1")
	RecordEdit(editInput(t, "Edit", "claude-1", root, args), time.Now())

	if got := loggedEdits(t); len(got) != 0 {
		t.Errorf("logged %+v", got)
	}
}

func TestRecordEdit_RecordsTheSubagent(t *testing.T) {
	useHome(t)
	root := editProject(t)
	in := editInput(t, "Edit", "claude-1", root, map[string]string{"file_path": filepath.Join(root, "a.rb")})
	in.AgentID = "agent-7"

	RecordEdit(in, time.Now())
	if got := loggedEdits(t); len(got) != 1 || got[0].Agent != "agent-7" || got[0].Session != "claude-1" {
		t.Errorf("got %+v", got)
	}
}

func TestRun_PostToolUseEditLogsAndSaysNothing(t *testing.T) {
	useHome(t)
	root := editProject(t)
	payload, _ := json.Marshal(map[string]any{
		"hook_event_name": "PostToolUse",
		"tool_name":       "MultiEdit",
		"session_id":      "claude-1",
		"cwd":             root,
		"tool_input":      map[string]string{"file_path": filepath.Join(root, "a.rb")},
	})

	var out bytes.Buffer
	if err := Run(bytes.NewReader(payload), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Errorf("an edit hook must add no context, wrote %q", out.String())
	}
	if got := loggedEdits(t); len(got) != 1 || got[0].Path != "a.rb" || !got[0].FirstEdit {
		t.Errorf("got %+v", got)
	}
}

// register writes a live-server registration for a running process (the
// test's own), as an MCP server's Register does.
func register(t *testing.T, ppid int, session, claude string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".rts", "live")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(mcp.LiveServer{PID: os.Getpid(), PPID: ppid, Session: session, ClaudeSession: claude})
	if err := os.WriteFile(filepath.Join(dir, session+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func withProcessTree(t *testing.T, tree map[int]int) {
	t.Helper()
	saved := parentPID
	parentPID = func(pid int) int { return tree[pid] }
	t.Cleanup(func() { parentPID = saved })
}

func TestRecordEdit_JoinsTheServerOfTheClaudeProcess(t *testing.T) {
	useHome(t)
	root := editProject(t)
	hookParent := os.Getppid()
	// hook -> sh (hookParent) -> claude 5001 -> shell 5002 -> terminal 5003
	withProcessTree(t, map[int]int{hookParent: 5001, 5001: 5002, 5002: 5003})
	register(t, 5001, "session-mine", "")
	register(t, 6001, "session-other", "") // another Claude Code in the same project
	register(t, 5003, "session-terminal", "")

	in := editInput(t, "Edit", "claude-1", root, map[string]string{"file_path": filepath.Join(root, "a.rb")})
	RecordEdit(in, time.Now())
	in.AgentID = "agent-3" // a subagent: same session id, same server
	RecordEdit(in, time.Now())

	got := loggedEdits(t)
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	for i, ev := range got {
		if ev.RTSSession != "session-mine" || ev.Join != "pid" {
			t.Errorf("edit %d joined %q by %q, want session-mine by pid (the nearest ancestor)", i, ev.RTSSession, ev.Join)
		}
	}
}

func TestRecordEdit_JoinPrefersTheNearestAncestor(t *testing.T) {
	useHome(t)
	root := editProject(t)
	// A Claude Code started from another one's Bash tool: both servers have
	// an ancestor of the hook as their parent, the inner one nearer.
	withProcessTree(t, map[int]int{os.Getppid(): 7001, 7001: 7002, 7002: 7003})
	register(t, 7003, "session-outer", "")
	register(t, 7001, "session-inner", "")

	RecordEdit(editInput(t, "Edit", "claude-1", root, map[string]string{"file_path": filepath.Join(root, "a.rb")}), time.Now())
	if got := loggedEdits(t); len(got) != 1 || got[0].RTSSession != "session-inner" {
		t.Errorf("got %+v", got)
	}
}

func TestRecordEdit_JoinByClaudeSessionIDWhenTheServerHasIt(t *testing.T) {
	useHome(t)
	root := editProject(t)
	withProcessTree(t, map[int]int{})
	register(t, 9999, "session-a", "claude-other")
	register(t, 9998, "session-b", "claude-1")

	RecordEdit(editInput(t, "Edit", "claude-1", root, map[string]string{"file_path": filepath.Join(root, "a.rb")}), time.Now())
	if got := loggedEdits(t); len(got) != 1 || got[0].RTSSession != "session-b" || got[0].Join != "env" {
		t.Errorf("got %+v", got)
	}
}

func TestRecordEdit_NoServerOfItsOwnJoinsNothing(t *testing.T) {
	useHome(t)
	root := editProject(t)
	// Another session is open in the same project, but is not this one's.
	withProcessTree(t, map[int]int{os.Getppid(): 5001, 5001: 1})
	register(t, 6001, "session-other", "")

	RecordEdit(editInput(t, "Edit", "claude-1", root, map[string]string{"file_path": filepath.Join(root, "a.rb")}), time.Now())
	if got := loggedEdits(t); len(got) != 1 || got[0].RTSSession != "" || got[0].Join != "" {
		t.Errorf("a session with no server of its own was given another's: %+v", got)
	}
}

func TestRecordEdit_JoinIsRetriedUntilItSucceeds(t *testing.T) {
	useHome(t)
	root := editProject(t)
	withProcessTree(t, map[int]int{os.Getppid(): 5001})
	args := map[string]string{"file_path": filepath.Join(root, "a.rb")}

	RecordEdit(editInput(t, "Edit", "claude-1", root, args), time.Now()) // no server yet
	register(t, 5001, "session-late", "")
	RecordEdit(editInput(t, "Edit", "claude-1", root, args), time.Now())
	RecordEdit(editInput(t, "Edit", "claude-1", root, args), time.Now())

	got := loggedEdits(t)
	if len(got) != 3 || got[0].RTSSession != "" || got[1].RTSSession != "session-late" || got[2].RTSSession != "session-late" {
		t.Errorf("got %+v", got)
	}
	if !got[0].FirstEdit || got[1].FirstEdit || got[2].FirstEdit {
		t.Errorf("first_edit flags wrong: %+v", got)
	}
}

func TestPruneMarkers_DropsOldOnes(t *testing.T) {
	useHome(t)
	root := editProject(t)
	args := map[string]string{"file_path": filepath.Join(root, "a.rb")}
	now := time.Now()

	RecordEdit(editInput(t, "Edit", "old-session", root, args), now.Add(-30*24*time.Hour))
	old := markerPath("old-session", root)
	if err := os.Chtimes(old, now.Add(-30*24*time.Hour), now.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	RecordEdit(editInput(t, "Edit", "new-session", root, args), now)

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("a month-old marker survived")
	}
	if _, err := os.Stat(markerPath("new-session", root)); err != nil {
		t.Errorf("the new marker is gone: %v", err)
	}
}

func TestRecordEdit_RejoinsWhenTheServerIsReplaced(t *testing.T) {
	home := useHome(t)
	root := editProject(t)
	withProcessTree(t, map[int]int{os.Getppid(): 5001})
	args := map[string]string{"file_path": filepath.Join(root, "a.rb")}

	register(t, 5001, "session-before", "")
	RecordEdit(editInput(t, "Edit", "claude-1", root, args), time.Now())

	// The session is resumed: the old server is gone, a new one runs.
	if err := os.Remove(filepath.Join(home, ".rts", "live", "session-before.json")); err != nil {
		t.Fatal(err)
	}
	register(t, 5001, "session-after", "")
	RecordEdit(editInput(t, "Edit", "claude-1", root, args), time.Now())

	got := loggedEdits(t)
	if len(got) != 2 || got[0].RTSSession != "session-before" || got[1].RTSSession != "session-after" {
		t.Errorf("got %+v", got)
	}
}
