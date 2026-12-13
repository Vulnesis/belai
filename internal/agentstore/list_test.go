// nosec GOSEC-G304,GOSEC-G204 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built; tests run fixed programs (go, git, the built binaries) with argv

package agentstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// copyFixture puts a testdata file at path under a fake home.
func copyFixture(t *testing.T, name, path string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	// Harnesses end every line; the shared fixtures may not.
	if s := string(data); !strings.HasSuffix(s, "\n") && strings.HasSuffix(name, ".jsonl") {
		data = append(data, '\n')
	}
	writeFixture(t, path, string(data))
}

// sqliteFixture builds a database from a testdata SQL script, or skips the
// test when sqlite3 is not installed.
func sqliteFixture(t *testing.T, script, path string) string {
	t.Helper()
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is not installed")
	}
	sql, err := os.ReadFile(filepath.Join("testdata", script))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, path)
	cmd.Stdin = strings.NewReader(string(sql))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3 %s: %v: %s", script, err, out)
	}
	return bin
}

func byAgent(srcs []Source) map[string][]Source {
	out := map[string][]Source{}
	for _, s := range srcs {
		out[s.Agent] = append(out[s.Agent], s)
	}
	return out
}

// ListSessions finds each JSONL dialect's sessions with their id, directory,
// turns, title and size, maps the agents onto harness ids, and takes the
// harness's own name over the first prompt.
func TestListSessionsJSONLDialects(t *testing.T) {
	home := t.TempDir()
	copyFixture(t, "claude.jsonl", filepath.Join(home, ".claude/projects/-home-u-proj-belai/aaaa1111-2222-3333-4444-555566667777.jsonl"))
	copyFixture(t, "codex.jsonl", filepath.Join(home, ".codex/sessions/2026/09/08/rollout-2026-09-08T22-31-00-bbbb1111-2222-3333-4444-555566667777.jsonl"))
	copyFixture(t, "pi.jsonl", filepath.Join(home, ".pi/agent/sessions/--home-u-proj-belai--/2026-09-08T22-31-00-000Z_cccc1111-2222-3333-4444-555566667777.jsonl"))
	writeFixture(t, filepath.Join(home, ".codex/session_index.jsonl"),
		`{"id":"bbbb1111-2222-3333-4444-555566667777","thread_name":"old name","updated_at":"2026-09-08T22:31:00Z"}
{"id":"bbbb1111-2222-3333-4444-555566667777","thread_name":"Find the nonce\u0007 rule","updated_at":"2026-09-08T22:31:05Z"}
`)
	r := newTestRegistry(home, home)
	got, err := r.ListSessions(context.Background(), ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	m := byAgent(got)
	for agent, want := range map[string]struct{ id, title string }{
		"claude-code": {"aaaa1111-2222-3333-4444-555566667777", "please find the nonce rule"},
		"codex":       {"bbbb1111-2222-3333-4444-555566667777", "Find the nonce rule"},
		"pi":          {"cccc1111-2222-3333-4444-555566667777", "where is the nonce"},
	} {
		if len(m[agent]) != 1 {
			t.Fatalf("%s: %d sessions, want 1", agent, len(m[agent]))
		}
		s := m[agent][0]
		if s.SessionID != want.id || s.Project != "/home/u/proj/belai" || s.Turns != 2 || s.Title != want.title || s.Size == 0 {
			t.Errorf("%s = %+v", agent, s)
		}
		if HarnessID(s.Agent) == "" {
			t.Errorf("%s has no harness id", agent)
		}
	}
	if HarnessID("belai") != "" || HarnessID("generic") != "" {
		t.Error("belai and generic are not third-party harnesses")
	}

	// Appended lines are read from where the last listing stopped.
	path := filepath.Join(home, ".claude/projects/-home-u-proj-belai/aaaa1111-2222-3333-4444-555566667777.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"user","message":{"role":"user","content":"and the hash?"},"sessionId":"aaaa1111-2222-3333-4444-555566667777","cwd":"/home/u/proj/belai"}` + "\n" +
		`{"type":"summary","summary":"Nonce rules"}` + "\n" + `{"type":"user","message":{"role":"user","content":"torn`)
	f.Close()
	got, _ = r.ListSessions(context.Background(), ListQuery{Agents: []string{"claude-code"}})
	if len(got) != 1 || got[0].Turns != 3 || got[0].Title != "Nonce rules" {
		t.Fatalf("after append = %+v", got)
	}
}

// The one-document dialects: a Gemini chat file is placed in the offered
// directory its project hash names, and aider's history in each offered
// directory is one session titled by its last session's first prompt.
func TestListSessionsGeminiAndAider(t *testing.T) {
	home, proj := t.TempDir(), t.TempDir()
	sum := sha256.Sum256([]byte(proj))
	copyFixture(t, "gemini.json", filepath.Join(home, ".gemini/tmp", hex.EncodeToString(sum[:]), "chats/session-2026-09-08T22-31-dddd1111.json"))
	copyFixture(t, "aider.chat.history.md", filepath.Join(proj, ".aider.chat.history.md"))
	r := newTestRegistry(home, home)
	got, err := r.ListSessions(context.Background(), ListQuery{Dirs: []string{proj}, Agents: []string{"gemini", "aider"}})
	if err != nil {
		t.Fatal(err)
	}
	m := byAgent(got)
	if g := m["gemini"]; len(g) != 1 || g[0].SessionID != "dddd1111-2222-3333-4444-555566667777" || g[0].Project != proj || g[0].Turns != 2 || g[0].Title != "explain the nonce" {
		t.Errorf("gemini = %+v", g)
	}
	if a := m["aider"]; len(a) != 1 || a[0].Project != proj || a[0].Turns != 2 || a[0].Title != "rename the nonce helper" {
		t.Errorf("aider = %+v", a)
	}
	if HarnessID("gemini") != "gemini-cli" || HarnessID("aider") != "aider" {
		t.Error("gemini and aider map onto their harness ids")
	}
}

// A database lists one source per top-level session with its counts and
// the harness's own name; opencode's subagent sessions are left out.
func TestListSessionsSQLiteDialects(t *testing.T) {
	home := t.TempDir()
	bin := sqliteFixture(t, "goose.sql", filepath.Join(home, ".local/share/goose/sessions/sessions.db"))
	sqliteFixture(t, "opencode.sql", filepath.Join(home, ".local/share/opencode/opencode.db"))
	r := newTestRegistry(home, home)
	r.sqlite = bin
	got, err := r.ListSessions(context.Background(), ListQuery{Agents: []string{"goose", "opencode"}})
	if err != nil {
		t.Fatal(err)
	}
	m := byAgent(got)
	if len(m["goose"]) != 2 || len(m["opencode"]) != 1 {
		t.Fatalf("goose %d, opencode %d sessions; want 2 and 1", len(m["goose"]), len(m["opencode"]))
	}
	g := m["goose"][0]
	if g.SessionID != "20260905_1" || g.Project != "/home/u/proj/belai" || g.Turns != 2 || g.Title != "Fix the nonce" || g.Size == 0 {
		t.Errorf("goose = %+v", g)
	}
	if g2 := m["goose"][1]; g2.Title != "list the files" {
		t.Errorf("an unnamed goose session takes its first prompt, got %+v", g2)
	}
	if o := m["opencode"][0]; o.SessionID != "ses_1" || o.Turns != 2 || o.Title != "Find the nonce rule" {
		t.Errorf("opencode = %+v", o)
	}
}

// A Claude Code session is titled by the name the person gave it, then by the
// generated one, whichever was written last; then by its first prompt.
func TestListSessionsClaudeTitles(t *testing.T) {
	const prompt = `{"type":"user","sessionId":"s","cwd":"/w","message":{"role":"user","content":"first prompt"}}` + "\n"
	const ai = `{"type":"ai-title","aiTitle":"Generated","sessionId":"s"}` + "\n"
	const custom = `{"type":"custom-title","customTitle":"Mine","sessionId":"s"}` + "\n"
	for want, body := range map[string]string{"first prompt": prompt, "Generated": prompt + ai, "Mine": prompt + custom + ai} {
		home := t.TempDir()
		writeFixture(t, filepath.Join(home, ".claude/projects/-w/s.jsonl"), body)
		got, err := newTestRegistry(home, home).ListSessions(context.Background(), ListQuery{})
		if err != nil || len(got) != 1 || got[0].Title != want {
			t.Errorf("want %q, got %+v, %v", want, got, err)
		}
	}
}

// Newer VS Code chat files are a snapshot line, then edits: the session is
// listed by the snapshot's id.
func TestListSessionsVSCodeEditLog(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".config/Code/User/workspaceStorage/w/chatSessions/file.jsonl")
	writeFixture(t, path, `{"kind":0,"v":{"sessionId":"vs-1","requests":[]}}`+"\n"+`{"kind":1,"k":["x"],"v":true}`+"\n")
	got, err := newTestRegistry(home, home).ListSessions(context.Background(), ListQuery{})
	if err != nil || len(got) != 1 || got[0].SessionID != "vs-1" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// Since drops old sessions and Limit keeps the newest.
func TestListSessionsSinceAndLimit(t *testing.T) {
	home := t.TempDir()
	copyFixture(t, "claude.jsonl", filepath.Join(home, ".claude/projects/a/aaaa1111-2222-3333-4444-555566667777.jsonl"))
	copyFixture(t, "pi.jsonl", filepath.Join(home, ".pi/agent/sessions/--a--/x_cccc1111-2222-3333-4444-555566667777.jsonl"))
	r := newTestRegistry(home, home)
	got, _ := r.ListSessions(context.Background(), ListQuery{Limit: 1})
	if len(got) != 1 {
		t.Fatalf("limit 1 = %d", len(got))
	}
	future := got[0].ModTime.Add(1e9)
	if got, _ := r.ListSessions(context.Background(), ListQuery{Since: future}); len(got) != 0 {
		t.Fatalf("since = %d", len(got))
	}
}
