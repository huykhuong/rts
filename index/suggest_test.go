package index

import (
	"fmt"
	"testing"
)

func TestNearest_RanksTheLikeliestMeaningFirst(t *testing.T) {
	idx := &IndexFile{Symbols: []Symbol{
		{Name: "CspViolation::Recorder", Kind: "class", Path: "a.rb", Line: 1},
		{Name: "VisualizationSource::Recorder", Kind: "class", Path: "b.rb", Line: 1},
		{Name: "proofread", Kind: "method", Path: "c.js", Line: 9, Container: "BoardEditorController"},
		{Name: "Proofreader", Kind: "class", Path: "d.rb", Line: 1},
		{Name: "mark_proofread", Kind: "method", Path: "e.rb", Line: 10, Container: "ProofreadMarking"},
		{Name: "User", Kind: "class", Path: "f.rb", Line: 1},
	}}

	for query, want := range map[string]string{
		"VisualizationVersion::Recorder": "VisualizationSource::Recorder", // the closer namespace
		"Proofread":                      "Proofreader",                   // a class for a class query
		"mark_proofread!":                "mark_proofread",                // the bang ignored
	} {
		got := Nearest(idx, query, 5)
		if len(got) == 0 || got[0].Name != want {
			t.Errorf("%s: nearest is %+v, want %s first", query, got, want)
		}
		for _, s := range got {
			if s.Name == "User" {
				t.Errorf("%s: an unrelated name was offered", query)
			}
		}
	}
}

func TestNearest_NothingCloseIsNothing(t *testing.T) {
	idx := &IndexFile{Symbols: []Symbol{{Name: "User", Kind: "class", Path: "a.rb", Line: 1}}}
	if got := Nearest(idx, "LibraryItem", 5); len(got) != 0 {
		t.Errorf("offered %+v for a name with nothing near it", got)
	}
	if got := Nearest(nil, "User", 5); got != nil {
		t.Errorf("a nil index offered %+v", got)
	}
}

func TestNearest_IsCapped(t *testing.T) {
	var symbols []Symbol
	for i := 0; i < 40; i++ {
		symbols = append(symbols, Symbol{Name: "Recorder", Kind: "class", Path: fmt.Sprintf("r%d.rb", i), Line: 1, Container: fmt.Sprintf("Ns%d", i)})
	}
	if got := Nearest(&IndexFile{Symbols: symbols}, "Wrong::Recorder", 5); len(got) != 5 {
		t.Errorf("got %d suggestions, want the cap of 5", len(got))
	}
}
