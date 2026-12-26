package voice

import (
	"fmt"
	"strings"
	"time"
)

// Entry is one voice as a session sends it. With an ID it changes the voice
// that has it, and only the fields it fills in; without one it is a voice to
// keep, and needs who, date, paraphrase and link.
type Entry struct {
	ID         string `json:"id"`
	Who        string `json:"who"`
	Date       string `json:"date"`
	Paraphrase string `json:"paraphrase"`
	Link       string `json:"link"`
	Status     string `json:"status"`
	Ticket     string `json:"ticket"`
	Reason     string `json:"reason"`

	// Separate says this is another point by somebody who already has a
	// voice at the same link, not that voice in other words.
	Separate bool `json:"separate"`

	// Reopen has to accompany a change from settled or left to open.
	Reopen bool `json:"reopen"`
}

// Call is one record_voices call.
type Call struct {
	Feature     string
	Maps        []string // the names of the project's feature maps
	NoMapYet    bool     // the feature is known to have no map
	RenamedFrom string   // a name whose voices now belong to Feature
	SearchedOn  string   // the day Slack and Linear were searched, if they were
	Voices      []Entry
	Session     string
}

// What a call did to a voice.
const (
	Added     = "added"
	Updated   = "updated"
	Unchanged = "unchanged"
)

// Change is what a call did to one voice.
type Change struct {
	Kind  string
	Voice Voice
	From  Standing // where it stood before, for an updated voice
}

// Result is what a call saved.
type Result struct {
	Feature  string // the name it is kept under
	HasMap   bool
	Changes  []Change
	Moved    int    // voices brought over from RenamedFrom
	Searched string // the feature's search date now
	Total    int
	Open     int
}

// Refusal is a call that was not saved, with everything wrong with it.
type Refusal struct{ Problems []string }

func (r *Refusal) Error() string {
	var buf strings.Builder
	buf.WriteString("Nothing was saved, not even the voices with nothing wrong. Fix these and send the whole call again:\n")
	for _, p := range r.Problems {
		fmt.Fprintf(&buf, "  - %s\n", p)
	}
	return buf.String()
}

func (r *Refusal) add(format string, args ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(format, args...))
}

// Record saves a call whole or not at all. A call with anything wrong comes
// back as a *Refusal listing every problem, so the fix is one resend and
// nobody has to work out which half was kept.
//
// It reads, changes and writes under the lock: two sessions building on one
// feature is ordinary, and a plain read-then-write loses one's voices.
func Record(projectRoot string, call Call, now time.Time) (*Result, error) {
	unlock, err := lock(projectRoot)
	if err != nil {
		return nil, err
	}
	defer unlock()

	store, err := Load(projectRoot)
	if err != nil {
		return nil, err
	}

	var refusal Refusal
	res := &Result{}

	name, hasMap := store.resolve(call, &refusal)
	res.Feature, res.HasMap = name, hasMap

	call.SearchedOn = oneLine(call.SearchedOn)
	if call.SearchedOn != "" {
		if p := checkDate("searched_on", call.SearchedOn, now); p != "" {
			refusal.add("%s", p)
		}
	}
	if len(call.Voices) == 0 && call.SearchedOn == "" && call.RenamedFrom == "" {
		refusal.add("there is nothing to save: send voices, searched_on, or both")
	}

	// With no feature to compare against, the voices are still checked one
	// by one, so those problems are in the same reply.
	f := &Feature{Name: name}
	if name != "" {
		res.Moved = store.rename(call.RenamedFrom, name, &refusal)
		f = store.featureNamed(name)
	}
	res.Changes = store.apply(f, call, now, &refusal)

	if len(refusal.Problems) > 0 {
		return nil, &refusal
	}

	// Never backwards: an older date would have the next session search
	// again what has been searched already.
	f.Searched = max(f.Searched, call.SearchedOn)

	if err := write(projectRoot, store); err != nil {
		return nil, err
	}
	res.Searched = f.Searched
	res.Total, res.Open = f.Counts()
	return res, nil
}

