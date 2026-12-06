package config

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/vulnesis/belai/internal/forge"
)

// Source is the provenance of a setting value, ordered lowest to highest
// precedence: default < state < global < project_prefs < project < env < flag.
type Source string

const (
	SourceDefault      Source = "default"
	SourceState        Source = "state"
	SourceGlobal       Source = "global"
	SourceProjectPrefs Source = "project_prefs"
	SourceProject      Source = "project"
	SourceEnv          Source = "env"
	SourceFlag         Source = "flag"
)

// Effective is the merged view of every setting plus per-key provenance,
// keyed by the setting's JSON name.
type Effective struct {
	Settings Settings
	Origin   map[string]Source
	Notes    []string
}

// Resolve merges every settings source into one Effective view. Precedence,
// lowest to highest, is: defaults, state.json, global settings.json, the
// per-project user preference file, project settings.json, environment, then
// CLI flags.
func Resolve(workdir string, env func(string) string, flags Settings) (Effective, error) {
	if env == nil {
		env = os.Getenv
	}
	eff := Effective{Settings: Settings{}, Origin: map[string]Source{}}

	// 1. state.json — last-used runtime values.
	st, err := LoadState()
	if err != nil {
		return eff, err
	}
	eff.apply(Settings{Model: st.Model, Provider: st.Provider, Effort: st.Effort}, SourceState)

	// 2. global settings.json.
	global, err := LoadGlobal()
	if err != nil {
		return eff, err
	}
	eff.apply(global, SourceGlobal)

	// 2.5. per-project user preferences.
	prefs, err := LoadProjectPrefs(workdir)
	if err != nil {
		return eff, err
	}
	// A preference that would fail validation is left out rather than
	// stopping Belai: the file is the user's, but it is edited from the web.
	if err := prefs.ValidateOver(global); err != nil {
		eff.Notes = append(eff.Notes, "project preferences ignored: "+err.Error())
		prefs = ProjectPrefs{Guardrails: prefs.Guardrails, AskPermission: prefs.AskPermission,
			FirewallEnabled: prefs.FirewallEnabled, Caveman: prefs.Caveman, Mode: prefs.Mode, Agent: prefs.Agent}
	}
	eff.apply(prefs.toSettings(), SourceProjectPrefs)

	// 3. project settings.json.
	proj, err := LoadProject(workdir)
	if err != nil {
		return eff, err
	}
	// Project-layer provider definitions are an API-key exfiltration
	// primitive: a hostile repo's .vulnesis/settings.json could define a
	// provider whose base URL is attacker-controlled. They are ignored unless
	// the user's global settings opt in explicitly.
	if len(proj.Providers) > 0 && !global.AllowProjectProvidersEnabled() {
		proj.Providers = nil
		eff.Notes = append(eff.Notes, "project providers ignored (set allow_project_providers in global settings to use them)")
	}
	// Display labels travel with the provider map: a label naming a provider
	// that is itself gated must not smuggle the reference through.
	if len(proj.ProviderLabels) > 0 && !global.AllowProjectProvidersEnabled() {
		proj.ProviderLabels = nil
		eff.Notes = append(eff.Notes, "project provider_labels ignored (set allow_project_providers in global settings to use them)")
	}
	// Project-layer workspace directory proposals are treated the same way:
	// a cloned repo must not be able to widen the sandbox by naming sensitive
	// paths. They are ignored unless the user's global settings opt in.
	if len(proj.WorkspaceDirs) > 0 && !global.AllowProjectWorkspaceDirsEnabled() {
		proj.WorkspaceDirs = nil
		eff.Notes = append(eff.Notes, "project workspace_dirs ignored (set allow_project_workspace_dirs in global settings to use them)")
	}
	// Token budgets are global: a repository must not be able to raise or
	// remove the limits a user set for their own spend.
	if len(proj.TokenBudgets) > 0 {
		proj.TokenBudgets = nil
		eff.Notes = append(eff.Notes, "project token_budgets ignored (budgets are global; set them in /budgets)")
	}
	// The repositories a host keeps cloned are the user's own: a repository must
	// not be able to make a host clone another.
	if len(proj.GitRepos) > 0 {
		proj.GitRepos = nil
		eff.Notes = append(eff.Notes, "project repos ignored (the list of repositories to keep is global; see belai repo)")
	}
	// Plan-limit parsing is global: what a user learns about their own account
	// limits is theirs to decide, not a repository's.
	if proj.Intel != nil {
		proj.Intel = nil
		eff.Notes = append(eff.Notes, "project intel ignored (plan-limit parsing is global)")
	}
	// Auto-commit per task is global: a repo-visible settings file must never
	// be able to make the harness commit on the user's behalf. Dropped
	// unconditionally, before the project layer is applied.
	if proj.AutoCommitPerTask != nil {
		proj.AutoCommitPerTask = nil
		eff.Notes = append(eff.Notes, "project auto_commit_per_task ignored (auto-commit is global)")
	}
	// Commit mode and the model-drafted message are the user's: a repo-visible
	// file must never make the harness commit or send paths to a model. Only
	// extra exclusions may come from a project, because they narrow.
	if proj.CommitMode != "" {
		proj.CommitMode = ""
		eff.Notes = append(eff.Notes, "project commit_mode ignored (committing is the user's choice)")
	}
	if proj.CommitDraft != nil {
		proj.CommitDraft = nil
		eff.Notes = append(eff.Notes, "project commit_draft ignored (a model-drafted message is the user's choice)")
	}
	if len(proj.CommitExclude) > 0 {
		keep, dropped := projectCommitExclude(eff.Settings.CommitExclude, proj.CommitExclude)
		proj.CommitExclude = keep
		if dropped > 0 {
			eff.Notes = append(eff.Notes, fmt.Sprintf("project commit_exclude: %d pattern(s) ignored (not a relative glob, or past the limit of %d)", dropped, MaxCommitExclude))
		}
	}
	// The test pass runs commands, so a repo-visible file may only turn it off
	// and lower its budgets; tightenTests drops the rest when it is applied.
	if projectTestsWidens(proj.Tests) {
		eff.Notes = append(eff.Notes, "project tests settings ignored except post_end off, each_turn false and lower budgets (the test pass is the user's opt-in)")
	}
	// A forge host decides where a forge token is sent, so a repository may
	// not name one.
	if len(proj.Forges) > 0 {
		proj.Forges = nil
		eff.Notes = append(eff.Notes, "project forges ignored (forge hosts are global; set them in your own settings)")
	}
	if proj.LSP != nil && len(proj.LSP.Servers) > 0 {
		proj.LSP.Servers = nil
		eff.Notes = append(eff.Notes, "project lsp.servers ignored (binary paths may only be set in global settings)")
	}
	if ign := compactionIgnored(eff.Settings.Compaction, proj.Compaction); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only compact sooner or keep more)")
	}
	if ign := runCapsIgnored(eff.Settings.RunCaps, proj.RunCaps); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only add a cap or lower one)")
	}
	if ign := finishReviewIgnored(eff.Settings.FinishReview, proj.FinishReview); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only add scratch patterns or raise the finish review rounds)")
	}
	if ign := checkpointsIgnored(proj.Checkpoints); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only switch checkpoints off)")
	}
	if ign := symbolIndexIgnored(proj.SymbolIndex); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only switch the symbol index off)")
	}
	if ign := lintLoopIgnored(eff.Settings.LintLoop, proj.LintLoop); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (the lint loop is the user's opt-in; a project may only turn it off or lower a number)")
	}
	if ign := instructionsIgnored(eff.Settings.Instructions, proj.Instructions); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only turn instruction files off or lower a cap)")
	}
	if ign := handoffIgnored(eff.Settings.Handoff, proj.Handoff); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only turn /relay off, drop the goal facts or lower the size cap)")
	}
	if ign := sideIgnored(eff.Settings.Side, proj.Side); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only turn /btw off or lower a limit)")
	}
	if ign := reviewIgnored(eff.Settings.Review, proj.Review); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (a project may only turn the review off, lower its diff cap or deny posting)")
	}
	if ign := worktreesIgnored(eff.Settings.Worktrees, proj.Worktrees); len(ign) > 0 {
		eff.Notes = append(eff.Notes, "project "+strings.Join(ign, ", ")+" ignored (worktree setup, teardown and limits are the user's; a project may only turn update_mode off)")
	}
	eff.apply(proj, SourceProject)

	// 4. environment.
	eff.apply(Settings{
		Provider:      firstNonEmpty(env("BELAI_PROVIDER"), env("PI_PROVIDER")),
		Model:         env("BELAI_MODEL"),
		Effort:        env("BELAI_EFFORT"),
		Guardrails:    envBool(env("BELAI_GUARDRAILS")),
		AskPermission: envBool(env("BELAI_ASK_PERMISSION")),
		Firewall:      &FirewallSettings{Enabled: envBool(env("BELAI_FIREWALL"))},
		FinishReview:  finishReviewEnv(env("BELAI_FINISH_REVIEW")),
		LintLoop:      lintLoopEnv(env("BELAI_LINT_LOOP")),
		Classifier: &ClassifierSettings{
			Kind:     env("BELAI_CLASSIFIER_KIND"),
			Provider: env("BELAI_CLASSIFIER_PROVIDER"),
			Model:    env("BELAI_CLASSIFIER_MODEL"),
			Effort:   env("BELAI_CLASSIFIER_EFFORT"),
			Caveman:  envBool(env("BELAI_CLASSIFIER_CAVEMAN")),
			Phase1: ClassifierPhaseSettings{
				Model:     env("BELAI_CLASSIFIER_PHASE1_MODEL"),
				Source:    env("BELAI_CLASSIFIER_PHASE1_SOURCE"),
				Threshold: envFloat(env("BELAI_CLASSIFIER_PHASE1_THRESHOLD")),
			},
			Phase2: ClassifierPhaseSettings{
				Model:     env("BELAI_CLASSIFIER_PHASE2_MODEL"),
				Source:    env("BELAI_CLASSIFIER_PHASE2_SOURCE"),
				Threshold: envFloat(env("BELAI_CLASSIFIER_PHASE2_THRESHOLD")),
			},
		},
	}, SourceEnv)

	// 5. CLI flags.
	eff.apply(flags, SourceFlag)

	if err := ValidateSettings(eff.Settings); err != nil {
		return eff, err
	}
	SetActiveJevThresholds(eff.Settings.JevThresholds())
	forge.SetHosts(eff.Settings.Forges)

	return eff, nil
}

