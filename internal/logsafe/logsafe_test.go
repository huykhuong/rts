package logsafe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsTempRoot(t *testing.T) {
	for root, want := range map[string]bool{
		"/var/folders/zz/abc/T/TestX123/001": true,
		"/private/var/folders/zz/abc/T/x":    true,
		"/tmp/work":                          true,
		"/private/tmp":                       true,
		"/tmpfoo/work":                       false,
		"/Users/huy/Development/steroidd":    false,
		"":                                   false,
	} {
		if got := IsTempRoot(root); got != want {
			t.Errorf("IsTempRoot(%q) = %v, want %v", root, got, want)
		}
	}
	if !IsTempRoot(t.TempDir()) {
		t.Errorf("t.TempDir() is not a temp root")
	}
}

func TestLeakedSinceReadsOnlyWhatWasAppended(t *testing.T) {
	log := strings.Join([]string{
		`{"root":"/var/folders/a/T/old"}`,
		`{"root":"/Users/huy/steroidd"}`,
	}, "\n") + "\n"
	appended := `{"root":"/Users/huy/steroidd","tool":"view_file"}` + "\n" +
		`{"root":"/var/folders/a/T/new","tool":"view_file"}` + "\n" +
		"not json\n"

	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(log+appended), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(path)
	defer f.Close()

	got := leakedSince(f, int64(len(log)))
	if len(got) != 1 || !strings.Contains(got[0], "/var/folders/a/T/new") {
		t.Errorf("leakedSince = %v, want only the appended scratch event", got)
	}
}

type fakeT struct{ failed string }

func (f *fakeT) Helper() {}
func (f *fakeT) Fatalf(format string, args ...any) {
	f.failed = format
}

func TestCheckFailsWhenTheLogIsTheRealOne(t *testing.T) {
	saved := realPath
	defer func() { realPath = saved }()
	realPath = filepath.Join(t.TempDir(), ".rts", "events.jsonl")

	ft := &fakeT{}
	Check(ft, realPath)
	if ft.failed == "" {
		t.Errorf("Check passed a run whose log path is the real log")
	}

	ft = &fakeT{}
	Check(ft, filepath.Join(t.TempDir(), "elsewhere.jsonl"))
	if ft.failed != "" {
		t.Errorf("Check failed a run that kept to its own log: %s", ft.failed)
	}
}

func TestCheckFailsOnScratchEventsInTheRealLog(t *testing.T) {
	saved, savedSize := realPath, realSize
	defer func() { realPath, realSize = saved, savedSize }()
	realPath = filepath.Join(t.TempDir(), "events.jsonl")
	realSize = 0
	if err := os.WriteFile(realPath, []byte(`{"root":"/var/folders/x/T/leak"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ft := &fakeT{}
	Check(ft, filepath.Join(t.TempDir(), "mine.jsonl"))
	if ft.failed == "" {
		t.Errorf("Check missed a scratch event appended to the real log")
	}
}
