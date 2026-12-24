package mcp

import (
	"os"
	"testing"

	"rts/internal/logsafe"
)

// Every test runs with a throwaway HOME, and the run fails if the real event
// log gained a scratch event meanwhile. A test that wants its own HOME still
// sets one with t.Setenv.
func TestMain(m *testing.M) { os.Exit(logsafe.Main(m.Run)) }

func TestTestsDoNotTouchRealEventLog(t *testing.T) {
	// A call that logs, from a test that does not set HOME.
	NewEventLogger("session-guard", t.TempDir()).Log(Event{Tool: "guard"})

	logsafe.Check(t, LogPath())
}
