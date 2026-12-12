// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package rc

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/agentstore"
	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/harnessdetect"
	"github.com/vulnesis/belai/internal/harnessrun"
	"github.com/vulnesis/belai/internal/nativelive"
	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/teleport"
)

const (
	nsClaudeID = "aaaa1111-2222-4333-8444-555566667777"
	nsTid      = "0190f0a2-6b7e-7c1d-8a52-0d9e4f1b7a33"
)

// nativeDaemon is a daemon that lists native sessions, offering dir, with
// home as its native home; harness children run as `true`.
func nativeDaemon(t *testing.T, ff Factory, dir, home string) *Daemon {
	t.Helper()
	if !harnessrun.Supported {
		t.Skip("this platform runs no harness sessions")
	}
	t.Setenv("BELAI_HOME", t.TempDir())
	exe, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true binary")
	}
	if ff == nil {
		ff = newFake()
	}
	d, err := New(Options{Factory: ff, HostID: testHost, Exe: exe, Max: 4, NativeSessions: true,
		NativeRoots: nativelive.Roots{Home: home}, Dirs: []Dir{{Path: dir, Name: "proj", Source: SourceArg}},
		Inventory: func() Inventory { return Inventory{} }})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// entry is a listed native session row for the index.
func entry(harnessID, id, cwd, live string, resumable bool, format agentstore.Format, path string) nativeEntry {
	pb := &nodev1.NativeSession{Harness: harnessID, NativeId: id, Format: string(format), Cwd: cwd, Live: live, Resumable: resumable,
		Key: nativelive.Key(harnessID, id, path)}
	if live == nativelive.Live {
		pb.LivePid = 4242
	}
	return nativeEntry{pb: pb, path: path, format: format}
}

func withCatalog(t *testing.T, hs ...harnessdetect.Harness) {
	t.Helper()
	prev := harnessdetect.Default.All()
	harnessdetect.Default.Set(hs)
	t.Cleanup(func() { harnessdetect.Default.Set(prev) })
}

// Sessions listed before the harnesses were detected say theirs does not work
// here; the detection has them listed again rather than leaving it at that.
func TestNativeListedAgainOnDetection(t *testing.T) {
	proj, _ := Normalize(t.TempDir())
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(claudeStore(t, home, proj), old, old); err != nil {
		t.Fatal(err)
	}
	d := nativeDaemon(t, nil, proj, home)
	withCatalog(t)
	ctx, cancel := context.WithCancel(t.Context())
	kick, done := make(chan struct{}, 1), make(chan struct{})
	go func() { defer close(done); d.watchNative(ctx, kick) }()
	defer func() { cancel(); <-done }()
	waitResumable := func(want bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if e, ok := d.natives().find("claude-code", nsClaudeID); ok && e.pb.GetResumable() == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("never listed with resumable = %v", want)
			}
		}
	}
	waitResumable(false)
	harnessdetect.Default.Set([]harnessdetect.Harness{{ID: "claude-code", Name: "Claude Code", State: harnessdetect.StateLaunch, Resume: true}})
	kick <- struct{}{}
	waitResumable(true)
}

