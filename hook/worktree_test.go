package hook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// asLinkedWorktree makes wtRoot look like a linked git worktree of mainRoot,
// the fixture shape index.ResolveRoot parses: a `.git` file naming a gitdir
// under `<main>/.git/worktrees/<name>`, and a `commondir` file inside it
// pointing back at `<main>/.git`.
func asLinkedWorktree(t *testing.T, mainRoot string) string {
	t.Helper()

	wtRoot := t.TempDir()
	gitdir := filepath.Join(mainRoot, ".git", "worktrees", "wt")
	if err := os.MkdirAll(gitdir, 0755); err != nil {
		t.Fatalf("mkdir gitdir: %v", err)
	}
	writeProjectFile(t, wtRoot, ".git", "gitdir: "+gitdir+"\n")
	if err := os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0644); err != nil {
		t.Fatalf("write commondir: %v", err)
	}
	return wtRoot
}

// TestSessionContext_WorktreeUsesMainCheckoutsBrief is the 35-of-73 bug: a
// session started inside a linked git worktree, which has no .rts/ of its
// own, must still be handed the main checkout's brief rather than nothing.
func TestSessionContext_WorktreeUsesMainCheckoutsBrief(t *testing.T) {
	resetSpawned(t)
	mainRoot := fullyIndexed(t)
	wtRoot := asLinkedWorktree(t, mainRoot)

	got := SessionContext(PreToolUseInput{HookEventName: "SessionStart", Source: "startup", Cwd: wtRoot}, time.Now())

	if !strings.Contains(got, "rts project map") {
		t.Errorf("worktree session did not get the main checkout's brief:\n%s", got)
	}

	// The refresh path is resolved too: a stale check (or reindex) started
	// from the worktree cwd must run against the main checkout, not spawn a
	// pointless index of the worktree's nonexistent .rts/.
	for _, root := range spawned {
		if root == wtRoot {
			t.Errorf("spawned a reindex of the worktree itself: %v", spawned)
		}
	}
}

// siblingProject is bashProject with a second linked worktree beside the main
// checkout instead of under .claude/worktrees/, as Hangout keeps them
// (hangout, hangout--some-job).
func siblingProject(t *testing.T) (root, sibling string) {
	t.Helper()
	root, _ = bashProject(t)
	sibling = asLinkedWorktree(t, root)
	gitdir := filepath.Join(root, ".git", "worktrees", "wt")
	writeProjectFile(t, gitdir, "gitdir", filepath.Join(sibling, ".git")+"\n")
	writeProjectFile(t, root, ".rts/symbols.json", "{}")
	writeProjectFile(t, sibling, "app/models/user.rb", "class User\nend\n")
	writeProjectFile(t, sibling, "docs/guide.md", "# guide\n")
	writeProjectFile(t, sibling, "tmp/out.log", "ok\n")
	return root, sibling
}

// A worktree beside the main checkout holds the same project's code. Until
// 2026-12-27 the hook knew only .claude/worktrees/, and every read of a
// Hangout job's code, from a session in the main checkout, went through.
func TestBashDenyReason_SiblingWorktree(t *testing.T) {
	root, sibling := siblingProject(t)
	outside := t.TempDir()
	writeProjectFile(t, outside, "app/models/user.rb", "class Other\nend\n")

	// (t.TempDir gives the two different parents, so the way over is worked out.)
	rel, err := filepath.Rel(root, filepath.Join(sibling, "app/models/user.rb"))
	if err != nil {
		t.Fatal(err)
	}
	denied := []struct{ name, cwd, cmd string }{
		{"by absolute path", root, "grep -n class " + sibling + "/app/models/user.rb"},
		{"after a cd", root, "cd " + sibling + " && cat app/models/user.rb"},
		{"by relative path", root, "sed -n 1,5p " + rel},
		{"from inside it", sibling, "cat app/models/user.rb"},
	}
	for _, c := range denied {
		got := bashDenyReason(c.cmd, c.cwd)
		if got == "" {
			t.Errorf("%s: allowed %q", c.name, c.cmd)
		} else if !strings.Contains(got, "absolute path") {
			t.Errorf("%s: the reason doesn't say to give the tools the worktree's absolute path: %s", c.name, got)
		}
	}
	if got := bashDenyReason("cat "+root+"/app/models/user.rb", sibling); got == "" {
		t.Error("the main checkout's code, read from the sibling, was allowed")
	}
	if got := bashDenyReason("cat app/models/user.rb", root); strings.Contains(got, "absolute path") {
		t.Errorf("a read in the session's own checkout needs no word on worktrees: %s", got)
	}

	for _, c := range []struct{ name, cwd, cmd string }{
		{"its docs", root, "cat " + sibling + "/docs/guide.md"},
		{"its tmp", root, "grep ok " + sibling + "/tmp/out.log"},
		{"its tests", root, "cd " + sibling + " && npm test 2>&1 | grep fail"},
		{"an unrelated project", root, "cat " + outside + "/app/models/user.rb"},
	} {
		if got := bashDenyReason(c.cmd, c.cwd); got != "" {
			t.Errorf("%s: denied %q: %s", c.name, c.cmd, got)
		}
	}
}
