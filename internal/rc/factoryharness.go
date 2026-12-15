package rc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/audit"
	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/harnessdetect"
	"github.com/vulnesis/belai/internal/harnessrun"
	"github.com/vulnesis/belai/internal/nativelive"
	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/proc"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/teleport"
)

// HarnessStart is a Keleustes dispatch's third-party harness fields
// (Dispatch.harness, harness_mode, harness_resume, harness_keys), plus the
// launch options the person set in Keleustes's New session dialog
// (Args, from the dispatch option OptHarnessArgs).
type HarnessStart struct {
	ID, Mode, Resume, Keys string
	Args                   []string
}

// OptHarnessArgs is the dispatch option carrying a harness's extra launch
// arguments: a JSON array of strings, appended to its argv and checked
// against the profile's never flags like every other argument.
const OptHarnessArgs = "harness_args"

const (
	// maxHarnessArgs bounds how many extra arguments one start carries.
	maxHarnessArgs = 32
	// maxHarnessArgBytes bounds one argument (an appended system prompt).
	maxHarnessArgBytes = 16 << 10
)

// harnessArgs reads OptHarnessArgs; a value that is not a JSON array of
// strings is refused with the reason.
func harnessArgs(opts map[string]string) ([]string, string) {
	raw, ok := opts[OptHarnessArgs]
	if !ok || raw == "" {
		return nil, ""
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil, "the harness options are not a list of arguments"
	}
	return args, ""
}

// checkHarnessArgs refuses extra arguments of the wrong shape: too many,
// too long, empty or holding a NUL. The never flags are checked when the
// argv is built (harness.Launch.Build).
func checkHarnessArgs(args []string) string {
	if len(args) > maxHarnessArgs {
		return "too many harness options"
	}
	for _, a := range args {
		if a == "" || len(a) > maxHarnessArgBytes || strings.ContainsRune(a, 0) {
			return "a harness option has the wrong shape"
		}
	}
	return ""
}

// checkHarness validates a harness start against what this host advertises:
// the harness detected as launchable, a mode its profile maps, a resume id of
// the native shape, a known key mode. It returns the reason it refuses.
func checkHarness(h HarnessStart, model string, cat *harnessdetect.Catalog) string {
	if !harnessrun.Supported || runtime.GOOS == "windows" {
		return "this host cannot run harness sessions"
	}
	d, ok := cat.Get(h.ID)
	if !ok || !d.Launchable() {
		return "this host does not offer that harness"
	}
	if h.Mode != "" && h.Mode != "default" {
		found := false
		for _, m := range d.Modes {
			found = found || m == h.Mode
		}
		if !found {
			return fmt.Sprintf("%s has no mode %q", d.Name, h.Mode)
		}
	}
	if h.Resume != "" && (!d.Resume || !harness.NativeIDShape.MatchString(h.Resume)) {
		return "that native session cannot be resumed here"
	}
	if model != "" && !harness.ModelShape.MatchString(model) {
		return "the model is not a model id"
	}
	if !harnessrun.ValidKeyMode(h.Keys) {
		return "unknown key mode"
	}
	if why := checkHarnessArgs(h.Args); why != "" {
		return why
	}
	if reg, ok := harness.ByID(h.ID); ok && reg.Launch != nil {
		for _, a := range h.Args {
			if reg.Launch.NeverPassed(a) {
				return fmt.Sprintf("%q may never be passed to %s", a, d.Name)
			}
		}
	}
	return ""
}

// harnessChildArgs is the fixed argv of one `belai rc-harness`. The prompt
// goes over stdin and a grant over its own pipe, never argv.
func harnessChildArgs(dispatch, sid string, h HarnessStart, model string, controls bool) []string {
	args := []string{"rc-harness", "-dispatch", dispatch, "-session-id", sid, "-harness", h.ID}
	for _, f := range [][2]string{{"-mode", h.Mode}, {"-model", model}, {"-resume", h.Resume}, {"-keys", h.Keys}} {
		if f[1] != "" {
			args = append(args, f[0], f[1])
		}
	}
	if controls {
		args = append(args, "-controls")
	}
	for _, a := range h.Args {
		args = append(args, "-arg", a)
	}
	return args
}