// A row says what may be done with a session and why not: a live one is
// followed, an uncertain one needs the owner, one outside the offered
// directories or in a store belai does not read is not resumed, and one in a
// teleportable format teleports unless it is running.
func TestNativeSessionRow(t *testing.T) {
	dir, _ := Normalize(t.TempDir())
	dirs := []Dir{{Path: dir}}
	cat := &harnessdetect.Catalog{}
	cat.Set([]harnessdetect.Harness{{ID: "claude-code", Name: "Claude Code", State: harnessdetect.StateLaunch, Resume: true}})
	src := agentstore.Source{Agent: "claude-code", Format: agentstore.FormatJSONLClaude, Path: "/h/.claude/projects/x/" + nsClaudeID + ".jsonl",
		SessionID: nsClaudeID, Project: dir, Title: "fix\x1b[31m it", Turns: 4, Size: 900, ModTime: time.UnixMilli(1000)}
	idle := nativeSessionPB(src, nativelive.State{Live: nativelive.Idle}, dirs, cat)
	if !idle.GetResumable() || !idle.GetTeleportable() || !idle.GetCwdOffered() || idle.GetRefusal() != "" ||
		idle.GetHarness() != "claude-code" || idle.GetTurns() != 4 || strings.ContainsRune(idle.GetTitle(), 0x1b) {
		t.Fatalf("idle = %+v", idle)
	}
	if idle.GetKey() != nativelive.Key("claude-code", nsClaudeID, src.Path) || strings.Contains(idle.String(), src.Path) {
		t.Fatalf("key = %q (the path must not travel)", idle.GetKey())
	}
	live := nativeSessionPB(src, nativelive.State{Live: nativelive.Live, PID: 9}, dirs, cat)
	if live.GetTeleportable() || live.GetLivePid() != 9 || !strings.Contains(live.GetRefusal(), "follow") {
		t.Fatalf("live = %+v", live)
	}
	if u := nativeSessionPB(src, nativelive.State{Live: nativelive.Uncertain}, dirs, cat); !u.GetTeleportable() || !strings.Contains(u.GetRefusal(), "confirmation") {
		t.Fatalf("uncertain = %+v", u)
	}
	other := src
	other.Project = "/somewhere/else"
	if o := nativeSessionPB(other, nativelive.State{Live: nativelive.Idle}, dirs, cat); o.GetCwdOffered() || !strings.Contains(o.GetRefusal(), "does not offer") {
		t.Fatalf("unoffered = %+v", o)
	}
	vs := agentstore.Source{Agent: "copilot-vscode", Format: agentstore.FormatJSONVSCode, Path: "/h/c.json", SessionID: "c1", Project: dir}
	if v := nativeSessionPB(vs, nativelive.State{Live: nativelive.Idle}, dirs, cat); v.GetResumable() || v.GetTeleportable() || v.GetRefusal() == "" {
		t.Fatalf("vscode = %+v", v)
	}
	codex := agentstore.Source{Agent: "codex", Format: agentstore.FormatJSONLCodex, Path: "/h/r.jsonl", SessionID: "c2", Project: dir}
	if c := nativeSessionPB(codex, nativelive.State{Live: nativelive.Idle}, dirs, cat); c.GetResumable() || !strings.Contains(c.GetRefusal(), "not installed") {
		t.Fatalf("undetected harness = %+v", c)
	}
}

// The first frame is the whole list, later ones the changes; a frame that
// was not committed (the link could not queue it) is offered again.
func TestNativeIndexFrames(t *testing.T) {
	n := &nativeIndex{byKey: map[string]nativeEntry{}, changed: make(chan struct{}, 1)}
	a := entry("pi", "a", "/w", nativelive.Idle, true, agentstore.FormatJSONLPi, "/a")
	b := entry("pi", "b", "/w", nativelive.Idle, true, agentstore.FormatJSONLPi, "/b")
	if !n.replace([]nativeEntry{a, b}, 1) {
		t.Fatal("a new list is a change")
	}
	f, commit := n.frame(true)
	if !f.GetFull() || len(f.GetUpsert()) != 2 {
		t.Fatalf("full = %+v", f)
	}
	commit()
	if f, _ := n.frame(false); f != nil {
		t.Fatalf("no change, got %+v", f)
	}
	b2 := entry("pi", "b", "/w", nativelive.Live, false, agentstore.FormatJSONLPi, "/b")
	if n.replace([]nativeEntry{a, b}, 2) {
		t.Fatal("the same list is no change")
	}
	n.replace([]nativeEntry{b2}, 3)
	f, commit = n.frame(false)
	if f.GetFull() || len(f.GetUpsert()) != 1 || f.GetUpsert()[0].GetLive() != nativelive.Live || !slices.Equal(f.GetRemoved(), []string{a.pb.GetKey()}) {
		t.Fatalf("delta = %+v", f)
	}
	// Not committed: offered again.
	if again, _ := n.frame(false); again == nil || len(again.GetRemoved()) != 1 {
		t.Fatalf("uncommitted delta lost: %+v", again)
	}
	commit()
	if f, _ := n.frame(false); f != nil {
		t.Fatalf("after commit = %+v", f)
	}
}

