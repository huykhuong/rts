package index

import "testing"

// Each case here is a lookup that missed in steroidd's event log.

func TestFind_OwnerAndMemberNotation(t *testing.T) {
	idx := &IndexFile{Symbols: []Symbol{
		{Name: "to_markdown", Kind: "method", Path: "app/models/report_chapter.rb", Line: 221, Container: "ReportChapter"},
		{Name: "to_markdown", Kind: "method", Path: "app/models/report.rb", Line: 411, Container: "Report"},
		{Name: "active", Kind: "scope", Path: "app/models/report.rb", Line: 12, Container: "Report"},
		{Name: "pdf_name", Kind: "method", Path: "app/models/concerns/report/naming.rb", Line: 3, Container: "Report::Naming"},
	}}

	for query, wantPath := range map[string]string{
		"ReportChapter#to_markdown": "app/models/report_chapter.rb",
		"Report.active":             "app/models/report.rb",
		"Report#pdf_name":           "app/models/concerns/report/naming.rb", // in a concern under Report
	} {
		got := Find(idx, query)
		if len(got.Symbols) != 1 || got.Symbols[0].Path != wantPath || got.MatchKind != "member" {
			t.Errorf("%s: got %+v, want one member match in %s", query, got, wantPath)
		}
	}
	if got := Find(idx, "Project#to_markdown"); len(got.Symbols) != 0 {
		t.Errorf("a member of a class that does not define it was found: %+v", got)
	}
}

func TestFind_ANameUsedOnlyAsANamespace(t *testing.T) {
	// `class Pdf::PriorityCard::Component` defines no PriorityCard line,
	// and "PriorityCard" missed.
	idx := &IndexFile{Symbols: []Symbol{
		{Name: "Pdf::PriorityCard::Component", Kind: "class", Path: "app/components/pdf/priority_card/component.rb", Line: 1},
		{Name: "call", Kind: "method", Path: "app/components/pdf/priority_card/component.rb", Line: 5, Container: "Pdf::PriorityCard::Component"},
	}}

	got := Find(idx, "PriorityCard")
	if got.MatchKind != "namespace" || len(got.Symbols) != 1 || got.Symbols[0].Kind != "class" {
		t.Errorf("got %+v, want the one class inside the namespace", got)
	}
	if got := Find(idx, "Pdf::PriorityCard"); got.MatchKind != "namespace" || len(got.Symbols) != 1 {
		t.Errorf("a qualified namespace: got %+v", got)
	}
}

func TestFind_LetterCaseOnlyBetweenNamesOfTheSameShape(t *testing.T) {
	idx := &IndexFile{Symbols: []Symbol{
		{Name: "HtmlGenerator", Kind: "class", Path: "a.rb", Line: 1},
		{Name: "proofread", Kind: "method", Path: "b.js", Line: 2, Container: "BoardEditorController"},
		{Name: "DATASET", Kind: "constant", Path: "c.rb", Line: 3, Container: "Seeds"},
	}}

	if got := Find(idx, "HTMLGenerator"); got.MatchKind != "case" || len(got.Symbols) != 1 {
		t.Errorf("HTMLGenerator: got %+v, want HtmlGenerator by case", got)
	}
	for _, query := range []string{"Proofread", "Dataset"} {
		if got := Find(idx, query); len(got.Symbols) != 0 {
			t.Errorf("%s was answered with a name of another sort: %+v", query, got)
		}
	}
}

func TestFind_StandInsDoNotHideTheRealDefinitions(t *testing.T) {
	idx := &IndexFile{Symbols: []Symbol{
		// A column only answers when nothing defines the name.
		{Name: "title", Kind: "column", Path: "db/schema.rb", Line: 10, Container: "reports"},
		{Name: "title", Kind: "method", Path: "app/models/report.rb", Line: 4, Container: "Report"},
		{Name: "html_slide", Kind: "column", Path: "db/schema.rb", Line: 20, Container: "images"},
		// A test's alias of a class must not hide the class.
		{Name: "Overrides", Kind: "alias", Path: "test/x_test.rb", Line: 13, Container: "XTest"},
		{Name: "FullPageVisual::OssFacts::Overrides", Kind: "class", Path: "app/services/overrides.rb", Line: 21},
		// A Stimulus controller must not hide the Rails controller.
		{Name: "ProofreadsController", Kind: "class", Path: "app/javascript/controllers/forms/proofreads_controller.js", Line: 3},
		{Name: "ContentElements::ProofreadsController", Kind: "class", Path: "app/controllers/content_elements/proofreads_controller.rb", Line: 1},
	}}

	if got := Find(idx, "title"); len(got.Symbols) != 1 || got.Symbols[0].Kind != "method" {
		t.Errorf("title: got %+v, want the method alone", got)
	}
	if got := Find(idx, "html_slide"); len(got.Symbols) != 1 || got.Symbols[0].Kind != "column" {
		t.Errorf("html_slide: got %+v, want the column", got)
	}
	if got := Find(idx, "Overrides"); len(got.Symbols) != 2 || got.Symbols[0].Kind != "class" {
		t.Errorf("Overrides: got %+v, want the class first, then the alias", got)
	}
	got := Find(idx, "ProofreadsController")
	if len(got.Symbols) != 2 || got.Symbols[0].Path != "app/controllers/content_elements/proofreads_controller.rb" {
		t.Errorf("ProofreadsController: got %+v, want the Rails controller, then the Stimulus one", got)
	}
}
