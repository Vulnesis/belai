package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/harness"
)

func TestCheckProfile(t *testing.T) {
	env := Env{Own: map[string][]string{"cc": {"ANTHROPIC_API_KEY", "CLAUDE_CODE_*"}}, Services: []string{"OPENAI_API_KEY"}}
	pty := func(conf, min string, grant ...string) *harness.Launch {
		return &harness.Launch{Tier: harness.TierPTY, Conf: conf, Bins: []string{"x"}, Argv: []string{"{bin}"}, MinVersion: min, GrantEnv: grant}
	}
	ok := map[string]*harness.Launch{
		"own":      pty(harness.ConfHost, "1.0", "ANTHROPIC_API_KEY"),
		"prefix":   pty(harness.ConfHost, "1.0", "CLAUDE_CODE_TOKEN"),
		"service":  pty(harness.ConfHost, "1.0", "OPENAI_API_KEY"),
		"docs":     pty(harness.ConfDocs, ""),
		"no grant": pty(harness.ConfHost, "1.0"),
	}
	for name, l := range ok {
		if err := checkProfile("cc", l, env); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]*harness.Launch{
		"no pin":       pty(harness.ConfHost, ""),
		"unrecorded":   pty(harness.ConfHost, "1.0", "AUGMENT_SESSION_AUTH"),
		"other's own":  pty(harness.ConfHost, "1.0", "CODEX_KEY"),
		"bare star":    pty(harness.ConfDocs, "", "STAR"),
		"not a prefix": pty(harness.ConfHost, "1.0", "CLAUDE_CODEX"),
	}
	env.Own["other"] = []string{"CODEX_*", "*"}
	for name, l := range bad {
		if err := checkProfile("cc", l, env); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
}

// Every T2 harness has a PTY launch profile in launch.json, and every
// profile there validates.
func TestTier2HaveProfiles(t *testing.T) {
	raw, err := os.ReadFile("launch.json")
	if err != nil {
		t.Fatal(err)
	}
	var profiles map[string]*harness.Launch
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&profiles); err != nil {
		t.Fatal(err)
	}
	var hs []harness.Harness
	for id, l := range profiles {
		if err := l.Validate(); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		hs = append(hs, harness.Harness{ID: id, Launch: l})
	}
	if missing := missingTier2(hs); len(missing) > 0 {
		t.Fatalf("T2 harnesses with no PTY launch profile: %s", strings.Join(missing, ", "))
	}
	if got := TierCounts(hs); !strings.Contains(got, "T2 41 (0 without a profile)") {
		t.Fatalf("counts %q", got)
	}
	// The generator's own rule set holds the missing ones.
	if m := missingTier2([]harness.Harness{{ID: "kode"}}); len(m) != len(tier2) {
		t.Fatalf("missing %d of %d with no profiles", len(m), len(tier2))
	}
}
