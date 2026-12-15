package tool

import (
	"fmt"
	"strings"
	"testing"
)

func viewRange(t *testing.T, path, source string, rng ViewRange) (string, ViewInfo) {
	t.Helper()
	var buf strings.Builder
	info, err := ViewFileRange(path, strings.NewReader(source), &buf, rng)
	if err != nil {
		t.Fatalf("ViewFileRange returned error: %v", err)
	}
	return buf.String(), info
}

// numberedSource returns n lines "line 1" .. "line n", each padded to width
// chars when width is larger than the bare text.
func numberedSource(n, width int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%-*s\n", width, fmt.Sprintf("line %d", i))
	}
	return b.String()
}

func TestViewFileRange_RangeOnPassthroughFile(t *testing.T) {
	got, info := viewRange(t, "docs/notes.md", numberedSource(10, 0), ViewRange{Offset: 3, Limit: 3})

	want := "# rts: lines 3-5 of 10 .md (next: offset=6)\n" +
		"3\tline 3\n" +
		"4\tline 4\n" +
		"5\tline 5\n"
	if got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
	if info.Capped {
		t.Error("a range within the caps should not be marked capped")
	}
}

func TestViewFileRange_RangeToEndOfFile(t *testing.T) {
	got, _ := viewRange(t, "docs/notes.md", numberedSource(10, 0), ViewRange{Offset: 9})

	if !strings.HasPrefix(got, "# rts: lines 9-10 of 10 .md (end of file)\n") {
		t.Errorf("header should say the range reached the end:\n%s", got)
	}
}

func TestViewFileRange_RangeOnRubyBypassesSkeleton(t *testing.T) {
	source := padToLarge(`class BigClass
  def method_one
    "body 1"
  end
end
`)
	got, _ := viewRange(t, "app/models/big_class.rb", source, ViewRange{Offset: 2, Limit: 3})

	if strings.Contains(got, "skeleton view") {
		t.Errorf("a range should bypass the skeleton:\n%s", got)
	}
	for _, want := range []string{"2\t  def method_one\n", "3\t    \"body 1\"\n", "4\t  end\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if !strings.Contains(got, " .rb (next: offset=5)") {
		t.Errorf("header should name the next offset:\n%s", got)
	}
}

func TestViewFileRange_OffsetPastTheEnd(t *testing.T) {
	var buf strings.Builder
	_, err := ViewFileRange("docs/notes.md", strings.NewReader(numberedSource(10, 0)), &buf, ViewRange{Offset: 11})
	if err == nil {
		t.Fatalf("an offset past the end should be an error, got:\n%s", buf.String())
	}
	if !strings.Contains(err.Error(), "has 10 lines") {
		t.Errorf("the error should give the line count: %v", err)
	}
}

func TestViewFile_CapByLines(t *testing.T) {
	source := numberedSource(ViewLineCap+500, 0)
	got, info := viewRange(t, "data/rows.txt", source, ViewRange{})

	if !info.Capped {
		t.Error("a file over the line cap should be marked capped")
	}
	if !strings.Contains(got, "showing lines 1-2000. Read on with view_file offset/limit, e.g. offset=2001 limit=2000.") {
		t.Errorf("header should say what is shown and how to read on:\n%s", firstLine(got))
	}
	if !strings.Contains(got, "\n2000\tline 2000\n") || strings.Contains(got, "line 2001\n") {
		t.Error("output should stop at line 2000")
	}
}

func TestViewFile_CapByChars(t *testing.T) {
	// 300 lines of 200 chars: well under the line cap, well over the char cap.
	source := numberedSource(300, 200)
	got, info := viewRange(t, "docs/big.md", source, ViewRange{})

	if !info.Capped {
		t.Error("a file over the char cap should be marked capped")
	}
	header := firstLine(got)
	body := strings.TrimPrefix(got, header+"\n")
	if len(body) > ViewCharCap {
		t.Errorf("body is %d chars, over the %d cap", len(body), ViewCharCap)
	}
	shown := strings.Count(body, "\n")
	want := fmt.Sprintf("showing lines 1-%d. Read on with view_file offset/limit, e.g. offset=%d limit=%d.", shown, shown+1, shown)
	if !strings.Contains(header, want) {
		t.Errorf("header %q should contain %q", header, want)
	}
	if !strings.Contains(header, "300 lines .md, 60300 chars") {
		t.Errorf("header should give the file's size: %q", header)
	}
}

