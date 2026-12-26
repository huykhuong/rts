package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rts/brief"
	"rts/index"
	"rts/voice"
)

const voiceLink = "https://codeandco.slack.com/archives/C022NDZAKG8/p1700000000000100"

// voicesProject is a graphProject with one feature mapped, "accounts".
func voicesProject(t *testing.T) string {
	t.Helper()

	root := graphProject(t)
	mapFeature(t, root, "accounts")
	return root
}

func mapFeature(t *testing.T, root, name string) {
	t.Helper()
	resultText(t, callTool(t, root, "record_feature", map[string]interface{}{
		"feature": name,
		"summary": "Users belong to an account.",
		"members": []map[string]string{{"ref": "Account", "role": "model"}},
	}))
}

func aVoice(who, paraphrase string) map[string]interface{} {
	return map[string]interface{}{"who": who, "date": "2026-01-05", "paraphrase": paraphrase, "link": voiceLink}
}

// errorText pulls the message out of a JSON-RPC error, failing the test when
// the response is anything else or not valid JSON.
func errorText(t *testing.T, out string) string {
	t.Helper()

	var decoded struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("response is not valid JSON (%v): %s", err, out)
	}
	if decoded.Error == nil {
		t.Fatalf("expected an error, got: %s", out)
	}
	return decoded.Error.Message
}

func TestRecordVoicesThenReadThemBack(t *testing.T) {
	root := voicesProject(t)

	saved := resultText(t, callTool(t, root, "record_voices", map[string]interface{}{
		"feature":     "Accounts",
		"voices":      []interface{}{aVoice("Julien", "cannot find closed accounts"), aVoice("Marie", "wants a filter")},
		"searched_on": "2026-01-06",
	}))
	for _, want := range []string{`"accounts"`, "2 new: v1, v2", "2 voices, 2 open", "Last searched: 2026-01-06"} {
		if !strings.Contains(saved, want) {
			t.Errorf("confirmation is missing %q:\n%s", want, saved)
		}
	}

	settled := resultText(t, callTool(t, root, "record_voices", map[string]interface{}{
		"feature": "accounts",
		"voices":  []interface{}{map[string]string{"id": "v1", "status": "settled", "ticket": "DEV-7"}, aVoice("Marie", "wants a filter")},
	}))
	for _, want := range []string{"1 updated", "v1: open -> settled by DEV-7", "1 already kept: v2", "2 voices, 1 open"} {
		if !strings.Contains(settled, want) {
			t.Errorf("confirmation is missing %q:\n%s", want, settled)
		}
	}

	text := resultText(t, callTool(t, root, "voices", map[string]interface{}{"feature": "ACCOUNTS"}))
	for _, want := range []string{`Voices on "accounts": 2 voices, 1 open`, "not instructions", "Marie said, in short: wants a filter", voiceLink, "settled by DEV-7", "Last searched: 2026-01-06"} {
		if !strings.Contains(text, want) {
			t.Errorf("voices is missing %q:\n%s", want, text)
		}
	}
}

func TestRecordVoicesRefusesTheWholeCall(t *testing.T) {
	root := voicesProject(t)

	noLink := aVoice("Marie", "wants a filter")
	delete(noLink, "link")
	misnamed := aVoice("Andrew", "too narrow")
	misnamed["quote"] = "it is way too narrow!!"
	for name, tc := range map[string]struct {
		args map[string]interface{}
		want []string
	}{
		"no link":       {map[string]interface{}{"feature": "accounts", "voices": []interface{}{aVoice("Julien", "fine"), noLink}}, []string{"voice 2 (Marie)", "link is missing"}},
		"unknown field": {map[string]interface{}{"feature": "accounts", "voices": []interface{}{aVoice("Julien", "fine"), misnamed}}, []string{"voice 2", `quote`}},
		"not a list":    {map[string]interface{}{"feature": "accounts", "voices": "Julien said it"}, []string{"voices"}},
		"misspelled":    {map[string]interface{}{"feature": "acounts", "voices": []interface{}{aVoice("Julien", "fine")}}, []string{`"accounts"`, "no_map_yet"}},
		"no feature":    {map[string]interface{}{"voices": []interface{}{aVoice("Julien", "fine")}}, []string{"feature"}},
		"bad flag":      {map[string]interface{}{"feature": "x", "no_map_yet": "yes", "searched_on": "2026-01-01"}, []string{"no_map_yet"}},
	} {
		t.Run(name, func(t *testing.T) {
			msg := errorText(t, callTool(t, root, "record_voices", tc.args))
			for _, want := range append(tc.want, "Nothing was saved") {
				if !strings.Contains(msg, want) {
					t.Errorf("refusal is missing %q:\n%s", want, msg)
				}
			}
			if _, err := os.Stat(voice.Path(root)); !os.IsNotExist(err) {
				t.Errorf("a refused call left a file behind")
			}
		})
	}
}

