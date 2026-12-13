// nosec GOSEC-G304,GOSEC-G204 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built; tests run fixed programs (go, git, the built binaries) with argv

package nativeport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(b, []byte("\n")) {
		b = append(b, '\n')
	}
	return b
}

func put(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// roundTrip exports s and imports the payload, after a JSON round trip (the
// bundle's encoding) and its Check.
func roundTrip(t *testing.T, s Source, format string, dst Target, o Options) (Payload, Result, error) {
	t.Helper()
	d, err := For(format)
	if err != nil {
		t.Fatal(err)
	}
	p, err := d.Export(context.Background(), s, o)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var back Payload
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if err := back.Check(); err != nil {
		t.Fatalf("check: %v", err)
	}
	res, err := d.Import(context.Background(), back, dst, o)
	return back, res, err
}

const srcCwd = "/home/u/proj/belai"

func TestClaudeRoundTrip(t *testing.T) {
	src, dstHome, dstCwd := t.TempDir(), t.TempDir(), t.TempDir()
	path := put(t, filepath.Join(src, ".claude/projects/-home-u-proj-belai/aaaa1111-2222-3333-4444-555566667777.jsonl"), fixture(t, "claude.jsonl"))
	_, res, err := roundTrip(t, Source{Harness: "claude-code", NativeID: "aaaa1111-2222-3333-4444-555566667777", Path: path, Cwd: srcCwd},
		"jsonl-claude", Target{Home: dstHome, Cwd: dstCwd}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(ClaudeDir(dstHome, dstCwd), "aaaa1111-2222-3333-4444-555566667777.jsonl"); res.Path != want {
		t.Fatalf("path %s, want %s", res.Path, want)
	}
	got, _ := os.ReadFile(res.Path)
	if strings.Contains(string(got), srcCwd) || strings.Count(string(got), `"cwd":"`+dstCwd+`"`) != 2 {
		t.Fatalf("cwd not rewritten:\n%s", got)
	}
	if !strings.Contains(string(got), "SHA-256 integrity hash") {
		t.Fatal("content lost")
	}
	// A repeated import of the same session is accepted; another content is not.
	d, _ := For("jsonl-claude")
	p, _ := d.Export(context.Background(), Source{Harness: "claude-code", NativeID: "aaaa1111-2222-3333-4444-555566667777", Path: path, Cwd: srcCwd}, Options{})
	if _, err := d.Import(context.Background(), p, Target{Home: dstHome, Cwd: dstCwd}, Options{}); err != nil {
		t.Fatalf("repeat import: %v", err)
	}
	p.Files[0] = newFile(p.Files[0].Name, []byte("{}\n"))
	if _, err := d.Import(context.Background(), p, Target{Home: dstHome, Cwd: dstCwd}, Options{}); !errors.Is(err, ErrExists) {
		t.Fatalf("other content: %v", err)
	}
}

func TestCodexRoundTrip(t *testing.T) {
	codexNow = func() time.Time { return time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC) }
	defer func() { codexNow = time.Now }()
	src, dstHome, dstCwd := t.TempDir(), t.TempDir(), t.TempDir()
	name := "rollout-2026-09-08T22-31-00-bbbb1111-2222-3333-4444-555566667777.jsonl"
	path := put(t, filepath.Join(src, ".codex/sessions/2026/09/08", name), fixture(t, "codex.jsonl"))
	_, res, err := roundTrip(t, Source{Harness: "codex", NativeID: "bbbb1111-2222-3333-4444-555566667777", Path: path, Cwd: srcCwd, Title: "Find <the> nonce"},
		"jsonl-codex", Target{Home: dstHome, Cwd: dstCwd}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != filepath.Join(dstHome, ".codex/sessions/2026/09/08", name) {
		t.Fatal(res.Path)
	}
	got, _ := os.ReadFile(res.Path)
	first := strings.SplitN(string(got), "\n", 2)[0]
	if !strings.Contains(first, `"cwd":"`+dstCwd+`"`) || strings.Contains(string(got), srcCwd) {
		t.Fatalf("session_meta cwd not rewritten: %s", first)
	}
	idx, _ := os.ReadFile(filepath.Join(dstHome, ".codex/session_index.jsonl"))
	if !strings.Contains(string(idx), `"id":"bbbb1111-2222-3333-4444-555566667777"`) || !strings.Contains(string(idx), "Find <the> nonce") {
		t.Fatalf("index = %s", idx)
	}
}

func TestPiRoundTrip(t *testing.T) {
	src, dstHome, dstCwd := t.TempDir(), t.TempDir(), t.TempDir()
	name := "2026-09-08T22-31-00-000Z_cccc1111-2222-3333-4444-555566667777.jsonl"
	path := put(t, filepath.Join(src, ".pi/agent/sessions/--home-u-proj-belai--", name), fixture(t, "pi.jsonl"))
	_, res, err := roundTrip(t, Source{Harness: "pi", NativeID: "cccc1111-2222-3333-4444-555566667777", Path: path, Cwd: srcCwd},
		"jsonl-pi", Target{Home: dstHome, Cwd: dstCwd}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(res.Path) != PiDir(dstHome, realDir(dstCwd)) || !strings.HasPrefix(filepath.Base(filepath.Dir(res.Path)), "--") {
		t.Fatal(res.Path)
	}
	got, _ := os.ReadFile(res.Path)
	if strings.Contains(string(got), srcCwd) {
		t.Fatalf("cwd not rewritten: %s", got)
	}
	if PiDir("/h", "/home/chris") != "/h/.pi/agent/sessions/--home-chris--" {
		t.Fatal(PiDir("/h", "/home/chris"))
	}
}

// A payload from another host is checked before it is imported.
func TestPayloadCheck(t *testing.T) {
	good := Payload{Format: "jsonl-claude", NativeID: "abc", SrcCwd: "/x", Files: []File{newFile("abc.jsonl", []byte("{}"))}}
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Payload){
		"format":   func(p *Payload) { p.Format = "json-vscode" },
		"id":       func(p *Payload) { p.NativeID = "../x" },
		"cwd":      func(p *Payload) { p.SrcCwd = "rel" },
		"traverse": func(p *Payload) { p.Files[0].Name = "../abc.jsonl" },
		"dot":      func(p *Payload) { p.Files[0].Name = ".bashrc" },
		"sum":      func(p *Payload) { p.Files[0].Data = []byte("{ }") },
	} {
		p := good
		p.Files = []File{good.Files[0]}
		mut(&p)
		if p.Check() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, f := range []string{"json-vscode", "json-generic", "json-gemini", "md-aider", "nope"} {
		if ok, why := Teleportable(f); ok || why == "" {
			t.Errorf("%s: teleportable=%v why=%q", f, ok, why)
		}
	}
	if ok, _ := Teleportable("sqlite-goose"); !ok {
		t.Error("goose is teleportable")
	}
}

// ---- SQLite -------------------------------------------------------------

func sqlite3(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is not installed")
	}
	return bin
}

func buildDB(t *testing.T, bin, script, path string, extra string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, path)
	cmd.Stdin = strings.NewReader(string(fixture(t, script)) + extra)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", script, err, out)
	}
}