func TestViewFile_LogShowsItsTail(t *testing.T) {
	source := numberedSource(5000, 100)
	got, info := viewRange(t, "log/development.log", source, ViewRange{})

	if !info.Capped {
		t.Error("an over-cap log should be marked capped")
	}
	if strings.Contains(got, "\tline 1 ") {
		t.Error("a capped log should not start from its first line")
	}
	if !strings.HasSuffix(got, "5000\tline 5000"+strings.Repeat(" ", 100-len("line 5000"))+"\n") {
		t.Error("a capped log should end with its last line")
	}
	body := strings.TrimPrefix(got, firstLine(got)+"\n")
	shown := strings.Count(body, "\n")
	first := 5000 - shown + 1
	want := fmt.Sprintf("showing the last lines %d-5000. Read earlier lines with view_file offset/limit, e.g. offset=%d limit=%d.",
		first, first-shown, shown)
	if !strings.Contains(firstLine(got), want) {
		t.Errorf("header %q should contain %q", firstLine(got), want)
	}
}

func TestViewFile_OneLineOverTheCapIsCut(t *testing.T) {
	// A minified bundle: under the skeleton threshold, one enormous line.
	source := "var x=1;" + strings.Repeat("a", 3*ViewCharCap) + "\n"
	got, info := viewRange(t, "public/bundle.js", source, ViewRange{})

	if !info.Capped {
		t.Error("a minified file over the char cap should be marked capped")
	}
	if len(got) > ViewCharCap+500 {
		t.Errorf("output is %d chars; the cap is %d", len(got), ViewCharCap)
	}
	if !strings.Contains(got, "[rts: line 1 cut at the 40000-char cap") {
		t.Errorf("a cut line should say so:\n%s", got[len(got)-200:])
	}
}

// Every file within the caps must come back byte for byte as it did before
// the caps existed.
func TestViewFile_UnderCapUnchanged(t *testing.T) {
	smallRuby := "class Foo\n  def bar\n  end\nend\n"
	bigRuby := padToLarge("class Big\n  def one\n    1\n  end\nend\n")
	atCharCap := strings.Repeat(strings.Repeat("x", 99)+"\n", ViewCharCap/100)
	atLineCap := numberedSource(ViewLineCap, 0)

	cases := []struct {
		path, source string
		old          func(string) string
	}{
		{"README.md", "a\nb\r\nc", func(s string) string { return passthroughOld(t, "README.md", kindPassthrough, s) }},
		{"notes.txt", atCharCap, func(s string) string { return passthroughOld(t, "notes.txt", kindPassthrough, s) }},
		{"rows.txt", atLineCap, func(s string) string { return passthroughOld(t, "rows.txt", kindPassthrough, s) }},
		{"weird.xyz", "hello\n", func(s string) string { return passthroughOld(t, "weird.xyz", kindUnknown, s) }},
		{"app/models/foo.rb", smallRuby, func(s string) string { return processOld(t, s) }},
		{"app/models/big.rb", bigRuby, func(s string) string { return processOld(t, s) }},
	}
	for _, c := range cases {
		got, info := viewRange(t, c.path, c.source, ViewRange{})
		if want := c.old(c.source); got != want {
			t.Errorf("%s changed:\ngot  %q\nwant %q", c.path, head(got), head(want))
		}
		if info.Capped {
			t.Errorf("%s should not be marked capped", c.path)
		}
	}
}

func passthroughOld(t *testing.T, path string, kind fileKind, source string) string {
	t.Helper()
	var buf strings.Builder
	if err := passthroughWithHeader(path, kind, strings.NewReader(source), &buf); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func processOld(t *testing.T, source string) string {
	t.Helper()
	var buf strings.Builder
	if err := Process(strings.NewReader(source), &buf); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func head(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}
