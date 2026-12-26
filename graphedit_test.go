package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"rts/graph"
	"rts/voice"
)

const cliVoices = `{
  "version": 1,
  "last_id": 1,
  "features": [
    {"name": "invoices", "voices": [
      {"id": "v1", "date": "2026-11-30", "who": "Ann", "paraphrase": "Totals round oddly.", "link": "https://linear.app/x/issue/A-1", "status": "open", "recorded_at": "2026-12-01T00:00:00Z"}
    ]}
  ]
}`

// filedProject is mappedProject with cliCategories imported and one voice
// kept under "invoices".
func filedProject(t *testing.T) string {
	t.Helper()
	root := mappedProject(t)
	db, err := graph.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cf, err := graph.ParseCategoryFile([]byte(cliCategories))
	if err != nil {
		t.Fatal(err)
	}
	if _, problems, err := graph.ImportCategories(db, cf, false); err != nil || len(problems) > 0 {
		t.Fatal(problems, err)
	}
	if err := os.WriteFile(voice.Path(root), []byte(cliVoices), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

func graphCLI(t *testing.T, root string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runGraphEdit(root, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// exported is the project's maps and filings as `rts categories export`
// prints them, with every map's other names: what a round trip must give
// back.
func exported(t *testing.T, root string) (string, []string) {
	t.Helper()
	db, err := graph.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cf, err := graph.ExportCategories(db)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(cf)
	names, err := graph.Names(db)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), names
}

func wantIn(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Errorf("output lacks %q:\n%s", w, text)
		}
	}
}

func TestGraphRm_DryRunThenRemoveThenRestore(t *testing.T) {
	root := filedProject(t)
	before, names := exported(t, root)

	code, out, errOut := graphCLI(t, root, "rm", "--dry-run", "sign in")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	wantIn(t, out, `Would remove "sign in" (would be saved as version`, "1 member, 0 connections, 0 notes",
		"filed under: Customers / Sign-in (also listed in Billing)", "Dry run: nothing was changed.")
	if after, _ := exported(t, root); after != before {
		t.Errorf("a dry run changed the graph")
	}

	code, out, _ = graphCLI(t, root, "rm", "invoices")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	wantIn(t, out, `Removed "invoices" (saved as version`, "filed under: Billing",
		`1 voice, 1 open stay kept under this name`, `Undo: rts graph restore "invoices" --version `, "no restart is needed")
	if _, left := exported(t, root); reflect.DeepEqual(left, names) {
		t.Errorf("the map is still listed: %v", left)
	}
	if data, _ := os.ReadFile(voice.Path(root)); string(data) != cliVoices {
		t.Errorf("rm changed voices.json")
	}

	code, out, _ = graphCLI(t, root, "restore", "--dry-run", "invoices")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	wantIn(t, out, `Would restore "invoices" from version`, "removed by rts graph rm", "Versions that can be restored", " * ", "Dry run")

	code, out, _ = graphCLI(t, root, "restore", "invoices")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	wantIn(t, out, `Restored "invoices"`, "filed under: Billing", "1 voice, 1 open kept under this name belong to it again", `Undo: rts graph rm "invoices"`)
	if after, afterNames := exported(t, root); after != before || len(afterNames) != len(names) {
		t.Errorf("rm then restore did not give back the same filings:\ngot:  %s\nwant: %s", after, before)
	}
}

func TestGraphRename_MovesVoicesAndRenamesBack(t *testing.T) {
	root := filedProject(t)
	before, _ := exported(t, root)

	code, out, errOut := graphCLI(t, root, "rename", "--keep-old-name", "invoices", "billing documents")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	wantIn(t, out, `Renamed "invoices" to "billing documents".`, "1 voice moved to the new name",
		`"invoices" is kept as another name of the map`, `Undo: rts graph rename "billing documents" "invoices"`)
	store, err := voice.Load(root)
	if err != nil || store.Find("billing documents") == nil || store.Find("invoices") != nil {
		t.Errorf("voices not moved: %+v %v", store, err)
	}

	code, out, _ = graphCLI(t, root, "rename", "billing documents", "invoices")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	wantIn(t, out, `"invoices" was one of its other names; it is the map's name now`, "1 voice moved")
	if after, _ := exported(t, root); after != before {
		t.Errorf("rename and back changed the filings or other names:\ngot:  %s\nwant: %s", after, before)
	}
	store, _ = voice.Load(root)
	if f := store.Find("invoices"); f == nil || len(f.Voices) != 1 {
		t.Errorf("voices not moved back: %+v", store.Features)
	}
}

func TestGraphRename_UnreadableVoicesChangeNothing(t *testing.T) {
	root := filedProject(t)
	before, _ := exported(t, root)
	if err := os.WriteFile(voice.Path(root), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := graphCLI(t, root, "rename", "invoices", "billing documents")
	if code != 1 || !strings.Contains(errOut, "could not move the voices") || !strings.Contains(errOut, "nothing was changed") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	if after, _ := exported(t, root); after != before {
		t.Errorf("the graph changed although the voices could not")
	}
}

func TestGraphEdit_RefusalsAndUsage(t *testing.T) {
	root := filedProject(t)
	before, _ := exported(t, root)

	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"rm", "invoices", "nope"}, 1, `no map is named "nope"`},
		{[]string{"rm"}, 2, "Usage: rts graph rm"},
		{[]string{"rename", "invoices"}, 2, "Usage:"},
		{[]string{"rename", "invoices", "Billing"}, 1, "is the name of a category"},
		{[]string{"rename", "invoices", "SIGN IN"}, 1, `is the name of the map "sign in"`},
		{[]string{"restore", "invoices", "--version", "x"}, 2, "--version takes a version number"},
		{[]string{"restore", "sign in"}, 1, `no saved version of "sign in"`},
		{[]string{"rm", "--keep-old-name", "invoices"}, 2, "Usage:"},
	} {
		code, _, errOut := graphCLI(t, root, c.args...)
		if code != c.code || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d, stderr %q; want %d and %q", c.args, code, errOut, c.code, c.want)
		}
	}
	if after, _ := exported(t, root); after != before {
		t.Errorf("a refused command changed the graph")
	}

	// No graph: nothing is created.
	empty := t.TempDir()
	if code, _, errOut := graphCLI(t, empty, "rm", "x"); code != 1 || !strings.Contains(errOut, "No features are mapped") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(empty, ".rts")); !os.IsNotExist(err) {
		t.Errorf("a refused rm created .rts")
	}
}

