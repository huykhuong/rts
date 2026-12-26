package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"rts/graph"
	"rts/index"
	"rts/mcp"
	"rts/voice"
)

const graphEditUsage = "Usage: rts graph rm [--dry-run] [--force] NAME...\n" +
	"       rts graph rename [--dry-run] [--force] [--keep-old-name] [--take-voices] OLD NEW\n" +
	"       rts graph restore [--dry-run] [--force] NAME [--version N]\n" +
	"Quote each name that has spaces: rts graph rm \"old board editor\"\n" +
	"--force goes ahead while sessions started before this rts was installed are open.\n" +
	"--take-voices lets a rename take the voices a removed map left under the new name.\n"

// liveNote is printed after every change: what a running session sees.
const liveNote = "Running `rts mcp` servers read graph.db and voices.json on every call, so open sessions see this now; no restart is needed.\n"

// isGraphEdit reports whether `rts graph` args are one of the commands that
// change maps rather than the name of a map to print.
func isGraphEdit(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "rm", "rename", "restore":
		return true
	}
	return false
}

// runGraphEdit is `rts graph rm`, `rename` and `restore`, the commands a
// person tidies a project's maps with. Each is all or nothing, saves what it
// removes or replaces to feature_history first, and with --dry-run does the
// whole change and rolls it back. It returns the exit code.
func runGraphEdit(root string, args []string, stdout, stderr io.Writer) int {
	cmd := args[0]
	tag := "[rts graph " + cmd + "]"
	usage := func() int {
		fmt.Fprint(stderr, graphEditUsage)
		return 2
	}

	var dryRun, keepOld, takeVoices, force, onlyNames bool
	var version int64
	var names []string
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case onlyNames:
			names = append(names, a)
		case a == "--":
			onlyNames = true
		case a == "--dry-run":
			dryRun = true
		case a == "--force":
			force = true
		case a == "--keep-old-name" && cmd == "rename":
			keepOld = true
		case a == "--take-voices" && cmd == "rename":
			takeVoices = true
		case (a == "--version" || strings.HasPrefix(a, "--version=")) && cmd == "restore":
			v := strings.TrimPrefix(a, "--version=")
			if a == "--version" {
				if i+1 >= len(args) {
					return usage()
				}
				i++
				v = args[i]
			}
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				fmt.Fprintf(stderr, "%s --version takes a version number, as `rts graph restore --dry-run NAME` lists them\n", tag)
				return 2
			}
			version = n
		case strings.HasPrefix(a, "-"):
			return usage()
		default:
			names = append(names, a)
		}
	}
	switch {
	case cmd == "rm" && len(names) == 0,
		cmd == "rename" && len(names) != 2,
		cmd == "restore" && len(names) != 1:
		return usage()
	}

	if stale := olderServers(root); len(stale) > 0 && !force {
		msg := staleServersMessage(stale)
		if !dryRun {
			fmt.Fprintf(stderr, "%s nothing was changed: %s", tag, msg)
			return 1
		}
		fmt.Fprintf(stderr, "%s warning: the real run will be refused: %s", tag, msg)
	}

	db, err := graph.OpenExisting(root)
	if err != nil {
		fmt.Fprintln(stderr, "No features are mapped in this project yet.")
		return 1
	}
	defer func() { _ = db.Close() }()
	idx, _ := index.Load(root) // without it, only the graph's own code names count

	switch cmd {
	case "rm":
		return graphRemove(root, db, names, dryRun, tag, stdout, stderr)
	case "rename":
		return graphRename(root, db, idx, names[0], names[1], keepOld, takeVoices, dryRun, tag, stdout, stderr)
	default:
		return graphRestore(root, db, idx, names[0], version, dryRun, tag, stdout, stderr)
	}
}

