package voice

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const twoFeatures = `{
  "version": 1,
  "last_id": 3,
  "features": [
    {"name": "html treemap board", "searched": "2026-12-01", "voices": [
      {"id": "v1", "date": "2026-11-30", "who": "Ann", "paraphrase": "Labels overlap.", "link": "https://linear.app/x/issue/A-1", "status": "open", "recorded_at": "2026-12-01T00:00:00Z"},
      {"id": "v2", "date": "2026-11-30", "who": "Bo", "paraphrase": "Too slow.", "link": "https://linear.app/x/issue/A-2", "status": "settled", "ticket": "A-2", "recorded_at": "2026-12-01T00:00:00Z"}
    ]},
    {"name": "treemap board", "voices": [
      {"id": "v3", "date": "2026-11-29", "who": "Cy", "paraphrase": "Colours clash.", "link": "https://linear.app/x/issue/A-3", "status": "open", "recorded_at": "2026-12-01T00:00:00Z"}
    ]}
  ]
}`

func voicesProject(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rts"), 0755); err != nil {
		t.Fatal(err)
	}
	if content != "" {
		if err := os.WriteFile(Path(root), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestMoveFeature_MovesAndUndoPutsTheFileBack(t *testing.T) {
	root := voicesProject(t, twoFeatures)

	m, err := MoveFeature(root, "HTML treemap board", "treemap board", false, true)
	if err != nil {
		t.Fatal(err)
	}
	if m.Moved != 2 || m.Already != 1 {
		t.Errorf("move = %+v, want 2 moved joining 1", m)
	}
	store, _ := Load(root)
	if store.Find("html treemap board") != nil || len(store.Find("treemap board").Voices) != 3 || store.Find("treemap board").Searched != "2026-12-01" {
		t.Errorf("store after the move = %+v", store.Features)
	}
	if err := m.Undo(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(Path(root)); string(data) != twoFeatures {
		t.Errorf("undo did not put the file back byte for byte:\n%s", data)
	}

	// Without merge, a name that already holds voices is refused, dry run
	// or not, and nothing is written.
	for _, dry := range []bool{true, false} {
		var occupied *Occupied
		if _, err := MoveFeature(root, "html treemap board", "treemap board", dry, false); !errors.As(err, &occupied) || occupied.Kept != 1 || occupied.Moving != 2 {
			t.Errorf("dry run %v: err = %v, want Occupied 1 kept, 2 moving", dry, err)
		}
	}
	if data, _ := os.ReadFile(Path(root)); string(data) != twoFeatures {
		t.Errorf("a refused move wrote the file")
	}

	// The lock is released: another move can run.
	m, err = MoveFeature(root, "html treemap board", "treemap", true, false)
	if err != nil {
		t.Fatal(err)
	}
	m.Keep()
	if m.Moved != 2 || m.Already != 0 {
		t.Errorf("dry run = %+v", m)
	}
	if data, _ := os.ReadFile(Path(root)); string(data) != twoFeatures {
		t.Errorf("a dry run wrote the file")
	}
}

func TestMoveFeature_ANameWithoutVoicesWritesNothing(t *testing.T) {
	root := voicesProject(t, "")
	m, err := MoveFeature(root, "a", "b", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Undo(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(root)); !os.IsNotExist(err) {
		t.Errorf("a move with nothing to move created voices.json")
	}

	// A change of letter case keeps the voices and takes the new spelling.
	root = voicesProject(t, twoFeatures)
	m, err = MoveFeature(root, "treemap board", "Treemap Board", false, false)
	if err != nil {
		t.Fatal(err)
	}
	m.Keep()
	store, _ := Load(root)
	if f := store.Find("treemap board"); f == nil || f.Name != "Treemap Board" || len(f.Voices) != 1 {
		t.Errorf("case change = %+v", f)
	}
	if total, open, err := Kept(root, "html treemap board"); err != nil || total != 2 || open != 1 {
		t.Errorf("Kept = %d, %d, %v", total, open, err)
	}
}