// startHarness starts a harness session for a Keleustes dispatch, under the
// same directory, session-cap and workspace rules as a belai session. The
// caller has already checked the kill switch and the deadline.
func (d *Daemon) startHarness(r sessionsync.Dispatch, h HarnessStart, grant *factorylink.Grant) (string, string) {
	if why := checkHarness(h, r.Model, harnessdetect.Default); why != "" {
		return "", why
	}
	if h.Keys == "" || h.Keys == harnessrun.KeysOwnLogin {
		// Own login: the grant never leaves the daemon.
		if grant != nil {
			grant.Drop()
		}
		grant = nil
	}
	cwd, ok := Allowed(d.dirs(), r.Cwd)
	if !ok {
		return "", "this host does not offer that directory"
	}
	return d.spawnHarness(r, cwd, h.ID, func(sid string) []string { return harnessChildArgs(r.ID, sid, h, r.Model, d.o.Controls) },
		sessionsync.CleanPrompt(r.Prompt), grant)
}

// spawnHarness starts one `belai rc-harness` in cwd (already checked) under
// the session cap: args builds its argv for the new session id, prompt goes
// over stdin and grant, when set, over its own pipe.
func (d *Daemon) spawnHarness(r sessionsync.Dispatch, cwd, what string, args func(sid string) []string, prompt string, grant *factorylink.Grant) (string, string) {
	d.mu.Lock()
	if len(d.sessions) >= d.o.Max {
		n := len(d.sessions)
		d.mu.Unlock()
		return "", fmt.Sprintf("this host is already running %d of %d sessions", n, d.o.Max)
	}
	d.mu.Unlock()
	sid, err := session.NewID()
	if err != nil {
		return "", "could not mint a session id"
	}
	cmd := exec.Command(d.o.Exe, args(sid)...) // nosec GOSEC-G204 -- re-executes this belai binary with a fixed subcommand argv
	cmd.Dir = cwd
	cmd.Env = withTitle(withoutGrantFD(os.Environ()), r.Title)
	cmd.Stdin = strings.NewReader(prompt)
	var grantR, grantW *os.File
	if grant != nil {
		if grantR, grantW, err = os.Pipe(); err != nil {
			return "", "could not start Belai: " + err.Error()
		}
		cmd.ExtraFiles = []*os.File{grantR}
		cmd.Env = append(cmd.Env, factorylink.GrantFDEnv+"=3")
	}
	logPath := d.sessionLog(sid)
	var logFile *os.File
	if logPath != "" {
		if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err == nil {
			if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil { // nosec GOSEC-G304 -- log and state files in belai's own state dirs
				logFile = f
				cmd.Stdout, cmd.Stderr = f, f
			}
		}
	}
	proc.SetProcessGroup(cmd)
	// exec.Command, not CommandContext: a stop signals the group itself.
	cmd.Cancel = nil
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		if grantR != nil {
			_ = grantR.Close()
			_ = grantW.Close()
		}
		return "", "could not start Belai: " + err.Error()
	}
	if grantR != nil {
		_ = grantR.Close()
		go writeGrant(grantW, grant.Encode())
	}
	pid := cmd.Process.Pid
	d.mu.Lock()
	d.sessions[sid] = &child{RunningSession{ID: sid, Dispatch: r.ID, Cwd: cwd, PID: pid, Started: time.Now()}}
	d.mu.Unlock()
	d.writeRecord()
	d.logf("started %s harness session %s in %s (pid %d)", what, short(sid), cwd, pid)
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		err := cmd.Wait()
		if logFile != nil {
			_ = logFile.Close()
		}
		d.mu.Lock()
		delete(d.sessions, sid)
		d.mu.Unlock()
		d.writeRecord()
		if err != nil {
			d.logf("harness session %s ended: %v (log: %s)", short(sid), err, logPath)
		} else {
			d.logf("harness session %s ended", short(sid))
		}
	}()
	return sid, ""
}

