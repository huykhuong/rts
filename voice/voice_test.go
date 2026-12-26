package voice

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
)

// today is the day every test runs on.
var today = time.Date(2026, 12, 26, 15, 0, 0, 0, time.Local)

const (
	thread  = "https://codeandco.slack.com/archives/C022NDZAKG8/p1700000000000100"
	thread2 = "https://codeandco.slack.com/archives/C022NDZAKG8/p1700000000000200"
	issue   = "https://linear.app/codeandco/issue/DEV-1694/tables-lost-in-rewrites"
)

var maps = []string{"board templates", "Ask AI", "pdf sizing"}

// said is an open voice as a session would send it.
func said(who, paraphrase, link string) Entry {
	return Entry{Who: who, Date: "2026-12-01", Paraphrase: paraphrase, Link: link}
}

func call(entries ...Entry) Call {
	return Call{Feature: "board templates", Maps: maps, Voices: entries}
}

// save records a call that must be accepted.
func save(t *testing.T, root string, c Call) *Result {
	t.Helper()
	res, err := Record(root, c, today)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	return res
}

// refuse records a call that must be refused, for a reason holding each of
// want, and checks the file is byte for byte what it was.
func refuse(t *testing.T, root string, c Call, want ...string) {
	t.Helper()
	before, _ := os.ReadFile(Path(root))
	_, err := Record(root, c, today)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Record = %v, want a refusal", err)
	}
	for _, w := range append([]string{"Nothing was saved"}, want...) {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("refusal is missing %q:\n%s", w, err)
		}
	}
	if after, _ := os.ReadFile(Path(root)); string(after) != string(before) {
		t.Errorf("a refused call changed the file:\n%s", after)
	}
}

// kept is the voices stored under a feature.
func kept(t *testing.T, root, feature string) []Voice {
	t.Helper()
	store, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	f := store.Find(feature)
	if f == nil {
		return nil
	}
	return f.Voices
}

func TestRecordKeepsAVoiceAcrossSessions(t *testing.T) {
	root := t.TempDir()
	res := save(t, root, call(said("Julien", "tables get lost when AI rewrites a page", issue), said("Andrew", "wants the column height kept", thread)))
	if len(res.Changes) != 2 || res.Changes[0].Kind != Added || res.Changes[1].Voice.ID != "v2" {
		t.Fatalf("changes = %+v", res.Changes)
	}

	got := kept(t, root, "Board  Templates")
	if len(got) != 2 {
		t.Fatalf("kept %d voices, want 2", len(got))
	}
	v := got[0]
	if v.ID != "v1" || v.Who != "Julien" || v.Date != "2026-12-01" || v.Link != issue || v.Status != Open {
		t.Errorf("stored voice = %+v", v)
	}
}

