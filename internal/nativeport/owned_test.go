// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package nativeport

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

const (
	ownedID = "aaaa1111-2222-3333-4444-555566667777"
	otherID = "bbbb1111-2222-3333-4444-555566667777"
)

// claudeHome is a Claude Code directory holding two full sessions and the
// files they share.
func claudeHome(t *testing.T) (string, Source) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "moved-claude")
	for _, id := range []string{ownedID, otherID} {
		for _, p := range []string{
			"projects/-w/" + id + ".jsonl",
			"projects/-w/" + id + "/subagents/agent-1.jsonl",
			"projects/-w/" + id + "/tool-results/a.txt",
			"uploads/" + id + "/1.png",
			"plans/some-words-" + id + ".md",
		} {
			put(t, filepath.Join(root, p), []byte(p))
		}
		if err := os.MkdirAll(filepath.Join(root, "session-env", id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"history.jsonl", "projects/-w/memory/m.md", "plans/mine.md"} {
		put(t, filepath.Join(root, p), []byte(p))
	}
	return root, Source{Harness: "claude-code", NativeID: ownedID, Path: filepath.Join(root, "projects/-w", ownedID+".jsonl")}
}

// tree is every path under root with its content.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = ""
		if d.Type().IsRegular() {
			b, err := os.ReadFile(p)
			out[rel] = string(b)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestClaudeRemoveTakesOnlyItsOwnFiles(t *testing.T) {
	root, s := claudeHome(t)
	before := tree(t, root)
	o, err := FilesOf("jsonl-claude", s)
	if err != nil {
		t.Fatal(err)
	}
	if o.Root != root || len(o.Items) != 5 || o.Items[4].Rel != "projects/-w/"+ownedID+".jsonl" {
		t.Fatalf("owned = %+v", o)
	}
	if o.Items[0].Files != 2 || !o.Items[0].Dir || len(o.Notes) == 0 {
		t.Fatalf("session directory = %+v, notes %v", o.Items[0], o.Notes)
	}
	if _, err := o.Remove(); err != nil {
		t.Fatal(err)
	}
	after := tree(t, root)
	for p, body := range before {
		got, there := after[p]
		mine := filepath.Base(p) != "" && containsID(p, ownedID)
		if mine && there {
			t.Errorf("%s was left", p)
		}
		if !mine && (!there || got != body) {
			t.Errorf("%s was touched", p)
		}
	}
}

func containsID(p, id string) bool {
	for i := 0; i+len(id) <= len(p); i++ {
		if p[i:i+len(id)] == id {
			return true
		}
	}
	return false
}

func TestRemoveRefusesChangedFiles(t *testing.T) {
	for name, change := range map[string]func(root string) error{
		"transcript grew": func(r string) error {
			return os.WriteFile(filepath.Join(r, "projects/-w", ownedID+".jsonl"), []byte("more"), 0o600)
		},
		"file added": func(r string) error {
			return os.WriteFile(filepath.Join(r, "projects/-w", ownedID, "tool-results/b.txt"), nil, 0o600)
		},
		"file gone": func(r string) error { return os.Remove(filepath.Join(r, "plans/some-words-"+ownedID+".md")) },
	} {
		t.Run(name, func(t *testing.T) {
			root, s := claudeHome(t)
			o, err := FilesOf("jsonl-claude", s)
			if err != nil {
				t.Fatal(err)
			}
			if err := change(root); err != nil {
				t.Fatal(err)
			}
			before := len(tree(t, root))
			if _, err := o.Remove(); !errors.Is(err, ErrOwnedChanged) {
				t.Fatalf("err = %v", err)
			}
			if len(tree(t, root)) != before {
				t.Fatal("something was removed")
			}
		})
	}
}

func TestOwnedRefusesLinks(t *testing.T) {
	for name, rel := range map[string]string{
		"session directory": "projects/-w/" + ownedID,
		"inside it":         "projects/-w/" + ownedID + "/tool-results",
		"uploads":           "uploads",
		"transcript":        "projects/-w/" + ownedID + ".jsonl",
	} {
		t.Run(name, func(t *testing.T) {
			root, s := claudeHome(t)
			p := filepath.Join(root, rel)
			away := filepath.Join(t.TempDir(), "away")
			if err := os.Rename(p, away); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(away, p); err != nil {
				t.Skip(err)
			}
			if o, err := FilesOf("jsonl-claude", s); err == nil {
				t.Fatalf("a link was accepted: %+v", o)
			}
		})
	}
}

func TestOwnedRefusesOtherNames(t *testing.T) {
	_, s := claudeHome(t)
	for _, id := range []string{"", "..", "a", otherID, "../" + ownedID} {
		bad := s
		bad.NativeID = id
		if _, err := FilesOf("jsonl-claude", bad); err == nil {
			t.Errorf("id %q was accepted", id)
		}
	}
	for _, f := range []string{"sqlite-goose", "jsonl-codex", "json-vscode", ""} {
		if _, err := FilesOf(f, s); err == nil {
			t.Errorf("format %q was accepted", f)
		}
	}
}

func TestPiRemove(t *testing.T) {
	root := t.TempDir()
	mine := put(t, filepath.Join(root, "--w--", "2026-09-08T22-31-00-000Z_"+ownedID+".jsonl"), []byte("a"))
	other := put(t, filepath.Join(root, "--w--", "2026-09-08T22-31-00-000Z_"+otherID+".jsonl"), []byte("b"))
	o, err := FilesOf("jsonl-pi", Source{NativeID: ownedID, Path: mine})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := o.Remove(); err != nil || n != 1 {
		t.Fatalf("freed %d, %v", n, err)
	}
	if _, err := os.Stat(mine); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the session was left")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal(err)
	}
}