func TestCheckNativeAdopt(t *testing.T) {
	key := strings.Repeat("ab", 32)
	for name, c := range map[string]struct {
		fd   *nodev1.Dispatch
		kind string
		ok   bool
	}{
		"resume":       {&nodev1.Dispatch{NativeAdopt: "resume", NativeKey: key}, "session", true},
		"confirm":      {&nodev1.Dispatch{NativeAdopt: "resume", NativeKey: key, Options: map[string]string{"native_confirm": "uncertain"}}, "session", true},
		"worker":       {&nodev1.Dispatch{NativeAdopt: "resume", NativeKey: key}, "worker", false},
		"no adopt":     {&nodev1.Dispatch{NativeKey: key}, "session", false},
		"bad action":   {&nodev1.Dispatch{NativeAdopt: "fork", NativeKey: key}, "session", false},
		"bad key":      {&nodev1.Dispatch{NativeAdopt: "resume", NativeKey: "../x"}, "session", false},
		"resume id":    {&nodev1.Dispatch{NativeAdopt: "resume", NativeKey: key, HarnessResume: "x"}, "session", false},
		"attachments":  {&nodev1.Dispatch{NativeAdopt: "resume", NativeKey: key, Attachments: []*nodev1.Attachment{{Name: "a"}}}, "session", false},
		"confirm word": {&nodev1.Dispatch{NativeAdopt: "resume", NativeKey: key, Options: map[string]string{"native_confirm": "live"}}, "session", false},
	} {
		if got := checkFactoryExtras(c.fd, c.kind) == ""; got != c.ok {
			t.Errorf("%s: ok = %v, want %v (%s)", name, got, c.ok, checkFactoryExtras(c.fd, c.kind))
		}
	}
	// The adoption's own option keys are not session settings.
	fd := &nodev1.Dispatch{NativeAdopt: "teleport_in", NativeKey: key, Options: map[string]string{"teleport_id": nsTid, "native_confirm": "uncertain"}}
	if why := checkFactoryOptions(dispatchOptions(fd), false); why != "" {
		t.Fatal(why)
	}
	if why := checkFactoryOptions(dispatchOptions(&nodev1.Dispatch{Options: map[string]string{"teleport_id": nsTid}}), false); why == "" {
		t.Fatal("teleport_id without native_adopt was taken")
	}
}

