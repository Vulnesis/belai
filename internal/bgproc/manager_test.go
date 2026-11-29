package bgproc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/tools"
)

func testManager(t *testing.T) *Manager {
	t.Helper()
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("BELAI_HOME", home)
	return NewManager(dir, run.Config{}, nil, config.Settings{}, posture.Defaults(), tools.Capabilities{})
}

func TestStartAndStop(t *testing.T) {
	m := testManager(t)
	p, err := m.Start("sleep", "sleep 30")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if p.State != StateRunning {
		t.Fatalf("state = %q, want running", p.State)
	}
	if err := m.Stop(p.ID); err != nil {
		t.Fatalf("stop: %v", err)
	}
	eventually(func() bool {
		_, ok := m.Lookup(p.ID)
		return !ok
	})
	if _, ok := m.Lookup(p.ID); ok {
		t.Fatal("stopped process should be removed")
	}
}

func TestExitFiresRecover(t *testing.T) {
	m := testManager(t)
	// Use a command that exits quickly with a distinct code.
	p, err := m.Start("false", "false")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = p // referenced only for the handle
	// drainEvents blocks until the recover event arrives, so there is no
	// separate wait for the exit.
	sawRecover := false
	drainEvents(m, func(e Event) bool {
		if e.Kind == "recover" {
			sawRecover = true
		}
		return sawRecover
	})
	if !sawRecover {
		t.Fatal("expected a recover event after unexpected exit")
	}
}

func TestStoppedByUserDoesNotRecover(t *testing.T) {
	m := testManager(t)
	p, err := m.Start("sleep", "sleep 30")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := m.Stop(p.ID); err != nil {
		t.Fatalf("stop: %v", err)
	}
	// handleExit sends the exit event after it has decided not to recover, so
	// any recover event for this stop would arrive before it.
	sawExit := false
	drainEvents(m, func(e Event) bool {
		if e.Kind == "recover" {
			t.Fatalf("unexpected recover event after user stop: %+v", e)
		}
		sawExit = e.Kind == "exit"
		return sawExit
	})
	if !sawExit {
		t.Fatal("no exit event after the user stop")
	}
}

func TestAttemptsCap(t *testing.T) {
	settings := config.Settings{Resilience: &config.ResilienceSettings{MaxProcessRecoveries: 2}}
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("BELAI_HOME", home)
	m := NewManager(dir, run.Config{}, nil, settings, posture.Defaults(), tools.Capabilities{})

	if _, err := m.Start("false", "false"); err != nil {
		t.Fatalf("start: %v", err)
	}
	// The first exit dispatches recovery; the recovery subagent cannot run
	// without a client, so the process just sits in StateRecovering. Burn the
	// remaining attempts by restarting with the same command, which counts as
	// one attempt and exits immediately again.
	// Each wait polls for the state it needs rather than sleeping, so a loaded
	// machine cannot make the test see a process that has not exited yet.
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				p, _ := m.Lookup("p0")
				t.Fatalf("timed out waiting for %s; process is %+v", what, p)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("the first exit to leave the process recovering", func() bool {
		p, ok := m.Lookup("p0")
		return ok && p.State == StateRecovering
	})
	_ = m.RestartProcess("p0", "false")
	waitFor("the restarted process to exit", func() bool {
		p, ok := m.Lookup("p0")
		return ok && p.State == StateRecovering
	})
	_ = m.RestartProcess("p0", "false")
	waitFor("the process to be removed after the attempt cap", func() bool {
		_, ok := m.Lookup("p0")
		return !ok
	})

	sawFail := false
	drainEvents(m, func(e Event) bool {
		if e.Kind == "fail" {
			sawFail = true
		}
		return sawFail
	})
	if !sawFail {
		t.Fatal("expected fail event after attempt cap")
	}
}

