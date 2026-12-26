package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rts/graph"
	"rts/index"
	"rts/internal/logsafe"
)

// No test here logs an event, but a stray one would land in the real log.
func TestMain(m *testing.M) { os.Exit(logsafe.Main(m.Run)) }

// mappedProject is a temporary project with two feature maps and no
// categories.
func mappedProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	db, err := graph.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, name := range []string{"invoices", "sign in"} {
		file := "app/" + strings.ReplaceAll(name, " ", "_") + ".rb"
		if err := os.MkdirAll(filepath.Join(root, "app"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, file), []byte("# x\n"), 0644); err != nil {
			t.Fatal(err)
		}
		f := graph.Feature{Name: name, Summary: name + ".", Members: []graph.Member{{Ref: file}}}
		if problems := graph.Resolve(root, "", &index.IndexFile{}, &f); len(problems) > 0 {
			t.Fatal(problems)
		}
		if _, err := graph.Record(db, f); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const cliCategories = `{
  "categories": [
    {"name": "Billing", "description": "Charging customers."},
    {"name": "Customers", "description": "Users and sign-in.", "subcategories": [
      {"name": "Sign-in", "description": "How users get in."}
    ]}
  ],
  "assignments": {
    "invoices": {"category": "Billing", "subcategory": null, "also": []},
    "sign in": {"category": "Customers", "subcategory": "Sign-in", "also": [{"category": "Billing", "subcategory": null}]}
  }
}`

func categoriesCLI(t *testing.T, root string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runCategories(root, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCategoriesImport_DryRunThenImportThenExport(t *testing.T) {
	root := mappedProject(t)
	file := writeFile(t, t.TempDir(), "categories.json", cliCategories)

	code, out, errOut := categoriesCLI(t, root, "import", "--dry-run", file)
	if code != 0 || !strings.Contains(out, "2 categories (1 subcategory), 2 maps filed, 1 also-listing") ||
		!strings.Contains(out, "Dry run: everything is valid. Nothing was written.") {
		t.Fatalf("dry run: code %d\n%s%s", code, out, errOut)
	}
	if _, out, _ := categoriesCLI(t, root, "export"); !strings.Contains(out, `"categories": []`) {
		t.Errorf("a dry run stored the categories:\n%s", out)
	}

	code, out, errOut = categoriesCLI(t, root, "import", file)
	if code != 0 || !strings.Contains(out, "  Billing") || !strings.Contains(out, "Imported.") {
		t.Fatalf("import: code %d\n%s%s", code, out, errOut)
	}

	code, out, _ = categoriesCLI(t, root, "export")
	if code != 0 {
		t.Fatalf("export failed: %s", out)
	}
	var got, want graph.CategoryFile
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("export is not JSON: %v\n%s", err, out)
	}
	_ = json.Unmarshal([]byte(cliCategories), &want)
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Errorf("export does not round-trip:\n%s\n%s", g, w)
	}
}

func TestCategoriesImport_RefusesAnInvalidFileAndWritesNothing(t *testing.T) {
	root := mappedProject(t)
	file := writeFile(t, t.TempDir(), "categories.json", strings.Replace(cliCategories, `"invoices": {"category": "Billing"`, `"invoices": {"category": "Payments"`, 1))

	code, out, errOut := categoriesCLI(t, root, "import", file)
	if code == 0 || !strings.Contains(errOut, "Nothing was imported") || !strings.Contains(errOut, `assignment "invoices": no such category`) {
		t.Fatalf("an invalid file should be refused: code %d\n%s%s", code, out, errOut)
	}
	if _, out, _ := categoriesCLI(t, root, "export"); !strings.Contains(out, `"categories": []`) {
		t.Errorf("a refused import stored something:\n%s", out)
	}
}

func TestCategoriesImport_NeverCreatesAGraph(t *testing.T) {
	root := t.TempDir()
	file := writeFile(t, t.TempDir(), "categories.json", cliCategories)

	if code, _, errOut := categoriesCLI(t, root, "import", file); code == 0 || !strings.Contains(errOut, "No features are mapped") {
		t.Errorf("import in a project with no maps should say so: %d %s", code, errOut)
	}
	if _, err := os.Stat(graph.Path(root)); !os.IsNotExist(err) {
		t.Errorf("import created a graph where there was none")
	}
}

func TestCategories_UsageOnBadArguments(t *testing.T) {
	root := mappedProject(t)
	for _, args := range [][]string{nil, {"import"}, {"frobnicate"}} {
		if code, _, errOut := categoriesCLI(t, root, args...); code == 0 || !strings.Contains(errOut, "Usage: rts categories") {
			t.Errorf("%v: want usage, got %d %s", args, code, errOut)
		}
	}
}