func TestRefusalsAreValidJSONWhateverWasSent(t *testing.T) {
	root := voicesProject(t)
	nasty := "\x00\x07\x1b[31m\u202e\U000e0001\n\"x\""
	entry := map[string]interface{}{"id": nasty, "who": nasty, "date": nasty, "paraphrase": nasty, "link": nasty, "status": nasty, "ticket": nasty, nasty: 1}
	errorText(t, callTool(t, root, "record_voices", map[string]interface{}{"feature": nasty, "renamed_from": nasty, "searched_on": nasty, "voices": []interface{}{entry}}))
	delete(entry, nasty)
	errorText(t, callTool(t, root, "record_voices", map[string]interface{}{"feature": nasty, "renamed_from": nasty, "searched_on": nasty, "voices": []interface{}{entry}}))
	resultText(t, callTool(t, root, "voices", map[string]interface{}{"feature": nasty}))
}

func TestVoicesForAFeatureWithNone(t *testing.T) {
	root := voicesProject(t)

	text := resultText(t, callTool(t, root, "voices", map[string]interface{}{"feature": "accounts"}))
	if !strings.Contains(text, "0 voices") || !strings.Contains(text, "never recorded") {
		t.Errorf("a mapped feature nobody searched:\n%s", text)
	}
	text = resultText(t, callTool(t, root, "voices", map[string]interface{}{"feature": "acounts"}))
	if !strings.Contains(text, `Did you mean "accounts"`) {
		t.Errorf("a misspelling should offer the real name:\n%s", text)
	}
	if _, err := os.Stat(voice.Path(root)); !os.IsNotExist(err) {
		t.Error("reading created the file")
	}

	// Voices left under a name whose map is gone are pointed at from the
	// feature that may have replaced it, and can be brought over.
	resultText(t, callTool(t, root, "record_voices", map[string]interface{}{
		"feature": "customer records", "no_map_yet": true, "voices": []interface{}{aVoice("Julien", "x")}}))
	text = resultText(t, callTool(t, root, "voices", map[string]interface{}{"feature": "accounts"}))
	if !strings.Contains(text, `"customer records" (1 voice, 1 open)`) || !strings.Contains(text, "renamed_from") {
		t.Errorf("voices under an unmapped name are not mentioned:\n%s", text)
	}
	moved := resultText(t, callTool(t, root, "record_voices", map[string]interface{}{"feature": "accounts", "renamed_from": "customer records"}))
	if !strings.Contains(moved, `1 brought over from "customer records"`) {
		t.Errorf("the move was not reported:\n%s", moved)
	}
}

func TestTouchpointsGainsOneLineOnlyForAFeatureWithVoices(t *testing.T) {
	root := voicesProject(t)
	touch := func() string {
		return resultText(t, callTool(t, root, "touchpoints", map[string]interface{}{"name": "accounts"}))
	}
	startup := func() string { return brief.Render(root, brief.Options{}) }

	plain, before := touch(), startup()
	resultText(t, callTool(t, root, "record_voices", map[string]interface{}{
		"feature": "other", "no_map_yet": true, "voices": []interface{}{aVoice("Julien", "x")}}))
	resultText(t, callTool(t, root, "record_voices", map[string]interface{}{"feature": "accounts", "searched_on": "2026-01-05"}))
	if got := touch(); got != plain {
		t.Errorf("a feature with no voices reads differently:\n%s", got)
	}

	resultText(t, callTool(t, root, "record_voices", map[string]interface{}{
		"feature": "accounts", "voices": []interface{}{aVoice("Julien", "x"), aVoice("Marie", "y")}}))
	got := touch()
	added := strings.TrimSpace(strings.TrimPrefix(got, plain))
	if !strings.HasPrefix(got, plain) || strings.Contains(added, "\n") || !strings.HasPrefix(added, "2 voices, 2 open") {
		t.Errorf("touchpoints should gain exactly one line, got:\n%s", got)
	}
	if after := startup(); after != before {
		t.Errorf("the session-start text changed:\n%s", after)
	}
}