// refused prints why a change was refused, or the error that stopped it.
func refused(stderr io.Writer, tag string, err error) int {
	var r *graph.Refused
	if errors.As(err, &r) {
		fmt.Fprintf(stderr, "%s nothing was changed:\n", tag)
		for _, p := range r.Problems {
			fmt.Fprintf(stderr, "  - %s\n", p)
		}
		return 1
	}
	fmt.Fprintf(stderr, "%s error: %v; nothing was changed\n", tag, err)
	return 1
}

// finish commits a change, or rolls back a dry run and says so.
func finish(p *graph.Pending, dryRun bool, tag string, stderr io.Writer) bool {
	if dryRun {
		p.Rollback()
		return true
	}
	if err := p.Commit(); err != nil {
		fmt.Fprintf(stderr, "%s error: %v; nothing was changed\n", tag, err)
		return false
	}
	return true
}

func graphRemove(root string, db *sql.DB, names []string, dryRun bool, tag string, stdout, stderr io.Writer) int {
	removed, pending, err := graph.Remove(db, names)
	if err != nil {
		return refused(stderr, tag, err)
	}
	// Voices stay under the name, as when `rts index` prunes a map: they are
	// colleagues' words the graph cannot save or restore, and a map restored
	// or saved under the name picks them up again.
	voices := make([]string, len(removed))
	for i, r := range removed {
		total, open, err := voice.Kept(root, r.Name)
		switch {
		case err != nil:
			voices[i] = fmt.Sprintf("voices could not be read (%v); none were changed", err)
		case total > 0:
			voices[i] = fmt.Sprintf("%s stay kept under this name; `rts voices list %q` shows them", voice.Count(total, open), r.Name)
		}
	}
	if !finish(pending, dryRun, tag, stderr) {
		return 1
	}

	verb, saved := "Removed", "saved as version"
	if dryRun {
		verb, saved = "Would remove", "would be saved as version"
	}
	for i, r := range removed {
		fmt.Fprintf(stdout, "%s %q (%s %d):\n", verb, r.Name, saved, r.Version)
		fmt.Fprintf(stdout, "  %s, %s, %s\n", plural(r.Members, "member", "members"), plural(r.Edges, "connection", "connections"), plural(r.Notes, "note", "notes"))
		printNamesAndFiling(stdout, r.Aliases, r.Category, r.Also)
		if r.Nudges > 0 {
			fmt.Fprintf(stdout, "  %s of open sessions\n", plural(r.Nudges, "nudge", "nudges"))
		}
		if voices[i] != "" {
			fmt.Fprintf(stdout, "  %s\n", voices[i])
		}
		fmt.Fprintf(stdout, "  Undo: rts graph restore %q --version %d\n", r.Name, r.Version)
	}
	if dryRun {
		fmt.Fprintln(stdout, "Dry run: nothing was changed.")
		return 0
	}
	fmt.Fprint(stdout, liveNote)
	return 0
}