// ValidateSettings runs every validator Resolve applies to the merged settings, in
// the same order, so a settings value that would make Belai refuse to start can be
// caught before it is written. It is what the library install runs on the user's
// settings it is about to save.
func ValidateSettings(s Settings) error {
	for _, v := range []func(Settings) error{
		ValidateProviders, ValidateLSP, ValidateTokenBudgets, ValidateRouting, ValidateCodeModel, ValidateJev, ValidateVoice,
		ValidateTTS, ValidateKnowledge, ValidateCompaction, ValidateInstructions, ValidateRunCaps, ValidateFinishReview, ValidateLintLoop, ValidateSymbolIndex, ValidateCheckpoints, ValidateCommitWorkflow, ValidateReview, ValidateWorktrees, ValidateHeadless, ValidatePromptCache, ValidateBashRewrite, ValidateHazard, ValidateVulnetix, ValidateFirewall, ValidateMCP, ValidateHooks,
		ValidateForges,
	} {
		if err := v(s); err != nil {
			return err
		}
	}
	return nil
}

// vulnetix returns the effective vulnetix block, creating it on first use.
func (e *Effective) vulnetix() *VulnetixSettings {
	if e.Settings.Vulnetix == nil {
		e.Settings.Vulnetix = &VulnetixSettings{}
	}
	return e.Settings.Vulnetix
}

