package tui

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vulnesis/belai/internal/agentprofile"
	"github.com/vulnesis/belai/internal/commands"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/fleet"
	"github.com/vulnesis/belai/internal/fuzzy"
	"github.com/vulnesis/belai/internal/profiles"
	"github.com/vulnesis/belai/internal/provider"
	"github.com/vulnesis/belai/internal/tools"
	"github.com/vulnesis/belai/internal/vulnetixcli"
)

// Handler runs a slash command with its argument.
type Handler func(*App, string) tea.Cmd

// Command is one registered slash command.
type Command struct {
	Name        string
	Description string
	// Args returns dynamic argument suggestions (e.g. memorised goal names).
	Args    func() []string
	Run     Handler // panics on Register if nil
	AliasOf string  // canonical target; empty for canonical commands
	Hidden  bool    // hidden commands dispatch but are absent from Names/Complete
}

// vulnetixDoneMsg carries the result of an async /vulnetix run.
type vulnetixDoneMsg struct {
	report commands.Report
	err    error
}

// Registry holds the slash commands and provides autocomplete.
type Registry struct {
	commands map[string]Command
	workdir  string

	// profileNames caches the /profile completion candidates. Listing profiles
	// is a directory scan plus a parse/validate per file; Complete runs on
	// every keystroke, so it must not re-scan. The list is loaded once per
	// Registry and is stable because nothing in-process writes the flat
	// profile directory (agent profiles live in a separate tree).
	profileNames       []string
	profileNamesLoaded bool
}

// profileNameList returns the memoised /profile completion names, loading
// them on first use.
func (r *Registry) profileNameList() []string {
	if !r.profileNamesLoaded {
		r.profileNamesLoaded = true
		names, err := profiles.List()
		if err != nil {
			return nil
		}
		out := make([]string, 0, len(names))
		for _, p := range names {
			out = append(out, p.Name)
		}
		r.profileNames = out
	}
	return r.profileNames
}