func graphRename(root string, db *sql.DB, idx *index.IndexFile, oldName, newName string, keepOld, takeVoices, dryRun bool, tag string, stdout, stderr io.Writer) int {
	r, pending, err := graph.Rename(db, idx, oldName, newName, keepOld)
	if err != nil {
		return refused(stderr, tag, err)
	}
	// voices.json is changed while the graph's transaction is still open,
	// and put back if the transaction then fails to commit.
	move, err := voice.MoveFeature(root, r.Old, r.New, dryRun, takeVoices)
	var occupied *voice.Occupied
	switch {
	case errors.As(err, &occupied):
		pending.Rollback()
		fmt.Fprintf(stderr, "%s nothing was changed: %v (left by a map of that name that was removed). Pass --take-voices to make them this map's.\n", tag, err)
		return 1
	case err != nil:
		pending.Rollback()
		fmt.Fprintf(stderr, "%s could not move the voices: %v; nothing was changed\n", tag, err)
		return 1
	}
	if dryRun {
		move.Keep()
		pending.Rollback()
	} else if err := pending.Commit(); err != nil {
		if uerr := move.Undo(); uerr != nil {
			fmt.Fprintf(stderr, "%s error: %v; graph.db is unchanged, but voices.json was already changed and could not be put back (%v): its voices under %q belong under %q\n", tag, err, uerr, r.New, r.Old)
			return 1
		}
		fmt.Fprintf(stderr, "%s error: %v; nothing was changed\n", tag, err)
		return 1
	} else {
		move.Keep()
	}

	verb, would := "Renamed", ""
	if dryRun {
		verb, would = "Would rename", "would be "
	}
	fmt.Fprintf(stdout, "%s %q to %q.\n", verb, r.Old, r.New)
	if len(r.Versions) > 0 {
		ids := make([]string, len(r.Versions))
		for i, v := range r.Versions {
			ids[i] = strconv.FormatInt(v, 10)
		}
		line := fmt.Sprintf("  saved versions %scarried to the new name: %s", would, strings.Join(ids, ", "))
		if r.Renumbered {
			line += " (renumbered to follow the versions of an earlier map of that name)"
		}
		fmt.Fprintln(stdout, line)
	}
	if r.Nudges > 0 {
		fmt.Fprintf(stdout, "  %s %scarried\n", plural(r.Nudges, "nudge", "nudges"), would)
	}
	if move.Moved > 0 {
		fmt.Fprintf(stdout, "  %s %smoved to the new name\n", plural(move.Moved, "voice", "voices"), would)
	}
	if move.Already > 0 {
		fmt.Fprintf(stdout, "  the map %stakes the %s already kept under %q; renaming back will not separate them\n", would, plural(move.Already, "voice", "voices"), r.New)
	}
	if r.DroppedAlias != "" {
		fmt.Fprintf(stdout, "  %q was one of its other names; it is the map's name now\n", r.DroppedAlias)
	}
	if r.KeptOldName {
		fmt.Fprintf(stdout, "  %q %sis kept as another name of the map, so sessions that use it still reach it\n", r.Old, would)
	}
	fmt.Fprintf(stdout, "  Undo: rts graph rename %q %q\n", r.New, r.Old)
	if dryRun {
		fmt.Fprintln(stdout, "Dry run: nothing was changed.")
		return 0
	}
	fmt.Fprint(stdout, liveNote)
	if !r.KeptOldName {
		fmt.Fprintf(stdout, "A session that already has %q in front of it will find no map by that name; --keep-old-name keeps it working.\n", r.Old)
	}
	return 0
}