// Resuming a native session refuses a live one (follow instead), an
// uncertain one without the owner's confirmation, one outside the offered
// directories, an unknown key and another harness; a confirmed one goes on
// to the harness start. Following needs a running session. Each attempt is
// one dispatch, refused with its reason.
func TestNativeAdoptRefusals(t *testing.T) {
	proj, _ := Normalize(t.TempDir())
	d := nativeDaemon(t, nil, proj, t.TempDir())
	live := entry("claude-code", "live-1", proj, nativelive.Live, true, agentstore.FormatJSONLClaude, "/s/live-1.jsonl")
	unsure := entry("claude-code", "unsure-1", proj, nativelive.Uncertain, true, agentstore.FormatJSONLClaude, "/s/unsure-1.jsonl")
	away := entry("claude-code", "away-1", "/not/offered", nativelive.Idle, true, agentstore.FormatJSONLClaude, "/s/away-1.jsonl")
	idle := entry("claude-code", "idle-1", proj, nativelive.Idle, true, agentstore.FormatJSONLClaude, "/s/idle-1.jsonl")
	noresume := entry("github-copilot", "c-1", proj, nativelive.Idle, false, agentstore.FormatJSONGeneric, "/s/c-1.json")
	noresume.pb.Refusal = "belai does not read this harness's session store"
	d.natives().replace([]nativeEntry{live, unsure, away, idle, noresume}, 1)
	start := func(action string, e nativeEntry, opts map[string]string, harnessID string) (string, string) {
		sid, _, why, _ := d.factoryStart(t.Context(), &nodev1.Dispatch{Id: "n-" + action + "-" + e.pb.GetNativeId(), Kind: "session",
			NativeAdopt: action, NativeKey: e.pb.GetKey(), Options: opts, Harness: harnessID}, nil)
		return sid, why
	}
	for name, c := range map[string]struct {
		action string
		e      nativeEntry
		opts   map[string]string
		h      string
		want   string
	}{
		"live":          {"resume", live, nil, "", "follow it instead"},
		"uncertain":     {"resume", unsure, nil, "", "owner's confirmation"},
		"confirmed":     {"resume", unsure, map[string]string{"native_confirm": "uncertain"}, "", "does not offer that harness"},
		"unoffered":     {"resume", away, nil, "", "does not offer the directory"},
		"not resumable": {"resume", noresume, nil, "", "does not read"},
		"harness":       {"resume", idle, nil, "codex", "another harness"},
		"idle resume":   {"resume", idle, nil, "", "does not offer that harness"},
		"follow idle":   {"follow", idle, nil, "", "not running"},
		"unknown":       {"resume", nativeEntry{pb: &nodev1.NativeSession{Key: strings.Repeat("cd", 32)}}, nil, "", "not listed"},
	} {
		if sid, why := start(c.action, c.e, c.opts, c.h); sid != "" || !strings.Contains(why, c.want) {
			t.Errorf("%s: sid %q why %q, want %q", name, sid, why, c.want)
		}
	}
	// A follow of a live session starts a read-only child: no prompt, no
	// grant, the daemon's own store path.
	sid, why := start("follow", live, nil, "")
	if why != "" || sid == "" {
		t.Fatalf("follow: %q %q", sid, why)
	}
	args := followChildArgs("d1", "s1", "claude-code", "live-1", "/s/live-1.jsonl", 4242)
	if !slices.Contains(args, "-follow") || slices.Contains(args, "-controls") || !slices.Contains(args, "4242") {
		t.Fatalf("follow argv = %v", args)
	}
	// The advert says the host lists native sessions and takes adoptions.
	o := d.factoryAdvert()
	if !o.NativeSessions || !slices.Contains(o.DispatchFeatures, "native_adopt") || slices.Contains(factoryDispatchFeatures, "native_adopt") {
		t.Fatalf("advert = %v %v", o.NativeSessions, o.DispatchFeatures)
	}
}

