package rc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/harnessdetect"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// The website names a harness start with these JSON fields; a daemon that
// lists FeatureHarness reads them.
func TestDispatchWebHarnessFields(t *testing.T) {
	var d sessionsync.Dispatch
	body := `{"id":"d1","kind":"start","cwd":"/w","harness":"codex","harnessMode":"plan","harnessResume":"0b6f9a3e-1111-4222-8333-444455556666","harnessKeys":"handoff"}`
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatal(err)
	}
	if d.Harness != "codex" || d.HarnessMode != "plan" || d.HarnessResume == "" || d.HarnessKeys != "handoff" {
		t.Fatalf("got %+v", d)
	}
	if why := checkWebHarness(d); why != "" {
		t.Fatal(why)
	}
}

func TestCheckWebHarness(t *testing.T) {
	base := sessionsync.Dispatch{Kind: "start", Harness: "codex"}
	with := func(f func(*sessionsync.Dispatch)) sessionsync.Dispatch {
		d := base
		f(&d)
		return d
	}
	for name, d := range map[string]sessionsync.Dispatch{
		"mode without harness":   {Kind: "start", HarnessMode: "plan"},
		"resume without harness": {Kind: "start", HarnessResume: "abc"},
		"keys without harness":   {Kind: "start", HarnessKeys: "handoff"},
		"worker":                 with(func(d *sessionsync.Dispatch) { d.Kind = "worker" }),
		"belai resume":           with(func(d *sessionsync.Dispatch) { d.Resume = "s1" }),
		"attachments":            with(func(d *sessionsync.Dispatch) { d.Refs = []sessionsync.AttachmentRef{{Name: "a.txt"}} }),
		"branch":                 with(func(d *sessionsync.Dispatch) { d.Branch = "main" }),
		"dirs":                   with(func(d *sessionsync.Dispatch) { d.Dirs = []string{"/x"} }),
		"profile":                with(func(d *sessionsync.Dispatch) { d.Profile = "reviewer" }),
		"provider":               with(func(d *sessionsync.Dispatch) { d.Provider = "openai" }),
		"belai mode":             with(func(d *sessionsync.Dispatch) { d.Mode = "plan" }),
		"always":                 with(func(d *sessionsync.Dispatch) { d.HarnessKeys = "always" }),
	} {
		if checkWebHarness(d) == "" {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, d := range map[string]sessionsync.Dispatch{
		"plain start": {Kind: "start"},
		"harness":     base,
		"own login":   with(func(d *sessionsync.Dispatch) { d.HarnessKeys = "own_login" }),
		"model":       with(func(d *sessionsync.Dispatch) { d.Model = "gpt-5" }),
	} {
		if why := checkWebHarness(d); why != "" {
			t.Errorf("%s: %s", name, why)
		}
	}
}

// Only what was detected as launchable is offered, with the names of the
// variables a key may be handed over in and never a path or a hash.
func TestWebHarnessList(t *testing.T) {
	got := webHarnessList([]harnessdetect.Harness{
		{ID: "claude-code", Name: "Claude Code", Version: "2.1.0\n\x1b[31m", State: harnessdetect.StateLaunch, Modes: []string{"default", "plan"},
			Resume: true, Conf: "H", AllowKeys: []string{"enter", "esc"}, Path: "/nix/store/x/bin/claude", VersionHash: "abc", Transcript: "claude-jsonl"},
		{ID: "cursor", Name: "Cursor", State: harnessdetect.StateGUI},
	})
	if len(got) != 1 || got[0].ID != "claude-code" || !got[0].Resume || !slices.Equal(got[0].Modes, []string{"default", "plan"}) {
		t.Fatalf("got %+v", got)
	}
	if !slices.Equal(got[0].AllowKeys, []string{"enter", "esc"}) {
		t.Errorf("allow keys: %v", got[0].AllowKeys)
	}
	if !slices.Contains(got[0].Keys, "ANTHROPIC_API_KEY") {
		t.Errorf("keys: %v", got[0].Keys)
	}
	b, _ := json.Marshal(got)
	for _, leak := range []string{"/nix/store", "abc", "\\u001b"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("advert carries %q: %s", leak, b)
		}
	}
}
