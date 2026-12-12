package tui

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vulnesis/belai/internal/audit"
	"github.com/vulnesis/belai/internal/brand"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/credentials"
	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/httpclient"
	"github.com/vulnesis/belai/internal/repomemory"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/tui/components"
	"github.com/vulnesis/belai/internal/version"
)

// Session sync (docs/session-sync.md). The host is the source of truth: the
// syncer tails the session JSONL that appendEntry writes, and a prompt typed on
// the website is admitted here, written to that JSONL like a typed prompt, and
// only then reaches the website — through the same tail.

// remotePromptMsg carries one prompt claimed from the website inbox.
type remotePromptMsg sessionsync.RemotePrompt

// syncAuthTTL is how long a resolved Authorization header is reused. Reading
// it can touch the OS keyring, which must not happen on every upload.
const syncAuthTTL = 5 * time.Minute

// createSessionFile makes the live session's JSONL exist at startup so the
// syncer can register the session with the website immediately, before its
// first line is written. It is idempotent: a resumed session's file already
// exists and is left untouched. It runs only on a real launch (Start), never
// from New alone, so tests that build an App without launching the TUI do not
// write a file.
func (a *App) createSessionFile() {
	if a.store == nil || a.storeDisabled {
		return
	}
	if err := a.store.Create(a.sessionKey, a.sessionID); err != nil {
		a.disableStore("create session file: " + err.Error())
	}
}

// startSessionSync starts the syncer when sync is on and a usable Vulnetix
// CLI credential resolves. It records why when it does not. Only a real run
// calls it; New alone (every test) never touches the network.
func (a *App) startSessionSync() {
	if a.syncer != nil {
		return
	}
	a.syncNote = ""
	if !a.settings.SyncEnabled() {
		a.syncNote = "off (sync.enabled is false)"
		return
	}
	// A host that joined a Keleustes server mirrors its sessions there, and
	// only there (docs/keleustes.md#sessions).
	if dir, err := config.GlobalDir(); err == nil {
		if be, err := factorylink.ActiveBackend(dir, "tui"); err == nil {
			a.startKeleustesSync(dir, be)
			return
		}
	}
	workdir := a.workdir
	header, err := credentials.VulnetixAuthHeader(workdir)
	if err != nil {
		a.syncNote = "off (not logged in with the Vulnetix CLI)"
		return
	}
	if err := sessionsync.UsableCredential(header); err != nil {
		a.syncNote = "off (" + err.Error() + ")"
		return
	}
	client, err := sessionsync.NewClient(sessionsync.BaseURL(os.Getenv("VULNESIS_WEB_URL")), cachedAuth(workdir), httpclient.Default())
	if err != nil {
		a.syncNote = "off (" + err.Error() + ")"
		return
	}
	dir, err := config.GlobalDir()
	if err != nil {
		a.syncNote = "off (" + err.Error() + ")"
		return
	}
	hostID, err := sessionsync.HostID(dir)
	if err != nil {
		a.syncNote = "off (" + err.Error() + ")"
		return
	}
	host := sessionsync.Host{Hostname: sessionsync.Hostname(), OS: runtime.GOOS, BelaiVersion: version.Version}
	// The shared memory (repo notes, fleet lessons) replicates while sync is
	// on, whatever the A2A blackout says (docs/a2a.md#repo-memory).
	a.memRepl = sessionsync.NewMemoryReplicator(client, hostID, repomemory.Root(dir))
	a.memRepl.Start(context.Background())
	a.syncer = sessionsync.New(sessionsync.Options{
		Client:        client,
		HostID:        hostID,
		Host:          host,
		RemotePrompts: a.settings.SyncRemotePromptsEnabled(),
		RemoteAnswers: a.settings.SyncRemoteAnswersEnabled(),
		Git:           a.gitSyncRaw(),
		A2A:           a.a2aInbox(client, hostID, a.memRepl.Wake),
		OnControls:    a.a2aControls(a.gitSyncControls()),
	})
	a.syncer.Start(context.Background())
	// The audit log goes where session sync goes: its own hash-chained facts
	// stream (docs/audit.md), uploaded with the same client and credential.
	a.audit = sessionsync.StartAudit(context.Background(), client, hostID, host, dir)
	if t := a.teleported; t != nil {
		audit.Emit(audit.Fact{Kind: audit.HostTeleport, ActorKind: audit.ActorHuman, SessionID: t.SessionID, Outcome: "completed",
			Data: map[string]string{"from": t.OriginID, "status": "completed"}})
		a.teleported = nil
	}
	// The kanban board mirrors through the same client, so it goes only
	// where session sync goes and only with the same credential.
	a.startKanbanSync(client, hostID)
	a.syncedID = ""
	// A resumed session is live on this host now, even before its next line.
	a.syncTouch()
}

