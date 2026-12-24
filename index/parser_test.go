package index

import (
	"fmt"
	"strings"
	"testing"
)

// rubySymbols parses src and returns "kind container name line" for each
// symbol, the shape these tests compare against.
func rubySymbols(path, src string) map[string]bool {
	got := map[string]bool{}
	for _, s := range ParseFile(path, []byte(src)) {
		got[fmt.Sprintf("%s %s %s %d", s.Kind, s.Container, s.Name, s.Line)] = true
	}
	return got
}

func wantSymbols(t *testing.T, got map[string]bool, want ...string) {
	t.Helper()
	for _, w := range want {
		if !got[w] {
			var have []string
			for g := range got {
				have = append(have, g)
			}
			t.Errorf("missing %q; have:\n  %s", w, strings.Join(have, "\n  "))
		}
	}
}

func TestParseFile_ContainersAreFullNames(t *testing.T) {
	// The container was only the innermost name, so a method in
	// `module Projects; module Reports; class Foo` was filed under "Foo"
	// and Projects::Reports::Foo#bar could not be looked up.
	src := `module Projects
  module Reports
    class PdfDownloadsController < BaseController
      def show
      end
    end
  end
end
`
	wantSymbols(t, rubySymbols("a.rb", src),
		"class Projects::Reports PdfDownloadsController 3",
		"method Projects::Reports::PdfDownloadsController show 4",
	)
}

func TestParseFile_BlocksThatDoNotEndStillCloseTheirClass(t *testing.T) {
	// Each of these used to open a block the parser counted and never
	// closed (or close one it never opened), so every symbol after it was
	// filed under the wrong class: 1,564 of steroidd's 10,899 Ruby files
	// ended the parse unbalanced.
	src := `class First
  def self.label = "First"
  def total(a, b) = a + b
  def one_liner; 1; end
  class Error < StandardError; end
  private def secret
    1
  end
  class << self
    def build
    end
  end
  def ==(other)
    true
  end
  value = if ready?
    1
  end
  SQL = <<~SQL
    end
    if this
  SQL
end

class Second
  def after
  end
end
`
	got := rubySymbols("a.rb", src)
	wantSymbols(t, got,
		"class_method First label 2",
		"method First total 3",
		"method First one_liner 4",
		"class First Error 5",
		"method First secret 6",
		"class_method First build 10",
		"class  Second 25",
		"method Second after 26",
	)
}

func TestParseFile_IndexesWhatRailsAndMetaprogrammingDefine(t *testing.T) {
	src := `class Report < ApplicationRecord
  has_many :included_report_chapters, -> { included_in_report }, class_name: "ReportChapter"
  belongs_to :project
  attr_accessor :lookup_only, :force
  attribute :status, :string, default: "draft"
  delegate :name, :client, to: :project, prefix: true
  delegate :title, to: :page
  alias_method :to_s, :name
  alias label title
  define_method(:ready?) { true }
  scope :active, -> { where(active: true) }
  STATES = %w[draft live].freeze
  Value = Data.define(:label, :hue)
  Point = Struct.new(:x, :y) do
    def length
    end
  end
  Shortcut = Pdf::RenderedHtml
end

Pdf::RenderedHtml = Data.define(:template, :variables)
`
	got := rubySymbols("app/models/report.rb", src)
	wantSymbols(t, got,
		"association Report included_report_chapters 2",
		"association Report project 3",
		"attribute Report lookup_only 4",
		"attribute Report force 4",
		"attribute Report status 5",
		"delegate Report project_name 6",
		"delegate Report project_client 6",
		"delegate Report title 7",
		"alias Report to_s 8",
		"alias Report label 9",
		"method Report ready? 10",
		"scope Report active 11",
		"constant Report STATES 12",
		"class Report Value 13",
		"class Report Point 14",
		"method Report::Point length 15",
		"alias Report Shortcut 18",
		"class  Pdf::RenderedHtml 21",
	)
	if got["attribute Report string 5"] {
		t.Error("an attribute's type was indexed as a name")
	}
}

func TestParseFile_SchemaColumnsAreIndexedUnderTheirTable(t *testing.T) {
	src := `ActiveRecord::Schema[8.0].define(version: 2026_12_01) do
  create_table "images", force: :cascade do |t|
    t.string "html_slide"
    t.references "project", null: false
    t.index ["project_id"], name: "index_images_on_project_id"
  end
end
`
	got := rubySymbols("db/schema.rb", src)
	wantSymbols(t, got,
		"column images html_slide 3",
		"column images project_id 4",
	)
	for g := range got {
		if strings.Contains(g, "index_images") || strings.Contains(g, " project_id\"") {
			t.Errorf("an index was indexed as a column: %s", g)
		}
	}
	if rubySymbols("app/models/image.rb", src)["column images html_slide 3"] {
		t.Error("columns were read from a file that is not db/schema.rb")
	}
}
