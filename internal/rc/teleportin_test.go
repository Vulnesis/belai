package rc

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// The website names the session to continue as teleportSession.
func TestDispatchTeleportInFields(t *testing.T) {
	var d sessionsync.Dispatch
	body := `{"id":"d1","kind":"teleport_in","cwd":"/w","prompt":"carry on","teleportSession":"0b6f9a3e-1111-4222-8333-444455556666","push":true}`
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatal(err)
	}
	if d.TeleportSession != "0b6f9a3e-1111-4222-8333-444455556666" || !d.Push || d.Prompt != "carry on" {
		t.Fatalf("got %+v", d)
	}
}

// teleportInDaemon is a daemon that offers one directory and holds, as a
// teleport would have written it, one session for dir (the offered directory
// when worktree is false, a directory outside the offer otherwise).
func teleportInDaemon(t *testing.T, worktree bool, hook func(TeleportedIn) (TeleportedIn, error)) (d *Daemon, offered, dir, written string, started *[]Child, calls *[]string) {
	t.Helper()
	t.Setenv("BELAI_HOME", t.TempDir())
	offered, _ = Normalize(t.TempDir())
	dir = offered
	if worktree {
		dir, _ = Normalize(t.TempDir())
	}
	store := session.NewStoreAt(t.TempDir())
	key, err := session.KeyFor(dir)
	if err != nil {
		t.Fatal(err)
	}
	written = session.MustID()
	w, err := session.NewWriter(store, key, written, session.Meta{Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	w.User("hello")
	w.Assistant("hi", nil, nil)
	started, calls = &[]Child{}, &[]string{}
	d, err = New(Options{
		Factory: &fakeFactory{}, HostID: testHost, Dirs: []Dir{{Path: offered, Name: "proj", Source: SourceArg}}, Max: 2,
		Inventory: func() Inventory { return Inventory{} },
		Sessions:  store,
		Start: func(c Child) (int, func() error, error) {
			*started = append(*started, c)
			return 999999, func() error { select {} }, nil
		},
		TeleportIn: func(_ context.Context, cwd, ref string, push bool, say func(string)) (TeleportedIn, error) {
			*calls = append(*calls, cwd+"|"+ref+"|"+map[bool]string{true: "push", false: "nopush"}[push])
			say("reading the transcript")
			return hook(TeleportedIn{Dir: dir, SessionID: written, Notices: []string{"created a worktree\x1b[31m", ""}})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return d, offered, dir, written, started, calls
}

const originSession = "0b6f9a3e-1111-4222-8333-444455556666"

// A teleport_in runs the teleport in the offered directory, then starts a
// session that resumes what the teleport wrote, and only then tells the
// backend which session continues it.
func TestWebTeleportInStartsTheContinuedSession(t *testing.T) {
	for _, worktree := range []bool{false, true} {
		var acked []string
		d, offered, dir, written, started, calls := teleportInDaemon(t, worktree, func(ti TeleportedIn) (TeleportedIn, error) {
			ti.Ack = func(_ context.Context, sid string) error { acked = append(acked, sid); return nil }
			ti.Refuse = func(context.Context, string) { t.Error("refused") }
			return ti, nil
		})
		r := sessionsync.Dispatch{ID: "d1", Kind: "teleport_in", Cwd: offered, Prompt: "  carry on  ", TeleportSession: originSession, Push: true}
		cwd, prompt, why := d.checkTeleportIn(r)
		if why != "" || cwd != offered || prompt != "carry on" {
			t.Fatalf("check: %q %q %q", cwd, prompt, why)
		}
		sid, report, why := d.webTeleportIn(t.Context(), r, cwd, prompt)
		if why != "" || !session.ValidID(sid) || sid == written || sid == originSession {
			t.Fatalf("worktree=%v: %q %q", worktree, sid, why)
		}
		if !slices.Equal(*calls, []string{offered + "|" + originSession + "|push"}) {
			t.Fatalf("hook calls = %v", *calls)
		}
		if len(*started) != 1 {
			t.Fatalf("started %d children", len(*started))
		}
		c := (*started)[0]
		if c.Cwd != dir || c.Resume != written || c.SessionID != sid || c.Prompt != "carry on" || c.Dispatch != "d1" || c.Fork != "" {
			t.Fatalf("child = %+v", c)
		}
		if !slices.Equal(acked, []string{sid}) {
			t.Fatalf("acked %v, want the running session %s", acked, sid)
		}
		if report != "created a worktree[31m" && report != "created a worktree" {
			t.Fatalf("report = %q", report)
		}
		d.mu.Lock()
		changed := d.worktreesChanged
		d.mu.Unlock()
		if changed != worktree {
			t.Fatalf("worktreesChanged = %v with worktree=%v", changed, worktree)
		}
	}
}

// A teleport that fails starts nothing, and one whose session cannot be
// started is closed with the reason so nothing it made is kept.
func TestWebTeleportInRefusals(t *testing.T) {
	d, offered, _, _, started, _ := teleportInDaemon(t, false, func(TeleportedIn) (TeleportedIn, error) {
		return TeleportedIn{}, errors.New("the origin host did not answer in time; is belai rc running there?")
	})
	r := sessionsync.Dispatch{ID: "d1", Kind: "teleport_in", Cwd: offered, Prompt: "go", TeleportSession: originSession}
	if _, _, why := d.webTeleportIn(t.Context(), r, offered, "go"); !strings.Contains(why, "did not answer") || len(*started) != 0 {
		t.Fatalf("why = %q, started %d", why, len(*started))
	}

	var refused []string
	d, offered, _, _, started, _ = teleportInDaemon(t, false, func(ti TeleportedIn) (TeleportedIn, error) {
		// The session the teleport says it wrote is not in this host's store.
		ti.SessionID = session.MustID()
		ti.Ack = func(context.Context, string) error { t.Error("acked"); return nil }
		ti.Refuse = func(_ context.Context, why string) { refused = append(refused, why) }
		return ti, nil
	})
	r.Cwd = offered
	if _, _, why := d.webTeleportIn(t.Context(), r, offered, "go"); why != "this host has no such session" || len(*started) != 0 {
		t.Fatalf("why = %q, started %d", why, len(*started))
	}
	if !slices.Equal(refused, []string{"this host has no such session"}) {
		t.Fatalf("refused = %v", refused)
	}

	// The backend not recording it is a notice: the session runs.
	d, offered, _, _, started, _ = teleportInDaemon(t, false, func(ti TeleportedIn) (TeleportedIn, error) {
		ti.Ack = func(context.Context, string) error { return errors.New("503") }
		return ti, nil
	})
	r.Cwd = offered
	sid, report, why := d.webTeleportIn(t.Context(), r, offered, "go")
	if why != "" || sid == "" || len(*started) != 1 || !strings.Contains(report, "did not record the teleport") {
		t.Fatalf("%q %q %q", sid, report, why)
	}
}

func TestCheckTeleportIn(t *testing.T) {
	d, offered, _, _, _, _ := teleportInDaemon(t, false, func(ti TeleportedIn) (TeleportedIn, error) { return ti, nil })
	ok := sessionsync.Dispatch{Kind: "teleport_in", Cwd: offered, Prompt: "go", TeleportSession: originSession}
	if _, _, why := d.checkTeleportIn(ok); why != "" {
		t.Fatal(why)
	}
	for name, f := range map[string]func(*sessionsync.Dispatch){
		"no session":      func(r *sessionsync.Dispatch) { r.TeleportSession = "" },
		"a path":          func(r *sessionsync.Dispatch) { r.TeleportSession = "../../etc/passwd" },
		"a prefix":        func(r *sessionsync.Dispatch) { r.TeleportSession = "0b6f9a3e" },
		"another dir":     func(r *sessionsync.Dispatch) { r.Cwd = t.TempDir() },
		"no prompt":       func(r *sessionsync.Dispatch) { r.Prompt = " \n " },
		"a relative path": func(r *sessionsync.Dispatch) { r.Cwd = "." },
	} {
		r := ok
		f(&r)
		if _, _, why := d.checkTeleportIn(r); why == "" {
			t.Errorf("%s: taken", name)
		}
	}
	// Full: the limit of sessions is a refusal before anything is asked.
	d.mu.Lock()
	d.sessions["a"], d.sessions["b"] = &child{}, &child{}
	d.mu.Unlock()
	if _, _, why := d.checkTeleportIn(ok); !strings.Contains(why, "limit of sessions") {
		t.Fatalf("full host: %q", why)
	}
	// A host with no teleport of its own (joined to Keleustes) takes none.
	if _, _, why := (&Daemon{}).checkTeleportIn(ok); !strings.Contains(why, "does not take a teleport") {
		t.Fatalf("no hook: %q", why)
	}
}

func TestTeleportInReport(t *testing.T) {
	if got := teleportInReport(nil); got != "" {
		t.Fatalf("empty = %q", got)
	}
	long := teleportInReport([]string{strings.Repeat("é", 400), strings.Repeat("b", 400)})
	if len(long) > maxTeleportInReport+len("…") || !strings.HasSuffix(long, "…") {
		t.Fatalf("len %d", len(long))
	}
	if got := teleportInReport([]string{"one\ntwo", "three"}); strings.Contains(got, "\n") || !strings.Contains(got, "; three") {
		t.Fatalf("got %q", got)
	}
}