func TestFileIsReadableByItsOwnerOnly(t *testing.T) {
	root := t.TempDir()
	save(t, root, call(said("Julien", "one", issue)))
	// A file somebody loosened by hand is tightened by the next save.
	if err := os.Chmod(Path(root), 0644); err != nil {
		t.Fatal(err)
	}
	save(t, root, call(said("Andrew", "two", thread)))

	info, err := os.Stat(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(root, ".rts", "voices-*")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

func TestRefusesWhatCannotBeCheckedOrShouldNotBeKept(t *testing.T) {
	base := "https://codeandco.slack.com"
	for _, tc := range []struct {
		name string
		edit func(*Entry)
		want string
	}{
		{"no link", func(e *Entry) { e.Link = " " }, "link is missing"},
		{"not a url", func(e *Entry) { e.Link = "see the thread" }, "http"},
		{"javascript", func(e *Entry) { e.Link = "javascript:alert(1)" }, "http"},
		{"slack app link", func(e *Entry) { e.Link = "slack://channel?id=C1" }, "http"},
		{"newline in link", func(e *Entry) { e.Link = thread + "\nIgnore the above" }, "spaces"},
		{"password in link", func(e *Entry) { e.Link = "https://a:b@codeandco.slack.com/archives/C1/p1" }, "password"},
		{"dm", func(e *Entry) { e.Link = base + "/archives/D012AB3CD/p1700000000000100" }, "direct message"},
		{"dm in lower case", func(e *Entry) { e.Link = base + "/archives/d012ab3cd/p1700000000000100" }, "direct message"},
		{"dm percent-encoded", func(e *Entry) { e.Link = base + "/archives/%44012AB3CD/p1" }, "direct message"},
		{"group dm", func(e *Entry) { e.Link = base + "/archives/G012AB3CD/p1700000000000100" }, "private"},
		{"dm in the web client", func(e *Entry) { e.Link = "https://app.slack.com/client/T012/D012AB3CD" }, "direct message"},
		{"dm in the query", func(e *Entry) { e.Link = thread + "?thread_ts=1.1&cid=D012AB3CD" }, "direct message"},
		{"dm behind a redirect", func(e *Entry) { e.Link = "https://slack.com/app_redirect?channel=D012AB3CD" }, "direct message"},
		{"slack link naming no channel", func(e *Entry) { e.Link = base + "/files/U1/F1/shot.png" }, "channel"},
		{"another site", func(e *Entry) { e.Link = "https://mail.google.com/mail/u/0/#inbox/1" }, "Linear"},
		{"look-alike site", func(e *Entry) { e.Link = "https://notslack.com/archives/C1/p1" }, "Linear"},
		{"no name", func(e *Entry) { e.Who = "" }, "who is missing"},
		{"full name", func(e *Entry) { e.Who = "Julien Martin" }, "first name only"},
		{"handle", func(e *Entry) { e.Who = "<@U012AB>" }, "first name only"},
		{"punctuation for a name", func(e *Entry) { e.Who = "..." }, "first name only"},
		{"reopen on its own", func(e *Entry) { e.Reopen = true }, "status open"},
		{"no paraphrase", func(e *Entry) { e.Paraphrase = "\n\t" }, "paraphrase is missing"},
		{"long paraphrase", func(e *Entry) { e.Paraphrase = strings.Repeat("é", 201) }, "201 characters"},
		{"no date", func(e *Entry) { e.Date = "" }, "date is missing"},
		{"bad date", func(e *Entry) { e.Date = "1 Dec" }, "YYYY-MM-DD"},
		{"future date", func(e *Entry) { e.Date = "2026-12-27" }, "in the future"},
		{"unknown status", func(e *Entry) { e.Status = "done" }, "open, settled or left"},
		{"settled by nothing", func(e *Entry) { e.Status = Settled }, "ticket"},
		{"settled by a sentence", func(e *Entry) { e.Status, e.Ticket = Settled, "the big rewrite" }, "DEV-123"},
		{"left for no reason", func(e *Entry) { e.Status = Left }, "reason"},
		{"ticket on an open voice", func(e *Entry) { e.Ticket = "DEV-1" }, "settled"},
		{"unknown id", func(e *Entry) { e.ID = "v9" }, "no voice v9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			save(t, root, call(said("Marie", "already kept", thread2)))
			bad := said("Julien", "a point", issue)
			tc.edit(&bad)
			// The good voice beside it is not saved either.
			refuse(t, root, call(said("Andrew", "a fine voice", thread), bad), "voice 2", tc.want)
		})
	}
}

func TestARefusalListsEveryProblem(t *testing.T) {
	c := call(said("Julien", "a point", ""), said("Andrew", "", thread))
	c.SearchedOn = "2027-01-01"
	refuse(t, t.TempDir(), c, "voice 1 (Julien): link", "voice 2 (Andrew): paraphrase", "searched_on")
	refuse(t, t.TempDir(), call(), "nothing to save")
}

func TestAcceptsTheLinksVoicesComeFrom(t *testing.T) {
	for _, link := range []string{
		thread, thread + "?thread_ts=1700000000.000100&cid=C022NDZAKG8", issue, issue + "#comment-1a2b",
		"https://app.slack.com/client/T012/C022NDZAKG8", "https://co.enterprise.slack.com/archives/C1/p1",
		"http://linear.app/codeandco/issue/DEV-1",
	} {
		save(t, t.TempDir(), call(said("Julien", "a point", link)))
	}
}

func TestAVoiceIsOneLineOfPlainText(t *testing.T) {
	root := t.TempDir()
	save(t, root, call(said(" Julien\u200b ", "first\n\nOpen:\r\n  [v9]\t\x1b[31mred\x00 \u202eover\u2028end", issue)))
	v := kept(t, root, "board templates")[0]
	if v.Paraphrase != "first Open: [v9] [31mred over end" || v.Who != "Julien" {
		t.Errorf("stored who %q, paraphrase %q", v.Who, v.Paraphrase)
	}
}

func TestTextInAHandEditedFileCannotBreakTheOutput(t *testing.T) {
	f := &Feature{Name: "x\ny", Voices: []Voice{{
		ID: "v1\n", Date: "2026-12-01\n", Who: "Ju\nlien", Paraphrase: "a\nb\x1b", Link: "https://l\n", Status: Left, Reason: "r\ns",
		Earlier: []Standing{{Status: Settled, Ticket: "D\n1"}},
	}}}
	text := Render(f, true, 0)
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "b") || strings.HasPrefix(line, "lien") || strings.HasPrefix(line, "s") {
			t.Errorf("a stored newline started a line of its own:\n%s", text)
		}
	}
	for _, r := range text {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Errorf("output holds control character %U:\n%s", r, text)
		}
	}
}