// startKeleustesSync mirrors the live session to the joined Keleustes server
// and takes its inbox from there, with the same gates as the website's
// (sync.remote_prompts, sync.remote_answers): the Syncer is the same, only its
// backend differs. The board, the shared memory and the A2A relay go to
// Keleustes too, through the Board service, each by the website's own code
// with only the server changed (docs/keleustes.md#board), and so does the
// audit log: this process's hash-chained facts stream goes to Keleustes's
// Sessions.Audit (#13).
func (a *App) startKeleustesSync(dir string, be *factorylink.SyncBackend) {
	hostID, err := sessionsync.HostID(dir)
	if err != nil {
		_ = be.Close()
		a.syncNote = "off (" + err.Error() + ")"
		return
	}
	a.syncKeleustes = be
	a.syncer = sessionsync.New(sessionsync.Options{
		Backend:       be,
		HostID:        hostID,
		Host:          sessionsync.Host{Hostname: sessionsync.Hostname(), OS: runtime.GOOS, BelaiVersion: version.Version},
		RemotePrompts: a.settings.SyncRemotePromptsEnabled(),
		RemoteAnswers: a.settings.SyncRemoteAnswersEnabled(),
		Git:           a.gitSyncRaw(),
	})
	a.syncer.Start(context.Background())
	a.startKeleustesStreams(dir, hostID)
	a.syncedID = ""
	a.syncTouch()
}

// startKeleustesStreams starts the board sync, the memory replication and the
// A2A relay against the joined Keleustes server. closeSync ends them.
func (a *App) startKeleustesStreams(dir, hostID string) {
	ctx, cancel := context.WithCancel(context.Background())
	stops := []func(){cancel}
	if k, err := factorylink.ActiveKanban(dir); err == nil {
		a.startKanbanSync(k, hostID)
		stops = append(stops, func() { _ = k.Close() })
	}
	if m, err := factorylink.ActiveMemory(dir); err == nil {
		a.memRepl = sessionsync.NewMemoryReplicator(m, hostID, repomemory.Root(dir))
		a.memRepl.UseStateFile(m.StateName())
		a.memRepl.Start(ctx)
		stops = append(stops, func() { _ = m.Close() })
	}
	if r, err := factorylink.ActiveA2A(dir); err == nil {
		if stop := a.a2aFactory(ctx, r, hostID); stop != nil {
			stops = append(stops, stop)
		} else {
			_ = r.Close()
		}
	}
	if s, err := keleustesAudit(dir); err == nil {
		host := sessionsync.Host{Hostname: sessionsync.Hostname(), OS: runtime.GOOS, BelaiVersion: version.Version}
		if a.audit = sessionsync.StartAuditOn(context.Background(), s, hostID, host, dir); a.audit != nil {
			// The last facts are flushed before the connection goes.
			stops = append(stops, func() {
				a.audit.Close(3 * time.Second)
				a.audit = nil
				_ = s.Close()
			})
		} else {
			_ = s.Close()
		}
	}
	a.factoryStop = func() {
		for _, f := range stops {
			f()
		}
	}
}

// retrySessionSync) starts sync after a login inside the TUI, when startup had
// found no credential. A run that never tried (every test) stays offline.
func (a *App) retrySessionSync() tea.Cmd {
	if a.syncer != nil || a.syncNote == "" || !a.settings.SyncEnabled() {
		return nil
	}
	a.startSessionSync()
	return a.watchRemote()
}

