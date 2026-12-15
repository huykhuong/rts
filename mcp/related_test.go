package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"rts/graph"
	"rts/index"
)

// relatedProject holds two pairs of maps that share two files each, and one
// map that shares nothing: "alpha" and "Beta Map" point at each other, as do
// "gamma" and "delta".
func relatedProject(t *testing.T) string {
	t.Helper()

	root := knowledgeProject(t)
	db, err := graph.Open(root)
	if err != nil {
		t.Fatalf("graph.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	idx := &index.IndexFile{}
	for name, files := range map[string][]string{
		"alpha":    {"lib/a.rb", "lib/b.rb", "lib/x.rb"},
		"Beta Map": {"lib/a.rb", "lib/b.rb", "lib/y.rb"},
		"gamma":    {"lib/c.rb", "lib/d.rb"},
		"delta":    {"lib/c.rb", "lib/d.rb", "lib/z.rb"},
		"lonely":   {"lib/w.rb"},
	} {
		f := graph.Feature{Name: name, Summary: name + "."}
		for _, file := range files {
			writeInto(t, root, file, "# "+file+"\n")
			f.Members = append(f.Members, graph.Member{Ref: file})
		}
		if problems := graph.Resolve(root, "", idx, &f); len(problems) > 0 {
			t.Fatalf("Resolve %s: %v", name, problems)
		}
		if _, err := graph.Record(db, f); err != nil {
			t.Fatalf("Record %s: %v", name, err)
		}
	}
	return root
}

// sessionCall calls a tool through a logger the caller keeps, as one server
// process does for every call in its session.
func sessionCall(t *testing.T, root string, logger *EventLogger, name string, args map[string]interface{}) string {
	t.Helper()
	return captureStdout(t, func() {
		handleToolsCall(toolCall(t, name, args), json.RawMessage("1"), root, logger.session,
			NewFileCache(), NewIndexCache(root), logger)
	})
}

func openMap(t *testing.T, root string, logger *EventLogger, name string) Event {
	t.Helper()
	sessionCall(t, root, logger, "touchpoints", map[string]interface{}{"name": name})
	events := loggedEvents(t, os.Getenv("HOME"))
	return events[len(events)-1]
}

func TestTouchpoints_LogsTheRelatedMapsShown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := relatedProject(t)
	logger := NewEventLogger("s1", root)

	ev := openMap(t, root, logger, "alpha")
	if !reflect.DeepEqual(ev.RelatedShown, []string{"Beta Map"}) {
		t.Errorf("related_shown = %q, want [Beta Map]", ev.RelatedShown)
	}
	if ev.FollowedRelated != "" {
		t.Errorf("a first call followed nothing, got %q", ev.FollowedRelated)
	}
}

func TestTouchpoints_LeavesTheFieldsOffWithNoRelatedMaps(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RTS_LOG", "")
	root := relatedProject(t)
	logger := NewEventLogger("s1", root)

	openMap(t, root, logger, "lonely")
	openMap(t, root, logger, "lib/a.rb") // a file: the answer lists maps, not related ones

	data, err := os.ReadFile(filepath.Join(home, ".rts", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range splitLines(data) {
		var raw map[string]any
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatal(err)
		}
		if _, ok := raw["related_shown"]; ok {
			t.Errorf("related_shown logged with none shown: %s", line)
		}
		if _, ok := raw["followed_related"]; ok {
			t.Errorf("followed_related logged with nothing followed: %s", line)
		}
	}
}

func TestTouchpoints_LogsAFollowInTheSameSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := relatedProject(t)
	logger := NewEventLogger("s1", root)

	openMap(t, root, logger, "alpha")
	openMap(t, root, logger, "gamma") // in between, so the follow is not just "the next call"

	ev := openMap(t, root, logger, "  beta MAP ")
	if ev.FollowedRelated != "alpha" {
		t.Errorf("followed_related = %q, want alpha", ev.FollowedRelated)
	}
	if !reflect.DeepEqual(ev.RelatedShown, []string{"alpha"}) {
		t.Errorf("the followed map's own related maps were not logged: %q", ev.RelatedShown)
	}

	// Asking again is not a second follow.
	if again := openMap(t, root, logger, "Beta Map"); again.FollowedRelated != "" {
		t.Errorf("a repeat ask counted as a follow from %q", again.FollowedRelated)
	}
	// alpha was asked for before Beta Map pointed at it: not a follow.
	if back := openMap(t, root, logger, "alpha"); back.FollowedRelated != "" {
		t.Errorf("a map the session opened before it was shown counted as a follow from %q", back.FollowedRelated)
	}
}

func TestTouchpoints_NoFollowAcrossSessionsOrForUnshownNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("RTS_LOG", "")
	root := relatedProject(t)

	first := NewEventLogger("s1", root)
	openMap(t, root, first, "alpha")

	second := NewEventLogger("s2", root)
	if ev := openMap(t, root, second, "Beta Map"); ev.FollowedRelated != "" || ev.Session != "s2" {
		t.Errorf("another session's pointer counted as a follow: %+v", ev)
	}
	if ev := openMap(t, root, first, "delta"); ev.FollowedRelated != "" {
		t.Errorf("a map never shown counted as a follow from %q", ev.FollowedRelated)
	}
}

func TestTouchpoints_ResponseIsUnchangedByTheLogging(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := relatedProject(t)

	db, err := graph.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	for _, name := range []string{"alpha", "Beta Map", "lonely", "lib/a.rb", "nothing here"} {
		want, err := graph.Touchpoints(db, root, checkoutRoot, nil, name, 1)
		if err != nil {
			t.Fatal(err)
		}

		t.Setenv("RTS_LOG", "0")
		quiet := sessionCall(t, root, NewEventLogger("off", root), "touchpoints", map[string]interface{}{"name": name})
		t.Setenv("RTS_LOG", "")
		logged := NewEventLogger("on", root)
		sessionCall(t, root, logged, "touchpoints", map[string]interface{}{"name": "alpha"})
		followed := sessionCall(t, root, logged, "touchpoints", map[string]interface{}{"name": name})

		if quiet != followed {
			t.Errorf("%s: the response differs with logging on:\noff: %s\non:  %s", name, quiet, followed)
		}
		if got := resultText(t, followed); got != want {
			t.Errorf("%s: the response is not graph.Touchpoints' text:\ngot:\n%s\nwant:\n%s", name, got, want)
		}
	}
}

func TestTouchpoints_RTSLogOffLogsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RTS_LOG", "0")
	root := relatedProject(t)
	logger := NewEventLogger("s1", root)

	sessionCall(t, root, logger, "touchpoints", map[string]interface{}{"name": "alpha"})
	sessionCall(t, root, logger, "touchpoints", map[string]interface{}{"name": "Beta Map"})
	if _, err := os.Stat(filepath.Join(home, ".rts", "events.jsonl")); !os.IsNotExist(err) {
		t.Errorf("RTS_LOG=0 still wrote the event log")
	}
	if logger.pointedAt != nil {
		t.Errorf("RTS_LOG=0 still tracked related maps: %v", logger.pointedAt)
	}
}

func splitLines(data []byte) []string {
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}