func graphRestore(root string, db *sql.DB, idx *index.IndexFile, name string, version int64, dryRun bool, tag string, stdout, stderr io.Writer) int {
	r, pending, err := graph.Restore(db, idx, name, version)
	if err != nil {
		return refused(stderr, tag, err)
	}
	total, open, verr := voice.Kept(root, r.Name)
	if !finish(pending, dryRun, tag, stderr) {
		return 1
	}

	verb := "Restored"
	if dryRun {
		verb = "Would restore"
	}
	what := "saved " + r.From.ReplacedAt.Local().Format("2006-01-02 15:04")
	if r.From.RemovedBy != "" {
		what = "removed by " + r.From.RemovedBy + " " + r.From.ReplacedAt.Local().Format("2006-01-02 15:04")
	}
	fmt.Fprintf(stdout, "%s %q from version %d (%s):\n", verb, r.Name, r.From.ID, what)
	fmt.Fprintf(stdout, "  %s, %s, %s\n", plural(r.Members, "member", "members"), plural(r.Edges, "connection", "connections"), plural(r.Notes, "note", "notes"))
	printNamesAndFiling(stdout, r.Aliases, r.Category, r.Also)
	if !r.AliasesKnown && r.Replaced {
		fmt.Fprintln(stdout, "  this version predates kept other names; the map keeps the ones it has")
	}
	if !r.FilingKnown && r.Replaced {
		fmt.Fprintln(stdout, "  this version predates kept filings; the map stays filed where it is")
	}
	for _, w := range r.Warnings {
		fmt.Fprintf(stdout, "  warning: %s\n", w)
	}
	switch {
	case verr != nil:
		fmt.Fprintf(stdout, "  voices could not be read (%v)\n", verr)
	case total > 0 && !r.Replaced:
		fmt.Fprintf(stdout, "  %s kept under this name belong to it again\n", voice.Count(total, open))
	}
	if r.Replaced {
		is := "is"
		if dryRun {
			is = "would be"
		}
		fmt.Fprintf(stdout, "  The version it replaced %s kept as version %d; undo: rts graph restore %q --version %d\n", is, r.Saved, r.Name, r.Saved)
	} else {
		fmt.Fprintf(stdout, "  Undo: rts graph rm %q\n", r.Name)
	}
	if dryRun {
		fmt.Fprintln(stdout, "Versions that can be restored, newest first (* is the one chosen; pick another with --version N):")
		for _, v := range r.Versions {
			mark := " "
			if v.ID == r.From.ID {
				mark = "*"
			}
			kind := "replaced"
			if v.RemovedBy != "" {
				kind = "removed by " + v.RemovedBy
			}
			fmt.Fprintf(stdout, " %s %5d  %s  %-22s %11s  %s\n", mark, v.ID, v.ReplacedAt.Local().Format("2006-01-02 15:04"), kind, plural(v.Members, "member", "members"), oneLineSummary(v.Summary, 60))
		}
		fmt.Fprintln(stdout, "Dry run: nothing was changed.")
		return 0
	}
	fmt.Fprint(stdout, liveNote)
	return 0
}

func printNamesAndFiling(w io.Writer, aliases []string, category string, also []string) {
	if len(aliases) > 0 {
		fmt.Fprintf(w, "  other names: %s\n", strings.Join(aliases, "; "))
	}
	if category != "" {
		line := "  filed under: " + category
		if len(also) > 0 {
			line += " (also listed in " + strings.Join(also, "; ") + ")"
		}
		fmt.Fprintln(w, line)
	}
}

func oneLineSummary(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

// executableTime is when the running rts binary was built or installed: its
// file's modification time.
var executableTime = func() (time.Time, error) {
	exe, err := os.Executable()
	if err != nil {
		return time.Time{}, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	info, err := os.Stat(exe)
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

// olderServers lists the running `rts mcp` servers for this project that
// started before this binary was written, so may run an older build. Such a
// build trims a map's saved versions without knowing about removals; the
// commands that keep those versions refuse to run beside it.
func olderServers(root string) []mcp.LiveServer {
	built, err := executableTime()
	if err != nil {
		return nil
	}
	built = built.Truncate(time.Second) // Started has whole seconds
	var out []mcp.LiveServer
	for _, s := range mcp.RunningServers() {
		if !sameDir(s.Root, root) {
			continue
		}
		started, err := time.Parse(time.RFC3339, s.Started)
		if err != nil || started.Before(built) {
			out = append(out, s)
		}
	}
	return out
}

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	canon := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	return canon(a) == canon(b)
}

func staleServersMessage(servers []mcp.LiveServer) string {
	built, _ := executableTime()
	var b strings.Builder
	fmt.Fprintf(&b, "%s for this project started before this rts was installed (%s) and may still run an older build, whose trim of saved versions can delete the copies rm, rename and restore keep.\nRestart these Claude Code sessions first:\n",
		plural(len(servers), "`rts mcp` server", "`rts mcp` servers"), built.Local().Format("2006-01-02 15:04"))
	for _, s := range servers {
		line := fmt.Sprintf("  pid %d, started %s", s.PID, s.Started)
		if s.ClaudeSession != "" {
			line += ", Claude session " + s.ClaudeSession
		}
		if s.Session != "" {
			line += ", rts session " + s.Session
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("or pass --force to go ahead anyway.\n")
	return b.String()
}
