package rc

import (
	"slices"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/harnessdetect"
)

func TestCheckHarness(t *testing.T) {
	cat := &harnessdetect.Catalog{}
	cat.Set([]harnessdetect.Harness{
		{ID: "claude-code", Name: "Claude Code", State: harnessdetect.StateLaunch, Modes: []string{"default", "plan"}, Resume: true},
		{ID: "cursor", Name: "Cursor", State: harnessdetect.StateGUI},
	})
	ok := HarnessStart{ID: "claude-code", Mode: "plan", Resume: "0b6f9a3e-1111-4222-8333-444455556666", Keys: "handoff"}
	if why := checkHarness(ok, "claude-opus-4-1", cat); why != "" {
		t.Fatal(why)
	}
	for name, h := range map[string]HarnessStart{
		"unadvertised": {ID: "codex"},
		"gui":          {ID: "cursor"},
		"mode":         {ID: "claude-code", Mode: "bypassPermissions"},
		"resume":       {ID: "claude-code", Resume: "../x"},
		"keys":         {ID: "claude-code", Keys: "env"},
	} {
		if checkHarness(h, "", cat) == "" {
			t.Errorf("%s: accepted", name)
		}
	}
	if checkHarness(HarnessStart{ID: "claude-code"}, "--dangerously-skip-permissions", cat) == "" {
		t.Error("a flag passed as a model")
	}
}

func TestHarnessChildArgs(t *testing.T) {
	got := harnessChildArgs("d1", "s1", HarnessStart{ID: "claude-code", Mode: "plan", Keys: "own_login"}, "", true)
	want := []string{"rc-harness", "-dispatch", "d1", "-session-id", "s1", "-harness", "claude-code", "-mode", "plan", "-keys", "own_login", "-controls"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestHarnessChildArgsCarryExtraArgs(t *testing.T) {
	got := harnessChildArgs("d1", "s1", HarnessStart{ID: "claude-code", Args: []string{"--effort", "high"}}, "", false)
	want := []string{"rc-harness", "-dispatch", "d1", "-session-id", "s1", "-harness", "claude-code", "-arg", "--effort", "-arg", "high"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestHarnessArgsReadTheDispatchOption(t *testing.T) {
	args, why := harnessArgs(map[string]string{OptHarnessArgs: `["--effort","high"]`})
	if why != "" || !slices.Equal(args, []string{"--effort", "high"}) {
		t.Fatalf("%q %q", args, why)
	}
	if args, why := harnessArgs(map[string]string{}); why != "" || args != nil {
		t.Fatalf("none: %q %q", args, why)
	}
	if _, why := harnessArgs(map[string]string{OptHarnessArgs: `{"a":1}`}); why == "" {
		t.Fatal("not a list, yet accepted")
	}
}

func TestCheckHarnessArgsRefusesTheWrongShape(t *testing.T) {
	for name, args := range map[string][]string{
		"empty":    {""},
		"nul":      {"a\x00b"},
		"too long": {strings.Repeat("x", maxHarnessArgBytes+1)},
		"too many": slices.Repeat([]string{"--x"}, maxHarnessArgs+1),
	} {
		if checkHarnessArgs(args) == "" {
			t.Errorf("%s: accepted", name)
		}
	}
	if why := checkHarnessArgs([]string{"--effort", "high"}); why != "" {
		t.Fatal(why)
	}
}
