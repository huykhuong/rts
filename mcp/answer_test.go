package mcp

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// deadPID is the pid of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot run true: %v", err)
	}
	return cmd.Process.Pid
}

func TestTouchpoints_LogsTheAnswerClass(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := relatedProject(t)
	logger := NewEventLogger("s1", root)

	if ev := openMap(t, root, logger, "alpha"); ev.Answer != "hit" {
		t.Errorf("a map's name: answer = %q, want hit", ev.Answer)
	}
	if ev := openMap(t, root, logger, "zzqqxx nonexistent"); ev.Answer != "miss" {
		t.Errorf("nothing matching: answer = %q, want miss", ev.Answer)
	}
	// "Beta" is no map's whole name, but is in one's name, so it is offered.
	if ev := openMap(t, root, logger, "Beta"); ev.Answer != "suggest" {
		t.Errorf("a partial name: answer = %q, want suggest", ev.Answer)
	}
}

func TestTouchpoints_NoMapsAtAllIsUnmapped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := t.TempDir()
	logger := NewEventLogger("s1", root)

	if ev := openMap(t, root, logger, "anything"); ev.Answer != "unmapped" {
		t.Errorf("no maps: answer = %q, want unmapped", ev.Answer)
	}
}

func TestComputeStats_IgnoresScratchRoots(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RTS_LOG", "")

	NewEventLogger("s1", t.TempDir()).Log(Event{Tool: "view_file", ResponseChars: 10})
	NewEventLogger("s1", "/Users/huy/Development/steroidd").Log(Event{Tool: "view_file", ResponseChars: 5})

	stats, err := ComputeStats("s1")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Calls != 1 || stats.ResponseChars != 5 {
		t.Errorf("stats = %+v; want only the call rooted in a real project", stats)
	}
}

func TestLiveServers_RegisterListAndForget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-abc")

	logger := NewEventLogger("session-1", "/proj")
	logger.Register()

	got := LiveServers()
	if len(got) != 1 || got[0].Session != "session-1" || got[0].PID != os.Getpid() ||
		got[0].PPID != os.Getppid() || got[0].ClaudeSession != "claude-abc" || got[0].Root != "/proj" {
		t.Fatalf("LiveServers = %+v", got)
	}

	// A registration whose process is gone is dropped and removed.
	dead := LiveServer{PID: deadPID(t), PPID: 1, Session: "session-dead"}
	data, _ := json.Marshal(dead)
	path := filepath.Join(liveDir(), "dead.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LiveServers(); len(got) != 1 {
		t.Errorf("a dead server was listed: %+v", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the dead registration was not removed")
	}

	logger.Unregister()
	if got := LiveServers(); len(got) != 0 {
		t.Errorf("Unregister left %+v", got)
	}
}

func TestRegister_DisabledLoggerWritesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "0")

	NewEventLogger("s", "/proj").Register()
	if _, err := os.Stat(liveDir()); !os.IsNotExist(err) {
		t.Errorf("RTS_LOG=0 still registered the server")
	}
}
