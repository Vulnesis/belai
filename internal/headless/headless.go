// Package headless builds top-level agent sessions outside the TUI: the CLI's
// -prompt run, each ACP session, and every fleet worker. One builder keeps
// them from drifting apart — the same registry, the same gates, the same
// fan-out ceiling — so a surface added for one reaches all three.
package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/vulnesis/belai/internal/a2alink"
	"github.com/vulnesis/belai/internal/agent"
	"github.com/vulnesis/belai/internal/agentpool"
	"github.com/vulnesis/belai/internal/budget"
	"github.com/vulnesis/belai/internal/checkpoint"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/credentials"
	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/gitsync"
	"github.com/vulnesis/belai/internal/httpclient"
	"github.com/vulnesis/belai/internal/kanban"
	"github.com/vulnesis/belai/internal/knowledge"
	"github.com/vulnesis/belai/internal/knowledge/kbgate"
	"github.com/vulnesis/belai/internal/mcp"
	"github.com/vulnesis/belai/internal/permissions"
	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/prompt"
	"github.com/vulnesis/belai/internal/repoindex"
	"github.com/vulnesis/belai/internal/repomap"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sandbox"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/tools"
)

// Params configures one headless session.
type Params struct { // nosec VNX-1043 -- parameter bag: every input of a headless session, set by name by its callers
	Cfg     run.Config
	Client  *http.Client
	Posture posture.Policy
	Workdir string
	// WorkspaceDirs are additional directories added to the session (the
	// /add-dir of the TUI): they become confinement roots, and each one's
	// repo map is sent to the model alongside Workdir's.
	WorkspaceDirs []string
	Settings      config.Settings
	PlanMode      bool
	// SessionID is stamped on outbound calls and kanban writes.
	SessionID string
	// AllowAsk is true when someone can answer a permission ask (an ACP
	// editor); the CLI and fleet workers cannot.
	AllowAsk bool
	// ShowsWarnings is true when a person reads the session's warnings (an ACP
	// editor shows them).
	ShowsWarnings bool
	// AllowClarify is true when someone can answer questions (a headless run
	// given the user's -answers file): the goal kickoff's clarification
	// round, AskUserQuestion and a stuck goal's question reach them.
	AllowClarify bool
	// AskDisabled resolves asks to allow. nil takes the settings' value.
	AskDisabled *bool
	// AskDecider answers an ask in the user's place above the user's threshold.
	// Set only where someone can be asked (AllowAsk); nil asks every time.
	AskDecider agent.AskDecider
	// MCP is the connected MCP manager whose tools join the surface; nil for
	// none. The builder waits for its servers.
	MCP *mcp.Manager
	// Kanban and KanbanSource are the board and provenance; nil for none.
	Kanban       *kanban.Store
	KanbanSource *kanban.Source
	// Claim, with Kanban, makes this a fleet worker's session: the worker
	// kanban tools replace the ordinary ones.
	Claim *tools.WorkerClaim
	// Narrow, when set, narrows the full registry before the kanban tools
	// are added (a worker profile's tools allowlist).
	Narrow func(*tools.Registry) *tools.Registry
	// Deny adds permission rules on top of the settings' own. They are the
	// harness's, so a Permit rule may exempt a call from them; the user's own
	// Deny and Block rules are never exempted.
	Deny []string
	// Permit exempts calls from Deny: a worker profile's own declaration, such
	// as write access to a synced file, which a broad Deny rule would
	// otherwise refuse.
	Permit []string
	// Persona is a worker profile's text; see agent.Options.Persona.
	Persona string
	// Extra tools join after Narrow, so an allowlist cannot drop them: a
	// worker's PublishBranch, bound to its worktree.
	Extra []tools.Tool
	// SandboxMounts: agent.Options.SandboxMounts (a worker's git paths).
	SandboxMounts []sandbox.Mount
	// GitSync: agent.Options.GitSync. nil for a fleet worker, which manages
	// its own branch.
	GitSync    *gitsync.Hygiene
	SandboxEnv []string
	// MaxIterations is the per-pass round budget; zero is the default.
	MaxIterations int
	// KnowledgeRoot is the trusted repository root whose .vulnesis output is
	// searchable through Grep, Glob and Read (docs/knowledge.md); empty means
	// Workdir. A worker sets it to its repository, never its worktree.
	KnowledgeRoot string
	// Facts are the engaged profile's facts (agentprofile.Facts). The cloud
	// tools read them as defaults and boundaries; nil means none.
	Facts map[string][]string
	// KnowledgeProfile is the agent profile whose documents are searchable, or
	// nil.
	KnowledgeProfile *knowledge.Profile
	// Knowledge is an already-open store; nil has the session open its own.
	Knowledge *knowledge.Store
	// Diagnostics, when set, replaces the session's diagnostics gate. Only a
	// `belai rc --web-controls` session sets it, to run live language servers
	// in a directory the host trusts when its web user turned them on, and to
	// close them when the session is rebuilt. Every other headless session runs
	// the fallback syntax checks alone.
	Diagnostics *rolemanager.DiagnosticsGate
	// A2A is the session's A2A endpoint (OpenA2A): its tools join the
	// registry and the session is attached to it. nil when A2A is off.
	A2A *a2alink.Link
	// RunCaps is the session's run-cap meter (docs/run-caps.md), or nil for
	// none. A fleet worker leaves it nil: its profile budget is its cap.
	RunCaps *budget.Meter
	// Checkpoints keeps the file copies behind a remote session's undo and
	// rewind (docs/checkpoints.md), or nil for none. Used only while the
	// settings keep checkpoints on.
	Checkpoints *checkpoint.Tracker
}

