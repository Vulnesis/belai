// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package nativeport

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sideID = "aaaa1111-2222-3333-4444-555566667777"

func contents(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(root, p)
			out[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestClaudeSidecarsTravel(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	src, home, cwd := t.TempDir(), t.TempDir(), t.TempDir()
	root := filepath.Join(src, ".claude")
	slug := filepath.Join(root, "projects/-home-u-proj-belai")
	file := put(t, filepath.Join(slug, sideID+".jsonl"), fixture(t, "claude.jsonl"))
	put(t, filepath.Join(slug, sideID, "subagents/agent-1.jsonl"), []byte(`{"cwd":"`+srcCwd+`"}`+"\n"))
	put(t, filepath.Join(slug, sideID, "tool-results/r1.txt"), []byte("big"))
	put(t, filepath.Join(root, "session-env", sideID, "env.sh"), []byte("A=1"))
	put(t, filepath.Join(root, "uploads", sideID, "a.png"), []byte("png"))
	put(t, filepath.Join(root, "plans/plan-"+sideID+".md"), []byte("plan"))
	put(t, filepath.Join(root, "plans/other.md"), []byte("not its own"))

	s := Source{Harness: "claude-code", NativeID: sideID, Path: file, Cwd: srcCwd}
	d, _ := For("jsonl-claude")
	p, err := d.Export(t.Context(), s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p, err = AddSidecars(p, s); err != nil || len(p.Files) != 2 {
		t.Fatalf("%d files, %v", len(p.Files), err)
	}
	if err := p.Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Import(t.Context(), p, Target{Home: home, Cwd: cwd}, Options{}); err != nil {
		t.Fatal(err)
	}
	got := contents(t, filepath.Join(home, ".claude"))
	at := "projects/" + filepath.Base(ClaudeDir(home, cwd)) + "/"
	for rel, want := range map[string]string{
		at + sideID + "/subagents/agent-1.jsonl": `{"cwd":"` + cwd + `"}` + "\n",
		at + sideID + "/tool-results/r1.txt":     "big",
		"session-env/" + sideID + "/env.sh":      "A=1",
		"uploads/" + sideID + "/a.png":           "png",
		"plans/plan-" + sideID + ".md":           "plan",
	} {
		if got[rel] != want {
			t.Errorf("%s = %q, want %q", rel, got[rel], want)
		}
	}
	if len(got) != 6 || got[at+sideID+".jsonl"] == "" {
		t.Errorf("imported %d files", len(got))
	}

	// A file the target already has otherwise fails the import whole.
	busy := t.TempDir()
	put(t, filepath.Join(busy, ".claude/uploads", sideID, "a.png"), []byte("mine"))
	if _, err := d.Import(t.Context(), p, Target{Home: busy, Cwd: cwd}, Options{}); err == nil {
		t.Error("a clash was imported")
	}
	if left := contents(t, busy); len(left) != 1 || left[".claude/uploads/"+sideID+"/a.png"] != "mine" {
		t.Errorf("left %v", left)
	}

	// A session with nothing beside its transcript carries an empty archive.
	lone := Source{Harness: "claude-code", NativeID: sideID, Cwd: srcCwd,
		Path: put(t, filepath.Join(t.TempDir(), "projects/x", sideID+".jsonl"), fixture(t, "claude.jsonl"))}
	p, _ = d.Export(t.Context(), lone, Options{})
	if p, err = AddSidecars(p, lone); err != nil || len(p.Files) != 2 {
		t.Errorf("lone: %d files, %v", len(p.Files), err)
	}
	if _, err := d.Import(t.Context(), p, Target{Home: t.TempDir(), Cwd: cwd}, Options{}); err != nil {
		t.Error(err)
	}
}

// An archive from another host writes nothing unless every entry fits.
func TestHostileSidecars(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	d, _ := For("jsonl-claude")
	for name, h := range map[string]tar.Header{
		"parent":          {Name: "session/../../../x"},
		"absolute":        {Name: "/etc/x"},
		"absolute inside": {Name: "session//etc/x"},
		"backslash":       {Name: `session/..\x`},
		"other kind":      {Name: "settings/x.json"},
		"top level":       {Name: "settings.json"},
		"other plan":      {Name: "plans/other.md"},
		"nested plan":     {Name: "plans/x/" + sideID + ".md"},
		"symlink":         {Name: "session/l", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		"hard link":       {Name: "session/l", Typeflag: tar.TypeLink, Linkname: "session/ok"},
		"directory":       {Name: "session/d/", Typeflag: tar.TypeDir},
		"device":          {Name: "session/d", Typeflag: tar.TypeChar},
		"twice":           {Name: "session/ok"},
	} {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		for _, e := range []tar.Header{{Name: "session/ok", Typeflag: tar.TypeReg}, h} {
			if err := w.WriteHeader(&e); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		w.Close()
		home := t.TempDir()
		p := Payload{Format: "jsonl-claude", Harness: "claude-code", NativeID: sideID, SrcCwd: srcCwd,
			Files: []File{newFile(sideID+".jsonl", fixture(t, "claude.jsonl")), newFile(SidecarsName, b.Bytes())}}
		if _, err := d.Import(t.Context(), p, Target{Home: home, Cwd: t.TempDir()}, Options{}); err == nil {
			t.Errorf("%s was imported", name)
		}
		if left := contents(t, home); len(left) > 0 {
			t.Errorf("%s wrote %v", name, left)
		}
	}
	p := Payload{Format: "jsonl-claude", NativeID: sideID, SrcCwd: srcCwd,
		Files: []File{newFile(sideID+".jsonl", nil), newFile(SidecarsName, []byte(strings.Repeat("x", 600)))}}
	if _, err := d.Import(t.Context(), p, Target{Home: t.TempDir(), Cwd: t.TempDir()}, Options{}); err == nil {
		t.Error("a damaged archive was imported")
	}
}