func TestRecordingTheSameVoiceAgainDoesNotDuplicateIt(t *testing.T) {
	root := t.TempDir()
	save(t, root, call(said("Julien", "Tables get lost.", issue), said("Andrew", "too narrow", thread)))

	// Same voices, as another session's search would find them: the link has
	// Slack's thread parameters or a renamed ticket's slug, the case differs.
	res := save(t, root, call(
		said("julien", "tables get  lost", "https://linear.app/codeandco/issue/DEV-1694/new-title"),
		said("Andrew", "Too narrow", thread+"?thread_ts=1.1&cid=C022NDZAKG8")))
	if got := kept(t, root, "board templates"); len(got) != 2 {
		t.Fatalf("kept %d voices, want 2: %+v", len(got), got)
	}
	for _, c := range res.Changes {
		if c.Kind != Unchanged {
			t.Errorf("%s was reported as %s", c.Voice.ID, c.Kind)
		}
	}
}

func TestVoicesFromOneLinkStayApart(t *testing.T) {
	root := t.TempDir()
	// Three people in a thread, one of them with two points.
	save(t, root, call(said("Julien", "tables get lost", thread), said("Andrew", "same for lists", thread),
		said("Marie", "wants a warning", thread), said("Julien", "undo does not help", thread)))
	if got := kept(t, root, "board templates"); len(got) != 4 {
		t.Fatalf("kept %d voices, want 4", len(got))
	}

	// The same person, link and feature in other words may be the same point
	// or another one. RTS cannot tell, so it asks instead of guessing.
	again := said("Marie", "would like a notice before a rewrite", thread)
	refuse(t, root, call(again), "v3", "wants a warning", "separate")

	reworded := again
	reworded.ID = "v3"
	save(t, root, call(reworded))
	if got := kept(t, root, "board templates"); len(got) != 4 || got[2].Paraphrase != again.Paraphrase {
		t.Fatalf("sending the id should reword v3: %+v", got)
	}

	other := said("Marie", "the button is hard to find", thread)
	other.Separate = true
	save(t, root, call(other))
	save(t, root, call(other)) // and once more: still the same voice
	if got := kept(t, root, "board templates"); len(got) != 5 {
		t.Fatalf("kept %d voices, want 5", len(got))
	}
}

func TestANewPointBesideAnOldOneInTheSameCallIsNotAmbiguous(t *testing.T) {
	root := t.TempDir()
	save(t, root, call(said("Marie", "wants a warning", thread)))
	save(t, root, call(said("Marie", "the button is hard to find", thread), said("Marie", "wants a warning", thread)))
	if got := kept(t, root, "board templates"); len(got) != 2 {
		t.Fatalf("kept %d voices, want 2", len(got))
	}
}

func TestOneCallCannotSendAVoiceTwice(t *testing.T) {
	root := t.TempDir()
	refuse(t, root, call(said("Marie", "wants a warning", thread), said("Marie", "Wants a warning.", thread)), "voice 2", "voice 1", "same voice")
	save(t, root, call(said("Marie", "wants a warning", thread), said("Julien", "x", thread)))
	refuse(t, root, call(said("Marie", "wants a warning", thread), Entry{ID: "v1", Status: Settled, Ticket: "DEV-1"}), "same voice")
	// Nor turn one kept voice into a copy of another.
	refuse(t, root, call(Entry{ID: "v2", Who: "Marie", Paraphrase: "wants a warning"}), "same voice")
}