// OpenA2A opens the A2A endpoint for a session about to be built from p
// (docs/a2a.md): profile names its Agent Card, ticket its work (a fleet
// worker's card), and rec writes its a2a_* transcript entries. It relays
// through Vulnetix when sync is on. nil when a2a.enabled is off. Close it when
// the session ends.
func OpenA2A(ctx context.Context, p Params, profile, ticket string, rec a2alink.Recorder) *a2alink.Link {
	var raw func() json.RawMessage
	if p.GitSync != nil {
		raw = p.GitSync.Raw
	}
	// A host joined to Keleustes relays there, and only there.
	var factory a2alink.FactoryRelay
	var sync *sessionsync.Client
	if r := keleustesA2A(p.Settings); r != nil {
		factory = r
	} else {
		sync = a2aSyncClient(p.Settings, p.Workdir)
	}
	l := a2alink.Open(ctx, a2alink.Options{
		Workdir: p.Workdir, SessionID: p.SessionID, Profile: profile, Settings: p.Settings,
		Cfg: p.Cfg, Client: p.Client, Posture: p.Posture, Sync: sync, Factory: factory,
		Ticket: ticket, Git: raw, Record: rec,
	})
	if l == nil && factory != nil {
		_ = factory.(*factorylink.A2ARelay).Close()
	}
	return l
}