// cachedAuth reads the CLI credential at most once per syncAuthTTL.
func cachedAuth(workdir string) func() (string, error) {
	var mu sync.Mutex
	var header string
	var at time.Time
	return func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if header != "" && time.Since(at) < syncAuthTTL {
			return header, nil
		}
		h, err := credentials.VulnetixAuthHeader(workdir)
		if err != nil {
			return "", err
		}
		if err := sessionsync.UsableCredential(h); err != nil {
			return "", err
		}
		header, at = h, time.Now()
		return header, nil
	}
}

// syncTouch points the syncer at the current session (once its file exists)
// and asks it to read the lines just written. appendEntry calls it after
// every successful write, so the website mirrors exactly what is on disk.
func (a *App) syncTouch() {
	if a.syncer == nil || a.store == nil || a.storeDisabled || a.sessionID == "" {
		return
	}
	if a.syncedID != a.sessionID {
		path := a.store.SessionPath(a.sessionKey, a.sessionID)
		if _, err := os.Stat(path); err != nil { // nosec GOSEC-G304 -- the session file this TUI writes
			return
		}
		a.syncer.Activate(sessionsync.SessionInfo{
			ID:              a.sessionID,
			Path:            path,
			ProjectKey:      string(a.sessionKey),
			ProjectName:     a.sessionKey.Project(),
			Cwd:             a.workdir,
			Name:            a.sessionName,
			Model:           a.cfg.Model,
			Provider:        a.cfg.Provider,
			Mode:            a.mode,
			ParentSessionID: a.parentSession,
		})
		a.syncedID = a.sessionID
	}
	a.syncer.UpdateMeta(a.sessionID, a.cfg.Model, a.cfg.Provider, a.mode)
	a.syncer.Nudge()
}

// closeSync flushes the mirror and moves the live session to History.
func (a *App) closeSync() {
	a.stopKanbanSync()
	if a.syncer == nil {
		return
	}
	a.syncer.Close(3 * time.Second)
	a.syncer = nil
	if a.syncKeleustes != nil {
		_ = a.syncKeleustes.Close()
		a.syncKeleustes = nil
	}
	if a.factoryStop != nil {
		a.factoryStop()
		a.factoryStop = nil
		a.memRepl = nil
	}
	a.audit.Close(3 * time.Second)
	a.audit = nil
	a.syncedID = ""
	a.remoteQueue = nil
}

// watchRemotePrompts waits for the next website prompt.
func (a *App) watchRemotePrompts() tea.Cmd {
	if a.syncer == nil || !a.syncer.RemotePromptsEnabled() {
		return nil
	}
	ch := a.syncer.Prompts()
	return func() tea.Msg {
		p, ok := <-ch
		if !ok {
			return nil
		}
		return remotePromptMsg(p)
	}
}

// remoteBusy reports whether a website prompt must wait: a turn is running or
// being prepared, or the user is on a screen other than the transcript.
func (a *App) remoteBusy() bool {
	return a.working() || a.preSend || a.view != viewChat
}

// handleRemotePrompt admits one website prompt the same way a typed prompt is
// admitted, or queues it behind the running turn.
func (a *App) handleRemotePrompt(p sessionsync.RemotePrompt) tea.Cmd {
	if a.syncer == nil {
		return nil
	}
	if p.SessionID != a.sessionID {
		a.syncer.Ack(p.ID, sessionsync.AckRefused, "the session is no longer active on the host", "")
		return nil
	}
	// Keleustes attachments (#53) are taken by `belai rc` sessions only; a
	// terminal session refuses the prompt rather than drop them silently.
	if len(p.Attachments) > 0 {
		a.syncer.Ack(p.ID, sessionsync.AckRefused, "a terminal session takes no attachments; attach them here with @", "")
		return nil
	}
	if a.remoteBusy() {
		a.remoteQueue = append(a.remoteQueue, p)
		a.syncer.Ack(p.ID, sessionsync.AckQueued, "", "")
		return nil
	}
	return a.submitRemote(p)
}