// claudeStore writes a Claude Code transcript under home for cwd.
func claudeStore(t *testing.T, home, cwd string) string {
	t.Helper()
	path := filepath.Join(nativeport.ClaudeDir(home, cwd), nsClaudeID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","sessionId":"` + nsClaudeID + `","cwd":"` + cwd + `","message":{"role":"user","content":"fix it"}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A teleport job naming a stopped native session uploads it as a native
// bundle (header and payload agree, the store path stays behind); a running
// one is refused, as is a running belai harness session, while a stopped
// harness session goes as its native session.
func TestNativeTeleportOrigin(t *testing.T) {
	proj, _ := Normalize(t.TempDir())
	home := t.TempDir()
	path := claudeStore(t, home, proj)
	ff := newFake()
	d := nativeDaemon(t, ff, proj, home)
	idle := entry("claude-code", nsClaudeID, proj, nativelive.Idle, true, agentstore.FormatJSONLClaude, path)
	idle.pb.Title = "fix it"
	running := entry("pi", "pi-1", proj, nativelive.Live, true, agentstore.FormatJSONLPi, "/s/pi-1.jsonl")
	d.natives().replace([]nativeEntry{idle, running}, 1)

	out, why, err := d.teleportUpload(t.Context(), teleportJob{TeleportID: nsTid, ToNode: "node-2", NativeKey: idle.pb.GetKey(), DstCwd: "/srv/app"})
	if err != nil || why != "" {
		t.Fatalf("upload: %v %q", err, why)
	}
	var res map[string]any
	_ = json.Unmarshal(out, &res)
	if res["native"] != "jsonl-claude" {
		t.Errorf("output = %s", out)
	}
	ff.mu.Lock()
	up := ff.uploads[len(ff.uploads)-1]
	ff.mu.Unlock()
	m := up.u.Native
	if m == nil || m.GetKey() != idle.pb.GetKey() || m.GetDstCwd() != "/srv/app" || m.GetSrcCwd() != proj || m.GetNativeId() != nsClaudeID || up.u.SessionID != "" {
		t.Fatalf("header = %+v", up.u)
	}
	b, err := teleport.DecodeBundle(up.data)
	if err != nil || b.Native == nil || b.Native.Check() != nil || len(b.Entries) != 0 {
		t.Fatalf("bundle = %+v %v", b, err)
	}
	if strings.Contains(string(up.data), path) {
		t.Error("the store path travelled")
	}
	// The header names every file the bundle carries, with its sum and size.
	if !sameParts(m.GetFiles(), b.Native.Parts()) || len(m.GetFiles()) != 1 || m.GetFiles()[0].GetSize() == 0 {
		t.Fatalf("header files = %+v, bundle parts = %+v", m.GetFiles(), b.Native.Parts())
	}

	// Asked for, the files beside the transcript go too, and the header says so.
	job, why := parseTeleportJob(`{"task":"teleport_upload","teleportId":"` + nsTid + `","nativeKey":"` + idle.pb.GetKey() + `","toNode":"node-2","sidecars":true}`)
	if why != "" || !job.Sidecars {
		t.Fatalf("sidecars job: %q %+v", why, job)
	}
	if _, why, err := d.teleportUpload(t.Context(), job); why != "" || err != nil {
		t.Fatalf("sidecars: %q %v", why, err)
	}
	ff.mu.Lock()
	files := ff.uploads[len(ff.uploads)-1].u.Native.GetFiles()
	ff.mu.Unlock()
	if len(files) != 2 || files[1].GetName() != nativeport.SidecarsName {
		t.Errorf("sidecars header = %+v", files)
	}
	if !slices.Contains(d.factoryAdvert().DispatchFeatures, featureNativeSidecars) {
		t.Error("sidecars are not advertised")
	}

	if _, why, _ := d.teleportUpload(t.Context(), teleportJob{TeleportID: nsTid, ToNode: "node-2", NativeKey: running.pb.GetKey()}); why != NativeRunningRefusal {
		t.Errorf("running native = %q", why)
	}
	// Live is never moved, even with the owner's confirmation; uncertain is
	// moved only with it.
	if _, why, _ := d.teleportUpload(t.Context(), teleportJob{TeleportID: nsTid, ToNode: "node-2", NativeKey: running.pb.GetKey(), NativeConfirm: "uncertain"}); why != NativeRunningRefusal {
		t.Errorf("confirmed live native = %q", why)
	}
	unsure := entry("claude-code", nsClaudeID, proj, nativelive.Uncertain, true, agentstore.FormatJSONLClaude, path)
	d.natives().replace([]nativeEntry{unsure, running}, 2)
	if _, why, _ := d.teleportUpload(t.Context(), teleportJob{TeleportID: nsTid, ToNode: "node-2", NativeKey: unsure.pb.GetKey()}); why != NativeUncertainRefusal {
		t.Errorf("unconfirmed uncertain native = %q", why)
	}
	if _, why, err := d.teleportUpload(t.Context(), teleportJob{TeleportID: nsTid, ToNode: "node-2", NativeKey: unsure.pb.GetKey(), NativeConfirm: "uncertain"}); why != "" || err != nil {
		t.Errorf("confirmed uncertain native = %q %v", why, err)
	}
	d.natives().replace([]nativeEntry{idle, running}, 3)
	if _, why, _ := d.teleportUpload(t.Context(), teleportJob{TeleportID: nsTid, ToNode: "node-2", NativeKey: strings.Repeat("ef", 32)}); !strings.Contains(why, "not listed") {
		t.Errorf("unknown key = %q", why)
	}
	for _, p := range []string{
		`{"task":"teleport_upload","teleportId":"` + nsTid + `","nativeKey":"` + idle.pb.GetKey() + `","toNode":"n2","dstCwd":"/srv/app"}`,
		`{"task":"teleport_upload","teleportId":"` + nsTid + `","nativeKey":"` + idle.pb.GetKey() + `","toNode":"n2","nativeConfirm":"uncertain"}`,
	} {
		if _, why := parseTeleportJob(p); why != "" {
			t.Errorf("%s: %s", p, why)
		}
	}
	for _, p := range []string{
		`{"task":"teleport_upload","teleportId":"` + nsTid + `","nativeKey":"../x","toNode":"n2"}`,
		`{"task":"teleport_upload","teleportId":"` + nsTid + `","nativeKey":"` + idle.pb.GetKey() + `","sessionId":"x","toNode":"n2"}`,
		`{"task":"teleport_upload","teleportId":"` + nsTid + `","nativeKey":"` + idle.pb.GetKey() + `","toNode":"n2","dstCwd":"rel/dir"}`,
		`{"task":"teleport_upload","teleportId":"` + nsTid + `","nativeKey":"` + idle.pb.GetKey() + `","toNode":"n2","nativeConfirm":"live"}`,
		`{"task":"teleport_upload","teleportId":"` + nsTid + `","sessionId":"s1","toNode":"n2","nativeConfirm":"uncertain"}`,
	} {
		if _, why := parseTeleportJob(p); why == "" {
			t.Errorf("%s: accepted", p)
		}
	}
}

// A belai harness session: refused while it runs, sent as its native
// session once stopped.
func TestHarnessSessionTeleportNarrowed(t *testing.T) {
	dir, store := tpOrigin(t)
	home := t.TempDir()
	path := claudeStore(t, home, dir)
	ff := newFake()
	d := nativeDaemon(t, ff, dir, home)
	d.o.Sessions = store
	const hs = "77777777-2222-4333-8444-555555555555"
	key, _ := sessionKey(dir)
	writeHarnessSession(t, store, key, hs, dir, nsClaudeID)
	d.natives().replace([]nativeEntry{entry("claude-code", nsClaudeID, dir, nativelive.Idle, true, agentstore.FormatJSONLClaude, path)}, 1)

	d.mu.Lock()
	d.sessions[hs] = &child{RunningSession{ID: hs}}
	d.mu.Unlock()
	if _, why, _ := d.teleportUpload(t.Context(), teleportJob{TeleportID: tpID, SessionID: hs, ToNode: "node-2"}); why != HarnessTeleportRefusal {
		t.Fatalf("running harness session = %q", why)
	}
	d.mu.Lock()
	delete(d.sessions, hs)
	d.mu.Unlock()
	if _, why, err := d.teleportUpload(t.Context(), teleportJob{TeleportID: tpID, SessionID: hs, ToNode: "node-2"}); why != "" || err != nil {
		t.Fatalf("stopped harness session = %q %v", why, err)
	}
	ff.mu.Lock()
	defer ff.mu.Unlock()
	if len(ff.uploads) != 1 || ff.uploads[0].u.Native == nil || ff.uploads[0].u.Native.GetNativeId() != nsClaudeID {
		t.Fatalf("uploads = %+v", ff.uploads)
	}
}

func sessionKey(dir string) (session.Key, error) { return session.KeyFor(dir) }

// writeHarnessSession stores a belai harness session whose start line names
// its native session, as the harness runner writes it.
func writeHarnessSession(t *testing.T, store *session.Store, key session.Key, sid, dir, nativeID string) {
	t.Helper()
	meta := session.Meta{Schema: session.SchemaVersion, Cwd: dir}.ToEntry("")
	start := session.Entry{ID: "harness_start", ParentID: meta.ID, Type: "system", Content: "Claude Code started", Timestamp: 2,
		Meta: map[string]any{"harness": "claude-code", "own": "harness_start", "nativeId": nativeID}}
	line := session.Entry{ID: "h-1", ParentID: start.ID, Type: "assistant", Role: "assistant", Content: "ok", Timestamp: 3,
		Meta: map[string]any{"harness": "claude-code"}}
	if err := store.Import(key, sid, []session.Entry{meta, start, line}); err != nil {
		t.Fatal(err)
	}
}

// downloadFactory serves one teleport bundle to teleport_in.
type downloadFactory struct {
	*fakeFactory
	bundle factorylink.TeleportBundle
}

func (f *downloadFactory) DownloadTeleport(_ context.Context, id string) (factorylink.TeleportBundle, error) {
	return f.bundle, nil
}

// teleport_in imports the bundle into this host's Claude Code store under
// the offered directory and resumes it; a bundle for another key, or one
// whose header and payload disagree, is refused before anything is written.
func TestNativeTeleportIn(t *testing.T) {
	src, srcHome := t.TempDir(), t.TempDir()
	path := claudeStore(t, srcHome, src)
	dlg, _ := nativeport.For("jsonl-claude")
	p, err := dlg.Export(context.Background(), nativeport.Source{Harness: "claude-code", NativeID: nsClaudeID, Path: path, Cwd: src}, nativeport.Options{})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := teleport.EncodeBundle(teleport.NewNativeBundle(p))
	key := nativelive.Key("claude-code", nsClaudeID, path)
	meta := &nodev1.NativeBundleMeta{Harness: "claude-code", Format: "jsonl-claude", NativeId: nsClaudeID, SrcCwd: src, Key: key}
	proj, _ := Normalize(t.TempDir())
	home := t.TempDir()
	ff := &downloadFactory{fakeFactory: newFake(), bundle: factorylink.TeleportBundle{TeleportID: nsTid, FromNode: "node-1", Native: meta, Data: data}}
	d := nativeDaemon(t, ff, proj, home)
	withCatalog(t, harnessdetect.Harness{ID: "claude-code", Name: "Claude Code", State: harnessdetect.StateLaunch, Resume: true})
	start := func(k string) (string, string) {
		sid, _, why, _ := d.factoryStart(t.Context(), &nodev1.Dispatch{Id: "ti-" + k[:4], Kind: "session", Cwd: proj, NativeAdopt: "teleport_in",
			NativeKey: k, Options: map[string]string{"teleport_id": nsTid}}, nil)
		return sid, why
	}
	if sid, why := start(strings.Repeat("0", 64)); sid != "" || !strings.Contains(why, "another native session") {
		t.Fatalf("other key: %q %q", sid, why)
	}
	meta.Format = "jsonl-pi"
	if _, why := start(key); !strings.Contains(why, "does not match") {
		t.Fatalf("header mismatch: %q", why)
	}
	meta.Format = "jsonl-claude"
	// The header's file list is what Keleustes audited: a bundle carrying
	// anything else is refused.
	meta.Files = []*nodev1.NativeBundleFile{{Name: nsClaudeID + ".jsonl", Sha256: strings.Repeat("ab", 32), Size: 1}}
	if _, why := start(key); !strings.Contains(why, "does not carry the files") {
		t.Fatalf("files mismatch: %q", why)
	}
	meta.Files = bundleFiles(p.Parts())
	if _, err := os.Stat(filepath.Join(nativeport.ClaudeDir(home, proj), nsClaudeID+".jsonl")); err == nil {
		t.Fatal("a refused teleport wrote the store")
	}
	sid, why := start(key)
	if why != "" || sid == "" {
		t.Fatalf("teleport_in: %q %q", sid, why)
	}
	got, err := os.ReadFile(filepath.Join(nativeport.ClaudeDir(home, proj), nsClaudeID+".jsonl"))
	if err != nil || !strings.Contains(string(got), `"cwd":"`+proj+`"`) {
		t.Fatalf("imported = %s %v", got, err)
	}
}
