package graph

import (
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"rts/index"
)

func TestRubyConstants_ReadsCodeNotProse(t *testing.T) {
	src := `# Project is mentioned in a comment
class Reports::Export < ApplicationService
  has_many :board_templates
  belongs_to :owner, class_name: "Admin::User"
  has_one :summary

  def call
    raise "Project not found" if ::Billing::Invoice.none?
    log "made #{Formatter.call(x)} for 'Quoted'"
    render(kind: Foo, opts: { Key: 1 })
    @Ivar = $Global
    :Symbol
    Limits::MAX_ROWS
  end
end
=begin
Hidden::Thing
=end
`
	got := rubyConstants([]byte(src))
	sort.Strings(got)
	want := []string{"::Billing::Invoice", "Admin::User", "ApplicationService", "BoardTemplate", "Foo", "Formatter", "Limits::MAX_ROWS", "Reports::Export", "Summary"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rubyConstants:\ngot  %q\nwant %q", got, want)
	}
}

func TestERBConstants_ReadsOnlyTheRubyInTags(t *testing.T) {
	src := `<h1>Project Overview</h1>
<%# Hidden in an ERB comment %>
<%= render Board::Card.new(board) %>
<p>Report <% if Feature.on? %>on<% end %></p>`
	got := erbConstants([]byte(src))
	sort.Strings(got)
	if want := []string{"Board::Card", "Feature"}; !reflect.DeepEqual(got, want) {
		t.Errorf("erbConstants = %q, want %q", got, want)
	}
}

func TestUnderscore_MatchesZeitwerkFileNames(t *testing.T) {
	for in, want := range map[string]string{
		"BoardTemplate":           "board_template",
		"Projects::PDFExport":     "projects/pdf_export",
		"LLM::Generate":           "llm/generate",
		"Mcp::BaseTool":           "mcp/base_tool",
		"Base::StyleGuides2Thing": "base/style_guides2_thing",
		"HTMLAudit::V2":           "html_audit/v2",
	} {
		if got := underscore(in); got != want {
			t.Errorf("underscore(%q) = %q, want %q", in, got, want)
		}
	}
}

