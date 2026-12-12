// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package rc

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/harnessdetect"
	"github.com/vulnesis/belai/internal/nativelive"
	"github.com/vulnesis/belai/internal/session"
)

func TestCheckNativeMigrate(t *testing.T) {
	key := strings.Repeat("ab", 32)
	for name, c := range map[string]struct {
		action, target, mode string
		ok                   bool
	}{
		"history":        {"migrate", "codex", "history", true},
		"summary":        {"migrate", "belai", "summary", true},
		"no mode":        {"migrate", "codex", "", false},
		"unknown mode":   {"migrate", "codex", "all", false},
		"no target":      {"migrate", "", "history", false},
		"mode elsewhere": {"resume", "", "history", false},
	} {
		fd := &nodev1.Dispatch{NativeAdopt: c.action, NativeKey: key, Harness: c.target, Options: map[string]string{"migrate_mode": c.mode}}
		if why := checkFactoryExtras(fd, "session"); (why == "") != c.ok {
			t.Errorf("%s: %q", name, why)
		}
		if why := checkFactoryOptions(dispatchOptions(fd), false); why != "" {
			t.Errorf("%s: options: %s", name, why)
		}
	}
}

// A stopped session is converted into the target's store under a new id and
// continued; the source is left byte for byte, and a target that does not start
// leaves no copy.
func TestNativeMigrate(t *testing.T) {
	proj, _ := Normalize(t.TempDir())
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	src := claudeStore(t, home, proj)
	before, _ := os.ReadFile(src)
	d := nativeDaemon(t, nil, proj, home)
	d.o.Sessions = session.NewStoreAt(filepath.Join(home, "belai-sessions"))
	withCatalog(t,
		harnessdetect.Harness{ID: "claude-code", Name: "Claude Code", State: harnessdetect.StateLaunch, Resume: true},
		harnessdetect.Harness{ID: "codex", Name: "Codex", State: harnessdetect.StateLaunch, Resume: true},
		harnessdetect.Harness{ID: "aider", Name: "aider", State: harnessdetect.StateLaunch})
	if o := d.factoryAdvert(); !slices.Contains(o.DispatchFeatures, featureNativeMigrate) {
		t.Fatalf("advert = %v", o.DispatchFeatures)
	}
	key := nativelive.Key("claude-code", nsClaudeID, src)
	n := 0
	start := func(target, mode, prompt string) (string, string) {
		n++
		sid, _, why, _ := d.factoryStart(t.Context(), &nodev1.Dispatch{Id: "m-" + string(rune('a'+n)), Kind: "session", NativeAdopt: "migrate",
			NativeKey: key, Harness: target, Prompt: prompt, Options: map[string]string{"migrate_mode": mode}}, nil)
		return sid, why
	}
	copies := func() []string {
		got, _ := filepath.Glob(filepath.Join(home, ".codex/sessions/*/*/*/*.jsonl"))
		return got
	}
	stored := func() []string {
		got, _ := filepath.Glob(filepath.Join(home, "belai-sessions/*/*.jsonl"))
		return got
	}

	// Written just now, it may still be running: the list is made again first.
	if _, why := start("codex", "history", ""); !strings.Contains(why, "may still be running") {
		t.Errorf("fresh: %q", why)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(src, old, old); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ target, mode, want string }{
		"same harness": {"claude-code", "history", "already in this harness"},
		"not offered":  {"pi", "history", "does not offer that harness"},
		"no writer":    {"aider", "history", "use a summary handoff"},
	} {
		if sid, why := start(c.target, c.mode, ""); sid != "" || !strings.Contains(why, c.want) {
			t.Errorf("%s: %q %q", name, sid, why)
		}
	}

	sid, why := start("codex", "history", "")
	if why != "" || sid == "" || len(copies()) != 1 {
		t.Fatalf("codex: %q %q, %d copies", sid, why, len(copies()))
	}
	if b, _ := os.ReadFile(copies()[0]); !strings.Contains(string(b), "fix it") || !strings.Contains(string(b), "moved here from Claude Code") || strings.Contains(string(b), nsClaudeID) {
		t.Errorf("converted = %s", b)
	}

	// A summary writes nothing: the hand-over is the new session's prompt.
	asked := ""
	d.o.Summarise = func(_ context.Context, excerpt string) string { asked = excerpt; return "## Goal\nx" }
	if sid, why := start("codex", "summary", "go on"); why != "" || sid == "" || !strings.Contains(asked, "User: fix it") || len(copies()) != 1 {
		t.Errorf("summary: %q %q, asked %q, %d copies", sid, why, asked, len(copies()))
	}

	// The session refuses options it does not know, so the migration's own stay here.
	spawn, child := d.o.Start, Child{}
	d.o.Start = func(c Child) (int, func() error, error) { child = c; return spawn(c) }
	if sid, why := start(targetBelai, "history", ""); why != "" || sid == "" || len(stored()) != 1 {
		t.Errorf("belai: %q %q, %d stored", sid, why, len(stored()))
	}
	if child.Resume == "" || len(child.Options) != 0 {
		t.Errorf("belai: resumes %q with options %v", child.Resume, child.Options)
	}

	// At the session cap nothing starts, and the copies are taken back.
	d.wg.Wait()
	d.o.Max = 0
	for _, target := range []string{"codex", targetBelai} {
		if sid, why := start(target, "history", ""); sid != "" || !strings.Contains(why, "already running") {
			t.Errorf("%s at the cap: %q %q", target, sid, why)
		}
	}
	if len(copies()) != 1 || len(stored()) != 1 {
		t.Errorf("copies left behind: %d in codex, %d in belai", len(copies())-1, len(stored())-1)
	}
	if after, _ := os.ReadFile(src); string(after) != string(before) {
		t.Error("the source was changed")
	}
}