// resolve settles which feature a call is about: a mapped feature first, by
// the map's own spelling, then a name voices are already kept under. Any
// other name is refused unless the call says the feature has no map yet,
// because a misspelling would otherwise start a second pile that nobody
// reading the first would find.
//
// Voices are tied to a map by its name and nothing else. Saving a map again
// keeps the name, so its voices stay. A map that is pruned leaves them under
// the name it had. A renamed feature is a new map to RTS, and renamed_from
// brings the voices over.
func (s *Store) resolve(call Call, refusal *Refusal) (name string, hasMap bool) {
	want := oneLine(call.Feature)
	if want == "" {
		refusal.add("feature is missing: the feature's name, as touchpoints gives it")
		return "", false
	}
	for _, m := range call.Maps {
		if sameName(m, want) {
			return m, true
		}
	}
	if f := s.Find(want); f != nil {
		return f.Name, false
	}
	if call.NoMapYet {
		if p := checkText("feature", want, maxFeatureChars); p != "" {
			refusal.add("%s", p)
			return "", false
		}
		return want, false
	}

	advice := "Call touchpoints with a word or two to find what it is called."
	if near := nearNames(want, append(s.names(), call.Maps...)); len(near) > 0 {
		advice = "Did you mean " + quoted(near) + "?"
	}
	refusal.add("no feature is called %q. %s If it really has no map yet, send no_map_yet: true to keep voices under this name", clip(want), advice)
	return "", false
}

func (s *Store) names() []string {
	var names []string
	for _, f := range s.Features {
		names = append(names, f.Name)
	}
	return names
}

func quoted(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", oneLine(n))
	}
	return strings.Join(q, " or ")
}

// featureNamed returns the feature kept under name, adding it if there is
// none, and takes on name's spelling.
func (s *Store) featureNamed(name string) *Feature {
	f := s.Find(name)
	if f == nil {
		s.Features = append(s.Features, Feature{Voices: []Voice{}})
		f = &s.Features[len(s.Features)-1]
	}
	f.Name = name
	return f
}

// rename moves what is kept under old to name and returns how many voices
// moved. The later of the two search dates stands.
func (s *Store) rename(old, name string, refusal *Refusal) int {
	old = oneLine(old)
	if old == "" {
		return 0
	}
	if sameName(old, name) {
		refusal.add("renamed_from is the feature's own name")
		return 0
	}
	from := s.Find(old)
	if from == nil {
		problem := fmt.Sprintf("renamed_from: no voices are kept under %q", clip(old))
		if near := nearNames(old, s.names()); len(near) > 0 {
			problem += "; did you mean " + quoted(near) + "?"
		}
		refusal.add("%s", problem)
		return 0
	}
	moved := *from

	kept := make([]Feature, 0, len(s.Features))
	for _, f := range s.Features {
		if !sameName(f.Name, old) {
			kept = append(kept, f)
		}
	}
	s.Features = kept

	to := s.featureNamed(name)
	to.Voices = append(to.Voices, moved.Voices...)
	to.Searched = max(to.Searched, moved.Searched)
	return len(moved.Voices)
}

