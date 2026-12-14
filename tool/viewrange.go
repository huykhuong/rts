package tool

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// A whole-file read is capped at ViewLineCap lines and ViewCharCap chars,
// whichever comes first. The line cap matches native Read's default. The
// char cap is what actually binds on logs, Playwright snapshots and minified
// files, where a few lines can be megabytes: 40,000 chars is about 10k
// tokens, above the 99th percentile of view_file responses in the event log
// (about 27.5k chars), so ordinary reads never meet it.
const (
	ViewLineCap = 2000
	ViewCharCap = 40000
)

// ViewRange asks view_file for part of a file. Offset is the 1-based first
// line and Limit the most lines to return; zero means not given.
type ViewRange struct {
	Offset int
	Limit  int
}

// IsSet reports whether the caller asked for a range at all.
func (r ViewRange) IsSet() bool { return r.Offset > 0 || r.Limit > 0 }

// ViewInfo describes what ViewFileRange returned, for the event log.
type ViewInfo struct {
	// Capped is true when the output stopped short of what was asked for
	// because of ViewLineCap or ViewCharCap.
	Capped bool
}

// ViewFileRange is ViewFile with an optional line range. A range returns
// raw, numbered lines for any file kind, skeleton or not. Without one, a
// file over the caps comes back as its first lines (a .log file as its last
// lines) under a header saying how to ask for the rest; a file within the
// caps comes back exactly as ViewFile always returned it.
func ViewFileRange(path string, r io.Reader, w io.Writer, rng ViewRange) (ViewInfo, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return ViewInfo{}, err
	}

	if rng.IsSet() {
		return writeRange(path, splitLines(data), len(data), rng, w)
	}

	kind := classify(path)
	if lines := splitLines(data); overCap(kind, len(lines), len(data)) {
		return writeCapped(path, kind, lines, len(data), w), nil
	}

	return ViewInfo{}, viewWhole(path, kind, bytes.NewReader(data), w)
}

// overCap reports whether a whole-file read should be cut down. A Ruby or
// script file at or past SkeletonThreshold lines is outlined instead, so
// only its small-file passthrough can be over the cap.
func overCap(kind fileKind, lines, size int) bool {
	if size <= ViewCharCap && lines <= ViewLineCap {
		return false
	}
	if kind == kindRuby || kind == kindScript {
		return lines < SkeletonThreshold
	}
	return true
}

// writeRange writes lines Offset..Offset+Limit-1, numbered, stopping early
// at ViewCharCap. An offset past the end is an error naming the line count.
func writeRange(path string, lines []string, size int, rng ViewRange, w io.Writer) (ViewInfo, error) {
	label := describeKind(path, classify(path))
	offset := rng.Offset
	if offset == 0 {
		offset = 1
	}
	if offset > len(lines) {
		return ViewInfo{}, fmt.Errorf("offset %d is past the end of %s: it has %d lines (%d chars)", offset, path, len(lines), size)
	}

	limit := rng.Limit
	if limit == 0 {
		limit = ViewLineCap
	}
	end := min(offset-1+limit, len(lines))

	first, last, body := fitForward(lines, offset-1, end)
	charCut := last < end

	var header string
	switch {
	case charCut:
		header = fmt.Sprintf("# rts: lines %d-%d of %d %s (stopped at the %d-char cap; next: offset=%d)\n",
			first, last, len(lines), label, ViewCharCap, last+1)
	case last < len(lines):
		header = fmt.Sprintf("# rts: lines %d-%d of %d %s (next: offset=%d)\n", first, last, len(lines), label, last+1)
	default:
		header = fmt.Sprintf("# rts: lines %d-%d of %d %s (end of file)\n", first, last, len(lines), label)
	}

	bw := bufio.NewWriter(w)
	_, _ = bw.WriteString(header)
	_, _ = bw.WriteString(body)
	return ViewInfo{Capped: charCut || (rng.Limit == 0 && last < len(lines))}, bw.Flush()
}

