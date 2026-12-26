// Package logsafe keeps scratch work out of the real event log.
//
// RTS appends to one global file, ~/.rts/events.jsonl, and reads it back to
// rank hot files and to report get_stats. A test that exercises a tool
// without pointing HOME elsewhere writes its fake events into that file, and
// they sit there for good: some 1,800 of them, rooted under /var/folders,
// were found in it. Two things stop that. Main gives a test binary a
// throwaway HOME, so no test can reach the real log by accident, and checks
// afterwards that none did. IsTempRoot lets the readers of the log ignore
// events from scratch directories that are already in it.
package logsafe

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// tempRoots are the directories whose projects are scratch.
var tempRoots = []string{"/var/folders", "/private/var/folders", "/tmp", "/private/tmp"}

// IsTempRoot reports whether root is under a temporary directory.
func IsTempRoot(root string) bool {
	if root == "" {
		return false
	}
	root = filepath.Clean(root)
	for _, dir := range append([]string{os.TempDir()}, tempRoots...) {
		dir = filepath.Clean(dir)
		if root == dir || strings.HasPrefix(root, dir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// A real log's state when the test binary started.
var (
	realPath string
	realSize int64
)

// RealLogPath is the user's real event log as it was when Main started, or
// "" when Main has not run.
func RealLogPath() string { return realPath }

// Main runs a package's tests with HOME pointing at a fresh temporary
// directory, and fails the run if the real event log gained an event whose
// root is a temporary directory while it ran. Use it from TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(logsafe.Main(m.Run)) }
//
// The check looks for scratch roots rather than any growth: real sessions
// append to the same file while the tests run, and their events have real
// project roots.
func Main(run func() int) int {
	if home, err := os.UserHomeDir(); err == nil {
		realPath = filepath.Join(home, ".rts", "events.jsonl")
		if info, err := os.Stat(realPath); err == nil {
			realSize = info.Size()
		}
	}
	realHome := os.Getenv("HOME")

	fake, err := os.MkdirTemp("", "rts-test-home-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "logsafe: no temporary HOME: %v\n", err)
		return 1
	}
	_ = os.Setenv("HOME", fake)

	code := run()

	_ = os.Setenv("HOME", realHome)
	_ = os.RemoveAll(fake)

	if leaked := Leaked(); len(leaked) > 0 {
		fmt.Fprintf(os.Stderr, "logsafe: the tests wrote %d event(s) with a temporary root into %s, first:\n%s\n",
			len(leaked), realPath, leaked[0])
		return 1
	}
	return code
}

// Leaked returns the events appended to the real log since Main started
// whose root is a temporary directory.
func Leaked() []string {
	if realPath == "" {
		return nil
	}
	f, err := os.Open(realPath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	return leakedSince(f, realSize)
}

func leakedSince(f io.ReadSeeker, offset int64) []string {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var ev struct {
			Root string `json:"root"`
		}
		if json.Unmarshal(bytes.TrimSpace(sc.Bytes()), &ev) == nil && IsTempRoot(ev.Root) {
			out = append(out, sc.Text())
		}
	}
	return out
}

// TB is the part of testing.TB that Check uses.
type TB interface {
	Helper()
	Fatalf(format string, args ...any)
}

// Check fails t if this test run has touched the real event log: the log
// path the code under test resolves is the real one, or the real log has
// gained scratch events since the run began. logPath is what the package's
// own LogPath returns now.
func Check(t TB, logPath string) {
	t.Helper()
	if realPath == "" {
		t.Fatalf("logsafe.Main did not run: add TestMain(m) { os.Exit(logsafe.Main(m.Run)) } to this package")
	}
	if logPath == realPath {
		t.Fatalf("the event log resolves to the real %s: a test changed HOME back or logsafe.Main did not run", realPath)
	}
	if leaked := Leaked(); len(leaked) > 0 {
		t.Fatalf("the real event log gained %d scratch event(s) during this run, first:\n%s", len(leaked), leaked[0])
	}
}
