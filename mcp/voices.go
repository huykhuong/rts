package mcp

// The voice tools: record_voices keeps what colleagues said about a feature
// after using it, and voices hands it to the next session that works there.
// The store and its rules are in rts/voice; this is the way in and out.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"rts/graph"
	"rts/voice"
)

// maxClosedVoices bounds the settled and left voices one read returns. They
// are history: worth a look, not worth a page. Open ones are never cut.
const maxClosedVoices = 15

// handleRecordVoices saves a call's voices whole or not at all.
func handleRecordVoices(args map[string]json.RawMessage, id json.RawMessage, root string, session string, logger *EventLogger) {
	call := voice.Call{Session: session}
	var refusal voice.Refusal
	problem := func(err error) {
		if err != nil {
			refusal.Problems = append(refusal.Problems, err.Error())
		}
	}

	var err error
	call.Feature, err = stringArg(args, "feature")
	problem(err)
	call.SearchedOn, err = optionalString(args, "searched_on")
	problem(err)
	call.RenamedFrom, err = optionalString(args, "renamed_from")
	problem(err)
	call.NoMapYet, err = boolArg(args, "no_map_yet")
	problem(err)
	call.Voices, err = voiceEntries(args["voices"])
	problem(err)
	if len(refusal.Problems) > 0 {
		sendError(id, refusal.Error())
		return
	}

	// The names are what a misspelled feature is caught by, so a graph that
	// cannot be read stops the save rather than waving every name through.
	if call.Maps, err = mapNames(root); err != nil {
		sendError(id, fmt.Sprintf("Nothing was saved. The feature's name is checked against the feature maps, and they could not be read: %v", err))
		return
	}

	res, err := voice.Record(root, call, time.Now())
	if err != nil {
		var refused *voice.Refusal
		if errors.As(err, &refused) {
			sendError(id, refused.Error())
		} else {
			sendError(id, fmt.Sprintf("Nothing was saved: %v", err))
		}
		return
	}

	text := formatSavedVoices(call, res)
	logger.Log(Event{
		Tool:          "record_voices",
		Name:          res.Feature,
		Matches:       len(res.Changes),
		ResponseChars: len(text),
	})
	sendText(id, text)
}

// formatSavedVoices reports what the save did to each voice, from the result
// and never from what was asked: a voice that was already kept, or one that
// moved from open to settled, should be seen as such.
func formatSavedVoices(call voice.Call, res *voice.Result) string {
	ids := map[string][]string{}
	var moved []string
	for _, c := range res.Changes {
		ids[c.Kind] = append(ids[c.Kind], c.Voice.ID)
		now := voice.Standing{Status: c.Voice.Status, Ticket: c.Voice.Ticket, Reason: c.Voice.Reason}
		if c.Kind == voice.Updated && now != c.From {
			moved = append(moved, fmt.Sprintf("  %s: %s -> %s", c.Voice.ID, c.From, now))
		}
	}

	var did []string
	if res.Moved > 0 {
		did = append(did, fmt.Sprintf("%d brought over from %q", res.Moved, strings.TrimSpace(call.RenamedFrom)))
	}
	for _, k := range []struct{ kind, words string }{
		{voice.Added, "new"}, {voice.Updated, "updated"}, {voice.Unchanged, "already kept"},
	} {
		if n := len(ids[k.kind]); n > 0 {
			did = append(did, fmt.Sprintf("%d %s: %s", n, k.words, strings.Join(ids[k.kind], ", ")))
		}
	}
	if len(did) == 0 {
		did = append(did, "no voices sent")
	}

	var buf strings.Builder
	fmt.Fprintf(&buf, "Saved on %q. %s.\n", res.Feature, strings.Join(did, "; "))
	for _, m := range moved {
		fmt.Fprintf(&buf, "%s\n", m)
	}
	fmt.Fprintf(&buf, "It now has %s.\n", voice.Count(res.Total, res.Open))
	switch {
	case res.Searched == "":
		buf.WriteString("Last searched: never recorded. Send searched_on once you have searched Slack and Linear for this feature.\n")
	case call.SearchedOn != "" && strings.TrimSpace(call.SearchedOn) != res.Searched:
		fmt.Fprintf(&buf, "Last searched: still %s, which is later than the date you sent.\n", res.Searched)
	default:
		fmt.Fprintf(&buf, "Last searched: %s.\n", res.Searched)
	}
	if !res.HasMap {
		buf.WriteString("There is no feature map by this name yet; saving one under it with record_feature ties the two together.\n")
	}
	return buf.String()
}

// handleVoices reads one feature's voices.
func handleVoices(args map[string]json.RawMessage, id json.RawMessage, root string, logger *EventLogger) {
	feature, err := stringArg(args, "feature")
	if err != nil {
		sendError(id, err.Error())
		return
	}
	store, err := voice.Load(root)
	if err != nil {
		sendError(id, fmt.Sprintf("Could not read the voices: %v", err))
		return
	}

	// Without the maps' names the voices can still be read; only the advice
	// about names is lost.
	maps, mapsErr := mapNames(root)
	text, shown := store.Answer(feature, maps, mapsErr == nil, maxClosedVoices)

	logger.Log(Event{
		Tool:          "voices",
		Name:          feature,
		Matches:       shown,
		ResponseChars: len(text),
	})
	sendText(id, text)
}

// voicesLine is what touchpoints adds to the map of a feature that has
// voices, and "" for one that has none. A voices file that cannot be read
// adds nothing: the map is the answer, and the voices tool and `rts doctor`
// report the file.
func voicesLine(root, feature string) string {
	store, err := voice.Load(root)
	if err != nil {
		return ""
	}
	f := store.Find(feature)
	if f == nil || len(f.Voices) == 0 {
		return ""
	}
	return fmt.Sprintf("\n%s: what colleagues said after using this feature. Call voices with its name to read them.\n", voice.Count(f.Counts()))
}

// mapNames lists the project's feature maps, none when it has no graph.
func mapNames(root string) ([]string, error) {
	db, err := graph.OpenExisting(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return graph.Names(db)
}

// voiceEntries reads the voices argument. A field RTS does not know is an
// error and not skipped: what a session thought it had saved would be gone.
func voiceEntries(raw json.RawMessage) ([]voice.Entry, error) {
	if raw == nil {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf(`"voices" must be an array of {"who", "date", "paraphrase", "link"} objects: %v`, err)
	}

	entries := make([]voice.Entry, len(items))
	var bad []string
	for i, item := range items {
		dec := json.NewDecoder(bytes.NewReader(item))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&entries[i]); err != nil {
			bad = append(bad, fmt.Sprintf("voice %d: %v", i+1, err))
		}
	}
	if len(bad) > 0 {
		return nil, errors.New(strings.Join(bad, "\n  - "))
	}
	return entries, nil
}

// optionalString is stringArg for an argument that may be left out.
func optionalString(args map[string]json.RawMessage, key string) (string, error) {
	if _, ok := args[key]; !ok {
		return "", nil
	}
	return stringArg(args, key)
}

func boolArg(args map[string]json.RawMessage, key string) (bool, error) {
	raw, ok := args[key]
	if !ok {
		return false, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, fmt.Errorf("argument %q must be true or false: %v", key, err)
	}
	return b, nil
}