// NewRegistry returns a Registry with the built-in commands registered.
func NewRegistry(workdir string) *Registry { // nosec VNX-1048 -- slash command table: registers each built-in command with its handler
	r := &Registry{commands: map[string]Command{}, workdir: workdir}

	r.Register("profile", "switch agent profile", func() []string {
		return r.profileNameList()
	}, func(a *App, arg string) tea.Cmd {
		if arg == "" {
			names, err := profiles.List()
			if err != nil {
				a.addSystem("profile list failed: " + err.Error())
				return nil
			}
			var parts []string
			for _, p := range names {
				marker := ""
				if p.Builtin {
					marker = " (built-in)"
				}
				parts = append(parts, p.Name+marker)
			}
			a.addSystem("profiles: " + strings.Join(parts, ", "))
			return nil
		}
		p, err := profiles.Load(arg)
		if err != nil {
			a.addSystem("profile: " + err.Error())
			return nil
		}
		a.agentExplicit = true
		a.setNamedAgent(p.Name)
		a.mode = "agent"
		a.modeExplicit = true
		a.modeSticky = true
		a.modeAuto = false
		// Re-resolve the carrier and reseal the system prompt on the next send.
		a.syncPlanMode()
		a.addSystem("profile: " + p.Name)
		return nil
	})
	r.Register("model", "pick provider and model for each role; /model <provider> <model> [effort] switches this session", nil, func(a *App, arg string) tea.Cmd {
		if strings.TrimSpace(arg) != "" {
			return a.runControl("/model " + arg)
		}
		return a.push(viewModel)
	})
	r.Register("mode", "show or set operating mode", nil, func(a *App, arg string) tea.Cmd {
		if arg != "" {
			return a.setOperatingMode(arg)
		}
		a.addSystem("mode: " + a.mode)
		return nil
	})
	r.Register("patch-tolerance", "show or set how loosely apply_patch anchors hunks this session: strict, whitespace or unicode", func() []string { return config.PatchTolerances }, func(a *App, arg string) tea.Cmd {
		return a.patchToleranceCmd(arg)
	})
	r.Register("finish-review", "show or set the finish review of the working tree before a goal is accepted as complete: status, on or off for this session", func() []string { return []string{"status", "on", "off"} }, func(a *App, arg string) tea.Cmd {
		return a.finishReviewCmd(arg)
	})
	r.Register("lint-loop", "show or set the per-edit lint loop, which runs the detected linter on each edited file: status, on or off for this session", func() []string { return []string{"status", "on", "off"} }, func(a *App, arg string) tea.Cmd {
		return a.lintLoopCmd(arg)
	})
	r.Register("symbols", "show the symbol index: /symbols for its size, /symbols <name> for where a name is declared, /symbols <path> for a file's declarations, /symbols refresh to re-read it; shown to you only, never sent to a model", func() []string { return []string{"status", "refresh"} }, func(a *App, arg string) tea.Cmd {
		return a.symbolsCommand(arg)
	})
	r.Register("init", "draft a root AGENTS.md for this repository from its detected facts; nothing is written until you approve the Write", nil, func(a *App, arg string) tea.Cmd {
		return a.initCommand()
	})
	r.Register("todos", "show plan progress", nil, func(a *App, arg string) tea.Cmd {
		if a.todos == nil || len(a.todos.Items) == 0 {
			a.addSystem("todos: no plan tracked yet")
			return nil
		}
		p := a.todos.Progress()
		a.addSystem(fmt.Sprintf("todos: %d/%d done", p.Completed(), p.Total))
		return nil
	})
	r.Register("handoff", "execute a plan file directly: /handoff <plan file path> [extra direction]", nil, func(a *App, arg string) tea.Cmd {
		return a.startHandoff(arg)
	})
	r.Register("execute", "leave plan mode and execute the plan", nil, func(a *App, arg string) tea.Cmd {
		if a.planReview.name == "" || a.planReview.path == "" {
			a.mode = "agent"
			a.modeExplicit = true
			a.modeSticky = true
			a.modeAuto = false
			a.syncPlanMode()
			a.saveMode()
			a.addSystem("plan mode off — executing")
			return nil
		}
		return a.submitPlanApprove()
	})
	r.Register("refine", "refine the extracted plan", nil, func(a *App, arg string) tea.Cmd {
		if a.planReview.name == "" || a.planReview.path == "" {
			a.editor.SetValue(a.lastPlanText)
			a.addSystem("refine the plan, then submit")
			return nil
		}
		a.editor.SetValue("")
		a.planReview.selected = planReviewRefine
		return a.submitPlanRefine("")
	})
	r.Register("vulnetix", "Vulnetix code review and firewall", func() []string {
		return []string{"review", "configure", "list", "status", "firewall", "mcp", "setup", "help"}
	}, func(a *App, arg string) tea.Cmd {
		// A review starts on the UI loop: it registers its progress, prints
		// its start line and reports each scanner as it finishes (review.go).
		// mcp and setup print and push views, so they run there too.
		if inv, err := commands.ParseInvocation(arg); err == nil {
			switch inv.Action {
			case commands.ActionRun:
				return a.startReview()
			case commands.ActionMCP:
				return a.vulnetixMCPCommand(inv.Args)
			case commands.ActionSetup:
				return a.openGettingStarted()
			case commands.ActionFirewall:
				// App state (the override, prefs, footer) changes here, so
				// it must run on the UI loop, and its key-sync command must
				// be returned as a command, not a message.
				return a.vulnetixFirewallCommand()
			case commands.ActionConfigure:
				return a.push(viewVulnetixConfig)
			case commands.ActionList:
				return a.push(viewVulnetixList)
			}
		}
		return func() tea.Msg {
			inv, err := commands.ParseInvocation(arg)
			if err != nil {
				return vulnetixDoneMsg{err: err}
			}
			switch inv.Action {
			case commands.ActionStatus:
				cli, err := vulnetixcli.Detect()
				if err != nil {
					return vulnetixDoneMsg{err: err}
				}
				if !a.vulnetixConfigState.probedAt.IsZero() && time.Since(a.vulnetixConfigState.probedAt) < 5*time.Minute {
					return vulnetixDoneMsg{report: commands.Report{Status: commands.Vulnetix{}.StatusText(a.vulnetixConfigState.cap)}}
				}
				return func() tea.Msg {
					cap := vulnetixcli.Probe(context.Background(), *cli, vulnetixcli.ProbeOptions{
						Observer: quietObserver{a},
					})
					return vulnetixDoneMsg{report: commands.Report{Status: commands.Vulnetix{}.StatusText(cap)}}
				}
			case commands.ActionHelp:
				return vulnetixDoneMsg{report: commands.Report{Status: "/vulnetix review | configure | list | status | firewall | mcp [remove|status] | setup"}}
			default:
				return nil // ActionRun is handled above, on the UI loop
			}
		}
	})
	r.Register("firewall", "configure the AI Firewall", func() []string {
		return []string{"on", "off", "use", "status"}
	}, func(a *App, arg string) tea.Cmd {
		return a.firewallCommand(arg)
	})
	r.Register("settings", "view and edit settings", nil, func(a *App, arg string) tea.Cmd {
		// Default the settings scope to project so a bare /settings edit
		// lands where the user expects (repo/.vulnesis/settings.json) and
		// the provenance label is honest — unless the user already chose a
		// scope this session, which reopening must not silently undo.
		if !a.settingsState.scopeChosen {
			a.settingsState.scope = config.ScopeProject
		}
		a.settingsState.notice = ""
		return a.push(viewSettings)
	})
	r.Register("providers", "manage providers, credentials and local models", func() []string {
		return []string{"report", "status", "launch", "download", "stop"}
	}, func(a *App, arg string) tea.Cmd {
		sub, flags := parseLocalModelArgs(arg)
		switch sub {
		case "":
			// Bare /providers opens the provider management screen.
			return a.push(viewProviders)
		case "report":
			return a.localModelReportCmd(flags.repo)
		case "status":
			return tea.Batch(a.push(viewProviders), a.localModelStatusCmd())
		case "launch":
			if flags.repo == "" {
				a.addSystem("usage: /providers launch <repo> [--port N] [--quant Q]")
				return nil
			}
			return tea.Batch(a.push(viewProviders), a.localModelLaunchCmd(flags.repo, flags.port, flags.quant))
		case "download":
			if flags.repo == "" {
				a.addSystem("usage: /providers download <repo> [--quant Q]")
				return nil
			}
			return tea.Batch(a.push(viewProviders), a.localModelDownloadCmd(flags.repo, flags.quant))
		case "stop":
			return tea.Batch(a.push(viewProviders), a.localModelStopCmd(flags.port))
		default:
			// Deep-link to a provider detail page.
			_, hasProfile := a.settings.Providers[sub]
			if provider.Builtin(sub) || hasProfile {
				a.openProviderDetail(sub)
				return a.push(viewProviderDetail)
			}
			a.addSystem("unknown /providers subcommand: " + sub)
			return nil
		}
	})
	r.Register("permissions", "edit tool permissions", nil, func(a *App, arg string) tea.Cmd {
		return a.push(viewPermissions)
	})
	r.Register("lsp", "manage language-server diagnostics; /lsp on|off [language] switches this session", nil, func(a *App, arg string) tea.Cmd {
		if strings.TrimSpace(arg) != "" {
			return a.runControl("/lsp " + arg)
		}
		return a.push(viewLSP)
	})
	r.Register("sync", "show or change session sync to the Vulnetix website", func() []string {
		return []string{"status", "on", "off", "backfill"}
	}, func(a *App, arg string) tea.Cmd {
		return a.syncCommand(arg)
	})
	r.Register("connect", "join this host to a Keleustes server as a managed node: /connect <token>, or /connect status", func() []string {
		return []string{"status"}
	}, func(a *App, arg string) tea.Cmd {
		return a.connectCommand(arg)
	})
	r.Register("disconnect", "leave the Keleustes server this host joined and delete its node certificate", nil, func(a *App, arg string) tea.Cmd {
		return a.disconnectCommand()
	})
	r.Register("gitsync", "rebase the branch onto origin's default branch before turns: on, off, or global on|off", func() []string {
		return []string{"status", "on", "off", "global on", "global off"}
	}, func(a *App, arg string) tea.Cmd {
		return a.gitSyncCommand(arg)
	})
	r.Register("budgets", "manage token budgets per provider and model", nil, func(a *App, arg string) tea.Cmd {
		return a.openBudgets()
	})
	r.Register("caps", "run caps: show what the session may spend and how much is used; /caps extend raises them by half", nil, func(a *App, arg string) tea.Cmd {
		return a.capsCommand(arg)
	})
	r.Register("intel", "session intelligence: plan limits, pace, trend, runway and usage over time (f12 opens the pane)", nil, func(a *App, arg string) tea.Cmd {
		if !a.settings.IntelEnabled() {
			a.addSystem("session intelligence is off (ui.intel is false)")
			return nil
		}
		return a.openIntel()
	})
	r.Register("btw", "ask a side question that stays out of the session history: one tool-less model call, the answer is shown and never recorded", nil, func(a *App, arg string) tea.Cmd {
		return a.btwCommand(arg)
	})
	r.Register("review", "review a change against a rubric with a read-only model turn: /review for the working tree, /review pr N, /review branch --base REF; /review post posts the last pull request review after you confirm", nil, func(a *App, arg string) tea.Cmd {
		return a.codeReviewCommand(arg)
	})
	r.Register("context", "break down where the last request's tokens went: system, tool definitions, history and the largest tool results, against the model's window", nil, func(a *App, arg string) tea.Cmd {
		return a.contextCommand(arg)
	})
	r.Register("cache", "show the prompt cache: lifetime, read share and keep-alive pings; /cache ttl 5m|1h and /cache keepalive N|off change the user settings", nil, func(a *App, arg string) tea.Cmd {
		return a.cacheCommand(arg)
	})
	r.Register("commit", "commit the files this session changed from a clean state, with an optional conventional message (/commit feat: add x); needs commit_mode ask or auto, never pushes", nil, func(a *App, arg string) tea.Cmd {
		return a.commitCommand(arg)
	})
	r.Register("worktree", "worktree sessions: /worktree new TITLE files a card a board agent works in its own git worktree, list shows the worktrees the harness made, update brings one up to date with its base and drop removes one, each after you confirm", func() []string {
		return worktreeVerbs
	}, func(a *App, arg string) tea.Cmd {
		return a.worktreeCommand(arg)
	})
	r.Register("diff", "read-only pane of the working tree's changes: staged, unstaged and untracked, per-file hunks", nil, func(a *App, arg string) tea.Cmd {
		return a.push(viewDiff)
	})
	r.Register("locate", "list the files explore locate may look at and where it would send its questions (/locate --dry-run)", func() []string {
		return []string{"--dry-run"}
	}, func(a *App, arg string) tea.Cmd {
		return a.locateCommand(arg)
	})
	r.Register("hazards", "list the hazard rails: the commands and files that always ask, whatever a rule or ask off says", nil, func(a *App, arg string) tea.Cmd {
		return a.hazardsCommand(arg)
	})
	r.Register("prompts", "manage the prompt library", nil, func(a *App, arg string) tea.Cmd {
		return a.push(viewPrompts)
	})
	r.Register("kanban", "view and manage the global kanban board; /kanban K-xxxxxx opens on one item", nil, func(a *App, arg string) tea.Cmd {
		if a.kb == nil {
			a.addSystem("kanban: off (the kanban setting is false)")
			return nil
		}
		if ref := strings.TrimSpace(arg); ref != "" {
			if err := a.kanbanFocus(ref); err != nil {
				a.addSystem("kanban: " + err.Error())
			}
		}
		return a.push(viewKanban)
	})
	r.Register("processes", "manage the process library", nil, func(a *App, arg string) tea.Cmd {
		return a.push(viewProcesses)
	})
	r.RegisterAlias("process", "processes")
	r.Register("yolo", "toggle guardrails and ask together", func() []string {
		return []string{"on", "off"}
	}, func(a *App, arg string) tea.Cmd {
		switch strings.TrimSpace(arg) {
		case "on":
			return a.setYolo(true)
		case "off":
			return a.setYolo(false)
		default:
			a.addSystem("yolo: on turns both guardrails and ask off; off restores the settings-file values")
			return nil
		}
	})
	r.Register("paste-image", "attach the image on the clipboard", nil, func(a *App, arg string) tea.Cmd {
		if !a.settings.ClipboardImagesEnabled() {
			a.addSystem("paste-image: clipboard images are turned off (ui.clipboard_images)")
			return nil
		}
		return readClipboardImageCmd(tea.KeyMsg{}, false)
	})
	r.Register("add-dir", "add a directory to the current workspace", nil, func(a *App, arg string) tea.Cmd {
		arg = strings.TrimSpace(arg)
		if arg == "" {
			return a.openAddDirPicker()
		}
		return a.addWorkspaceDirCmd(arg, true)
	})
	r.Register("help", "browse commands and keyboard shortcuts in a scrollable screen", nil, func(a *App, arg string) tea.Cmd {
		return a.push(viewHelp)
	})
	r.Register("clear", "start a new session", nil, func(a *App, arg string) tea.Cmd {
		a.startNewSession()
		return nil
	})
	r.Register("welcome", "reopen the Getting started guide", nil, func(a *App, arg string) tea.Cmd {
		return a.openGettingStarted()
	})
	r.RegisterAlias("new", "clear")
	r.RegisterAlias("reset", "clear")
	r.Register("exit", "quit and print the resume card", nil, func(a *App, arg string) tea.Cmd {
		// Typing a whole command is confirmation enough: no two-press arm, and
		// the exit card prints exactly as it does after the armed ctrl+d.
		// A session-end test pass runs first when the settings ask for one;
		// quitting again exits at once.
		if cmd, deferred := a.quitTestPass(); deferred {
			return cmd
		}
		a.cancelTestPass()
		if a.rmCancel != nil {
			a.rmCancel()
		}
		a.stopFirewallWatch()
		a.stopLocalServers()
		if a.procManager != nil {
			a.procManager.Shutdown()
		}
		return tea.Quit
	})
	r.RegisterAlias("quit", "exit")
	r.Register("compact", "summarise the session into a new one; /compact <focus> steers the summary, /compact status shows thresholds and the breaker", nil, func(a *App, arg string) tea.Cmd {
		return a.compactCommand(arg)
	})
	r.Register("undo", "put back the files your last prompt changed, after you confirm; what it overwrites is kept so the undo can be undone", nil, func(a *App, arg string) tea.Cmd {
		return a.undoCommand(arg)
	})
	r.Register("rewind", "pick a checkpoint and restore the code, the conversation or both to just before that prompt, after you confirm", nil, func(a *App, arg string) tea.Cmd {
		return a.rewindCommand(arg)
	})
	r.Register("relay", "draft a handoff note, review and edit it, then continue in a fresh session; /relay <direction> steers the note", nil, func(a *App, arg string) tea.Cmd {
		return a.relayCommand(arg)
	})
	r.Register("resume", "resume a session by id or browse sessions on disk", nil, func(a *App, arg string) tea.Cmd {
		if strings.TrimSpace(arg) != "" {
			return a.resumeByID(arg)
		}
		return a.push(viewResume)
	})
	r.Register("tree", "browse the session as a tree, continue from an earlier point or fork a branch", nil, func(a *App, arg string) tea.Cmd {
		return a.treeCommand(arg)
	})
	r.Register("plugin", "list, enable, disable or remove plugins (install with belai plugin install)", nil, func(a *App, arg string) tea.Cmd {
		a.addSystem(pluginCommand(arg))
		return nil
	})
	r.Register("mcp", "manage MCP servers (built-in switches, local and remote servers, secrets); /mcp list, /mcp restart <name>", nil, func(a *App, arg string) tea.Cmd {
		return a.mcpCommand(arg)
	})
	r.Register("sandbox", "show the OS sandbox status and policy for commands", nil, func(a *App, arg string) tea.Cmd {
		a.addSystem(a.sandboxReport())
		return nil
	})
	r.Register("egress", "show the hosts the sandbox egress proxy allows and the connections it refused; /egress allow HOST for this session", func() []string {
		return []string{"list", "allow", "revoke"}
	}, func(a *App, arg string) tea.Cmd {
		return a.egressCommand(arg)
	})
	r.Register("commands", "list custom slash commands; /<name> runs one", nil, func(a *App, arg string) tea.Cmd {
		return a.customCommandsCommand()
	})
	r.Register("skills", "list installed skills", nil, func(a *App, arg string) tea.Cmd {
		a.addSystem(skillsListing(tools.InstalledSkills()))
		return nil
	})
	r.Register("rename", "rename this session", nil, func(a *App, arg string) tea.Cmd {
		return a.renameSession(arg)
	})
	r.Register("export", "export this session (or one by id) as Markdown", nil, func(a *App, arg string) tea.Cmd {
		return a.exportSessionCmd(arg)
	})
	r.Register("agent", "pick an agent profile or manage background agents", func() []string {
		return []string{"create", "list", "edit", "start", "stop", "pause", "resume", "log"}
	}, func(a *App, arg string) tea.Cmd {
		if strings.TrimSpace(arg) == "" {
			a.openAgentPicker()
			return nil
		}
		sub, rest, _ := strings.Cut(arg, " ")
		switch sub {
		case "create":
			name := strings.TrimSpace(rest)
			if name == "" {
				a.addSystem("agent create <name>")
				return nil
			}
			// Fail locally before any classifier round trip: the name the user
			// typed must be the name on disk, so it has to validate first.
			if err := agentprofile.Stub(name).Validate(); err != nil {
				a.addSystem("agent create: " + err.Error())
				return nil
			}
			if a.classifier == nil {
				a.addSystem("agent create: no classifier configured")
				return nil
			}

			ctx, cancel := context.WithCancel(context.Background())
			handle := a.registerAgentDesignActivity(name, cancel)
			a.setPhaseRoleManager("agent designer")

			b := agentprofile.Builder{Classifier: a.classifier, MaxAttempts: 3, Caveman: a.settings.ClassifierCavemanEnabled()}
			b.OnAttempt = func(attempt int, note string) {
				if handle == nil {
					return
				}
				if note == "" {
					note = fmt.Sprintf("attempt %d/%d", attempt, b.MaxAttempts)
				} else {
					note = fmt.Sprintf("attempt %d/%d: %s", attempt, b.MaxAttempts, note)
				}
				handle.Append(note)
			}

			buildCmd := func() tea.Msg {
				prompt := fmt.Sprintf("Design an agent profile named %q. Infer a meaningful description and a tailored system prompt from the name.", name)
				p, err := b.Build(ctx, prompt)
				if err != nil {
					return agentBuilderDoneMsg{name: name, handle: handle, err: err}
				}
				// The LLM designs the fields but must never rename the user's
				// profile: /agent create <name> is name-first.
				p.Name = name
				path, err := agentprofile.Save(p)
				if err != nil {
					return agentBuilderDoneMsg{name: name, handle: handle, err: err}
				}
				return agentBuilderDoneMsg{name: name, handle: handle, profile: p, path: path}
			}
			return tea.Batch(buildCmd, a.workSpin.Tick)
		case "list":
			return a.openAgentsTab(agentTabProfiles)
		case "edit":
			name := strings.TrimSpace(rest)
			if name == "" {
				a.addSystem("agent edit <name>")
				return nil
			}
			if _, err := agentprofile.Load(name); err != nil {
				a.addSystem("agent edit: " + err.Error())
				return nil
			}
			a.agentState.pendingEditProfile = name
			return a.push(viewAgent)
		case "start", "stop", "pause", "resume", "log":
			name := strings.TrimSpace(rest)
			if name == "" {
				a.addSystem("agent " + sub + " <name>")
				return nil
			}
			switch sub {
			case "start":
				return a.startAgentProfile(name)
			case "stop":
				a.stopAgent(name)
			case "pause":
				a.pauseAgent(name)
			case "resume":
				return a.resumeAgent(name)
			case "log":
				// The log is the agent's audit trail on the /agents screen.
				a.agentState.auditFilter = "bg:" + name
				a.agentState.auditSel = 0
				return a.openAgentsTab(agentTabAudit)
			}
			return nil
		default:
			a.addSystem("agent: unknown subcommand " + sub)
			return nil
		}
	})
	r.Register("agents", "live agents, workers, profiles and the audit trail", func() []string {
		return []string{"live", "profiles", "audit", "workers"}
	}, func(a *App, arg string) tea.Cmd {
		// "fleet" and "running" are the tabs' earlier names and still work.
		switch strings.TrimSpace(arg) {
		case "profiles":
			return a.openAgentsTab(agentTabProfiles)
		case "audit":
			a.agentState.auditFilter = ""
			return a.openAgentsTab(agentTabAudit)
		case "workers", "fleet":
			a.agentState.fleet.loaded = time.Time{}
			return tea.Batch(a.openAgentsTab(agentTabFleet), a.fleetTick())
		case "live", "running":
			return a.openAgentsTab(agentTabLive)
		default:
			// Nothing has run yet: the profiles are the useful first view.
			if len(a.ledger.order) == 0 {
				return a.openAgentsTab(agentTabProfiles)
			}
			return a.openAgentsTab(agentTabLive)
		}
	})
	r.Register("rc", "remote control: let the Vulnetix website start and drive Belai sessions on this machine", func() []string {
		return []string{"start", "stop", "status", "setup"}
	}, func(a *App, arg string) tea.Cmd {
		return a.rcCommand(arg)
	})
	r.Register("voice", "speech input: dictate into the composer with a hold-to-talk key or always listening", func() []string {
		return []string{"status", "debug", "on", "off", "download", "push", "listen", "insert", "submit", "cleanup"}
	}, func(a *App, arg string) tea.Cmd {
		return a.voiceCommand(arg)
	})
	r.Register("tts", "read replies aloud: on, off, stop, voice, speed, cache", func() []string {
		return []string{"status", "on", "off", "stop", "reports", "voice", "speed", "cache"}
	}, func(a *App, arg string) tea.Cmd {
		return a.ttsCommand(arg)
	})
	r.Register("trusted", "manage trusted directories, the ones remote control offers", nil, func(a *App, arg string) tea.Cmd {
		return a.openTrusted()
	})
	r.Register("inbox", "cards waiting on you: flow checkpoints, cards assigned to a person, blocked cards", nil, func(a *App, arg string) tea.Cmd {
		return a.openInbox()
	})
	r.Register("knowledge", "browse and search indexed knowledge: this project, every project, the agents; reindex re-reads the source tree", func() []string {
		return []string{"project", "global", "agents", "reindex"}
	}, func(a *App, arg string) tea.Cmd {
		tab := knowTabProject
		switch strings.ToLower(strings.TrimSpace(arg)) {
		case "reindex":
			return a.reindexSource()
		case "global":
			tab = knowTabGlobal
		case "agents", "agent":
			tab = knowTabAgents
		}
		return a.openKnowledge(tab)
	})
	r.Register("fleet", "kanban worker agents: start, stop and watch them", func() []string {
		return []string{"start", "crew", "stop", "nodes"}
	}, func(a *App, arg string) tea.Cmd {
		sub, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
		rest = strings.TrimSpace(rest)
		open := func() tea.Cmd {
			a.agentState.fleet.loaded = time.Time{}
			return tea.Batch(a.openAgentsTab(agentTabFleet), a.fleetTick())
		}
		switch sub {
		case "":
			return open()
		case "nodes":
			return fleetNodes()
		case "start", "crew":
			// --on asks Keleustes to run it on another node.
			if strings.Contains(" "+rest+" ", " --on ") || strings.Contains(" "+rest+" ", " -on ") {
				name, on, cwd, ok := parseOn(rest, a.workdir)
				if !ok {
					a.addSystem("fleet " + sub + " <name> --on <node|any> [--cwd DIR]")
					return nil
				}
				kind := "worker"
				if sub == "crew" {
					kind = "crew"
				}
				return fleetRequest(kind, name, on, cwd)
			}
			if rest == "" {
				a.addSystem("fleet " + sub + " <name>")
				return nil
			}
			if sub == "crew" {
				a.startFleetWorkers("", rest, 0)
			} else {
				a.startFleetWorkers(rest, "", 1)
			}
			return open()
		case "stop":
			reg, err := a.fleetRegistry()
			if err != nil {
				a.addSystem("fleet: " + err.Error())
				return nil
			}
			var recs []fleet.Record
			if rest == "" || rest == "all" {
				recs, err = reg.Live()
			} else {
				recs, err = reg.Resolve(rest)
			}
			if err != nil {
				a.addSystem("fleet: " + err.Error())
				return nil
			}
			a.addSystem(fmt.Sprintf("⚙ stopping %d worker(s); their items go back to the board", len(recs)))
			return func() tea.Msg {
				for _, r := range recs {
					_ = reg.Stop(r, 20*time.Second)
				}
				return fleetTickMsg{}
			}
		}
		a.addSystem("fleet: unknown subcommand " + sub + " (start, crew, stop, nodes)")
		return nil
	})
	r.Register("crew", "the crew control room: a crew run's workers, cards, providers, scope, faults and audit", nil, func(a *App, arg string) tea.Cmd {
		arg = strings.TrimSpace(arg)
		if arg != "" {
			// A run id or a crew name picks the run the room opens on.
			if reg, err := a.fleetRegistry(); err == nil {
				runs, _ := reg.ListRuns()
				for _, r := range runs {
					if r.ID == arg || (r.Crew == arg && r.State.Live()) {
						a.crew.runID = r.ID
						break
					}
				}
			}
		}
		a.crew.loaded = time.Time{}
		return a.push(viewControlRoom)
	})
	// Hidden alias: dispatchable, absent from Names() and autocomplete.
	r.RegisterHiddenAlias("provider", "providers")
	registerSessionControls(r)
	return r
}