// apply puts a call's voices into f and returns what each one did.
//
// Which kept voice an entry means is settled first, for all of them: by id,
// or by saying the same thing at the same link. What is left is new, unless
// its person already has a voice at that link which nothing else in the call
// accounts for. That one may be the same point in other words, or another
// point. Merging would lose one and adding would double the other, so the
// session is shown both and asked.
func (s *Store) apply(f *Feature, call Call, now time.Time, refusal *Refusal) []Change {
	entries := make([]Entry, len(call.Voices))
	labels := make([]string, len(call.Voices))
	for i, e := range call.Voices {
		entries[i] = e.clean()
		labels[i] = entries[i].label(i)
	}

	const (
		isNew  = -1
		nobody = -2 // refused, or an id with no feature to look it up in
	)
	target := make([]int, len(entries)) // index into f.Voices, or one of the above
	takenBy := map[int]int{}            // the other way round
	for i, e := range entries {
		at := f.position(e)
		first, taken := takenBy[at]
		switch {
		case at < 0 && e.ID == "":
			target[i] = isNew
		case at < 0:
			target[i] = nobody
			if f.Name != "" {
				refusal.add("%s: %s", labels[i], s.missingID(e.ID, f.Name))
			}
		case taken:
			target[i] = nobody
			refusal.add("%s: it is the same voice as %s, [%s]; send it once", labels[i], labels[first], f.Voices[at].ID)
		default:
			target[i], takenBy[at] = at, i
		}
	}

	before := len(f.Voices)
	seen := map[string]int{} // new voices in this call, by key
	changes := make([]Change, 0, len(entries))
	for i, e := range entries {
		var v Voice
		if target[i] >= 0 {
			v = f.Voices[target[i]]
		}
		old := v

		problems := e.problems(now)
		if e.ID == "" && target[i] >= 0 {
			// Matched by who, link and words, so those are the same but for
			// spelling. The ones already kept stay.
			e.Who, e.Link, e.Paraphrase = "", "", ""
		}
		if len(problems) == 0 && target[i] != nobody {
			if p := e.applyTo(&v); p != "" {
				problems = append(problems, p)
			}
		}
		for _, p := range problems {
			refusal.add("%s: %s", labels[i], p)
		}
		if len(problems) > 0 || target[i] == nobody {
			continue
		}

		if target[i] >= 0 {
			change := Change{Kind: Unchanged, Voice: v, From: old.standing()}
			if v.differs(old) {
				change.Kind = Updated
			}
			f.Voices[target[i]] = v
			changes = append(changes, change)
			continue
		}

		if first, dup := seen[v.key()]; dup {
			refusal.add("%s: it is the same voice as %s; send it once", labels[i], labels[first])
			continue
		}
		seen[v.key()] = i
		if !e.Separate {
			if p := f.ambiguous(v, before, takenBy); p != "" {
				refusal.add("%s: %s", labels[i], p)
				continue
			}
		}
		v.ID = s.nextID()
		v.RecordedAt = now.UTC().Truncate(time.Second)
		v.Session = call.Session
		f.Voices = append(f.Voices, v)
		changes = append(changes, Change{Kind: Added, Voice: v})
	}

	// A reworded voice, or one brought over from another name, can end up
	// saying what another already says.
	if len(refusal.Problems) == 0 {
		holder := map[string]string{}
		for _, v := range f.Voices {
			if other, dup := holder[v.key()]; dup {
				refusal.add("[%s] and [%s] would be the same voice: %s, one link and the same words. Change only one of them, or remove one with `rts voices remove`", other, v.ID, oneLine(v.Who))
			}
			holder[v.key()] = v.ID
		}
	}
	return changes
}

// position finds the kept voice an entry means, or -1.
func (f *Feature) position(e Entry) int {
	if e.ID != "" {
		for i, v := range f.Voices {
			if strings.EqualFold(v.ID, e.ID) {
				return i
			}
		}
		return -1
	}
	sent := Voice{Who: e.Who, Link: e.Link, Paraphrase: e.Paraphrase}
	for i, v := range f.Voices {
		if v.key() == sent.key() {
			return i
		}
	}
	return -1
}

// ambiguous returns the question to put when somebody already has a voice at
// v's link that no other entry of the call accounts for, or "". Only the
// first `before` voices were there when the call came in.
func (f *Feature) ambiguous(v Voice, before int, takenBy map[int]int) string {
	var kept []string
	for i, k := range f.Voices[:before] {
		if _, taken := takenBy[i]; !taken && k.sourceKey() == v.sourceKey() {
			kept = append(kept, fmt.Sprintf("[%s] %q", k.ID, oneLine(k.Paraphrase)))
		}
	}
	if len(kept) == 0 {
		return ""
	}
	return fmt.Sprintf("%s already has a voice at this link: %s. If this is the same point, send that id to update it, or leave it out. If it is another point, send separate: true", v.Who, strings.Join(kept, ", "))
}

// missingID explains an id the feature does not have.
func (s *Store) missingID(id, feature string) string {
	for _, f := range s.Features {
		if f.position(Entry{ID: id}) >= 0 {
			return fmt.Sprintf("%s is kept under %q, not %q", clip(id), oneLine(f.Name), feature)
		}
	}
	return fmt.Sprintf("there is no voice %s; the voices tool lists the ids", clip(id))
}