func TestLockReclaimsStalePID(t *testing.T) {
	m := testManager(t)
	// Write a lock file claiming a pid that cannot possibly be alive.
	lockPath := filepath.Join(m.logsDir, lockName(m.workdir, "sleep"))
	if err := os.WriteFile(lockPath, []byte("9999999"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start("sleep", "sleep 30"); err != nil {
		t.Fatalf("stale lock reclaim failed: %v", err)
	}
}

func TestLockRemovedAfterStop(t *testing.T) {
	m1 := testManager(t)
	dir := m1.workdir
	p, err := m1.Start("sleep", "sleep 30")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	m1.Stop(p.ID)
	// handleExit releases the lock before it drops the process from the
	// table, so once Lookup misses the lock is gone.
	eventually(func() bool {
		_, ok := m1.Lookup(p.ID)
		return !ok
	})

	m2 := NewManager(dir, run.Config{}, nil, config.Settings{}, posture.Defaults(), tools.Capabilities{})
	if _, err := m2.Start("sleep", "sleep 30"); err != nil {
		t.Fatalf("start after stop failed: %v", err)
	}
}

func TestLogGrepLineNumbersAndContext(t *testing.T) {
	m := testManager(t)
	entry, _ := m.Start("echo", "echo one && echo two && echo MATCH && echo four")
	var out string
	eventually(func() bool {
		var err error
		if out, err = m.LogGrep(entry.ID, "MATCH", 10, 1); err != nil {
			t.Fatalf("LogGrep: %v", err)
		}
		return strings.Contains(out, "four")
	})
	if !strings.Contains(out, fmt.Sprintf("%s:3: MATCH", entry.ID)) {
		t.Fatalf("expected MATCH line, got %q", out)
	}
	if !strings.Contains(out, "two") || !strings.Contains(out, "four") {
		t.Fatalf("expected context lines, got %q", out)
	}
	if strings.Contains(out, "one") {
		t.Fatalf("did not expect context beyond one line, got %q", out)
	}
}

func TestTailAfterExit(t *testing.T) {
	m := testManager(t)
	p, err := m.Start("echo", "echo alpha && echo beta")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	// A process that exits unexpectedly stays in the active map in the
	// recovering state; Tail should still resolve it by name.
	var tail string
	eventually(func() bool {
		if tail, err = m.Tail("echo", 10); err != nil {
			t.Fatalf("Tail: %v", err)
		}
		return strings.Contains(tail, "beta")
	})
	if !strings.Contains(tail, "alpha") || !strings.Contains(tail, "beta") {
		t.Fatalf("tail = %q, want alpha and beta", tail)
	}
	_ = p
}

func TestHistorySurvivesStop(t *testing.T) {
	m := testManager(t)
	p, err := m.Start("echo", "echo alpha && sleep 60")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	// Stop only once alpha is in the log, so the tail below has it.
	eventually(func() bool {
		tail, _ := m.TailByID(p.ID, 10)
		return strings.Contains(tail, "alpha")
	})
	if err := m.Stop(p.ID); err != nil {
		t.Fatalf("stop: %v", err)
	}
	eventually(func() bool {
		_, ok := m.Lookup(p.ID)
		return !ok
	})

	// Stopped processes are removed from the active map, but their snapshot
	// and log path are preserved in history under the process name.
	if _, ok := m.Lookup(p.ID); ok {
		t.Fatal("stopped process should not be in active map")
	}
	hist, ok := m.ProcessByName("echo")
	if !ok {
		t.Fatal("expected history entry for echo")
	}
	if hist.LogPath == "" {
		t.Fatal("history must retain the log path")
	}

	tail, err := m.Tail("echo", 10)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if !strings.Contains(tail, "alpha") {
		t.Fatalf("tail = %q, want alpha", tail)
	}
}

func TestTailByIDAndLogDirectory(t *testing.T) {
	m := testManager(t)
	// The default log directory should sit under BELAI_HOME/belai/logs.
	if !strings.Contains(m.logsDir, string(filepath.Separator)+"logs") {
		t.Fatalf("logsDir = %q, want .../logs", m.logsDir)
	}
	p, err := m.Start("echo", "echo hello log")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	var tail string
	eventually(func() bool {
		if tail, err = m.TailByID(p.ID, 10); err != nil {
			t.Fatalf("TailByID: %v", err)
		}
		return strings.Contains(tail, "hello log")
	})
	if !strings.Contains(tail, "hello log") {
		t.Fatalf("tail = %q, want hello log", tail)
	}
}

// eventually polls ok for up to five seconds. A process's output reaches its
// log a little after it is written, later still under -race on a loaded
// runner, so a test that reads a log waits for the line, not a fixed sleep.
func eventually(ok func() bool) {
	for deadline := time.Now().Add(5 * time.Second); !ok() && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
}

func drainEvents(m *Manager, stop func(Event) bool) {
	timeout := time.After(2 * time.Second)
	for {
		select {
		case e := <-m.Events():
			if stop(e) {
				return
			}
		case <-timeout:
			return
		}
	}
}