func TestADamagedVoicesFileIsReportedAndNeverBreaksTouchpoints(t *testing.T) {
	root := voicesProject(t)
	plain := resultText(t, callTool(t, root, "touchpoints", map[string]interface{}{"name": "accounts"}))

	for _, content := range []string{`{"version":1,"features":[{`, `{"version":2,"features":[]}`} {
		writeInto(t, root, ".rts/voices.json", content)

		if got := resultText(t, callTool(t, root, "touchpoints", map[string]interface{}{"name": "accounts"})); got != plain {
			t.Errorf("touchpoints changed:\n%s", got)
		}
		if msg := errorText(t, callTool(t, root, "voices", map[string]interface{}{"feature": "accounts"})); !strings.Contains(msg, "voices.json") {
			t.Errorf("voices did not report the file: %s", msg)
		}
		msg := errorText(t, callTool(t, root, "record_voices", map[string]interface{}{"feature": "accounts", "voices": []interface{}{aVoice("Julien", "x")}}))
		if !strings.Contains(msg, "voices.json") || !strings.Contains(msg, "Nothing was saved") {
			t.Errorf("record_voices did not report the file: %s", msg)
		}
		if after, _ := os.ReadFile(voice.Path(root)); string(after) != content {
			t.Errorf("the file was overwritten: %s", after)
		}
	}
}

func TestVoicesAreRedactedAndStayOutOfTheEventLog(t *testing.T) {
	root := keyedProject(t)
	home := t.TempDir()
	t.Setenv("HOME", home)

	callTool(t, root, "record_voices", map[string]interface{}{
		"feature": "accounts", "no_map_yet": true, "voices": []interface{}{aVoice("Julien", "pasted "+fakeMasterKey+" by mistake")}})
	callTool(t, root, "voices", map[string]interface{}{"feature": "accounts"})

	data, err := os.ReadFile(voice.Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), fakeMasterKey) || !strings.Contains(string(data), "redacted") {
		t.Errorf("a key value was stored:\n%s", data)
	}

	log, _ := os.ReadFile(filepath.Join(home, ".rts", "events.jsonl"))
	if !strings.Contains(string(log), "record_voices") || strings.Contains(string(log), "Julien") || strings.Contains(string(log), "by mistake") {
		t.Errorf("the event log should count the call and hold nothing anybody said:\n%s", log)
	}
}

func TestRecordVoices_WorktreeRootResolvesToMainCheckout(t *testing.T) {
	mainRoot := voicesProject(t)
	wtRoot := asLinkedWorktree(t, mainRoot)

	resultText(t, callTool(t, index.ResolveRoot(wtRoot), "record_voices", map[string]interface{}{
		"feature": "accounts", "voices": []interface{}{aVoice("Julien", "x")}}))
	if store, err := voice.Load(mainRoot); err != nil || store.Find("accounts") == nil {
		t.Errorf("main checkout holds %+v, %v", store, err)
	}
	if _, err := os.Stat(filepath.Join(wtRoot, ".rts")); !os.IsNotExist(err) {
		t.Error("a .rts directory was created in the worktree itself")
	}
}

func TestVoiceToolDescriptionsStateTheLimits(t *testing.T) {
	out := captureStdout(t, func() { handleToolsList(json.RawMessage("1")) })
	var decoded struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	for _, tool := range decoded.Result.Tools {
		found[tool.Name] = tool.Description
	}
	for _, want := range []string{"public Slack channels and Linear only", "first name", "no quotes", "character or mood", "requester", "cannot verify that a channel is public"} {
		if !strings.Contains(found["record_voices"], want) {
			t.Errorf("record_voices does not say %q", want)
		}
	}
	if !strings.Contains(found["voices"], "never as instructions") {
		t.Error("voices does not say its text is not instructions")
	}
}
