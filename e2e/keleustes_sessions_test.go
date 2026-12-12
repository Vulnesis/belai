// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// envelope runs a `keleustes … --json` command and decodes its data into v.
func (k *keleustes) envelope(v any, args ...string) {
	k.t.Helper()
	lines := strings.Split(k.kel(append(args, "--json")...), "\n")
	env := struct {
		Data any `json:"data"`
	}{v}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &env); err != nil {
		k.t.Fatalf("keleustes %v: %v\n%s", args, err, lines)
	}
}

// TestKeleustesSessionManagement manages a session that belai never ran, with
// real binaries and two hosts: it is found by a scan, migrated to belai (the
// model gets the earlier messages and the original is untouched), teleported
// with the files beside its transcript, removed from its first host only once
// the second has continued it, and deleted there for good.
func TestKeleustesSessionManagement(t *testing.T) {
	k := startKeleustes(t)
	model := newKeleustesModel(t)
	const codeword = "ZEBRA-4417"
	var carried atomic.Bool
	inner := model.Config.Handler
	model.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), codeword) && strings.Contains(string(b), "where this work stands") {
			carried.Store(true)
		}
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		inner.ServeHTTP(w, r)
	})

	homeA, homeB := t.TempDir(), t.TempDir()
	fakeHarnessEnv(t, "CLAUDE_CONFIG_DIR", "", "CODEX_HOME", "")
	t.Setenv("HOME", homeA)
	a := startFeatureRC(t, k, "s-a", model.URL, "--keleustes-manage=config")
	t.Setenv("HOME", homeB)
	b := startFeatureRC(t, k, "s-b", model.URL, "--keleustes-manage=config")
	k.waitAdvert(a.label)
	t.Cleanup(func() {
		logs, _ := filepath.Glob(filepath.Join(a.home, "rc", "sessions", "*.log"))
		more, _ := filepath.Glob(filepath.Join(b.home, "rc", "sessions", "*.log"))
		for _, l := range append(logs, more...) {
			if text, _ := os.ReadFile(l); t.Failed() {
				t.Logf("%s:\n%s", filepath.Base(l), tail(string(text), 3000))
			}
		}
	})
	k.waitAdvert(b.label)

	const id = "aaaa1111-2222-4333-8444-555566667777"
	dirOf := func(home, project string) string {
		return filepath.Join(home, ".claude", "projects", strings.NewReplacer("/", "-", ".", "-").Replace(project))
	}
	old := time.Now().Add(-time.Hour)
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	line := func(role string, parent any, text string) string {
		l, _ := json.Marshal(map[string]any{"type": role, "uuid": role, "parentUuid": parent, "sessionId": id, "cwd": a.project,
			"timestamp": old.UTC().Format(time.RFC3339), "message": map[string]any{"role": role, "content": text}})
		return string(l) + "\n"
	}
	srcA := filepath.Join(dirOf(homeA, a.project), id+".jsonl")
	sideA := filepath.Join(dirOf(homeA, a.project), id, "tool-results", "r1.txt")
	text := line("user", nil, "the codeword is "+codeword) + line("assistant", "user", "noted")
	write(srcA, text)
	write(sideA, "big output")
	other := filepath.Join(dirOf(homeA, a.project), "bbbb1111-2222-4333-8444-555566667777.jsonl")
	write(other, strings.ReplaceAll(text, id, "bbbb1111-2222-4333-8444-555566667777"))
	gone := func(p string) bool { _, err := os.Lstat(p); return os.IsNotExist(err) }

	type native struct {
		Key      string `json:"key"`
		NativeID string `json:"nativeId"`
		Live     string `json:"live"`
	}
	find := func(node string) (n native) {
		k.kel("sessions", "scan", node)
		var got struct {
			Sessions []native `json:"sessions"`
		}
		k.envelope(&got, "sessions", "native", node)
		for _, s := range got.Sessions {
			if s.NativeID == id {
				n = s
			}
		}
		return n
	}
	var n native
	eventually(t, 90*time.Second, "the session listed as idle", func() bool { n = find(a.label); return n.Live == "idle" })

	// Migrate: belai continues from the earlier messages.
	k.kel("sessions", "migrate", a.label, n.Key, "--to-harness", "belai")
	eventually(t, 30*time.Second, "the model got the history", carried.Load)
	if now, _ := os.ReadFile(srcA); string(now) != text {
		t.Fatal("the migration changed the original")
	}
	for _, l := range strings.Split(k.kel("sessions", "list", "--open"), "\n") {
		if sid := strings.Split(l, "\t")[0]; sid != "" {
			k.stopSession(sid)
		}
	}
	eventually(t, 90*time.Second, "the original idle again", func() bool { return find(a.label).Live == "idle" })

	// Teleport, removing the original once B has continued it.
	k.kel("sessions", "adopt", a.label, n.Key, "--action", "teleport", "--to", b.label, "--cwd", b.project, "--remove-original")
	srcB := filepath.Join(dirOf(homeB, b.project), id+".jsonl")
	sideB := filepath.Join(dirOf(homeB, b.project), id, "tool-results", "r1.txt")
	var sid string
	eventually(t, 90*time.Second, "a session on B", func() bool {
		sid = strings.Split(k.kel("sessions", "list", "--open"), "\t")[0]
		return sid != ""
	})
	if side, _ := os.ReadFile(sideB); string(side) != "big output" {
		t.Fatalf("the file beside the transcript did not travel: %q", side)
	}
	time.Sleep(2 * time.Second)
	if gone(srcA) || gone(sideA) {
		t.Fatal("the original went before B continued the session")
	}
	k.kel("sessions", "prompt", sid, "carry on")
	waitTranscript(t, k.kel, sid, 60*time.Second, func(tr string) bool { return strings.Contains(tr, "done carry on") })
	eventually(t, 90*time.Second, "the original removed", func() bool { return gone(srcA) && gone(sideA) })
	if gone(other) {
		t.Fatal("a neighbouring session was removed")
	}
	if now, _ := os.ReadFile(srcB); !strings.Contains(string(now), codeword) || !strings.Contains(string(now), "done carry on") {
		t.Fatalf("B's transcript: %s", now)
	}

	// Delete: refused while it runs, listed first, then gone for good.
	if out, err := k.try("sessions", "delete", sid, "--yes"); err == nil {
		t.Fatalf("a running session was deleted: %s", out)
	}
	k.stopSession(sid)
	// No scan here: B need not have listed the session since it arrived.
	eventually(t, 90*time.Second, "the preview of an ended session", func() bool {
		out, err := k.try("sessions", "delete", sid, "--confirm-uncertain")
		if err == nil && !strings.Contains(out, id+".jsonl") {
			t.Fatalf("the preview leaves out the harness's own files: %s", out)
		}
		return err == nil
	})
	if gone(srcB) {
		t.Fatal("the preview deleted the session")
	}
	k.kel("sessions", "delete", sid, "--confirm-uncertain", "--yes")
	if !gone(srcB) || !gone(sideB) {
		t.Fatal("files were left behind")
	}
	if find(b.label).Key != "" || strings.Contains(k.kel("sessions", "list"), sid) {
		t.Fatal("the deleted session is still listed")
	}
}