// NewSession builds the session.
func NewSession(ctx context.Context, p Params) (*agent.Session, error) {
	caps := tools.DetectDefault()
	ix := repoindex.Scan(ctx, p.Workdir)
	// The full registry: read_only narrows agent-mode turns inside the session
	// (Options.ReadOnlyAgent) and never goal mode or an accepted plan.
	reg := tools.DefaultWithCaps(p.Workdir, false, caps, ix)
	reg.CloudHub().SetFacts(p.Facts)
	for _, d := range p.WorkspaceDirs {
		if err := reg.Cwd().AddRoot(d); err != nil {
			return nil, fmt.Errorf("add workspace directory %s: %w", d, err)
		}
	}
	// A worker whose profile files handoffs under other repositories resolves
	// the name against this index: the checkouts beneath its directory.
	if p.Claim != nil && p.Claim.HandoffRepos {
		p.Claim.UseRepoIndex(ix)
	}
	// A headless session waits for the MCP servers to connect (or fail) so
	// their tools are on the surface from its first turn.
	if p.MCP != nil {
		p.MCP.Wait()
		reg = reg.With(p.MCP.Tools()...)
	}
	if p.Narrow != nil {
		reg = p.Narrow(reg)
	}
	if len(p.Extra) > 0 {
		reg = reg.With(p.Extra...)
	}
	// The global kanban board: search and update on every call, the loop and
	// wrap-up tools added per turn by the session — or, for a worker, the
	// tools bound to its claim.
	if p.Claim != nil {
		reg = reg.WithKanbanWorker(p.Kanban, p.KanbanSource, p.Claim)
	} else {
		reg = reg.WithKanban(p.Kanban, p.KanbanSource)
	}
	// The A2A tools ride on every top-level session, after the allowlist.
	reg = p.A2A.Install(reg)

	perms := permissions.From(p.Settings.Permissions.Allow, p.Settings.Permissions.Ask, p.Settings.Permissions.Deny).WithHarness(p.Deny, p.Permit)
	repoMap := repomap.Scan(ctx, p.Workdir)
	var workspaceMaps []repomap.Map
	for _, d := range p.WorkspaceDirs {
		if m := repomap.Scan(ctx, d); m.Head != "" {
			workspaceMaps = append(workspaceMaps, m)
		}
	}

	var promptOpts prompt.Options
	if p.Settings.Caveman != nil && *p.Settings.Caveman {
		promptOpts.Caveman = true
	}
	askDisabled := !p.Settings.AskPermissionEnabled()
	if p.AskDisabled != nil {
		askDisabled = *p.AskDisabled
	}

	kb := p.Knowledge
	if kb == nil {
		root := p.KnowledgeRoot
		if root == "" {
			root = p.Workdir
		}
		// An unattended session waits for the index, so its first search sees
		// the same documents its last one will.
		kb = kbgate.Open(ctx, kbgate.Setup{
			Cfg: p.Cfg, Client: p.Client, Levels: p.Posture, Settings: p.Settings,
			Root: root, Profile: p.KnowledgeProfile,
		}, true)
	}

	sess, err := agent.NewSession(agent.Options{
		RunCaps:       p.RunCaps,
		Checkpoints:   p.Checkpoints,
		AskDecider:    p.AskDecider,
		Knowledge:     kb,
		WebPages:      true, // top-level session: WebFetch cache and index (docs/web-fetch.md)
		Cfg:           p.Cfg,
		Client:        p.Client,
		Registry:      reg,
		Perms:         perms,
		Posture:       p.Posture,
		PlanMode:      p.PlanMode,
		ReadOnlyAgent: p.Settings.ReadOnlyEnabled(),
		Workdir:       p.Workdir,
		Settings:      p.Settings,
		PromptOptions: promptOpts,
		SessionID:     p.SessionID,
		AllowAsk:      p.AllowAsk,
		ShowsWarnings: p.ShowsWarnings,
		AllowClarify:  p.AllowClarify,
		Caps:          caps,
		RepoIndex:     ix,
		PlanSurface:   tools.PlanSurface{GuardrailsOff: !p.Settings.GuardrailsEnabled(), Perms: perms},
		AskDisabled:   askDisabled,
		// Top-level session: explore subagents may fan out from here. A
		// subagent sets this false so it can never fan out again.
		AllowExplore: true,
		// Top-level goal-mode prompts may run the unbounded pass loop; a
		// subagent never does.
		AllowPassLoop: true,
		ModeDetector:  run.NewModeDetector(p.Cfg),
		Jev:           run.NewJevJobs(p.Cfg, p.Settings.JevJobSet),
		RepoMap:       &repoMap,
		WorkspaceMaps: workspaceMaps,
		// The same settings-backed fan-out ceiling the TUI uses; without it
		// max_agents had no effect on the CLI.
		AgentPool: agentpool.New(p.Settings.Resilience.MaxAgentsOr(config.DefaultMaxAgents)),
		// Headless: live language servers are off (unless the caller built
		// its own gate), but fallback syntax checks still run when enabled.
		Diagnostics:   diagnostics(p, reg),
		Persona:       p.Persona,
		SandboxMounts: p.SandboxMounts,
		SandboxEnv:    p.SandboxEnv,
		MaxIterations: p.MaxIterations,
		GitSync:       p.GitSync,
	})
	if err == nil {
		p.A2A.Attach(sess)
	}
	return sess, err
}

// Kanban opens the global board for a headless session, or returns nils
// when the kanban setting is off. A session with no id yet gets one for the
// provenance its writes carry. provWorkdir is the directory provenance is
// taken from — for a worker, the trusted repository root, never its
// worktree.
func Kanban(provWorkdir, sessionID string, settings config.Settings) (*kanban.Store, *kanban.Source) {
	if !settings.KanbanEnabled() {
		return nil, nil
	}
	store, err := kanban.OpenDefault()
	if err != nil {
		return nil, nil
	}
	if sessionID == "" {
		sessionID = session.MustID()
	}
	return store, kanban.NewSource(kanban.ProvenanceFor(provWorkdir, sessionID, HostID()))
}