func query(t *testing.T, bin, db, q string) string {
	t.Helper()
	out, err := exec.Command(bin, db, q).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v %s", q, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A goose session imported into a store that already holds a session with
// its id: the session (and its thread) are remapped, every message follows,
// its directory is rebased, and the foreign keys hold.
func TestGooseRoundTrip(t *testing.T) {
	bin := sqlite3(t)
	src, dstHome, dstCwd := t.TempDir(), t.TempDir(), t.TempDir()
	srcDB := filepath.Join(src, ".local/share/goose/sessions/sessions.db")
	dstDB := filepath.Join(dstHome, ".local/share/goose/sessions/sessions.db")
	buildDB(t, bin, "goose.sql", srcDB, "")
	buildDB(t, bin, "goose.sql", dstDB, "")
	before := query(t, bin, dstDB, "SELECT count(*) FROM messages;")
	p, res, err := roundTrip(t, Source{Harness: "goose", NativeID: "20260905_1", Path: srcDB, Cwd: srcCwd},
		"sqlite-goose", Target{Home: dstHome, Cwd: dstCwd}, Options{SQLite: bin})
	if err != nil {
		t.Fatal(err)
	}
	if p.SchemaVersion != "10" {
		t.Errorf("schema version %q", p.SchemaVersion)
	}
	if res.NativeID == "20260905_1" || !strings.HasPrefix(res.NativeID, "20260905_1-") || res.Remapped != 2 {
		t.Fatalf("result = %+v", res)
	}
	if got := query(t, bin, dstDB, "SELECT count(*) FROM messages WHERE session_id = '"+res.NativeID+"';"); got != "2" {
		t.Errorf("messages for the import = %s", got)
	}
	if got := query(t, bin, dstDB, "SELECT count(*) FROM messages;"); got == before {
		t.Error("nothing was added")
	}
	if got := query(t, bin, dstDB, "SELECT working_dir FROM sessions WHERE id = '"+res.NativeID+"';"); got != dstCwd {
		t.Errorf("working_dir = %s", got)
	}
	thread := query(t, bin, dstDB, "SELECT thread_id FROM sessions WHERE id = '"+res.NativeID+"';")
	if thread == "th1" || query(t, bin, dstDB, "SELECT count(*) FROM threads WHERE id = '"+thread+"';") != "1" ||
		query(t, bin, dstDB, "SELECT count(*) FROM thread_messages WHERE thread_id = '"+thread+"';") != "1" {
		t.Errorf("thread %q not carried", thread)
	}
	if got := query(t, bin, dstDB, "PRAGMA foreign_key_check;"); got != "" {
		t.Errorf("foreign keys broken: %s", got)
	}
	if got := query(t, bin, dstDB, "SELECT content_json FROM messages WHERE session_id = '"+res.NativeID+"' AND role = 'assistant';"); !strings.Contains(got, "it's a | pipe") {
		t.Errorf("content = %s", got)
	}
}

// opencode: the project row the target already holds is kept, the session,
// messages, parts and todos follow with fresh ids where they clash (inside
// the JSON data too), the share secret stays behind, and the keys hold.
func TestOpenCodeRoundTrip(t *testing.T) {
	bin := sqlite3(t)
	src, dstHome, dstCwd := t.TempDir(), t.TempDir(), t.TempDir()
	srcDB := filepath.Join(src, ".local/share/opencode/opencode.db")
	dstDB := filepath.Join(dstHome, ".local/share/opencode/opencode.db")
	buildDB(t, bin, "opencode.sql", srcDB, "")
	buildDB(t, bin, "opencode.sql", dstDB, "DELETE FROM part; DELETE FROM message; DELETE FROM todo; DELETE FROM session_share; DELETE FROM session WHERE id = 'ses_child';")
	p, res, err := roundTrip(t, Source{Harness: "opencode", NativeID: "ses_1", Path: srcDB, Cwd: srcCwd},
		"sqlite-opencode", Target{Home: dstHome, Cwd: dstCwd}, Options{SQLite: bin})
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range p.Tables {
		if tb.Name == "session_share" {
			t.Fatal("the share secret travelled")
		}
	}
	if res.NativeID == "ses_1" || !strings.HasPrefix(res.NativeID, "ses_1-") {
		t.Fatalf("session not remapped: %+v", res)
	}
	if got := query(t, bin, dstDB, "SELECT count(*) FROM project;"); got != "1" {
		t.Errorf("projects = %s", got)
	}
	if got := query(t, bin, dstDB, "SELECT count(*) FROM message WHERE session_id = '"+res.NativeID+"';"); got != "2" {
		t.Errorf("messages = %s", got)
	}
	if got := query(t, bin, dstDB, "SELECT count(*) FROM part WHERE session_id = '"+res.NativeID+"';"); got != "2" {
		t.Errorf("parts = %s", got)
	}
	if got := query(t, bin, dstDB, "SELECT count(*) FROM todo WHERE session_id = '"+res.NativeID+"';"); got != "1" {
		t.Errorf("todos = %s", got)
	}
	data := query(t, bin, dstDB, "SELECT data FROM message WHERE session_id = '"+res.NativeID+"' AND data LIKE '%user%';")
	if !strings.Contains(data, `"sessionID":"`+res.NativeID+`"`) || !strings.Contains(data, `"cwd":"`+dstCwd+`"`) {
		t.Errorf("message data = %s", data)
	}
	if got := query(t, bin, dstDB, "SELECT directory FROM session WHERE id = '"+res.NativeID+"';"); got != dstCwd {
		t.Errorf("directory = %s", got)
	}
	if got := query(t, bin, dstDB, "PRAGMA foreign_key_check;"); got != "" {
		t.Errorf("foreign keys broken: %s", got)
	}
}

// A schema version mismatch, a store that does not exist yet and a locked
// store are refused, and nothing is written.
func TestSQLiteImportRefusals(t *testing.T) {
	bin := sqlite3(t)
	src := t.TempDir()
	srcDB := filepath.Join(src, ".local/share/goose/sessions/sessions.db")
	buildDB(t, bin, "goose.sql", srcDB, "")
	d, _ := For("sqlite-goose")
	p, err := d.Export(context.Background(), Source{Harness: "goose", NativeID: "20260905_1", Path: srcDB, Cwd: srcCwd}, Options{SQLite: bin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Export(context.Background(), Source{Harness: "goose", NativeID: "nope", Path: srcDB, Cwd: srcCwd}, Options{SQLite: bin}); err == nil {
		t.Error("a session the store lacks was exported")
	}

	empty := t.TempDir()
	if _, err := d.Import(context.Background(), p, Target{Home: empty, Cwd: empty}, Options{SQLite: bin}); err == nil || !strings.Contains(err.Error(), "no store") {
		t.Errorf("no store: %v", err)
	}

	newer := t.TempDir()
	newerDB := filepath.Join(newer, ".local/share/goose/sessions/sessions.db")
	buildDB(t, bin, "goose.sql", newerDB, "INSERT INTO schema_version (version) VALUES (11);")
	if _, err := d.Import(context.Background(), p, Target{Home: newer, Cwd: newer}, Options{SQLite: bin}); !errors.Is(err, ErrSchema) {
		t.Errorf("schema mismatch: %v", err)
	}

	locked := t.TempDir()
	lockedDB := filepath.Join(locked, ".local/share/goose/sessions/sessions.db")
	buildDB(t, bin, "goose.sql", lockedDB, "")
	before := query(t, bin, lockedDB, "SELECT count(*) FROM messages;")
	holder := exec.Command(bin, lockedDB)
	in, _ := holder.StdinPipe()
	out, _ := holder.StdoutPipe()
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); _ = holder.Wait() }()
	_, _ = io.WriteString(in, "BEGIN IMMEDIATE;\nSELECT 'held';\n")
	buf := make([]byte, 16)
	if n, _ := out.Read(buf); !strings.Contains(string(buf[:n]), "held") {
		t.Fatalf("lock holder said %q", buf[:n])
	}
	if _, err := d.Import(context.Background(), p, Target{Home: locked, Cwd: locked}, Options{SQLite: bin}); !errors.Is(err, ErrLocked) {
		t.Errorf("locked: %v", err)
	}
	_, _ = io.WriteString(in, "ROLLBACK;\n")
	in.Close()
	_ = holder.Wait()
	if got := query(t, bin, lockedDB, "SELECT count(*) FROM messages;"); got != before {
		t.Errorf("a refused import wrote rows: %s -> %s", before, got)
	}
}

// An import goes where the harness on this host looks: its moved directory.
func TestImportFollowsMovedConfigDirs(t *testing.T) {
	src, home, claude, codex := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("CODEX_HOME", codex)
	rollout := "rollout-2026-09-08T10-00-00-bbbb1111-2222-3333-4444-555566667777.jsonl"
	for _, c := range []struct {
		format, root string
		s            Source
	}{
		{"jsonl-claude", claude, Source{Harness: "claude-code", NativeID: sideID, Cwd: srcCwd,
			Path: put(t, filepath.Join(src, "projects/x", sideID+".jsonl"), fixture(t, "claude.jsonl"))}},
		{"jsonl-codex", codex, Source{Harness: "codex", NativeID: "bbbb1111-2222-3333-4444-555566667777", Cwd: srcCwd,
			Path: put(t, filepath.Join(src, "sessions/2026/09/08", rollout), fixture(t, "codex.jsonl"))}},
	} {
		_, res, err := roundTrip(t, c.s, c.format, Target{Home: home, Cwd: t.TempDir()}, Options{})
		if err != nil {
			t.Fatalf("%s: %v", c.format, err)
		}
		if rel, err := filepath.Rel(c.root, res.Path); err != nil || !filepath.IsLocal(rel) {
			t.Errorf("%s went to %s, not under %s", c.format, res.Path, c.root)
		}
	}
	if left := contents(t, home); len(left) > 0 {
		t.Errorf("the default home got %v", left)
	}
}
