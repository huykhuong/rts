package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"rts/graph"
)

const categoriesUsage = "Usage: rts categories import [--dry-run] <file.json>\n" +
	"       rts categories export\n"

// runCategories is `rts categories`: import replaces the project's category
// tree and every map's filing with a file's, export prints them in the same
// shape. It returns the exit code.
//
// The tree is the index library a session browses for a map, so it is only
// ever written whole, from a file a person has read, and never left half
// written: import checks everything before it writes anything.
func runCategories(root string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, categoriesUsage)
		return 2
	}

	switch args[0] {
	case "import":
		dryRun := false
		var file string
		for _, a := range args[1:] {
			switch {
			case a == "--dry-run":
				dryRun = true
			case file == "" && !strings.HasPrefix(a, "-"):
				file = a
			default:
				fmt.Fprint(stderr, categoriesUsage)
				return 2
			}
		}
		if file == "" {
			fmt.Fprint(stderr, categoriesUsage)
			return 2
		}
		return importCategories(root, file, dryRun, stdout, stderr)
	case "export":
		if len(args) > 1 {
			fmt.Fprint(stderr, categoriesUsage)
			return 2
		}
		return exportCategories(root, stdout, stderr)
	}
	fmt.Fprint(stderr, categoriesUsage)
	return 2
}

func importCategories(root, file string, dryRun bool, stdout, stderr io.Writer) int {
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintf(stderr, "[rts categories] %v\n", err)
		return 1
	}
	cf, err := graph.ParseCategoryFile(data)
	if err != nil {
		fmt.Fprintf(stderr, "[rts categories] %s: %v\n", file, err)
		return 1
	}

	// Maps are what is filed, so a project without them has nothing to
	// import into, and gets no empty graph from trying.
	db, err := graph.OpenExisting(root)
	if err != nil {
		fmt.Fprintln(stderr, "No features are mapped in this project yet: there is nothing to file.")
		return 1
	}
	defer func() { _ = db.Close() }()

	res, problems, err := graph.ImportCategories(db, cf, dryRun)
	if err != nil {
		fmt.Fprintf(stderr, "[rts categories] %v\n", err)
		return 1
	}
	if len(problems) > 0 {
		fmt.Fprintf(stderr, "Nothing was imported. Fix these in %s and run it again:\n", file)
		for _, p := range problems {
			fmt.Fprintf(stderr, "  - %s\n", p)
		}
		return 1
	}

	fmt.Fprintf(stdout, "%s: %s (%s), %s filed, %s.\n", file,
		plural(res.Categories, "category", "categories"), plural(res.Subcategories, "subcategory", "subcategories"),
		plural(res.Maps, "map", "maps"), plural(res.Also, "also-listing", "also-listings"))
	width := 0
	for _, c := range res.PerCategory {
		width = max(width, len(c.Name))
	}
	for _, c := range res.PerCategory {
		fmt.Fprintf(stdout, "  %-*s  %s\n", width, c.Name, plural(c.Maps, "map", "maps"))
	}
	if dryRun {
		fmt.Fprintln(stdout, "Dry run: everything is valid. Nothing was written.")
		return 0
	}
	fmt.Fprintln(stdout, "Imported. The next session's brief shows the tree.")
	return 0
}

func exportCategories(root string, stdout, stderr io.Writer) int {
	cf := &graph.CategoryFile{Categories: []graph.CategorySpec{}, Assignments: map[string]graph.Assignment{}}
	if db, err := graph.OpenExisting(root); err == nil {
		defer func() { _ = db.Close() }()
		if cf, err = graph.ExportCategories(db); err != nil {
			fmt.Fprintf(stderr, "[rts categories] %v\n", err)
			return 1
		}
		// A map not filed yet has no assignment to export, and importing
		// the file back would refuse it: say which they are.
		if tree, err := graph.LoadTree(db); err == nil && tree != nil && len(tree.Unfiled) > 0 {
			names := make([]string, len(tree.Unfiled))
			for i, m := range tree.Unfiled {
				names[i] = fmt.Sprintf("%q", m.Name)
			}
			fmt.Fprintf(stderr, "%s not filed yet, so left out: %s\n", plural(len(names), "map is", "maps are"), strings.Join(names, ", "))
		}
	}

	out, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "[rts categories] %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, string(out))
	return 0
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