// Native adoption (Dispatch.native_adopt): a session a third-party harness
// keeps on this host, listed by key (factorynative.go), is continued in a new
// harness session ("resume"), followed read-only while its own process runs
// ("follow"), first imported from a teleport and then continued
// ("teleport_in"), or converted and continued in another harness ("migrate",
// nativemigrate.go). Every refusal is audited with the reason; nothing of the
// store's path leaves the host.

// nativeAdoptKeys are the Dispatch.options a native adoption takes:
// native_confirm "uncertain" is the owner's confirmation that a session that
// may still be running is to be continued anyway; teleport_id names the
// teleport a teleport_in imports; migrate_mode says what a migrate carries.
var nativeAdoptKeys = []string{"native_confirm", "teleport_id", "migrate_mode"}

// checkNativeAdopt refuses native adoption fields that do not fit together,
// before anything is looked up.
func checkNativeAdopt(fd *nodev1.Dispatch, kind string) string {
	switch {
	case kind != "session":
		return "native adoption applies to a session dispatch"
	case fd.GetNativeAdopt() == "":
		return "a native session key comes with native_adopt"
	case !slices.Contains([]string{"resume", "follow", "teleport_in", "migrate"}, fd.GetNativeAdopt()):
		return fmt.Sprintf("unknown native adoption %q", sanitize.Ident(fd.GetNativeAdopt(), 32))
	case !factorylink.ValidNativeKey(fd.GetNativeKey()):
		return "a native adoption names the native session's key"
	case fd.GetHarnessResume() != "":
		return "a native adoption names its session by key, not harness_resume"
	case len(fd.GetAttachments()) > 0:
		return "a native adoption takes no attachments"
	}
	if c := fd.GetOptions()["native_confirm"]; c != "" && c != "uncertain" {
		return "native_confirm takes only \"uncertain\""
	}
	mode := fd.GetOptions()["migrate_mode"]
	switch {
	case fd.GetNativeAdopt() != "migrate" && mode != "":
		return "migrate_mode applies to a migration"
	case fd.GetNativeAdopt() == "migrate" && mode != "history" && mode != "summary":
		return "a migration's migrate_mode is history or summary"
	case fd.GetNativeAdopt() == "migrate" && fd.GetHarness() == "":
		return "a migration names the harness to continue in"
	}
	return ""
}

// adoptNative applies one native adoption dispatch.
func (d *Daemon) adoptNative(ctx context.Context, fd *nodev1.Dispatch, r sessionsync.Dispatch, grant *factorylink.Grant) (sid, why string, failed bool) {
	action := fd.GetNativeAdopt()
	harnessID := sanitize.Ident(fd.GetHarness(), 64)
	defer func() {
		status := "started"
		if why != "" {
			status = "refused"
			if failed {
				status = "failed"
			}
		}
		audit.Emit(audit.Fact{Kind: audit.HostDispatch, ActorKind: audit.ActorWeb, Actor: harnessID, SessionID: sid, Outcome: status,
			Data: map[string]string{"dispatch": "native_adopt", "action": action, "kind": harnessID, "status": status,
				"reason": sanitize.Line(why, 200), "digest": fd.GetNativeKey()}})
	}()
	if !d.nativeOn() {
		return "", "this host does not adopt native sessions", false
	}
	if action == "teleport_in" {
		return d.teleportIn(ctx, fd, r, grant)
	}
	if action == "migrate" {
		// The whole session is copied: list again, so one that started running
		// since the last scan is seen.
		if _, err := d.rescanNative(ctx); err != nil {
			return "", sanitize.Line(err.Error(), 200), true
		}
	}
	e, ok := d.natives().lookup(fd.GetNativeKey())
	if !ok {
		return "", "that native session is not listed on this host (the list is refreshed every two minutes)", false
	}
	harnessID = e.pb.GetHarness()
	if h := fd.GetHarness(); h != "" && h != harnessID && action != "migrate" {
		return "", "the dispatch names another harness than the native session's", false
	}
	cwd, ok := Allowed(d.dirs(), e.pb.GetCwd())
	if !ok {
		return "", "this host does not offer the directory that session ran in", false
	}
	if r.Cwd != "" {
		if c, ok := Allowed(d.dirs(), r.Cwd); !ok || c != cwd {
			return "", "a native session continues in the directory it ran in", false
		}
	}
	r.Cwd = cwd
	switch action {
	case "follow":
		if e.pb.GetLive() == nativelive.Idle {
			return "", "that session is not running; continue it instead", false
		}
		return d.startFollow(r, e, cwd, grant)
	}
	switch e.pb.GetLive() {
	case nativelive.Live:
		return "", fmt.Sprintf("that session is still running (pid %d): continuing it would give it two writers; follow it instead", e.pb.GetLivePid()), false
	case nativelive.Uncertain:
		if fd.GetOptions()["native_confirm"] != "uncertain" {
			return "", "that session may still be running; continuing it needs the owner's confirmation (native_confirm=uncertain)", false
		}
		audit.Emit(audit.Fact{Kind: audit.HostDispatch, ActorKind: audit.ActorHuman, Actor: harnessID, Outcome: "confirmed",
			Data: map[string]string{"dispatch": "native_adopt", "action": action, "kind": harnessID, "decision": "uncertain_confirmed", "digest": e.pb.GetKey()}})
	}
	if action == "migrate" {
		return d.migrateNative(ctx, fd, r, e, grant)
	}
	if !e.pb.GetResumable() {
		why := e.pb.GetRefusal()
		if why == "" {
			why = "that native session cannot be resumed here"
		}
		return "", why, false
	}
	sid, why = d.startHarness(r, HarnessStart{ID: harnessID, Mode: fd.GetHarnessMode(), Resume: e.pb.GetNativeId(), Keys: fd.GetHarnessKeys()}, grant)
	return sid, why, strings.HasPrefix(why, "could not start Belai") || strings.HasPrefix(why, "could not mint")
}