// drainRemoteQueue submits the oldest queued website prompt once the host is
// idle. It runs on every tick.
func (a *App) drainRemoteQueue() tea.Cmd {
	if len(a.remoteQueue) == 0 || a.syncer == nil || a.remoteBusy() {
		return nil
	}
	p := a.remoteQueue[0]
	a.remoteQueue = a.remoteQueue[1:]
	if p.SessionID != a.sessionID {
		a.syncer.Ack(p.ID, sessionsync.AckRefused, "the session is no longer active on the host", "")
		return nil
	}
	return a.submitRemote(p)
}

// submitRemote runs a website prompt as a typed prompt would run, minus the
// composer: the user's draft and pending attachments are left alone, and a
// leading "/" or "!" is plain text: a prompt is never a slash command or a
// shell command (a shell line has its own channel, internal/rc/shell.go). Admission (sanitize + classifier) happens in
// the turn exactly as for a typed prompt, and a refusal lands in the
// transcript, which the website then shows.
func (a *App) submitRemote(p sessionsync.RemotePrompt) tea.Cmd {
	text := sessionsync.CleanPrompt(p.Content)
	if text == "" {
		a.syncer.Ack(p.ID, sessionsync.AckRefused, "the prompt was empty after cleaning", "")
		return nil
	}
	// Agent mode with no carrier would wait on the host's agent picker, which
	// the website cannot answer. The host moves to Auto instead, so the role
	// manager decides the mode and the agent profile for this prompt, as it
	// does for a prompt typed in Auto. The website never names an agent.
	if a.mode == "agent" && a.namedAgent == "" && !a.modeAuto {
		a.enterAutoMode()
	}
	firstUser := !a.hasUserMessage()
	before := a.lastEntryID
	a.echoUserMessage(components.Message{Role: "user", Content: text, RemoteID: p.ID})
	entryID := ""
	if a.lastEntryID != before {
		entryID = a.lastEntryID
	}
	a.syncer.Ack(p.ID, sessionsync.AckAccepted, "", entryID)
	return a.dispatchPrompt(text, nil, "", firstUser)
}

// enterAutoMode moves the live session to Auto for a website prompt that
// arrived with no agent engaged. It is the session's own state only: unlike
// /mode auto it saves no preference, because a website prompt never changes
// what the host remembers.
func (a *App) enterAutoMode() {
	a.mode = "agent"
	a.modeAuto = true
	a.modeExplicit = false
	a.modeSticky = false
	a.modeDecision = rolemanager.ModeDecision{}
	a.syncPlanMode()
	a.addSystem("auto mode on: no agent was selected, so the role manager picks the mode and agent for this prompt")
	a.refreshFooter()
}

// userEntry is the session entry for a user message; a website prompt keeps
// its origin and request id.
func userEntry(m components.Message) session.Entry {
	e := session.Entry{Type: "user", Role: "user", Content: m.Text()}
	if m.RemoteID != "" {
		e.Meta = map[string]any{"source": "web", "remote_prompt_id": m.RemoteID}
	}
	if imgs, ok := m.Meta["images"]; ok {
		if e.Meta == nil {
			e.Meta = map[string]any{}
		}
		e.Meta["images"] = imgs
	}
	return e
}

// syncCommand implements /sync [status|on|off|backfill].
func (a *App) syncCommand(arg string) tea.Cmd {
	switch strings.TrimSpace(arg) {
	case "", "status":
		a.addSystem(a.syncStatusText())
		return nil
	case "on", "off":
		on := strings.TrimSpace(arg) == "on"
		if err := config.Mutate(config.ScopeGlobal, a.workdir, func(s *config.Settings) error {
			if s.Sync == nil {
				s.Sync = &config.SyncSettings{}
			}
			s.Sync.Enabled = &on
			return nil
		}); err != nil {
			a.addSystem("sync: " + err.Error())
			return nil
		}
		if err := a.reloadSettings(); err != nil {
			a.addSystem("sync: " + err.Error())
		}
		if !on {
			a.closeSync()
			a.syncNote = "off (sync.enabled is false)"
			a.addSystem("session sync off: this and future sessions stay on this machine")
			return nil
		}
		a.startSessionSync()
		a.addSystem(a.syncStatusText())
		return a.watchRemote()
	case "backfill":
		return a.syncBackfill()
	default:
		a.addSystem("usage: /sync [status|on|off|backfill]")
		return nil
	}
}