func TestGraphRename_IntoANameWithKeptVoicesNeedsTakeVoices(t *testing.T) {
	root := filedProject(t)
	// "invoices" is removed; its voice stays under the name.
	if code, _, errOut := graphCLI(t, root, "rm", "invoices"); code != 0 {
		t.Fatal(errOut)
	}
	before, _ := os.ReadFile(voice.Path(root))

	for _, dry := range []bool{true, false} {
		args := []string{"rename", "sign in", "invoices"}
		if dry {
			args = []string{"rename", "--dry-run", "sign in", "invoices"}
		}
		code, _, errOut := graphCLI(t, root, args...)
		if code != 1 {
			t.Errorf("%v: exit %d", args, code)
		}
		wantIn(t, errOut, `1 voice is kept under "invoices"`, "--take-voices", "nothing was changed")
	}
	if after, _ := os.ReadFile(voice.Path(root)); string(after) != string(before) {
		t.Errorf("a refused rename changed voices.json")
	}
	if _, names := exported(t, root); !contains(names, "sign in") {
		t.Errorf("a refused rename renamed the map: %v", names)
	}

	code, out, errOut := graphCLI(t, root, "rename", "--take-voices", "sign in", "invoices")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	wantIn(t, out, `takes the 1 voice already kept under "invoices"`)
}

func TestGraphRename_DryRunCreatesNoFiles(t *testing.T) {
	root := filedProject(t)
	lock := filepath.Join(root, ".rts", "voices.lock")
	_ = os.Remove(lock)
	if code, _, errOut := graphCLI(t, root, "rename", "--dry-run", "invoices", "billing documents"); code != 0 {
		t.Fatal(errOut)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Errorf("a dry run created %s", lock)
	}
}

func TestGraphEdit_RefusedWhileAnOlderServerRuns(t *testing.T) {
	root := filedProject(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	saved := executableTime
	executableTime = func() (time.Time, error) { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC), nil }
	defer func() { executableTime = saved }()

	live := filepath.Join(home, ".rts", "live")
	if err := os.MkdirAll(live, 0755); err != nil {
		t.Fatal(err)
	}
	register := func(pid int, started string) {
		data, _ := json.Marshal(map[string]any{"pid": pid, "session": "s-old", "claude_session": "c-123", "root": root, "started": started})
		if err := os.WriteFile(filepath.Join(live, strconv.Itoa(pid)+".json"), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	register(1<<22-7, "2026-12-01T00:00:00Z")     // dead: ignored
	register(os.Getpid(), "2026-12-26T13:00:00Z") // started after the install: fine
	if code, _, errOut := graphCLI(t, root, "rm", "invoices"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if code, _, _ := graphCLI(t, root, "restore", "invoices"); code != 0 {
		t.Fatal("restore failed")
	}

	register(os.Getpid(), "2026-12-26T11:00:00Z") // started before it
	before, _ := exported(t, root)
	for _, args := range [][]string{{"rm", "invoices"}, {"rename", "invoices", "x"}, {"restore", "invoices"}} {
		code, _, errOut := graphCLI(t, root, args...)
		if code != 1 {
			t.Errorf("%v: exit %d", args, code)
		}
		wantIn(t, errOut, "started before this rts was installed", fmt.Sprintf("pid %d", os.Getpid()), "c-123", "--force")
	}
	if after, _ := exported(t, root); after != before {
		t.Errorf("a refused command changed the graph")
	}

	code, out, errOut := graphCLI(t, root, "rm", "--dry-run", "invoices")
	if code != 0 {
		t.Fatalf("dry run: exit %d: %s", code, errOut)
	}
	wantIn(t, errOut, "started before this rts was installed")
	wantIn(t, out, "Dry run")

	if code, _, errOut := graphCLI(t, root, "rm", "--force", "invoices"); code != 0 {
		t.Errorf("--force: exit %d: %s", code, errOut)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