// codeProject is a small Rails tree with a namespace module opened in two
// files, a class reopened in a test, and a class whose only file breaks the
// naming convention.
func codeProject(t *testing.T) (string, *index.IndexFile) {
	t.Helper()
	root := t.TempDir()
	idx := &index.IndexFile{GeneratedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	add := func(path, src string, syms ...index.Symbol) {
		write(t, root, path, src)
		for _, s := range syms {
			s.Path = path
			idx.Symbols = append(idx.Symbols, s)
		}
	}
	add("app/models/report.rb", "class Report\nend\n", index.Symbol{Name: "Report", Kind: "class"})
	add("app/models/reports/export.rb", "module Reports\n  class Export\n    def run = Report.new && Summary.call\n  end\nend\n",
		index.Symbol{Name: "Reports", Kind: "module"}, index.Symbol{Name: "Export", Kind: "class", Container: "Reports"})
	add("app/models/reports/summary.rb", "module Reports\n  class Summary\n  end\nend\n",
		index.Symbol{Name: "Reports", Kind: "module"}, index.Symbol{Name: "Summary", Kind: "class", Container: "Reports"})
	add("app/models/summary.rb", "class Summary\nend\n", index.Symbol{Name: "Summary", Kind: "class"})
	add("lib/odd_place.rb", "class Misplaced\nend\n", index.Symbol{Name: "Misplaced", Kind: "class"})
	add("test/models/report_test.rb", "class Report\nend\n", index.Symbol{Name: "Report", Kind: "class"})
	return root, idx
}

func TestResolve_PrefersTheFilesOwnNamespaceAndTheConventionalFile(t *testing.T) {
	_, idx := codeProject(t)
	ci := codeIndexOf(idx)

	nss := ci.namespaces("app/models/reports/export.rb")
	if want := []string{"Reports::Export", "Reports"}; !reflect.DeepEqual(nss, want) {
		t.Fatalf("namespaces = %q, want %q", nss, want)
	}
	for _, c := range []struct{ ref, q, path string }{
		{"Summary", "Reports::Summary", "app/models/reports/summary.rb"}, // the enclosing namespace wins, as in Ruby
		{"::Summary", "Summary", "app/models/summary.rb"},                // explicitly top level
		{"Report", "Report", "app/models/report.rb"},                     // not the test that reopens it
		{"Report::MAX", "Report", "app/models/report.rb"},                // a constant names its class
		{"Misplaced", "Misplaced", "lib/odd_place.rb"},                   // one file, convention or not
		{"Reports", "", ""}, // a namespace opened in two files: not guessed
		{"Nowhere", "", ""},
	} {
		q, p := ci.resolve(c.ref, nss)
		if q != c.q || p != c.path {
			t.Errorf("resolve(%q) = %q, %q; want %q, %q", c.ref, q, p, c.q, c.path)
		}
	}
}

// codeLinksSection returns the "Code links" part of a map's answer, or "".
func codeLinksSection(t *testing.T, db *sql.DB, root string, idx *index.IndexFile, name string) (string, Shown) {
	t.Helper()
	text, shown, err := TouchpointsShowing(db, root, "", idx, name, 1)
	if err != nil {
		t.Fatalf("Touchpoints: %v", err)
	}
	i := strings.Index(text, "\nCode links")
	if i < 0 {
		return "", shown
	}
	return text[i:], shown
}

// linkedProject: "billing" uses Pricing (in "pricing"); Checkout (in
// "checkout") uses Invoice (in "billing"); an unmapped job uses Invoice too.
func linkedProject(t *testing.T) (string, *index.IndexFile, *sql.DB) {
	t.Helper()
	root := t.TempDir()
	idx := &index.IndexFile{GeneratedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	add := func(path, src, class string) {
		write(t, root, path, src)
		idx.Symbols = append(idx.Symbols, index.Symbol{Name: class, Kind: "class", Path: path, Line: 1})
	}
	add("app/models/invoice.rb", "class Invoice\n  def total = Pricing.for(self)\nend\n", "Invoice")
	add("app/models/pricing.rb", "class Pricing\nend\n", "Pricing")
	add("app/models/checkout.rb", "class Checkout\n  def pay = Invoice.create!\nend\n", "Checkout")
	add("app/jobs/remind_job.rb", "class RemindJob\n  def perform = Invoice.overdue\nend\n", "RemindJob")
	add("app/models/coupon.rb", "class Coupon\nend\n", "Coupon")

	db := open_(t, root)
	for name, members := range map[string][]string{
		"billing":  {"Invoice"},
		"pricing":  {"Pricing", "Coupon"},
		"checkout": {"Checkout"},
	} {
		f := Feature{Name: name, Summary: name + "."}
		for _, m := range members {
			f.Members = append(f.Members, Member{Ref: m})
		}
		saved(t, db, root, idx, f)
	}
	return root, idx, db
}

func TestCodeLinks_NameTheMapsAFeatureUsesAndIsUsedBy(t *testing.T) {
	root, idx, db := linkedProject(t)

	got, shown := codeLinksSection(t, db, root, idx, "billing")
	want := "\nCode links (read from the code, not saved by a session; call touchpoints with a map name to open it):\n" +
		"  pricing: this map uses Pricing\n" +
		"  checkout: it uses Invoice\n" +
		"  in no map, uses this map: app/jobs/remind_job.rb\n"
	if got != want {
		t.Errorf("code links:\ngot:\n%s\nwant:\n%s", got, want)
	}
	// Pricing is named from one file that names nothing else; Invoice from
	// two, so its link weighs less.
	if !reflect.DeepEqual(shown.CodeLinks, []string{"pricing", "checkout"}) {
		t.Errorf("Shown.CodeLinks = %q", shown.CodeLinks)
	}
	if shown.CodeScanned == 0 {
		t.Errorf("the first read found a cache nothing had built")
	}
	if _, again := codeLinksSection(t, db, root, idx, "billing"); again.CodeScanned != 0 {
		t.Errorf("the second read rebuilt the cache (%d files)", again.CodeScanned)
	}

	// Without an index there is nothing to resolve against: the map reads
	// as it did before code links existed.
	if text, _ := Touchpoints(db, root, "", nil, "billing", 1); strings.Contains(text, "Code links") {
		t.Errorf("code links shown with no index:\n%s", text)
	}
}

func TestCodeLinks_ReadTheMapsOwnFilesAsTheyAreNow(t *testing.T) {
	root, idx, db := linkedProject(t)
	codeLinksSection(t, db, root, idx, "billing") // builds the cache

	// An edit to the map's own file shows at once, without a reindex.
	write(t, root, "app/models/invoice.rb", "class Invoice\n  def total = Coupon.apply(self)\nend\n")
	got, _ := codeLinksSection(t, db, root, idx, "billing")
	if !strings.Contains(got, "  pricing: this map uses Coupon\n") {
		t.Errorf("the edited file's new reference is missing:\n%s", got)
	}
}

func TestCodeLinks_SkipMapsTheRelatedSectionAlreadyNames(t *testing.T) {
	root, idx, db := linkedProject(t)
	// "pricing" and "billing" now share two members, so Related maps lists
	// pricing; the code links must not repeat it.
	write(t, root, "lib/shared_a.rb", "# a\n")
	write(t, root, "lib/shared_b.rb", "# b\n")
	for _, name := range []string{"billing", "pricing"} {
		var id int64
		if err := db.QueryRow("SELECT id FROM features WHERE name = ?", name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		f, err := load(db, id)
		if err != nil {
			t.Fatal(err)
		}
		f.Members = append(f.Members, Member{Ref: "lib/shared_a.rb"}, Member{Ref: "lib/shared_b.rb"})
		saved(t, db, root, idx, f)
	}

	text, shown, err := TouchpointsShowing(db, root, "", idx, "billing", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(shown.Related, []string{"pricing"}) {
		t.Fatalf("related = %q, want [pricing]", shown.Related)
	}
	if !reflect.DeepEqual(shown.CodeLinks, []string{"checkout"}) || strings.Contains(text[strings.Index(text, "\nCode links"):], "pricing") {
		t.Errorf("pricing repeated in the code links:\n%s", text)
	}
}

func TestCodeLinks_IgnoreHubClasses(t *testing.T) {
	root, idx, db := linkedProject(t)
	// Pricing becomes a hub: named from hubRefFiles files.
	for i := 0; i < hubRefFiles; i++ {
		path := fmt.Sprintf("app/services/s%d.rb", i)
		write(t, root, path, "class S"+fmt.Sprint(i)+"\n  def x = Pricing.now\nend\n")
		idx.Symbols = append(idx.Symbols, index.Symbol{Name: "S" + fmt.Sprint(i), Kind: "class", Path: path, Line: 1})
	}
	got, _ := codeLinksSection(t, db, root, idx, "billing")
	if strings.Contains(got, "Pricing") {
		t.Errorf("a class named from %d files still links maps:\n%s", hubRefFiles, got)
	}
	if !strings.Contains(got, "  checkout: it uses Invoice\n") {
		t.Errorf("the non-hub link went missing:\n%s", got)
	}
}

func TestCodeLinks_StayWithinTheBudget(t *testing.T) {
	links := CodeLinks{}
	long := strings.Repeat("VeryLongNamespace::", 6) + "Thing"
	for i := 0; i < 10; i++ {
		links.Maps = append(links.Maps, CodeLink{
			Name:   fmt.Sprintf("a map with a rather long descriptive name %d", i),
			Uses:   []string{long + "A", long + "B", long + "C"},
			UsedBy: []string{long + "D", long + "E"},
			Weight: 10 - float64(i),
		})
	}
	links.UsesUnmapped = []string{long, long + "2", long + "3"}
	links.UsedByFiles = []string{"app/" + long + ".rb", "app/x.rb", "app/y.rb"}

	var buf strings.Builder
	shown := renderCodeLinks(&buf, links, nil)
	if buf.Len() > codeLinksBudget {
		t.Errorf("section is %d chars, over the %d budget:\n%s", buf.Len(), codeLinksBudget, buf.String())
	}
	if len(shown) == 0 || len(shown) > codeMaxMaps {
		t.Errorf("shown %d maps, want 1 to %d", len(shown), codeMaxMaps)
	}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n")[1:] {
		if len(line) > codeLineMax+2 {
			t.Errorf("line of %d chars: %s", len(line), line)
		}
	}
}

func TestCodeLinks_DropWeakLinks(t *testing.T) {
	var buf strings.Builder
	shown := renderCodeLinks(&buf, CodeLinks{Maps: []CodeLink{
		{Name: "strong", Uses: []string{"A"}, Weight: 1},
		{Name: "weak", Uses: []string{"B"}, Weight: codeMinWeight / 2},
	}}, nil)
	if !reflect.DeepEqual(shown, []string{"strong"}) || strings.Contains(buf.String(), "weak") {
		t.Errorf("a link under codeMinWeight was shown:\n%s", buf.String())
	}
}

func TestRefreshCodeRefs_RebuildsOnlyForANewerIndex(t *testing.T) {
	root, idx, db := linkedProject(t)

	n, err := RefreshCodeRefs(db, root, idx)
	if err != nil || n == 0 {
		t.Fatalf("first refresh read %d files, err %v; want a build", n, err)
	}
	if n, err := RefreshCodeRefs(db, root, idx); err != nil || n != 0 {
		t.Errorf("a current cache was rebuilt: %d files, err %v", n, err)
	}

	// A file that starts referencing Coupon is seen once a newer index is.
	write(t, root, "app/jobs/remind_job.rb", "class RemindJob\n  def perform = Coupon.expire\nend\n")
	newer := &index.IndexFile{GeneratedAt: idx.GeneratedAt.Add(time.Hour), Symbols: idx.Symbols}
	if n, err := RefreshCodeRefs(db, root, newer); err != nil || n == 0 {
		t.Fatalf("a newer index did not rebuild: %d files, err %v", n, err)
	}
	var refs []string
	rows, err := db.Query("SELECT ref FROM code_refs WHERE path = 'app/jobs/remind_job.rb' AND origin = 'code'")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var r string
		_ = rows.Scan(&r)
		refs = append(refs, r)
	}
	if !reflect.DeepEqual(refs, []string{"Coupon"}) {
		t.Errorf("remind_job refs = %q, want [Coupon]", refs)
	}

	// An older index (a session still holding the previous one) leaves the
	// newer cache alone.
	if n, err := RefreshCodeRefs(db, root, idx); err != nil || n != 0 {
		t.Errorf("an older index rebuilt the cache: %d files, err %v", n, err)
	}
}

func TestCodeRefs_LeaveTheSchemaVersionAlone(t *testing.T) {
	root, idx, db := linkedProject(t)
	if _, err := RefreshCodeRefs(db, root, idx); err != nil {
		t.Fatal(err)
	}
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != SchemaVersion {
		t.Errorf("user_version = %d, want %d: an older rts would refuse the graph", v, SchemaVersion)
	}
}