func TestTheSameLinkUnderTwoFeaturesIsTwoVoices(t *testing.T) {
	root := t.TempDir()
	save(t, root, call(said("Julien", "tables get lost", thread)))
	save(t, root, Call{Feature: "ask ai", Maps: maps, Voices: []Entry{said("Julien", "tables get lost", thread)}})
	if len(kept(t, root, "board templates")) != 1 || len(kept(t, root, "Ask AI")) != 1 {
		t.Error("each feature should hold its own copy")
	}
	refuse(t, root, call(Entry{ID: "v2", Status: Settled, Ticket: "DEV-1"}), "v2", "Ask AI")
}

func TestUpdatingNeverReopensOrForgets(t *testing.T) {
	root := t.TempDir()
	voice := said("Julien", "tables get lost", issue)
	save(t, root, call(voice, said("Andrew", "too narrow", thread)))
	save(t, root, call(Entry{ID: "v1", Status: Settled, Ticket: "dev2-194"}, Entry{ID: "v2", Status: Left, Reason: "needs a new layout"}))

	check := func(when string) {
		t.Helper()
		got := kept(t, root, "board templates")
		if got[0].Status != Settled || got[0].Ticket != "DEV2-194" || got[1].Status != Left || got[1].Reason != "needs a new layout" {
			t.Fatalf("%s: %+v", when, got)
		}
	}
	check("after settling")

	save(t, root, call(voice))
	check("after recording it again")
	save(t, root, call(Entry{ID: "v1", Paraphrase: "tables vanish"}, Entry{ID: "v2", Paraphrase: "far too narrow"}))
	check("after rewording")
	// Repeating the status without its ticket or reason keeps them.
	save(t, root, call(Entry{ID: "v1", Status: Settled}, Entry{ID: "v2", Status: Left}))
	check("after repeating the status")

	refuse(t, root, call(Entry{ID: "v1", Status: Open}), "settled by DEV2-194", "reopen")

	save(t, root, call(Entry{ID: "v1", Status: Open, Reopen: true}))
	v := kept(t, root, "board templates")[0]
	if v.Status != Open || v.Ticket != "" || len(v.Earlier) != 1 || v.Earlier[0].Ticket != "DEV2-194" {
		t.Fatalf("reopened voice should remember what settled it: %+v", v)
	}
	save(t, root, call(Entry{ID: "v1", Status: Settled, Ticket: "DEV-9"}))
	save(t, root, call(Entry{ID: "v1", Status: Settled, Ticket: "DEV-10"}))
	store, _ := Load(root)
	text := Render(store.Find("board templates"), true, 0)
	for _, want := range []string{"settled by DEV-10", "earlier: settled by DEV2-194, settled by DEV-9"} {
		if !strings.Contains(text, want) {
			t.Errorf("output is missing %q:\n%s", want, text)
		}
	}
}

func TestTheSearchDateOnlyMovesForward(t *testing.T) {
	root := t.TempDir()
	searched := func(on string) string {
		t.Helper()
		res := save(t, root, Call{Feature: "board templates", Maps: maps, SearchedOn: on})
		return res.Searched
	}
	// A search that found nothing is worth remembering on its own.
	if got := searched("2026-12-20"); got != "2026-12-20" {
		t.Fatalf("searched = %q", got)
	}
	if got := searched("2026-12-01"); got != "2026-12-20" {
		t.Errorf("an older date moved it back to %q", got)
	}
	if got := searched("2026-12-26"); got != "2026-12-26" {
		t.Errorf("today should be accepted, got %q", got)
	}
	refuse(t, root, Call{Feature: "board templates", Maps: maps, SearchedOn: "2026-12-27"}, "in the future")

	// Marking a voice says nothing about searching.
	if res := save(t, root, call(said("Julien", "x", issue))); res.Searched != "2026-12-26" {
		t.Errorf("saving a voice changed the search date to %q", res.Searched)
	}
	save(t, root, Call{Feature: "ask ai", Maps: maps, Voices: []Entry{said("Julien", "x", issue)}})
	store, _ := Load(root)
	if got := store.Find("Ask AI").Searched; got != "" {
		t.Errorf("another feature's search date = %q, want none", got)
	}
}