// Register adds or replaces a command. It panics on a nil handler, making a
// "registered but unknown" command structurally impossible to construct.
func (r *Registry) Register(name, description string, args func() []string, run Handler) {
	if run == nil {
		panic("tui: command " + name + " registered with nil handler")
	}
	r.commands[name] = Command{Name: name, Description: description, Args: args, Run: run}
}

// RegisterAlias registers alias as a first-class command dispatching as target.
// Aliases appear in Names() and autocomplete so they stay discoverable.
func (r *Registry) RegisterAlias(alias, target string) {
	r.commands[alias] = Command{Name: alias, AliasOf: target, Description: "alias of /" + target}
}

// RegisterHiddenAlias registers an alias that dispatches but is absent from
// Names() and Complete().
func (r *Registry) RegisterHiddenAlias(alias, target string) {
	r.commands[alias] = Command{Name: alias, AliasOf: target, Description: "alias of /" + target, Hidden: true}
}

// Command returns a command by name.
func (r *Registry) Command(name string) (Command, bool) {
	c, ok := r.commands[name]
	return c, ok
}

// Canonical resolves an alias to its handler name, returning the input
// unchanged when it is not an alias.
func (r *Registry) Canonical(name string) string {
	if c, ok := r.commands[name]; ok && c.AliasOf != "" {
		return c.AliasOf
	}
	return name
}

// Names returns all visible command names, sorted.
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.commands))
	for n, c := range r.commands {
		if c.Hidden {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Complete returns slash-command completions for a partial input such as
// "/pro" (command name) or "/agent st" (argument completion), ranked by
// fuzzy match so "/pmt" still finds /prompts. It returns nil when there is
// nothing to suggest.
func (r *Registry) Complete(input string) []string {
	if !strings.HasPrefix(input, "/") {
		return nil
	}
	body := strings.TrimPrefix(input, "/")
	if !strings.Contains(body, " ") {
		return r.completeCommand(body)
	}
	name, argQuery, _ := strings.Cut(body, " ")
	cmd, ok := r.commands[name]
	if !ok || cmd.Args == nil {
		return nil
	}
	args := slices.Clone(cmd.Args())
	sort.Strings(args)
	var out []string
	for _, a := range fuzzy.Strings(argQuery, args) {
		out = append(out, "/"+name+" "+a)
	}
	return out
}

func (r *Registry) completeCommand(query string) []string {
	var out []string
	for _, n := range fuzzy.Strings(query, r.Names()) {
		out = append(out, "/"+n)
	}
	return out
}