// followChildArgs is the fixed argv of a follow: no prompt, no grant, no
// controls; the store path is the daemon's own (never Keleustes's).
func followChildArgs(dispatch, sid, harnessID, nativeID, path string, pid int32) []string {
	args := []string{"rc-harness", "-follow", "-dispatch", dispatch, "-session-id", sid, "-harness", harnessID,
		"-native-id", nativeID, "-native-path", path}
	if pid > 0 {
		args = append(args, "-live-pid", strconv.Itoa(int(pid)))
	}
	return args
}

// startFollow starts a read-only follow of a live native session.
func (d *Daemon) startFollow(r sessionsync.Dispatch, e nativeEntry, cwd string, grant *factorylink.Grant) (string, string, bool) {
	// A follow runs no harness and types nothing: no key is handed over.
	if grant != nil {
		grant.Drop()
	}
	if !harnessrun.Supported || runtime.GOOS == "windows" {
		return "", "this host cannot run harness sessions", false
	}
	h, ok := harness.ByID(e.pb.GetHarness())
	if !ok || h.Launch == nil || h.Launch.Transcript == nil || h.Launch.Transcript.Dialect != string(e.format) {
		return "", "belai does not read this harness's transcript, so it cannot follow it", false
	}
	sid, why := d.spawnHarness(r, cwd, e.pb.GetHarness()+" follow", func(sid string) []string {
		return followChildArgs(r.ID, sid, e.pb.GetHarness(), e.pb.GetNativeId(), e.path, e.pb.GetLivePid())
	}, "", nil)
	return sid, why, strings.HasPrefix(why, "could not start Belai") || strings.HasPrefix(why, "could not mint")
}

// teleportDownloader is a Factory that can fetch a teleport bundle
// (*factorylink.RC).
type teleportDownloader interface {
	DownloadTeleport(ctx context.Context, id string) (factorylink.TeleportBundle, error)
}

