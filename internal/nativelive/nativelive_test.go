package nativelive

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeProc writes one process into a fake /proc: its argv, a stat line with
// start time start, its cwd and its open files.
func fakeProc(t *testing.T, root string, pid string, argv []string, start, cwd string, open ...string) {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(argv, "\x00")+"\x00"), 0o644))
	// Field 2 holds a space and a ")" to check the parse starts after the last one.
	fields := []string{pid, "(odd) name)", "S"}
	for i := 4; i <= 21; i++ {
		fields = append(fields, "0")
	}
	fields = append(fields, start, "0")
	must(t, os.WriteFile(filepath.Join(dir, "stat"), []byte(strings.Join(fields, " ")+"\n"), 0o644))
	if cwd != "" {
		must(t, os.Symlink(cwd, filepath.Join(dir, "cwd")))
	}
	for i, p := range open {
		must(t, os.Symlink(p, filepath.Join(dir, "fd", string(rune('3'+i)))))
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDetect(t *testing.T) {
	home, procRoot := t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	old := now.Add(-time.Hour)
	sessions := filepath.Join(home, ".claude", "sessions")
	must(t, os.MkdirAll(sessions, 0o755))
	// A live claude (start time matches), a stale file whose pid was reused,
	// and one whose process is gone.
	must(t, os.WriteFile(filepath.Join(sessions, "100.json"), []byte(`{"pid":100,"sessionId":"live-1","procStart":"4242"}`), 0o600))
	must(t, os.WriteFile(filepath.Join(sessions, "101.json"), []byte(`{"pid":101,"sessionId":"reused-1","procStart":"1"}`), 0o600))
	must(t, os.WriteFile(filepath.Join(sessions, "102.json"), []byte(`{"pid":102,"sessionId":"gone-1","procStart":"7"}`), 0o600))
	fakeProc(t, procRoot, "100", []string{"/usr/bin/claude"}, "4242", "/w/a")
	fakeProc(t, procRoot, "101", []string{"/usr/bin/claude"}, "999", "/w/z")
	// A pi (node script) holding its session file open, and a codex in /w/c.
	fakeProc(t, procRoot, "200", []string{"/usr/bin/node", "/opt/pi/bin/pi"}, "5", "/w/b", "/h/.pi/s1.jsonl")
	fakeProc(t, procRoot, "300", []string{"/usr/local/bin/codex"}, "6", "/w/c")
	fakeProc(t, procRoot, "400", []string{"/usr/bin/vim"}, "6", "/w/d", "/h/.pi/s3.jsonl")
	codexIdx := filepath.Join(home, ".codex", "session_index.jsonl")
	must(t, os.MkdirAll(filepath.Dir(codexIdx), 0o755))
	must(t, os.WriteFile(codexIdx, []byte(`{"id":"cx-recent","thread_name":"x","updated_at":"`+now.Add(-10*time.Second).Format(time.RFC3339Nano)+`"}`+"\n"), 0o600))
	must(t, os.Chtimes(codexIdx, now, now))

	r := Roots{Home: home, Proc: procRoot, Now: func() time.Time { return now },
		Bins: map[string][]string{"claude-code": {"claude"}, "pi": {"pi"}, "codex": {"codex"}, "goose": {"goose"}}}
	cands := []Candidate{
		{Harness: "claude-code", NativeID: "live-1", Cwd: "/w/a", ModTime: old},
		{Harness: "claude-code", NativeID: "reused-1", Cwd: "/w/y", ModTime: old},
		{Harness: "claude-code", NativeID: "gone-1", Cwd: "/w/y", ModTime: old},
		{Harness: "pi", NativeID: "s1", Path: "/h/.pi/s1.jsonl", Cwd: "/w/b", ModTime: old},
		{Harness: "pi", NativeID: "s2", Path: "/h/.pi/s2.jsonl", Cwd: "/w/x", ModTime: now.Add(-5 * time.Second)},
		{Harness: "codex", NativeID: "cx-new", Path: "/h/r2.jsonl", Cwd: "/w/c", ModTime: old.Add(time.Minute)},
		{Harness: "codex", NativeID: "cx-old", Path: "/h/r1.jsonl", Cwd: "/w/c", ModTime: old},
		{Harness: "codex", NativeID: "cx-recent", Path: "/h/r3.jsonl", Cwd: "/w/q", ModTime: old},
		{Harness: "pi", NativeID: "s3", Path: "/h/.pi/s3.jsonl", Cwd: "/w/d", ModTime: old},
		{Harness: "goose", NativeID: "g1", Path: "/h/sessions.db", Cwd: "/w/g", ModTime: old, Shared: true},
	}
	got := Detect(r, cands)
	want := []State{
		{Live, 100}, {Idle, 0}, {Idle, 0},
		{Live, 200}, {Uncertain, 0},
		{Uncertain, 300}, {Idle, 0}, {Uncertain, 0},
		// vim holding the file is not the harness.
		{Idle, 0}, {Idle, 0},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s/%s = %+v, want %+v", cands[i].Harness, cands[i].NativeID, got[i], want[i])
		}
	}
}

// Without /proc (macOS) the Claude registry is checked by signal 0 alone.
func TestDetectWithoutProc(t *testing.T) {
	home := t.TempDir()
	sessions := filepath.Join(home, ".claude", "sessions")
	must(t, os.MkdirAll(sessions, 0o755))
	must(t, os.WriteFile(filepath.Join(sessions, "55.json"), []byte(`{"pid":55,"sessionId":"mac-1","procStart":"x"}`), 0o600))
	r := Roots{Home: home, Proc: filepath.Join(home, "no-proc"), Alive: func(pid int) bool { return pid == 55 }, Bins: map[string][]string{}}
	got := Detect(r, []Candidate{{Harness: "claude-code", NativeID: "mac-1"}, {Harness: "claude-code", NativeID: "mac-2"}})
	if got[0] != (State{Live, 55}) || got[1].Live != Idle {
		t.Fatalf("got %+v", got)
	}
}

func TestKey(t *testing.T) {
	a := Key("claude-code", "id", "/p")
	if len(a) != 64 || a == Key("claude-code", "id", "/q") || a == Key("codex", "id", "/p") {
		t.Fatal(a)
	}
	if strings.Contains(a, "/p") {
		t.Fatal("the key carries the path")
	}
}