func (a *App) syncStatusText() string {
	if a.syncer == nil {
		note := a.syncNote
		if note == "" {
			note = "off"
		}
		return "session sync: " + note
	}
	st := a.syncer.Status()
	var b strings.Builder
	if be := a.syncKeleustes; be != nil {
		fmt.Fprintf(&b, "session sync: on · Keleustes %q", be.Profile().ServerName)
		if a.syncer.RemotePromptsEnabled() {
			b.WriteString(" · prompts from Keleustes on")
		} else {
			b.WriteString(" · view-only (sync.remote_prompts is false)")
		}
		if st.Registered {
			fmt.Fprintf(&b, "\n  this session: %d lines on Keleustes", st.LastSeq+1)
		} else {
			b.WriteString("\n  this session: appears in Keleustes once registered")
		}
		if len(a.remoteQueue) > 0 {
			fmt.Fprintf(&b, "\n  %d prompt(s) queued behind the running turn", len(a.remoteQueue))
		}
		if st.LastError != "" {
			b.WriteString("\n  last error: " + st.LastError)
		}
		b.WriteString("\n  this host mirrors to Keleustes instead of the Vulnetix website while it is joined (/connect status)")
		return b.String()
	}
	b.WriteString("session sync: on")
	if a.syncer.RemotePromptsEnabled() {
		b.WriteString(" · web prompts on")
	} else {
		b.WriteString(" · view-only (sync.remote_prompts is false)")
	}
	if a.syncer.RemoteAnswersEnabled() {
		b.WriteString(" · web answers on")
	} else {
		b.WriteString(" · asks answered here only (sync.remote_answers is false)")
	}
	switch {
	case st.Registered:
		fmt.Fprintf(&b, "\n  this session: %d lines on the website", st.LastSeq+1)
	default:
		b.WriteString("\n  this session: appears on the website once registered")
	}
	if len(a.remoteQueue) > 0 {
		fmt.Fprintf(&b, "\n  %d web prompt(s) queued behind the running turn", len(a.remoteQueue))
	}
	if st.LastError != "" {
		b.WriteString("\n  last error: " + st.LastError)
	}
	b.WriteString("\n  History: " + brand.URL("https://www.vulnetix.com/resolve/belai-history"))
	b.WriteString("\n  Sessions and hosts: " + rcURL() + " · /rc lets the website start sessions here")
	return b.String()
}

// syncBackfillDoneMsg reports a /sync backfill.
type syncBackfillDoneMsg struct {
	n   int
	err error
}

// syncBackfill uploads this project's earlier sessions to History.
func (a *App) syncBackfill() tea.Cmd {
	if a.syncer == nil {
		a.addSystem(a.syncStatusText())
		return nil
	}
	if a.store == nil {
		return nil
	}
	infos, err := a.store.SessionsIn(a.sessionKey)
	if err != nil {
		a.addSystem("sync backfill: " + err.Error())
		return nil
	}
	var todo []sessionsync.SessionInfo
	for _, s := range infos {
		if s.ID == a.sessionID {
			continue
		}
		todo = append(todo, sessionsync.SessionInfo{
			ID: s.ID, Path: a.store.SessionPath(a.sessionKey, s.ID),
			ProjectKey: string(a.sessionKey), ProjectName: a.sessionKey.Project(),
			Model: s.Model, Provider: s.Provider,
		})
	}
	if len(todo) == 0 {
		a.addSystem("sync backfill: no earlier sessions in this project")
		return nil
	}
	a.addSystem(fmt.Sprintf("sync backfill: uploading %d earlier session(s) to History…", len(todo)))
	s := a.syncer
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		n, err := s.Backfill(ctx, todo)
		return syncBackfillDoneMsg{n: n, err: err}
	}
}

// keleustesAuditSink is the audit upload to a joined Keleustes server.
type keleustesAuditSink interface {
	sessionsync.AuditBackend
	Close() error
}

// keleustesAudit opens it; a variable so a test can stand in for the server.
var keleustesAudit = func(dir string) (keleustesAuditSink, error) {
	s, err := factorylink.ActiveAudit(dir)
	if err != nil {
		return nil, err
	}
	return s, nil
}