// teleportIn imports a teleported native session into this host's harness
// store and continues it: the bundle is checked against the dispatch (the
// key), against its own header (harness, format, id) and against this host
// (an offered directory, a harness whose transcript is that format), then
// imported with nativeport, then resumed like any native session.
func (d *Daemon) teleportIn(ctx context.Context, fd *nodev1.Dispatch, r sessionsync.Dispatch, grant *factorylink.Grant) (string, string, bool) {
	tid := fd.GetOptions()["teleport_id"]
	if !factorylink.ValidTeleportID(tid) {
		return "", "a teleport_in names the teleport (options teleport_id)", false
	}
	dl, ok := d.o.Factory.(teleportDownloader)
	if !ok {
		return "", "this host cannot download teleports", false
	}
	cwd, ok := Allowed(d.dirs(), r.Cwd)
	if !ok {
		return "", "this host does not offer that directory", false
	}
	tb, err := dl.DownloadTeleport(ctx, tid)
	if err != nil {
		return "", "could not download the teleport: " + sanitize.Line(err.Error(), 200), true
	}
	meta := tb.Native
	switch {
	case meta == nil:
		return "", "that teleport does not carry a native session", false
	case meta.GetKey() != fd.GetNativeKey():
		return "", "the teleport carries another native session than the dispatch names", false
	case fd.GetHarness() != "" && fd.GetHarness() != meta.GetHarness():
		return "", "the dispatch names another harness than the teleport carries", false
	}
	if dst := meta.GetDstCwd(); dst != "" {
		if c, ok := Allowed(d.dirs(), dst); !ok || c != cwd {
			return "", "the teleport is for another directory than the dispatch names", false
		}
	}
	b, err := teleport.DecodeBundle(tb.Data)
	if err != nil {
		return "", sanitize.Line(err.Error(), 200), false
	}
	if b.Native == nil {
		return "", "that teleport does not carry a native session", false
	}
	p := *b.Native
	if err := p.Check(); err != nil {
		return "", sanitize.Line(err.Error(), 200), false
	}
	if p.Format != meta.GetFormat() || p.NativeID != meta.GetNativeId() || p.Harness != meta.GetHarness() || p.SchemaVersion != meta.GetSchemaVersion() {
		return "", "the teleport's bundle does not match its header", false
	}
	// The header's file list is what Keleustes audited: the bundle must carry
	// exactly those files (an older source sends none, and is taken as before).
	if len(meta.GetFiles()) > 0 && !sameParts(meta.GetFiles(), p.Parts()) {
		return "", "the teleport's bundle does not carry the files its header names", false
	}
	h, ok := harness.ByID(p.Harness)
	if !ok || h.Launch == nil || h.Launch.Transcript == nil || h.Launch.Transcript.Dialect != p.Format {
		return "", "the teleport's session is not one this harness keeps", false
	}
	// The harness must be able to continue it here before anything is written.
	start := HarnessStart{ID: p.Harness, Mode: fd.GetHarnessMode(), Resume: p.NativeID, Keys: fd.GetHarnessKeys()}
	if why := checkHarness(start, r.Model, harnessdetect.Default); why != "" {
		return "", why, false
	}
	dialect, err := nativeport.For(p.Format)
	if err != nil {
		return "", sanitize.Line(err.Error(), 200), false
	}
	res, err := dialect.Import(ctx, p, nativeport.Target{Home: d.nativeRoots().Home, Cwd: cwd}, nativeport.Options{SQLite: sqlite3Bin()})
	sums := strings.Join(p.Sums(), " ")
	if err != nil {
		why := sanitize.Line(err.Error(), 200)
		audit.Emit(audit.Fact{Kind: audit.HostTeleport, ActorKind: audit.ActorWeb, ItemID: sanitize.Ident(tid, 64), Outcome: "refused",
			Data: map[string]string{"kind": p.Harness, "reason": why, "digest": sums}})
		return "", "could not import the native session: " + why, false
	}
	audit.Emit(audit.Fact{Kind: audit.HostTeleport, ActorKind: audit.ActorWeb, ItemID: sanitize.Ident(tid, 64), Outcome: "imported",
		Data: map[string]string{"kind": p.Harness, "from": sanitize.Ident(tb.FromNode, 64), "digest": sums,
			"files": strconv.Itoa(len(p.Files)), "count": strconv.Itoa(res.Remapped)}})
	d.logf("teleport: imported a %s session from node %s into %s", p.Harness, sanitize.Ident(tb.FromNode, 64), cwd)
	r.Cwd = cwd
	start.Resume = res.NativeID
	sid, why := d.startHarness(r, start, grant)
	return sid, why, strings.HasPrefix(why, "could not start Belai") || strings.HasPrefix(why, "could not mint")
}