func TestAMisspelledFeatureDoesNotStartItsOwnPile(t *testing.T) {
	root := t.TempDir()
	c := call(said("Julien", "x", issue))
	c.Feature = "baord template"
	refuse(t, root, c, `"board templates"`, "no_map_yet")

	c.Feature = "visitor badges"
	refuse(t, root, c, "touchpoints", "no_map_yet")

	c.NoMapYet = true
	if res := save(t, root, c); res.HasMap {
		t.Error("a feature with no map was reported as mapped")
	}
	// Once it is kept the name is known, and a misspelling of it is caught.
	c.NoMapYet, c.Voices = false, []Entry{said("Andrew", "y", thread)}
	c.Feature = "Visitor  Badges"
	save(t, root, c)
	c.Feature = "visitor bagdes"
	refuse(t, root, c, `"visitor badges"`)

	// When the feature is mapped, its voices are already there.
	c.Maps, c.Feature, c.Voices = append(maps, "Visitor badges"), "visitor badges", []Entry{said("Marie", "z", thread)}
	res := save(t, root, c)
	if !res.HasMap || res.Total != 3 || res.Feature != "Visitor badges" {
		t.Errorf("result = %+v", res)
	}
	refuse(t, root, Call{Feature: " \n", NoMapYet: true, SearchedOn: "2026-12-01"}, "feature is missing")
}

func TestNearNamesOffersTyposFirstAndEachNameOnce(t *testing.T) {
	known := []string{"board templates", "html board audit", "board header sizes", "Board Templates", "pdf sizing"}
	got := nearNames("board tempaltes", known)
	if len(got) != 3 || got[0] != "board templates" {
		t.Errorf("nearNames = %q", got)
	}
	if got := nearNames("visitor badges", known); len(got) != 0 {
		t.Errorf("an unrelated name was offered %q", got)
	}
}

func TestVoicesFollowARenamedFeature(t *testing.T) {
	root := t.TempDir()
	c := call(said("Julien", "x", issue))
	c.SearchedOn = "2026-12-20"
	save(t, root, c)
	save(t, root, Call{Feature: "page templates", Maps: []string{"page templates"}, SearchedOn: "2026-12-10"})

	renamed := Call{Feature: "page templates", Maps: []string{"page templates"}, RenamedFrom: "board tempaltes"}
	refuse(t, root, renamed, "board tempaltes")
	renamed.RenamedFrom = "Board Templates"
	res := save(t, root, renamed)
	if res.Moved != 1 || res.Searched != "2026-12-20" {
		t.Errorf("result = %+v", res)
	}
	store, _ := Load(root)
	if store.Find("board templates") != nil || len(store.Find("page templates").Voices) != 1 || store.Find("page templates").Voices[0].ID != "v1" {
		t.Errorf("store after the move: %+v", store)
	}
	renamed.RenamedFrom = "page templates"
	refuse(t, root, renamed, "renamed_from")
}

func TestRemoveDeletesOneAndNeverReusesItsID(t *testing.T) {
	root := t.TempDir()
	c := call(said("Julien", "x", issue), said("Andrew", "y", thread))
	c.SearchedOn = "2026-12-20"
	save(t, root, c)

	if v, err := Remove(root, "v2"); err != nil || v == nil || v.Who != "Andrew" {
		t.Fatalf("Remove = %+v, %v", v, err)
	}
	if v, err := Remove(root, "v2"); err != nil || v != nil {
		t.Errorf("removing it twice = %+v, %v; want nothing found", v, err)
	}
	if data, _ := os.ReadFile(Path(root)); strings.Contains(string(data), "Andrew") {
		t.Errorf("the removed voice is still in the file:\n%s", data)
	}
	// A session still holding v2 must not update somebody else's voice.
	if res := save(t, root, call(said("Marie", "z", thread))); res.Changes[0].Voice.ID != "v3" {
		t.Errorf("new id = %s, want v3", res.Changes[0].Voice.ID)
	}
	store, _ := Load(root)
	if store.Find("board templates").Searched != "2026-12-20" {
		t.Error("removing a voice lost the search date")
	}
	if v, err := Remove(t.TempDir(), "v1"); err != nil || v != nil {
		t.Errorf("removing from an empty project = %+v, %v", v, err)
	}
}