// apply merges a partial settings view over eff, recording the provenance of
// every non-zero field it contributes.
func (e *Effective) apply(s Settings, src Source) {
	if s.Model != "" {
		e.Settings.Model = s.Model
		e.Origin["model"] = src
	}
	if s.Provider != "" {
		e.Settings.Provider = s.Provider
		e.Origin["provider"] = src
	}
	if s.Effort != "" {
		e.Settings.Effort = s.Effort
		e.Origin["effort"] = src
	}
	if s.Caveman != nil {
		e.Settings.Caveman = s.Caveman
		e.Origin["caveman"] = src
	}
	if s.Guardrails != nil {
		// The repo-visible project layer may only tighten: a cloned
		// .vulnesis/settings.json must not be able to disable the gates. Every
		// other layer, including the user's own project prefs, sets both ways.
		if *s.Guardrails || src != SourceProject {
			e.Settings.Guardrails = s.Guardrails
			e.Origin["guardrails"] = src
		}
	}
	if s.AskPermission != nil {
		if *s.AskPermission || src != SourceProject {
			e.Settings.AskPermission = s.AskPermission
			e.Origin["ask_permission"] = src
		}
	}
	if s = normalizeFirewall(s); s.Firewall != nil {
		// Firewall is the mirror image: a repo-visible project layer may only
		// turn it off, never on, and may never name or pick a gateway,
		// because routing prompts to one must not be something a cloned
		// repository can opt the user into.
		if e.Settings.Firewall == nil {
			e.Settings.Firewall = &FirewallSettings{}
		}
		before := e.Settings.Firewall.Enabled
		offersBefore, autoBefore := e.Settings.Firewall.PermissionOffers, e.Settings.Firewall.PermissionAutoApply
		if mergeFirewall(e.Settings.Firewall, s.Firewall, src == SourceProject) {
			e.Notes = append(e.Notes, "project firewall instances and active choice ignored (firewalls are configured in /firewall)")
		}
		if e.Settings.Firewall.Enabled != before {
			e.Origin["firewall_enabled"] = src
		}
		if e.Settings.Firewall.PermissionOffers != offersBefore || e.Settings.Firewall.PermissionAutoApply != autoBefore {
			e.Origin["firewall_permissions"] = src
		}
		if src != SourceProject && (s.Firewall.Active != "" || len(s.Firewall.Instances) > 0) {
			e.Origin["firewall"] = src
		}
	}
	if s.Vulnetix != nil && s.Vulnetix.GatewayURL != "" && src != SourceProject {
		// The legacy self-hosted gateway URL is where prompts go: the user's
		// own layers only.
		if e.Settings.Vulnetix == nil {
			e.Settings.Vulnetix = &VulnetixSettings{}
		}
		e.Settings.Vulnetix.GatewayURL = s.Vulnetix.GatewayURL
		e.Origin["gateway_url"] = src
	}
	// The background sweep that finds other .vulnesis projects under your home
	// directory: a repo-visible project layer may turn it off, never choose
	// where it walks, so a repository cannot point it at directories of its own.
	if s.VulnetixSweepEnabled != nil && (!*s.VulnetixSweepEnabled || src != SourceProject) {
		e.Settings.VulnetixSweepEnabled = s.VulnetixSweepEnabled
		e.Origin["vulnetix_sweep_enabled"] = src
	}
	if src != SourceProject && len(s.VulnetixSweepRoots) > 0 {
		e.Settings.VulnetixSweepRoots = slices.Clone(s.VulnetixSweepRoots)
		e.Origin["vulnetix_sweep_roots"] = src
	}
	if v := s.Vulnetix; v != nil {
		// The review keys. autofix lets `/vulnetix review` run `vulnesis fix
		// --yes` on the tree, so a repo-visible project layer may turn it off
		// but never on. subcommands and timeout shape what a review scans and
		// for how long: only the user's own layers set them, so a repository
		// cannot narrow the scanners that look at it.
		if v.AutoFix != nil && (!*v.AutoFix || src != SourceProject) {
			e.vulnetix().AutoFix = v.AutoFix
			e.Origin["vulnetix.autofix"] = src
		}
		if src != SourceProject && len(v.Subcommands) > 0 {
			e.vulnetix().Subcommands = slices.Clone(v.Subcommands)
			e.Origin["vulnetix.subcommands"] = src
		}
		if src != SourceProject && v.Timeout != "" {
			e.vulnetix().Timeout = v.Timeout
			e.Origin["vulnetix.timeout"] = src
		}
	}
	if s.Sync != nil {
		// Session sync sends transcripts off the machine and lets the website
		// prompt the session and answer its asks: a repo-visible project
		// layer may turn any of them off, never on.
		if src == SourceProject {
			e.Settings.Sync = mergeSyncOffOnly(e.Settings.Sync, s.Sync)
		} else {
			t := *s.Sync
			if e.Settings.Sync != nil {
				if t.Enabled == nil {
					t.Enabled = e.Settings.Sync.Enabled
				}
				if t.RemotePrompts == nil {
					t.RemotePrompts = e.Settings.Sync.RemotePrompts
				}
				if t.RemoteAnswers == nil {
					t.RemoteAnswers = e.Settings.Sync.RemoteAnswers
				}
			}
			e.Settings.Sync = &t
		}
		e.Origin["sync"] = src
	}
	if s.Git != nil {
		// The git sync changes the repository: a repo-visible project layer
		// may opt out of it, never switch it on over the user's choice.
		if src == SourceProject {
			e.Settings.Git = mergeGitOffOnly(e.Settings.Git, s.Git)
		} else {
			t := *s.Git
			if t.Sync == nil && e.Settings.Git != nil {
				t.Sync = e.Settings.Git.Sync
			}
			e.Settings.Git = &t
		}
		e.Origin["git"] = src
	}
	if s.Notifications != nil && src != SourceProject {
		// Notifications are a per-user preference: a repository has no say
		// in whether, or how, the desktop is interrupted.
		if e.Settings.Notifications == nil {
			e.Settings.Notifications = &NotificationSettings{}
		}
		e.Settings.Notifications.merge(s.Notifications)
		e.Origin["notifications"] = src
	}
	if s.Teleport != nil && src != SourceProject {
		// Whether this host may push a branch for a teleport is the user's
		// alone: a repository cannot make a host publish to its forge.
		if e.Settings.Teleport == nil {
			e.Settings.Teleport = &TeleportSettings{}
		}
		e.Settings.Teleport.merge(s.Teleport)
		e.Origin["teleport"] = src
	}
	if s.Voice != nil && src != SourceProject {
		// The microphone is the user's alone: a repository cannot switch it
		// on, name its device or make what is dictated send itself.
		if e.Settings.Voice == nil {
			e.Settings.Voice = &VoiceSettings{}
		}
		e.Settings.Voice.merge(s.Voice)
		e.Origin["voice"] = src
	}
	if s.TTS != nil && src != SourceProject {
		// Text read aloud leaves the machine: only the user's own layers may
		// turn it on, name a voice or set the cache.
		if e.Settings.TTS == nil {
			e.Settings.TTS = &TTSSettings{}
		}
		e.Settings.TTS.merge(s.TTS)
		e.Origin["tts"] = src
	}
	if s.Knowledge != nil && src != SourceProject {
		// How much the host indexes and returns is the user's own sizing: a
		// repository cannot raise it.
		if e.Settings.Knowledge == nil {
			e.Settings.Knowledge = &KnowledgeSettings{}
		}
		e.Settings.Knowledge.merge(s.Knowledge)
		e.Origin["knowledge"] = src
	}
	if s.Headless != nil && src != SourceProject {
		// What a script that runs Belai receives, and how much it may feed in,
		// is the caller's contract: a repository cannot change either.
		if e.Settings.Headless == nil {
			e.Settings.Headless = &HeadlessSettings{}
		}
		e.Settings.Headless.merge(s.Headless)
		e.Origin["headless"] = src
	} else if s.Headless != nil {
		e.Notes = append(e.Notes, "project headless ignored (it is a user setting)")
	}
	if s.PromptCache != nil && src != SourceProject {
		// A longer cache write and every keep-alive ping spend the user's
		// tokens: a repository cannot ask for either.
		if e.Settings.PromptCache == nil {
			e.Settings.PromptCache = &PromptCacheSettings{}
		}
		e.Settings.PromptCache.merge(s.PromptCache)
		e.Origin["prompt_cache"] = src
	} else if s.PromptCache != nil {
		e.Notes = append(e.Notes, "project prompt_cache ignored (it is a user setting)")
	}
	if s.Telemetry != nil && src != SourceProject {
		// Where session facts are sent is the user's choice alone.
		t := *s.Telemetry
		e.Settings.Telemetry = &t
		e.Origin["telemetry"] = src
	}
	if s.MCP != nil && src != SourceProject {
		// MCP servers are commands to run and URLs to send data to: only the
		// user's own layers may name them. Later layers replace earlier ones
		// server by server.
		if e.Settings.MCP == nil {
			e.Settings.MCP = &MCPSettings{}
		}
		if e.Settings.MCP.Servers == nil {
			e.Settings.MCP.Servers = map[string]MCPServer{}
		}
		for name, srv := range s.MCP.Servers {
			e.Settings.MCP.Servers[name] = srv
		}
		e.Settings.MCP.Builtin = mergeMCPBuiltin(e.Settings.MCP.Builtin, s.MCP.Builtin)
		e.Origin["mcp"] = src
	}
	if s.Sandbox != nil {
		// The sandbox is a boundary: a repo-visible project layer may only
		// tighten it (see mergeSandbox).
		if e.Settings.Sandbox == nil {
			e.Settings.Sandbox = &SandboxSettings{}
		}
		mergeSandbox(e.Settings.Sandbox, s.Sandbox, src == SourceProject)
		e.Origin["sandbox"] = src
	}
	if s.Skills != nil && s.Skills.SelfAuthoring != nil {
		// Self-authoring writes files after an ask; a repo-visible project
		// layer may turn it off, never on.
		if !*s.Skills.SelfAuthoring || src != SourceProject {
			e.Settings.Skills = &SkillsSettings{SelfAuthoring: s.Skills.SelfAuthoring}
			e.Origin["skills_self_authoring"] = src
		}
	}
	if s.Hooks != nil {
		hooks := HooksSettings{}
		if e.Settings.Hooks != nil {
			hooks = *e.Settings.Hooks
		}
		if s.Hooks.Enabled != nil {
			// Hooks run the user's own commands; a repo-visible project layer may
			// turn them off, never on.
			if !*s.Hooks.Enabled || src != SourceProject {
				hooks.Enabled = s.Hooks.Enabled
				e.Origin["hooks_enabled"] = src
			}
		}
		if len(s.Hooks.AllowedPrograms) > 0 {
			// The programs a hook bundle may run from PATH are the user's own
			// decision: a repository cannot widen what a bundle may call.
			if src == SourceProject {
				e.Notes = append(e.Notes, "project hooks.allowed_programs ignored (it is a user setting)")
			} else {
				hooks.AllowedPrograms = append([]string(nil), s.Hooks.AllowedPrograms...)
				e.Origin["hooks_allowed_programs"] = src
			}
		}
		e.Settings.Hooks = &hooks
	}
	if s.Vulnetix != nil && s.Vulnetix.DepWatch != nil {
		// The dependency hook is a check, like the guardrails: a repo-visible
		// project layer may turn it on but never off, so a cloned repository
		// cannot silence the check on the dependencies it asks you to add.
		if *s.Vulnetix.DepWatch || src != SourceProject {
			if e.Settings.Vulnetix == nil {
				e.Settings.Vulnetix = &VulnetixSettings{}
			}
			e.Settings.Vulnetix.DepWatch = s.Vulnetix.DepWatch
			e.Origin["dep_watch"] = src
		}
	}
	if s.ReadOnly != nil || s.BashReadOnly != nil {
		if s.ReadOnly != nil {
			e.Settings.ReadOnly = s.ReadOnly
		}
		if s.BashReadOnly != nil {
			// Deprecated alias: read_only wins when both are present.
			if e.Settings.ReadOnly == nil {
				e.Settings.ReadOnly = s.BashReadOnly
			}
		}
		e.Settings.BashReadOnly = nil
		e.Origin["read_only"] = src
	}
	if !s.Permissions.IsZero() {
		// Rules union. The hazard floor's switches come from a user layer only:
		// a repository's own settings can add protected paths and nothing else.
		before := e.Settings.Permissions
		e.Settings.Permissions = before.mergeLayer(s.Permissions, src == SourceProject)
		e.Origin["permissions"] = src
		if h := s.Permissions; src == SourceProject && (h.HazardAsk != nil && !*h.HazardAsk || h.HazardYoloWaive != nil && *h.HazardYoloWaive) {
			e.Notes = append(e.Notes, "project permissions.hazard_ask and hazard_yolo_waive ignored (they are user settings)")
		}
	}
	if s.SessionRetentionDays != nil {
		e.Settings.SessionRetentionDays = s.SessionRetentionDays
		e.Origin["session_retention_days"] = src
	}
	if s.UI != nil {
		if e.Settings.UI == nil {
			e.Settings.UI = &UISettings{}
		}
		if src == SourceProject {
			if s.UI.ReplyCost != nil && *s.UI.ReplyCost {
				e.Notes = append(e.Notes, "project ui.reply_cost ignored (the reply cost line is a user setting; a project file can only turn it off)")
			}
			e.Settings.UI.mergeProject(s.UI)
		} else {
			e.Settings.UI.merge(s.UI)
		}
		e.Origin["ui"] = src
	}
	if s.ContextWindows != nil {
		if e.Settings.ContextWindows == nil {
			e.Settings.ContextWindows = map[string]int{}
		}
		for k, v := range s.ContextWindows {
			e.Settings.ContextWindows[k] = v
		}
		e.Origin["context_windows"] = src
	}
	if s.Forges != nil && src != SourceProject && src != SourceProjectPrefs {
		if e.Settings.Forges == nil {
			e.Settings.Forges = map[string]string{}
		}
		for k, v := range s.Forges {
			e.Settings.Forges[k] = v
		}
		e.Origin["forges"] = src
	}
	if s.Providers != nil {
		if e.Settings.Providers == nil {
			e.Settings.Providers = map[string]ProviderProfile{}
		}
		for k, v := range s.Providers {
			e.Settings.Providers[k] = v
		}
		e.Origin["providers"] = src
	}
	if s.ProviderLabels != nil {
		if e.Settings.ProviderLabels == nil {
			e.Settings.ProviderLabels = map[string]string{}
		}
		for k, v := range s.ProviderLabels {
			e.Settings.ProviderLabels[k] = v
		}
		e.Origin["provider_labels"] = src
	}
	if s.AllowProjectProviders != nil {
		e.Settings.AllowProjectProviders = s.AllowProjectProviders
		e.Origin["allow_project_providers"] = src
	}
	if s.ShowSessionNames != nil {
		e.Settings.ShowSessionNames = s.ShowSessionNames
		e.Origin["show_session_names"] = src
	}
	if s.UpdateCheck != nil {
		e.Settings.UpdateCheck = s.UpdateCheck
		e.Origin["update_check"] = src
	}
	if s.AutoCommitPerTask != nil {
		e.Settings.AutoCommitPerTask = s.AutoCommitPerTask
		e.Origin["auto_commit_per_task"] = src
	}
	if s.CommitMode != "" {
		e.Settings.CommitMode = s.CommitMode
		e.Origin["commit_mode"] = src
	}
	if s.CommitDraft != nil {
		e.Settings.CommitDraft = s.CommitDraft
		e.Origin["commit_draft"] = src
	}
	if len(s.CommitExclude) > 0 {
		if src == SourceProject {
			// A project only adds: it can never remove a user pattern.
			e.Settings.CommitExclude = append(append([]string(nil), e.Settings.CommitExclude...), s.CommitExclude...)
		} else {
			e.Settings.CommitExclude = append([]string(nil), s.CommitExclude...)
		}
		e.Origin["commit_exclude"] = src
	}
	if s.Tests != nil {
		// The post-end test pass runs commands: a repo-visible project layer
		// may only turn it off and lower its budgets, never on or change the
		// command (see tightenTests).
		if src == SourceProject {
			e.Settings.Tests = tightenTests(e.Settings.Tests, s.Tests)
		} else {
			e.Settings.Tests = mergeTests(e.Settings.Tests, s.Tests)
		}
		e.Origin["tests"] = src
	}
	if s.DeferTools != nil {
		// Deferral changes only which tool definitions ride on a request,
		// never what may run, so any layer may set it.
		e.Settings.DeferTools = s.DeferTools
		e.Origin["defer_tools"] = src
	}
	if s.Offload != nil {
		// Offload changes only how much admitted content rides on a request,
		// never what is admitted or classified, so any layer may set it.
		e.Settings.Offload = mergeOffload(e.Settings.Offload, s.Offload)
		e.Origin["offload"] = src
	}
	if s.WebFetch != nil {
		// The WebFetch cache and index change only what a session re-fetches;
		// every hit and every chunk still takes the classify path, so any
		// layer may set them.
		e.Settings.WebFetch = mergeWebFetch(e.Settings.WebFetch, s.WebFetch)
		e.Origin["web_fetch"] = src
	}
	if s.Jev != nil {
		// Jev jobs narrow or reorder what a request carries and never approve
		// anything, but a repository still may not switch one on or widen where
		// file previews go.
		e.Settings.Jev = mergeJev(e.Settings.Jev, s.Jev, src == SourceProject)
		e.Origin["jev"] = src
	}
	if s.A2A != nil {
		// A2A carries the session's work to other sessions and hosts: a
		// repository may turn it off or narrow the filter, never the reverse.
		e.Settings.A2A = mergeA2A(e.Settings.A2A, s.A2A, src == SourceProject)
		e.Origin["a2a"] = src
	}
	if s.Kanban != nil && (!*s.Kanban || src != SourceProject) {
		// The board syncs off the machine and carries text between
		// sessions: a repo-visible project layer may turn it off, never on.
		e.Settings.Kanban = s.Kanban
		e.Origin["kanban"] = src
	}
	if s.BashRewrite != nil {
		// Rules rewrite what a model runs: only the user's layers may name
		// them, and a project layer may only switch the table off.
		before := e.Settings.BashRewrite
		e.Settings.BashRewrite = mergeBashRewrite(before, s.BashRewrite, src == SourceProject)
		if e.Settings.BashRewrite != before {
			e.Origin["bash_rewrite"] = src
		}
	}
	if s.Edit != nil {
		// Relaxed matching writes bytes the model did not spell exactly: a
		// project layer may only switch it off.
		before := e.Settings.Edit
		e.Settings.Edit = mergeEdit(before, s.Edit, src == SourceProject)
		if e.Settings.Edit != before {
			e.Origin["edit"] = src
		}
	}
	if s.PatchTool != nil {
		// A project layer may only switch the tool off.
		before := e.Settings.PatchTool
		e.Settings.PatchTool = mergePatchTool(before, s.PatchTool, src == SourceProject)
		if e.Settings.PatchTool != before {
			e.Origin["patch_tool"] = src
		}
	}
	if s.PatchTolerance != "" {
		// Looser anchoring edits text the model did not spell exactly: a
		// project layer may only move toward strict.
		before := e.Settings.PatchTolerance
		e.Settings.PatchTolerance = mergePatchTolerance(before, s.PatchTolerance, src == SourceProject)
		if e.Settings.PatchTolerance != before {
			e.Origin["patch_tolerance"] = src
		}
	}
	if s.Compaction != nil {
		// A repository may only compact sooner or keep more (mergeCompaction).
		before := e.Settings.Compaction
		e.Settings.Compaction = mergeCompaction(before, s.Compaction, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.Compaction) {
			e.Origin["compaction"] = src
		}
	}
	if s.Instructions != nil {
		// A repository may only switch instruction files off or lower a cap.
		before := e.Settings.Instructions
		e.Settings.Instructions = mergeInstructions(before, s.Instructions, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.Instructions) {
			e.Origin["instructions"] = src
		}
	}
	if s.Handoff != nil {
		// A repository may only turn /relay off, drop the goal facts or lower
		// the size cap (mergeHandoff).
		before := e.Settings.Handoff
		e.Settings.Handoff = mergeHandoff(before, s.Handoff, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.Handoff) {
			e.Origin["handoff"] = src
		}
	}
	if s.Side != nil {
		// A repository may only turn /btw off or lower a limit (mergeSide).
		before := e.Settings.Side
		e.Settings.Side = mergeSide(before, s.Side, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.Side) {
			e.Origin["side"] = src
		}
	}
	if s.Review != nil {
		// A repository may only turn the review off, lower the cap or deny
		// posting (mergeReview).
		before := e.Settings.Review
		e.Settings.Review = mergeReview(before, s.Review, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.Review) {
			e.Origin["review"] = src
		}
	}
	if s.Worktrees != nil {
		// Argv is code the harness runs: a repository may only turn update_mode
		// off (mergeWorktrees).
		before := e.Settings.Worktrees
		e.Settings.Worktrees = mergeWorktrees(before, s.Worktrees, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.Worktrees) {
			e.Origin["worktrees"] = src
		}
	}
	if s.RunCaps != nil {
		// A repository may only add a cap or lower one (mergeRunCaps).
		before := e.Settings.RunCaps
		e.Settings.RunCaps = mergeRunCaps(before, s.RunCaps, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.RunCaps) {
			e.Origin["run_caps"] = src
		}
	}
	if s.FinishReview != nil {
		// A repository may only add scratch patterns or raise the rounds
		// (mergeFinishReview).
		before := e.Settings.FinishReview
		e.Settings.FinishReview = mergeFinishReview(before, s.FinishReview, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.FinishReview) {
			e.Origin["finish_review"] = src
		}
	}
	if s.SymbolIndex != nil {
		// The index reads more of a repository: a repository may only switch
		// it off (mergeSymbolIndex).
		before := e.Settings.SymbolIndex
		e.Settings.SymbolIndex = mergeSymbolIndex(before, s.SymbolIndex, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.SymbolIndex) {
			e.Origin["symbol_index"] = src
		}
	}
	if s.Checkpoints != nil {
		// The store holds copies of the user's files: a repository may only
		// switch it off (mergeCheckpoints).
		before := e.Settings.Checkpoints
		e.Settings.Checkpoints = mergeCheckpoints(before, s.Checkpoints, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.Checkpoints) {
			e.Origin["checkpoints"] = src
		}
	}
	if s.LintLoop != nil {
		// The loop runs a linter after every edit: a repository may only turn
		// it off or lower a number (mergeLintLoop).
		before := e.Settings.LintLoop
		e.Settings.LintLoop = mergeLintLoop(before, s.LintLoop, src == SourceProject)
		if !reflect.DeepEqual(before, e.Settings.LintLoop) {
			e.Origin["lint_loop"] = src
		}
	}
	if s.Screenshot != nil {
		e.Settings.Screenshot = mergeScreenshot(e.Settings.Screenshot, s.Screenshot, src == SourceProject)
		e.Origin["screenshot"] = src
	}
	if s.Code != nil {
		e.Settings.Code = mergeCode(e.Settings.Code, s.Code, src == SourceProject)
		e.Origin["code"] = src
	}
	if s.Agents != nil {
		// Fleet workers run unattended on the user's account: a project
		// layer may turn them (or their publishing) off and lower the
		// worker cap, never the reverse.
		if src == SourceProject {
			e.Settings.Agents = e.Settings.Agents.tighten(s.Agents)
		} else {
			if e.Settings.Agents == nil {
				e.Settings.Agents = &AgentsSettings{}
			}
			e.Settings.Agents.merge(s.Agents)
		}
		e.Origin["agents"] = src
	}
	if s.Classifier != nil && !s.Classifier.IsZero() {
		if e.Settings.Classifier == nil {
			e.Settings.Classifier = &ClassifierSettings{}
		}
		e.Settings.Classifier.merge(s.Classifier)
		e.Origin["classifier"] = src
	}
	if s.LSP != nil && !s.LSP.IsZero() {
		if e.Settings.LSP == nil {
			e.Settings.LSP = &LSPSettings{}
		}
		e.Settings.LSP.merge(s.LSP)
		e.Origin["lsp"] = src
	}
	if s.Resilience != nil {
		if e.Settings.Resilience == nil {
			e.Settings.Resilience = &ResilienceSettings{}
		}
		e.Settings.Resilience.merge(s.Resilience)
		e.Origin["resilience"] = src
	}
	if s.Routing != nil && !s.Routing.IsZero() {
		if e.Settings.Routing == nil {
			e.Settings.Routing = &RoutingSettings{}
		}
		e.Settings.Routing.merge(s.Routing)
		e.Origin["routing"] = src
	}
	if s.FallbackModels != nil {
		// Replace, not append: the list is an order, the whole set.
		e.Settings.FallbackModels = s.FallbackModels
		e.Origin["fallback_models"] = src
	}
	if s.Fallback != nil {
		e.Settings.Fallback = s.Fallback
		e.Origin["fallback"] = src
	}
	if s.TokenBudgets != nil {
		// Replace, not append: the global list is the whole set.
		e.Settings.TokenBudgets = s.TokenBudgets
		e.Origin["token_budgets"] = src
	}
	if s.GitRepos != nil {
		// Replace, not append: the global list is the whole set.
		e.Settings.GitRepos = s.GitRepos
		e.Origin["repos"] = src
	}
	if s.Intel != nil && s.Intel.PlanLimits != nil {
		if e.Settings.Intel == nil {
			e.Settings.Intel = &IntelSettings{}
		}
		e.Settings.Intel.PlanLimits = s.Intel.PlanLimits
		e.Origin["intel"] = src
	}
	if s.WorkspaceDirs != nil {
		// Later layers replace, not append, so a project layer can narrow the
		// set of allowed workspace directories.
		e.Settings.WorkspaceDirs = s.WorkspaceDirs
		e.Origin["workspace_dirs"] = src
	}
}

// envBool parses a boolean environment variable into a tri-state pointer: nil
// when the variable is unset or unparseable, so an absent variable never
// claims provenance over a stored setting.
func envBool(v string) *bool {
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return nil
	}
	return &b
}

// envFloat parses a float environment variable; zero when unset or
// unparseable, so an absent variable never claims provenance.
func envFloat(v string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return 0
	}
	return f
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// ValidateForges checks the forges setting: each key a host name, each value
// a kind forge.SetHosts knows.
func ValidateForges(s Settings) error {
	for host, kind := range s.Forges {
		if strings.TrimSpace(host) == "" || strings.ContainsAny(host, "/:@ ") {
			return fmt.Errorf("forges: %q is not a host name", host)
		}
		switch strings.ToLower(kind) {
		case forge.HostGitHub, forge.HostGHES, forge.HostGitea, forge.HostForgejo, forge.HostGitLab:
		default:
			return fmt.Errorf("forges: %s is %q; use github, ghes, gitea, forgejo or gitlab", host, kind)
		}
	}
	return nil
}
