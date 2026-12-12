// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package nativeconv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/nativeport"
)

func TestPlaceAndUndo(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	n := New{Title: "T", Cwd: cwd, Now: now, Messages: []Message{{Role: "user", Text: "hi", At: now}, {Role: "assistant", Text: "yo", At: now}}}
	count := func() (files int) {
		_ = filepath.Walk(home, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() && filepath.Base(p) != "session_index.jsonl" {
				files++
			}
			return nil
		})
		return files
	}
	for _, f := range []string{"jsonl-claude", "jsonl-codex", "jsonl-pi"} {
		id, undo, err := n.Place(t.Context(), f, home, nativeport.Options{})
		if err != nil || id == "" || count() != 1 {
			t.Fatalf("%s: %q %v, %d files", f, id, err, count())
		}
		if err := undo(t.Context()); err != nil || count() != 0 {
			t.Errorf("%s undo: %v, %d files", f, err, count())
		}
	}
	if Writable("md-aider") || !Writable("sqlite-goose") {
		t.Error("Writable")
	}
}

// goose and opencode import the session themselves.
func TestPlaceThroughTheHarness(t *testing.T) {
	n := New{Title: "T", Cwd: t.TempDir(), Now: now, Messages: []Message{{Role: "user", Text: "hi", At: now}}}
	stub := func(body string) (nativeport.Options, string) {
		dir := t.TempDir()
		log, bin := filepath.Join(dir, "log"), filepath.Join(dir, "prog")
		script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nfor last; do :; done\n" + body + "\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return nativeport.Options{LookPath: func(string) (string, error) { return bin, nil }}, log
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	o, log := stub(`case "$2" in import) grep -q '"text":"hi"' "$last" && echo "Imported session: $(basename "$last" .json)";; esac`)
	id, undo, err := n.Place(t.Context(), "sqlite-opencode", "/h", o)
	if err != nil || !strings.HasPrefix(id, "ses_") {
		t.Fatalf("opencode: %q %v", id, err)
	}
	if err := undo(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(read(log)), "\n")
	if len(got) != 2 || !strings.HasPrefix(got[0], "session import --standalone --directory "+n.Cwd+" ") || got[1] != "session delete --standalone "+id {
		t.Errorf("ran %q", got)
	}
	if _, err := os.Stat(got[0][strings.LastIndex(got[0], " ")+1:]); err == nil {
		t.Error("the import file was left behind")
	}

	o, _ = stub(`grep -q '"type":"session"' "$last" && printf 'Detected format: Pi\nSession imported:\n20261207_1 - hi\n'`)
	if id, _, err := n.Place(t.Context(), "sqlite-goose", "/h", o); err != nil || id != "20261207_1" {
		t.Errorf("goose: %q %v", id, err)
	}
	for _, body := range []string{"echo no such command >&2; exit 2", "echo done"} {
		o, _ = stub(body)
		for _, f := range []string{"sqlite-goose", "sqlite-opencode"} {
			if _, _, err := n.Place(t.Context(), f, "/h", o); err == nil {
				t.Errorf("%s: %q was taken as an import", f, body)
			}
		}
	}
}