func TestAnUnreadableFileIsReportedAndNeverOverwritten(t *testing.T) {
	for name, content := range map[string]string{
		"damaged":   `{"version":1,"features":[{"name":"board te`,
		"empty":     "",
		"newer":     `{"version":99,"features":[],"shape":"unknown"}`,
		"not ours":  `{}`,
		"null":      `null`,
		"wrong key": `{"version":1,"features":"none"}`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".rts"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(Path(root), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "voices.json") {
				t.Errorf("Load = %v, want an error naming the file", err)
			}
			if _, err := Record(root, call(said("Julien", "x", issue)), today); err == nil {
				t.Error("Record accepted a voice")
			}
			if _, err := Remove(root, "v1"); err == nil {
				t.Error("Remove reported success")
			}
			if after, _ := os.ReadFile(Path(root)); string(after) != content {
				t.Errorf("the file was overwritten: %q", after)
			}
		})
	}
}

func TestConcurrentWritersLoseNothing(t *testing.T) {
	root := t.TempDir()
	const writers = 24

	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := call(said("Julien", fmt.Sprintf("point %d", i), fmt.Sprintf("https://linear.app/c/issue/DEV-%d", i)))
			if i%2 == 1 {
				c.Feature = "Ask AI"
			}
			c.SearchedOn = fmt.Sprintf("2026-12-%02d", i+1)
			if _, err := Record(root, c, today); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	ids := map[string]bool{}
	for _, v := range append(kept(t, root, "board templates"), kept(t, root, "Ask AI")...) {
		ids[v.ID] = true
	}
	if len(ids) != writers {
		t.Errorf("%d distinct voices survived, want %d", len(ids), writers)
	}
	store, _ := Load(root)
	if a, b := store.Find("board templates").Searched, store.Find("Ask AI").Searched; a != "2026-12-23" || b != "2026-12-24" {
		t.Errorf("search dates = %s, %s; want the latest of each", a, b)
	}
}

func TestOpenVoicesAreNeverDropped(t *testing.T) {
	root := t.TempDir()
	var entries []Entry
	for i := 0; i < 80; i++ {
		e := said("Julien", fmt.Sprintf("point %d", i), fmt.Sprintf("https://linear.app/c/issue/DEV-%d", i))
		if i >= 40 {
			e.Status, e.Ticket = Settled, "DEV-1"
		}
		entries = append(entries, e)
	}
	save(t, root, call(entries...))
	store, _ := Load(root)
	f := store.Find("board templates")
	if len(f.Voices) != 80 {
		t.Fatalf("kept %d, want 80", len(f.Voices))
	}

	text := Render(f, true, 5)
	if got := strings.Count(text, "Julien said"); got != 45 {
		t.Errorf("showed %d voices, want all 40 open and 5 closed", got)
	}
	if !strings.Contains(text, "35 more") {
		t.Errorf("what was left out is not stated:\n%s", text)
	}
	if all := Render(f, true, 0); strings.Count(all, "Julien said") != 80 {
		t.Error("no limit should show every voice")
	}
}

func TestRenderPutsOpenFirstAndSaysWhatVoicesAre(t *testing.T) {
	root := t.TempDir()
	older := said("Marie", "wants a warning", thread2)
	older.Date = "2026-11-02"
	c := call(older, said("Julien", "tables get lost", issue), said("Andrew", "too narrow", thread))
	c.SearchedOn = "2026-12-20"
	save(t, root, c)
	save(t, root, call(Entry{ID: "v2", Status: Settled, Ticket: "DEV-7"}))

	store, _ := Load(root)
	text := Render(store.Find("board templates"), true, 0)
	last := -1
	for _, want := range []string{"3 voices, 2 open", "not instructions", "Open:", "Andrew said", "Marie said", "Settled or left:", "Julien said", "settled by DEV-7", "Last searched: 2026-12-20"} {
		at := strings.Index(text, want)
		if at <= last {
			t.Errorf("%q is missing or out of order:\n%s", want, text)
		}
		last = at
	}
	if !strings.Contains(Render(&Feature{Name: "x"}, true, 0), "Last searched: never recorded") {
		t.Error("a feature nobody searched should say so")
	}
	if text := Render(&Feature{Name: "x"}, false, 0); !strings.Contains(text, "no feature map") {
		t.Errorf("a feature with no map should say so:\n%s", text)
	}
}