// HostID is this install's sync host id, or "".
func HostID() string {
	if dir, err := config.GlobalDir(); err == nil {
		if id, err := sessionsync.HostID(dir); err == nil {
			return id
		}
	}
	return ""
}

// SyncClient returns the session-sync client when the kanban and sync
// settings are on and a usable Vulnetix CLI credential resolves, or nil.
func SyncClient(settings config.Settings, workdir string) *sessionsync.Client {
	return syncClient(settings, workdir)
}

// syncClient returns the session-sync client when the kanban and sync
// settings are on and a usable Vulnetix CLI credential resolves.
func syncClient(settings config.Settings, workdir string) *sessionsync.Client {
	if !settings.KanbanEnabled() || !settings.SyncEnabled() {
		return nil
	}
	header, err := credentials.VulnetixAuthHeader(workdir)
	if err != nil || sessionsync.UsableCredential(header) != nil {
		return nil
	}
	client, err := sessionsync.NewClient(sessionsync.BaseURL(os.Getenv("VULNESIS_WEB_URL")),
		func() (string, error) { return header, nil }, httpclient.Default())
	if err != nil {
		return nil
	}
	return client
}

// a2aSyncClient is the relay's client: sync on and a usable credential,
// whatever the board setting says.
func a2aSyncClient(settings config.Settings, workdir string) *sessionsync.Client {
	if !settings.SyncEnabled() {
		return nil
	}
	header, err := credentials.VulnetixAuthHeader(workdir)
	if err != nil || sessionsync.UsableCredential(header) != nil {
		return nil
	}
	client, err := sessionsync.NewClient(sessionsync.BaseURL(os.Getenv("VULNESIS_WEB_URL")),
		func() (string, error) { return header, nil }, httpclient.Default())
	if err != nil {
		return nil
	}
	return client
}

// KanbanRemote is the board's backend when the kanban and sync settings are
// on: the joined Keleustes server when this host has an active, unrevoked
// profile (docs/keleustes.md#board), else the website with a usable Vulnetix
// CLI credential. It returns nil when there is neither; done releases it.
func KanbanRemote(settings config.Settings, workdir string) (kanban.Remote, func()) {
	if !settings.KanbanEnabled() || !settings.SyncEnabled() {
		return nil, func() {}
	}
	if dir, err := config.GlobalDir(); err == nil {
		if k, err := factorylink.ActiveKanban(dir); err == nil {
			return k, func() { _ = k.Close() }
		}
	}
	if c := syncClient(settings, workdir); c != nil {
		return c, func() {}
	}
	return nil, func() {}
}

// FlushKanban pushes the board's unsynced changes once, best effort. A
// headless run never pulls in the background; a fleet worker pulls with
// PullKanban.
func FlushKanban(settings config.Settings, workdir string) {
	if !settings.KanbanEnabled() || !settings.SyncEnabled() {
		return
	}
	store, err := kanban.OpenDefault()
	if err != nil {
		return
	}
	if out, err := store.Outbox(); err != nil || len(out) == 0 {
		return
	}
	remote, done := KanbanRemote(settings, workdir)
	if remote == nil {
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = kanban.NewSyncer(store, remote, kanban.SyncOptions{}).Flush(ctx)
}

// PullKanban pushes local changes and pulls the website's, once, best
// effort, so a worker sees items filed on the web.
func PullKanban(ctx context.Context, store *kanban.Store, settings config.Settings, workdir string) {
	if store == nil {
		return
	}
	remote, done := KanbanRemote(settings, workdir)
	if remote == nil {
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s := kanban.NewSyncer(store, remote, kanban.SyncOptions{})
	s.Sync(ctx)
}

// diagnostics is the caller's gate, or the headless one: fallback syntax
// checks only.
func diagnostics(p Params, reg *tools.Registry) rolemanager.DiagnosticsGate {
	if p.Diagnostics != nil {
		return *p.Diagnostics
	}
	return rolemanager.DiagnosticsGateFromSettings(p.Settings, reg.Cwd().Roots(), false)
}

// keleustesA2A is the Keleustes relay when sync is on and this host has an
// active, unrevoked profile, or nil.
func keleustesA2A(settings config.Settings) *factorylink.A2ARelay {
	if !settings.SyncEnabled() {
		return nil
	}
	dir, err := config.GlobalDir()
	if err != nil {
		return nil
	}
	r, err := factorylink.ActiveA2A(dir)
	if err != nil {
		return nil
	}
	return r
}