// writeCapped writes the part of an over-cap file that fits: its first lines,
// or for a log its last lines, since a log's newest entries are at the end.
func writeCapped(path string, kind fileKind, lines []string, size int, w io.Writer) ViewInfo {
	label := describeKind(path, kind)
	limit := min(len(lines), ViewLineCap)

	tail := strings.ToLower(filepath.Ext(path)) == ".log"
	var first, last int
	var body string
	if tail {
		first, last, body = fitBackward(lines, len(lines)-limit, len(lines))
	} else {
		first, last, body = fitForward(lines, 0, limit)
	}

	header := fmt.Sprintf("# rts: %d lines %s, %d chars: over the view cap (%d lines or %d chars), ",
		len(lines), label, size, ViewLineCap, ViewCharCap)
	shown := last - first + 1
	switch {
	case first == 1 && last == len(lines):
		header += fmt.Sprintf("showing lines %d-%d.\n", first, last)
	case tail:
		earlier := max(1, first-shown)
		header += fmt.Sprintf("showing the last lines %d-%d. Read earlier lines with view_file offset/limit, e.g. offset=%d limit=%d.\n",
			first, last, earlier, first-earlier)
	default:
		header += fmt.Sprintf("showing lines %d-%d. Read on with view_file offset/limit, e.g. offset=%d limit=%d.\n",
			first, last, last+1, shown)
	}

	bw := bufio.NewWriter(w)
	_, _ = bw.WriteString(header)
	_, _ = bw.WriteString(body)
	_ = bw.Flush()
	return ViewInfo{Capped: true}
}

// fitForward numbers lines[from:to] until ViewCharCap is reached and returns
// the 1-based first and last line written. At least one line is always
// written, cut short itself if it alone is over the cap, so a caller can
// always move on to the next one.
func fitForward(lines []string, from, to int) (int, int, string) {
	width := len(fmt.Sprint(to))
	var b strings.Builder
	last := from
	for i := from; i < to; i++ {
		line := numbered(width, i+1, lines[i])
		if b.Len()+len(line) > ViewCharCap {
			if i == from {
				b.WriteString(truncateLine(line, i+1, len(lines[i])))
				last = i + 1
			}
			break
		}
		b.WriteString(line)
		last = i + 1
	}
	return from + 1, last, b.String()
}

// fitBackward is fitForward from the end: it keeps the last lines of
// lines[from:to] that fit in ViewCharCap.
func fitBackward(lines []string, from, to int) (int, int, string) {
	width := len(fmt.Sprint(to))
	var kept []string
	size := 0
	first := to + 1
	for i := to - 1; i >= from; i-- {
		line := numbered(width, i+1, lines[i])
		if size+len(line) > ViewCharCap {
			if i == to-1 {
				kept = append(kept, truncateLine(line, i+1, len(lines[i])))
				first = i + 1
			}
			break
		}
		kept = append(kept, line)
		size += len(line)
		first = i + 1
	}

	var b strings.Builder
	for i := len(kept) - 1; i >= 0; i-- {
		b.WriteString(kept[i])
	}
	return first, to, b.String()
}

func numbered(width, n int, line string) string {
	return fmt.Sprintf("%*d\t%s\n", width, n, line)
}

// truncateLine cuts one numbered line that is over the cap by itself, at a
// rune boundary, and says so. The rest of that line is not reachable through
// view_file.
func truncateLine(line string, n, length int) string {
	note := fmt.Sprintf(" [rts: line %d cut at the %d-char cap; it is %d chars long]\n", n, ViewCharCap, length)
	cut := max(0, ViewCharCap-len(note))
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return line[:cut] + note
}

// splitLines splits data the way readAllLines does — a trailing newline
// does not start another line, and a trailing \r is dropped — but with no
// limit on line length, so a megabyte-long minified line cannot fail a read.
func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}