// clean makes every field one line of plain text. The link is only trimmed:
// a line break inside one is refused, not joined into another address.
func (e Entry) clean() Entry {
	e.ID, e.Who, e.Date = oneLine(e.ID), oneLine(e.Who), oneLine(e.Date)
	e.Paraphrase, e.Reason = oneLine(e.Paraphrase), oneLine(e.Reason)
	e.Status = strings.ToLower(oneLine(e.Status))
	e.Ticket = strings.ToUpper(oneLine(e.Ticket))
	e.Link = strings.TrimSpace(e.Link)
	return e
}

// label names an entry in a refusal: by its place in the call, and by
// person or id so it can be found without counting.
func (e Entry) label(i int) string {
	switch {
	case e.ID != "":
		return fmt.Sprintf("voice %d [%s]", i+1, clip(e.ID))
	case e.Who != "":
		return fmt.Sprintf("voice %d (%s)", i+1, clip(e.Who))
	}
	return fmt.Sprintf("voice %d", i+1)
}

// problems lists what is wrong with an entry on its own. An entry with an id
// may leave out any field it does not change.
func (e Entry) problems(now time.Time) []string {
	var out []string
	check := func(value, problem string) {
		if problem != "" && (value != "" || e.ID == "") {
			out = append(out, problem)
		}
	}
	check(e.Link, checkLink(e.Link))
	check(e.Who, checkWho(e.Who))
	check(e.Date, checkDate("date", e.Date, now))
	check(e.Paraphrase, checkText("paraphrase", e.Paraphrase, MaxParaphraseChars))

	switch e.Status {
	case "", Open, Settled, Left:
	default:
		out = append(out, fmt.Sprintf("status %q must be open, settled or left", clip(e.Status)))
	}
	if e.Reopen && e.Status != Open {
		out = append(out, "reopen goes with status open")
	}
	if e.Ticket != "" {
		switch {
		case e.Status != Settled:
			out = append(out, "a ticket goes with status settled")
		case !ticketPattern.MatchString(e.Ticket):
			out = append(out, fmt.Sprintf("ticket %q must be a ticket id such as DEV-123", clip(e.Ticket)))
		}
	}
	if e.Reason != "" {
		if e.Status != Left {
			out = append(out, "a reason goes with status left")
		} else if p := checkText("reason", e.Reason, maxReasonChars); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// applyTo writes an entry's fields over v, and returns why it cannot when
// that would reopen a voice nobody asked to reopen or leave one settled by
// nothing. What a voice was settled by or left for is moved to Earlier when
// it changes, never dropped.
func (e Entry) applyTo(v *Voice) string {
	fill := func(dst *string, value string) {
		if value != "" {
			*dst = value
		}
	}
	fill(&v.Who, e.Who)
	fill(&v.Date, e.Date)
	fill(&v.Paraphrase, e.Paraphrase)
	fill(&v.Link, e.Link)

	was := v.standing()
	next := was
	switch e.Status {
	case "":
		if was.Status == "" {
			next.Status = Open
		}
	case Open:
		if (was.Status == Settled || was.Status == Left) && !e.Reopen {
			return fmt.Sprintf("[%s] is %s. Leave status out to keep it that way, or send reopen: true with status open if it really is open again", v.ID, was)
		}
		next = Standing{Status: Open}
	case Settled:
		next = Standing{Status: Settled, Ticket: e.Ticket}
		if e.Ticket == "" && was.Status == Settled {
			next = was
		}
		if next.Ticket == "" {
			return "settled needs the ticket that settled it"
		}
	case Left:
		next = Standing{Status: Left, Reason: e.Reason}
		if e.Reason == "" && was.Status == Left {
			next = was
		}
		if next.Reason == "" {
			return "left needs the reason it was left"
		}
	}

	if next != was {
		if was.Status == Settled || was.Status == Left {
			v.Earlier = append(append([]Standing(nil), v.Earlier...), was)
		}
		v.Status, v.Ticket, v.Reason = next.Status, next.Ticket, next.Reason
	}
	return ""
}

func (v *Voice) standing() Standing {
	return Standing{Status: v.Status, Ticket: v.Ticket, Reason: v.Reason}
}

// differs reports whether a reader would see any difference.
func (v *Voice) differs(old Voice) bool {
	return v.Who != old.Who || v.Date != old.Date || v.Paraphrase != old.Paraphrase ||
		v.Link != old.Link || v.standing() != old.standing()
}
