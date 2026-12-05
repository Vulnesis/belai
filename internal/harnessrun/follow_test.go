package harnessrun

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/audit"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// metaMirror records what a session registers with.
type metaMirror struct {
	*fakeMirror
	mu   sync.Mutex
	meta []sessionsync.SessionMeta
}

func (m *metaMirror) PutSessionControls(ctx context.Context, id string, meta sessionsync.SessionMeta) (int64, sessionsync.Controls, error) {
	m.mu.Lock()
	m.meta = append(m.meta, meta)
	m.mu.Unlock()
	return m.fakeMirror.PutSessionControls(ctx, id, meta)
}

// A follow mirrors a live session read-only: history first, then what the
// running harness appends; it registers with no remote input at all and ends
// when the followed process does.
func TestFollowMirrorsALiveSessionReadOnly(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok || h.Launch == nil || h.Launch.Transcript == nil {
		t.Skip("no claude-code profile")
	}
	home, cwd := t.TempDir(), t.TempDir()
	const id = "aaaa1111-2222-4333-8444-555566667777"
	dir := filepath.Join(home, ".claude", "projects", harness.CwdSlug(realDir(cwd)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	line := func(role, text string) string {
		return `{"type":"` + role + `","sessionId":"` + id + `","message":{"role":"` + role + `","content":"` + text + `"}}` + "\n"
	}
	if err := os.WriteFile(path, []byte(line("user", "old question")+line("assistant", "old answer")), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &metaMirror{fakeMirror: newMirror()}
	var alive atomic.Bool
	alive.Store(true)
	var facts []audit.Fact
	var fmu sync.Mutex
	done := make(chan error, 1)
	go func() {
		done <- Follow(context.Background(), FollowConfig{SessionID: "s-follow-1", DispatchID: "d1", Harness: h, Cwd: cwd, Home: home,
			NativeID: id, Path: path, Mirror: m, Alive: alive.Load, Poll: 20 * time.Millisecond,
			Dir: filepath.Join(t.TempDir(), "s"), Ledger: filepath.Join(t.TempDir(), "l.jsonl"),
			Audit: func(f audit.Fact) { fmu.Lock(); facts = append(facts, f); fmu.Unlock() }})
	}()
	waitFor(t, func() bool { return m.has("", "old answer") })
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(line("user", "new question"))
	f.Close()
	waitFor(t, func() bool { return m.has("", "new question") })
	alive.Store(false)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the follow did not end with its process")
	}
	if r := m.endReason(); r != "the followed session ended" {
		t.Errorf("end reason %q", r)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.meta) == 0 {
		t.Fatal("never registered")
	}
	for _, meta := range m.meta {
		if meta.Mode != FollowMode || meta.RemotePrompts || meta.RemoteAnswers || meta.Controls || meta.Shell ||
			meta.TranscriptSource != "native" || meta.HarnessSessionID != id {
			t.Errorf("meta = %+v", meta)
		}
	}
	fmu.Lock()
	defer fmu.Unlock()
	if len(facts) == 0 || facts[0].Outcome != "follow" {
		t.Errorf("audit = %+v", facts)
	}
}

// A path outside the harness's own store is refused before anything is read.
func TestFollowRefusesAStoreOutsideTheHarnessRoot(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok || h.Launch == nil || h.Launch.Transcript == nil {
		t.Skip("no claude-code profile")
	}
	home := t.TempDir()
	stray := filepath.Join(t.TempDir(), "x.jsonl")
	_ = os.WriteFile(stray, []byte("{}\n"), 0o600)
	m := newMirror()
	err := Follow(context.Background(), FollowConfig{SessionID: "s2", Harness: h, Cwd: home, Home: home, NativeID: "x", Path: stray, Mirror: m,
		Audit: func(audit.Fact) {}, Dir: filepath.Join(t.TempDir(), "s"), Ledger: filepath.Join(t.TempDir(), "l.jsonl")})
	if err == nil || m.endReason() != "refused" {
		t.Fatalf("err %v, end %q", err, m.endReason())
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func realDir(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// The owner can stop a follow (the mirror, not the followed session); every
// other inbox item is refused, since a follow types nothing.
func TestFollowTakesTheOwnersStopOnly(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok || h.Launch == nil || h.Launch.Transcript == nil {
		t.Skip("no claude-code profile")
	}
	home, cwd := t.TempDir(), t.TempDir()
	const id = "bbbb1111-2222-4333-8444-555566667777"
	dir := filepath.Join(home, ".claude", "projects", harness.CwdSlug(realDir(cwd)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","sessionId":"`+id+`","message":{"role":"user","content":"hi"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newMirror()
	done := make(chan error, 1)
	go func() {
		done <- Follow(context.Background(), FollowConfig{SessionID: "s-follow-2", DispatchID: "d2", Harness: h, Cwd: cwd, Home: home,
			NativeID: id, Path: path, Mirror: m, Poll: 20 * time.Millisecond,
			Dir: filepath.Join(t.TempDir(), "s"), Ledger: filepath.Join(t.TempDir(), "l.jsonl")})
	}()
	waitFor(t, func() bool { return m.has("", "hi") })
	m.inbox <- sessionsync.Inbox{
		Prompts:  []sessionsync.RemotePrompt{{ID: "p1", Content: "type this"}},
		Commands: []sessionsync.RemoteCommand{{ID: "k1", Key: "enter"}},
	}
	waitFor(t, func() bool { return m.ackOf("p1") != "" && m.ackOf("k1") != "" })
	if a := m.ackOf("p1"); a[:len(sessionsync.AckRefused)] != sessionsync.AckRefused {
		t.Errorf("prompt ack %q", a)
	}
	if a := m.ackOf("k1"); a[:len(sessionsync.AckRefused)] != sessionsync.AckRefused {
		t.Errorf("key ack %q", a)
	}
	m.inbox <- sessionsync.Inbox{Commands: []sessionsync.RemoteCommand{{ID: "s1", Signal: sessionsync.SignalStop}}}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the follow did not stop")
	}
	if a := m.ackOf("s1"); a != sessionsync.AckAccepted+":" {
		t.Errorf("stop ack %q", a)
	}
	if r := m.endReason(); r != "stopped by the owner" {
		t.Errorf("end reason %q", r)
	}
}
