package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/lsp"
	"github.com/vulnesis/belai/internal/tui/components"
)

// settingsViewState tracks the settings browser UI.
type settingsViewState struct {
	selected int
	scope    config.Scope
	// scopeChosen records that the user picked the scope with `s` this
	// session, so reopening /settings keeps it instead of snapping back to
	// project.
	scopeChosen bool
	editMode    bool
	errorMsg    string
	// notice explains a saved edit that a higher settings layer shadows.
	notice string
	// gl is the grouped list's own state: scroll offset, filter, changed-only.
	gl glState
}

// settingsRow is one declarative settings-browser row.
type settingsRow struct {
	key   string
	label string
	kind  string   // toggle | choose | text | submenu | pick
	opts  []string // choose options
	value string   // rendered effective value
	src   string   // provenance label
	// disabled greys the row out and makes space/enter skip it. It is how a
	// row that only means something under another row's setting — an effort
	// with reasoning off — stays visible without being changeable.
	disabled bool
	// help is the one-line description shown under the selected row. Empty
	// rows render no help line.
	help string
	// group names the rail entry the row lives under (settingsGroupOf).
	group string
	// section labels a run of rows inside a group; empty means none.
	section string
	// note is an extra detail line after help, such as a slider's range.
	note string
	// dim marks a row that has no effect while another row's setting is off.
	// It only changes how the row reads; the row stays editable. dimWhy says
	// which setting it waits on.
	dim    bool
	dimWhy string
}

// settingsChromeRows is what the screen spends outside the grouped body: the
// view's own padding (2), the header and its rule (2), the scope line and the
// key line.
const settingsChromeRows = 6

func (a *App) settingsView() string {
	rows := a.settingsRows()
	w := a.contentWidth()
	st := &a.settingsState
	var b strings.Builder
	b.WriteString(components.SectionHeader("Settings", "esc back", w))

	path := config.ProjectSettingsPath(a.workdir)
	scope := string(st.scope)
	if st.scope == config.ScopeGlobal {
		p, _ := config.GlobalSettingsPath()
		path = p
	}
	if scope == "" {
		// The view opens before a scope has been chosen; it writes project.
		scope = string(config.ScopeProject)
	}
	b.WriteString(components.Chip(scope, components.ColorTealSoft) +
		"  " + components.MutedStyle.Render(ansi.Truncate(path, max(w-ansi.StringWidth(scope)-6, 8), "…")) + "\n")

	groups := st.gl.visible(a.settingsGroups(rows))
	st.selected = glSnap(groups, st.selected)

	var status []string
	if st.errorMsg != "" {
		status = append(status, components.DangerStyle.Render(ansi.Truncate("✗ "+st.errorMsg, w, "…")))
	} else if st.notice != "" {
		status = append(status, components.WarnStyle.Render(ansi.Truncate("! "+st.notice, w, "…")))
	}
	foot := a.settingsHelpLine(rows, w)
	extra := len(status)
	editor := ""
	if st.editMode {
		editor = a.renderFieldEditor("edit", w)
		foot = components.HelpBar("enter", "save", "esc", "cancel")
		extra += lipgloss.Height(editor)
	}

	bodyH := 0
	if a.height > 0 {
		bodyH = max(a.height-settingsChromeRows-extra, glMinBody)
	}
	b.WriteString(glBody(glSpec{groups: groups, cursor: st.selected, empty: "no setting matches"}, &st.gl, w, bodyH))
	for _, l := range status {
		b.WriteString("\n" + l)
	}
	if editor != "" {
		b.WriteString("\n" + editor)
	}
	b.WriteString("\n" + foot)
	return lipgloss.NewStyle().Padding(1).Render(b.String())
}

// settingsHelpLine is the key line: movement, edit and back stay on screen at
// any width, and a slider row swaps in its own keys.
func (a *App) settingsHelpLine(rows []settingsRow, w int) string {
	st := &a.settingsState
	if st.gl.filtering {
		return glHelpLine([]glKey{{"type", "to filter", 1}, {"enter", "keep", 1}, {"esc", "clear", 1}}, w)
	}
	keys := []glKey{
		{"↑↓", "move", 1}, {"space", "edit/open", 1}, {"esc", "back", 1},
		{"[ ]", "group", 2}, {"/", "filter", 3}, {"x", "unset", 3},
		{"s", "scope", 4}, {"m", "changed", 5},
	}
	if st.selected < len(rows) && rows[st.selected].kind == "slider" {
		keys = append(keys, glKey{"←→", "nudge", 2})
	}
	return glHelpLine(keys, w)
}

// settingsGroupDefs is the rail: every row belongs to exactly one group.
var settingsGroupDefs = []struct{ key, title string }{
	{"general", "General"},
	{"display", "Display"},
	{"tests", "Tests"},
	{"agents", "Agents"},
	{"access", "Access"},
	{"budgets", "Budgets"},
	{"voice", "Voice"},
	{"readaloud", "Read aloud"},
	{"firewall", "Firewall"},
	{"knowledge", "Knowledge"},
	{"jevjobs", "Jev jobs"},
	{"jevthresholds", "Jev thresholds"},
}

// settingsGroupOf names the group a row key lives under.
func settingsGroupOf(key string) string {
	switch {
	case strings.HasPrefix(key, "tests."):
		return "tests"
	case strings.HasPrefix(key, "voice."):
		return "voice"
	case strings.HasPrefix(key, "tts."):
		return "readaloud"
	case strings.HasPrefix(key, "firewall."):
		return "firewall"
	case strings.HasPrefix(key, knowledgeRowPrefix):
		return "knowledge"
	case strings.HasPrefix(key, jevRowPrefix):
		return "jevjobs"
	case strings.HasPrefix(key, jevThresholdRowPrefix):
		return "jevthresholds"
	}
	switch key {
	case "banner", "colors", "spinner", "show_reasoning", "show_tool_calls",
		"show_edits", "show_internal_work", "layout", "show_todos", "show_a2a", "mouse", "mac_key_hints", "show_session_names", "idle_pane":
		return "display"
	case "max_agents", "plan_explore", "goal_explore", "agents.clone":
		return "agents"
	case "permissions", "lsp":
		return "access"
	case "token_budgets", "budget_cycle_seconds", "budget_warn", "intel", "plan_limits", "reply_cost":
		return "budgets"
	}
	return "general"
}

// settingsWritesGlobalOnly reports whether a row is saved to the user's own
// settings whatever scope the screen shows: the project layer cannot set it.
func settingsWritesGlobalOnly(key string) bool {
	switch {
	case key == "auto_commit_per_task", key == "commit_mode", key == "commit_draft", key == "plan_limits", key == "agents.clone", key == "lint_loop.enabled", key == "reply_cost",
		strings.HasPrefix(key, "tests."),
		strings.HasPrefix(key, "voice."),
		strings.HasPrefix(key, "tts."),
		strings.HasPrefix(key, "firewall."),
		strings.HasPrefix(key, knowledgeRowPrefix),
		strings.HasPrefix(key, jevThresholdRowPrefix):
		return true
	}
	return false
}

// decorateSettingsRows sets each row's group and marks the rows that wait on
// another setting. It only reads settings, so it changes nothing a handler sees.
func decorateSettingsRows(rows []settingsRow, s config.Settings) {
	for i := range rows {
		r := &rows[i]
		r.group = settingsGroupOf(r.key)
		switch {
		case strings.HasPrefix(r.key, "tests.") && r.key != "tests.post_end" && r.key != "tests.each_turn" && !s.TestsEnabled():
			r.dim, r.dimWhy = true, "takes effect once test pass is on"
		case strings.HasPrefix(r.key, "voice.") && r.key != "voice.enabled" && !voiceEnabledNow(s):
			r.dim, r.dimWhy = true, "takes effect once voice input is on"
		case strings.HasPrefix(r.key, "tts.") && r.key != "tts.enabled" && !s.TTS.TTSEnabled():
			r.dim, r.dimWhy = true, "takes effect once read aloud is on"
		}
	}
}

// settingsGroups lays the rows out as rail groups, with a heading wherever a
// row's section changes. A group with no rows (Jev while no backend is
// configured) is not on the rail.
func (a *App) settingsGroups(rows []settingsRow) []glGroup {
	byGroup := map[string]*glGroup{}
	var out []*glGroup
	for _, d := range settingsGroupDefs {
		g := &glGroup{key: d.key, title: d.title}
		byGroup[d.key] = g
		out = append(out, g)
	}
	for i, r := range rows {
		g := byGroup[r.group]
		if g == nil {
			g = byGroup["general"]
		}
		if r.section != "" && !sectionSeen(g.rows, r.section) {
			g.rows = append(g.rows, glRow{idx: -1, header: true, label: r.section})
		}
		g.rows = append(g.rows, glRow{
			idx: i, key: r.key, label: r.label, value: r.value, src: r.src,
			dim: r.dim, match: r.help, detail: a.settingsDetail(r),
		})
	}
	var groups []glGroup
	for _, g := range out {
		if len(g.rows) > 0 {
			groups = append(groups, *g)
		}
	}
	return groups
}

func sectionSeen(rows []glRow, section string) bool {
	for _, r := range rows {
		if r.header && r.label == section {
			return true
		}
	}
	return false
}

// settingsDetail is the detail pane of one row: its name and choices, what it
// does, the rule that binds it, and where it comes from and is saved.
func (a *App) settingsDetail(r settingsRow) []string {
	title := components.EmphStyle.Render(r.label)
	if len(r.opts) > 0 {
		title += components.MutedStyle.Render("   choices: " + strings.Join(r.opts, ", "))
	}
	out := []string{title}
	if r.help != "" {
		out = append(out, r.help)
	}
	if r.dim && r.dimWhy != "" {
		out = append(out, components.WarnStyle.Render(r.dimWhy))
	}
	if r.note != "" {
		out = append(out, components.MutedStyle.Render(r.note))
	}
	if band := a.jevBandNote(r.key); band != "" {
		out = append(out, components.MutedStyle.Render(band))
	}
	src := r.src
	if src == "" {
		src = "default"
	}
	line := "from " + src
	switch {
	case r.kind == "submenu":
		line += " · opens its own screen"
	case settingsWritesGlobalOnly(r.key):
		line += " · saved to global only"
	default:
		scope := string(a.settingsState.scope)
		if scope == "" {
			scope = string(config.ScopeProject)
		}
		line += " · saved to " + scope + " (s to switch)"
	}
	return append(out, components.MutedStyle.Render(line))
}

// jevBandNote states the live gap between the allow and deny cut-offs for
// their two rows, the one rule a nudge can break.
func (a *App) jevBandNote(key string) string {
	if key != jevThresholdRowPrefix+"allow_at" && key != jevThresholdRowPrefix+"deny_at" {
		return ""
	}
	var th *config.JevThresholdSettings
	if a.settings.Jev != nil {
		th = a.settings.Jev.Thresholds
	}
	r := th.Resolved()
	gap := r.DenyAt - r.AllowAt
	return fmt.Sprintf("now allow %.2f, deny %.2f, gap %.2f; the gap must stay at least %.2f",
		r.AllowAt, r.DenyAt, gap, config.JevMinBand)
}

func (a *App) settingsRows() []settingsRow { // nosec VNX-1048 -- settings table: one row per editable setting, each with its getter and setter
	s := a.settings
	origin := a.eff.Origin

	providerVal := s.Provider
	if providerVal == "" {
		providerVal = "—"
	}
	modelVal := s.Model
	if modelVal == "" {
		modelVal = "—"
	}
	effortVal := s.Effort
	if effortVal == "" {
		effortVal = "—"
	}
	cavemanVal := "off"
	if s.Caveman != nil && *s.Caveman {
		cavemanVal = "on"
	}
	readOnlyVal := boolLabel(s.ReadOnlyEnabled())
	retentionVal := "28 days"
	if s.SessionRetentionDays != nil {
		retentionVal = fmt.Sprintf("%d days", *s.SessionRetentionDays)
	}
	bannerVal := "shown"
	if s.UI != nil && s.UI.Banner != nil {
		bannerVal = showLabel(*s.UI.Banner)
	}
	colorsVal := boolLabel(s.ColorsEnabled())
	spinnerVal := showLabel(s.SpinnerEnabled())
	reasoningVal := showLabel(s.ReasoningVisible())
	toolCallsVal := showLabel(s.ToolCallsVisible())
	editsVal := showLabel(s.EditsVisible())
	todosVal := showLabel(s.TodosVisible())
	a2aShowVal := showLabel(s.A2AVisible())
	a2aEnabledVal := boolLabel(s.A2AEnabled())
	handoffEnabledVal := boolLabel(s.HandoffEnabled())
	handoffGoalVal := boolLabel(s.HandoffIncludeGoal())
	sideEnabledVal := boolLabel(s.SideEnabled())
	reviewEnabledVal := boolLabel(s.ReviewEnabled())
	macHintsVal := showLabel(s.MacKeyHints())
	mouseVal := boolLabel(s.MouseEnabled())
	showNamesVal := showLabel(s.SessionNamesVisible())
	updateCheckVal := boolLabel(s.UpdateCheckEnabled())
	autoCommitVal := boolLabel(s.AutoCommitPerTaskEnabled())
	commitModeVal := s.CommitModeEffective()
	commitDraftVal := boolLabel(s.CommitDraftEnabled())
	cloneVal := boolLabel(s.AgentsCloneEnabled())
	testsPostEndVal := s.TestsPostEnd()
	testsScopeVal := s.TestsScope()
	testsOnFailVal := s.TestsOnFail()
	testsReportVal := boolLabel(s.TestsReportEnabled())
	testsEachTurnVal := boolLabel(s.TestsEachTurn())
	lintLoopVal := boolLabel(s.LintLoopEnabled())
	testsMaxFixVal := strconv.Itoa(s.TestsMaxFixPasses())
	testsTimeoutVal := fmt.Sprintf("%ds", s.TestsTimeoutSeconds())
	testsCommandVal := "detected"
	if c := s.TestsCommand(); len(c) > 0 {
		testsCommandVal = strings.Join(c, " ")
	}
	permsVal := fmt.Sprintf("%d allow · %d ask · %d deny", len(s.Permissions.Allow), len(s.Permissions.Ask), len(s.Permissions.Deny))
	maxAgentsVal := strconv.Itoa(config.DefaultMaxAgents)
	if s.Resilience != nil && s.Resilience.MaxAgents != 0 {
		maxAgentsVal = strconv.Itoa(s.Resilience.MaxAgents)
	}
	planExploreVal := boolLabel(s.PlanExploreEnabled())
	goalExploreVal := boolLabel(s.GoalExploreEnabled())
	budgetCycleVal := fmt.Sprintf("%ds", int(s.BudgetCycle().Seconds()))
	budgetWarnVal := boolLabel(s.BudgetWarnEnabled())
	budgetsVal := fmt.Sprintf("%d set", len(s.TokenBudgets))
	intelVal := boolLabel(s.IntelEnabled())
	planLimitsVal := boolLabel(s.PlanLimitsEnabled())
	replyCostVal := boolLabel(s.ReplyCostEnabled())

	rows := []settingsRow{
		{key: "provider", label: "provider", kind: "text", value: providerVal, src: sourceLabel(origin["provider"])},
		{key: "model", label: "model", kind: "text", value: modelVal, src: sourceLabel(origin["model"])},
		{key: "effort", label: "effort", kind: "choose", opts: []string{"low", "medium", "high"}, value: effortVal, src: sourceLabel(origin["effort"])},
		{key: "caveman", label: "caveman", kind: "toggle", value: cavemanVal, src: sourceLabel(origin["caveman"])},
		{key: "read_only", label: "read-only tools", kind: "toggle", value: readOnlyVal, src: sourceLabel(origin["read_only"])},
		{key: "session_retention_days", label: "session retention", kind: "text", value: retentionVal, src: sourceLabel(origin["session_retention_days"])},
		{key: "banner", label: "banner", kind: "toggle", value: bannerVal, src: sourceLabel(origin["ui"])},
		{key: "colors", label: "colours", kind: "toggle", value: colorsVal, src: sourceLabel(origin["ui"])},
		{key: "spinner", label: "spinner", kind: "toggle", value: spinnerVal, src: sourceLabel(origin["ui"])},
		{key: "show_reasoning", label: "reasoning", kind: "toggle", value: reasoningVal, src: sourceLabel(origin["ui"])},
		{key: "show_tool_calls", label: "tool calls", kind: "toggle", value: toolCallsVal, src: sourceLabel(origin["ui"])},
		{key: "show_edits", label: "file edits", kind: "toggle", value: editsVal, src: sourceLabel(origin["ui"])},
		{key: "show_internal_work", label: "internal work", kind: "choose", opts: []string{"hidden", "decisions", "security", "all"}, value: s.InternalWorkLevel(), src: sourceLabel(origin["ui"])},
		{key: "layout", label: "layout", kind: "choose", opts: config.LayoutNames, value: s.Layout(), src: sourceLabel(origin["ui"]), help: "clean is the usual thread; chronological places every late row by the time it happened and shows the time on each row"},
		{key: "idle_pane", label: "empty composer pane", kind: "choose", opts: config.IdlePaneNames, value: s.IdlePane(), src: sourceLabel(origin["ui"]), help: "the one pane shown above an empty composer while the chat is idle: none, the kanban board, or a runs panel tab (activity, helpers, processes, crew, git, ci, intel). It goes away when you type; none by default"},
		{key: "show_todos", label: "todo panel", kind: "toggle", value: todosVal, src: sourceLabel(origin["ui"])},
		{key: "show_a2a", label: "A2A messages", kind: "toggle", value: a2aShowVal, src: sourceLabel(origin["ui"]), help: "shows A2A broadcasts, messages, replies and acks between agents in the transcript, in their own colour; shown by default"},
		{key: "a2a.enabled", label: "A2A messaging", kind: "toggle", value: a2aEnabledVal, src: sourceLabel(origin["a2a"]), help: "agents broadcast what they work on and can message each other (docs/a2a.md); takes effect on the next start"},
		{key: "handoff.enabled", label: "relay handoff", kind: "toggle", value: handoffEnabledVal, src: sourceLabel(origin["handoff"]), help: "/relay drafts a note, lets you review and edit it, then continues in a fresh session (docs/handoff.md); a project layer can only turn this off"},
		{key: "handoff.include_goal", label: "relay shares goal", kind: "toggle", value: handoffGoalVal, src: sourceLabel(origin["handoff"]), help: "gives the relay drafter the goal objective and todo list as facts; a project layer can only turn this off; the size cap handoff.max_bytes is a settings file key"},
		{key: "review.enabled", label: "code review", kind: "toggle", value: reviewEnabledVal, src: sourceLabel(origin["review"]), help: "/review and belai review judge a change with a read-only model turn and check each finding against the diff (docs/review.md); a project layer can only turn this off; review.max_diff_kb, review.post and review.rubric_file are settings file keys"},
		{key: "side.enabled", label: "side questions", kind: "toggle", value: sideEnabledVal, src: sourceLabel(origin["side"]), help: "/btw asks the model one tool-less question that never joins the conversation or the session record (docs/side-question.md); a project layer can only turn this off; side.history_turns and side.max_reply_bytes are settings file keys"},
		{key: "a2a.filter", label: "A2A broadcasts received", kind: "choose", opts: config.A2AFilterNames, value: s.A2AFilter(), src: sourceLabel(origin["a2a"]), help: "repo hears broadcasts about this repository, all hears every one, off hears none and still broadcasts"},
		{key: "mouse", label: "mouse capture", kind: "toggle", value: mouseVal, src: sourceLabel(origin["ui"])},
		{key: "mac_key_hints", label: "macOS keyboard hints", kind: "toggle", value: macHintsVal, src: sourceLabel(origin["ui"]), help: "adds the Mac form after an F key, such as f9 (Fn+⏭). Unset, it follows the platform: shown on macOS, hidden elsewhere. Turn it on in a virtual machine running on Mac hardware"},
		{key: "show_session_names", label: "session names", kind: "toggle", value: showNamesVal, src: sourceLabel(origin["show_session_names"])},
		{key: "update_check", label: "update check", kind: "toggle", value: updateCheckVal, src: sourceLabel(origin["update_check"])},
		{key: "lint_loop.enabled", label: "lint after edits", kind: "toggle", value: lintLoopVal, src: sourceLabel(origin["lint_loop"]), help: "runs the repository's detected linter on each file after an edit and returns its findings on the tool result — off by default; a project layer can only turn this off"},
		{key: "commit_mode", label: "commit mode", kind: "choose", opts: config.CommitModeNames, value: commitModeVal, src: sourceLabel(origin["commit_mode"]), help: "off never commits; ask shows the files and the message after a completed goal and commits on a yes; auto commits them. Only files the session changed from a clean state are staged, and /commit commits the rest on request (docs/commit-workflow.md); global only"},
		{key: "commit_draft", label: "model-drafted commit message", kind: "toggle", value: commitDraftVal, src: sourceLabel(origin["commit_draft"]), help: "a model writes the words of the commit message from the file names and line counts, never the diff; the harness checks and falls back to its own message; off by default, global only"},
		{key: "auto_commit_per_task", label: "auto-commit per task", kind: "toggle", value: autoCommitVal, src: sourceLabel(origin["auto_commit_per_task"]), help: "commits each completed goal's changed files as one conventional commit; the legacy switch for commit mode auto, which the commit mode row overrides; global only"},
		{key: "tests.post_end", label: "test pass", kind: "choose", opts: []string{"off", "goal", "goal_plan", "session"}, value: testsPostEndVal, src: sourceLabel(origin["tests"]), help: "runs detected tests at the end of a goal, plan, or session — off by default; a project layer can only turn this off"},
		{key: "tests.each_turn", label: "test pass each turn", kind: "toggle", value: testsEachTurnVal, src: sourceLabel(origin["tests"]), help: "also runs detected tests after a plain agent turn that edited files, in the TUI only — off by default; a project layer can only turn this off"},
		{key: "tests.scope", label: "test scope", kind: "choose", opts: []string{"affected", "full"}, value: testsScopeVal, src: sourceLabel(origin["tests"]), help: "affected runs only the suites owning changed paths, falling back to the full suite"},
		{key: "tests.on_fail", label: "test on fail", kind: "choose", opts: []string{"off", "diagnose", "fix"}, value: testsOnFailVal, src: sourceLabel(origin["tests"]), help: "what happens when the test pass fails: nothing, a read-only diagnosis, or an agentic diagnose-and-fix loop"},
		{key: "tests.command", label: "test command", kind: "text", value: testsCommandVal, src: sourceLabel(origin["tests"]), help: "override the detected test command argv — user layers only; clear to return to the detected command"},
		{key: "tests.report", label: "test report", kind: "toggle", value: testsReportVal, src: sourceLabel(origin["tests"]), help: "a fast-model report on a passing test run instead of the harness-composed line"},
		{key: "tests.max_fix_passes", label: "test fix passes", kind: "text", value: testsMaxFixVal, src: sourceLabel(origin["tests"]), help: "bounds the diagnose-and-fix loop"},
		{key: "tests.timeout_seconds", label: "test timeout", kind: "text", value: testsTimeoutVal, src: sourceLabel(origin["tests"]), help: "one suite run's time limit in seconds"},
		{key: "max_agents", label: "max agents", kind: "text", value: maxAgentsVal, src: sourceLabel(origin["resilience"])},
		{key: "plan_explore", label: "plan explore", kind: "toggle", value: planExploreVal, src: sourceLabel(origin["resilience"])},
		{key: "goal_explore", label: "goal explore", kind: "toggle", value: goalExploreVal, src: sourceLabel(origin["resilience"])},
		{key: "agents.clone", label: "clone repositories", kind: "toggle", value: cloneVal, src: sourceLabel(origin["agents"]), help: "belai rc clones a repository a Software Factory request names and this machine lacks, under the worktrees directory, and starts the workers there. Global only; belai rc -no-clone turns it off for one daemon"},
		{key: "permissions", label: "permissions", kind: "submenu", value: permsVal, src: sourceLabel(origin["permissions"])},
		{key: "lsp", label: "language servers", kind: "submenu", value: lspSummary(a), src: sourceLabel(origin["lsp"])},
		{key: "token_budgets", label: "token budgets", kind: "submenu", value: budgetsVal, src: sourceLabel(origin["token_budgets"])},
		{key: "budget_cycle_seconds", label: "budget cycle", kind: "text", value: budgetCycleVal, src: sourceLabel(origin["ui"])},
		{key: "budget_warn", label: "budget warnings", kind: "toggle", value: budgetWarnVal, src: sourceLabel(origin["ui"])},
		{key: "intel", label: "session intelligence", kind: "toggle", value: intelVal, src: sourceLabel(origin["ui"]), help: "the footer slot, the intel tab (f12) and /intel"},
		{key: "reply_cost", label: "reply cost line", kind: "toggle", value: replyCostVal, src: sourceLabel(origin["ui"]), help: "prints tokens in and out, the cache share and an estimated cost under each agent model call, from provider counts and list prices — off by default; a project layer can only turn this off"},
		{key: "plan_limits", label: "plan limits", kind: "toggle", value: planLimitsVal, src: sourceLabel(origin["intel"]), help: "read provider rate-limit response headers into plan-limit readings — global only"},
		{key: "voice.enabled", label: "voice input", kind: "toggle", value: boolLabel(voiceEnabledNow(s)), src: sourceLabel(origin["voice"]), help: "dictate into the composer (/voice); on by default when the speech model is built in — global only"},
		{key: "voice.key", label: "voice key", kind: "choose", opts: config.VoiceKeys, value: s.Voice.VoiceKeyOr(), src: sourceLabel(origin["voice"]), help: "hold to dictate, or tap to start and stop; if your terminal keeps f11 for fullscreen, pick ctrl+space"},
		{key: "voice.mode", label: "voice mode", kind: "choose", opts: []string{config.VoiceModePushToTalk, config.VoiceModeListen}, value: s.Voice.VoiceModeOr(), src: sourceLabel(origin["voice"]), help: "push_to_talk records while the key is held or toggled; listen keeps the microphone open while the composer is ready"},
		{key: "voice.delivery", label: "voice delivery", kind: "choose", opts: []string{config.VoiceDeliveryInsert, config.VoiceDeliverySubmit}, value: s.Voice.VoiceDeliveryOr(), src: sourceLabel(origin["voice"]), help: "insert leaves dictated text in the composer; submit also sends it, except text that starts with / or !, or holds an @path"},
		{key: "voice.cleanup", label: "voice cleanup", kind: "toggle", value: boolLabel(s.Voice.VoiceCleanupEnabled()), src: sourceLabel(origin["voice"]), help: "a fast-model pass that tidies the transcript before it is inserted"},
		{key: "voice.wake_word", label: "wake word", kind: "toggle", value: boolLabel(s.Voice.VoiceWakeWordEnabled()), src: sourceLabel(origin["voice"]), help: "listen mode acts only on speech that starts with \"Hey, Belay\"; anything else is dropped unheard. Turning it on sets mode listen"},
		{key: "voice.commands", label: "voice commands", kind: "toggle", value: boolLabel(s.Voice.VoiceCommandsEnabled()), src: sourceLabel(origin["voice"]), help: "spoken keywords (stop, option 2, submit, skip, approve, deny) while a matching ask or turn is open, and Jev's voice_command job"},
		{key: "tts.enabled", label: "read aloud", kind: "toggle", value: boolLabel(s.TTS.TTSEnabled()), src: sourceLabel(origin["tts"]), help: "read replies aloud (ctrl+b, /tts). The text is sent to Microsoft's read-aloud service; turning it on is /tts on, which asks you to agree first"},
		{key: "tts.read_reports", label: "read reports aloud", kind: "toggle", value: boolLabel(s.TTS.TTSReadReports()), src: sourceLabel(origin["tts"]), help: "read each turn's final reply aloud when the turn ends, with a player card in the thread"},
		{key: "tts.voice", label: "read aloud voice", kind: "choose", opts: ttsVoiceOpts(s.TTS.TTSVoiceOr()), value: s.TTS.TTSVoiceOr(), src: sourceLabel(origin["tts"]), help: "the voice; /tts voice NAME sets any other, such as en-GB-RyanNeural"},
		{key: "tts.speed", label: "read aloud speed", kind: "choose", opts: ttsSpeedChoices(), value: strconv.FormatFloat(s.TTS.TTSSpeedOr(), 'g', -1, 64), src: sourceLabel(origin["tts"]), help: "playback speed, pitch kept; the card's speed chips change it for one clip"},
		{key: "tts.cache_mb", label: "read aloud cache", kind: "choose", opts: []string{"0", "64", "256", "1024"}, value: strconv.Itoa(s.TTS.TTSCacheMBOr()), src: sourceLabel(origin["tts"]), help: "megabytes of audio kept for replay, least recently used out first; 0 keeps none"},
		{key: "voice.log", label: "voice log", kind: "toggle", value: boolLabel(s.Voice.VoiceLogEnabled()), src: sourceLabel(origin["voice"]), help: "show voice's automatic notices and its cleanup rows in the transcript; the session record keeps them either way"},
	}
	rows = append(rows,
		settingsRow{key: "firewall.permission_offers", label: "permission offers", kind: "toggle", value: boolLabel(s.FirewallPermissionOffersShown()), src: sourceLabel(origin["firewall_permissions"]), help: "show the card belai adds when a prompt states an AI Firewall permission (never use Bash, mask emails); off, the offer is still kept in the session record and on the console — global only"},
		settingsRow{key: "firewall.permission_auto_apply", label: "auto-apply permissions", kind: "toggle", value: boolLabel(s.FirewallPermissionAutoApply()), src: sourceLabel(origin["firewall_permissions"]), help: "apply offered permission rules to your org's AI Firewall at once, with no click; off by default — global only"},
	)
	rows = append(rows, knowledgeRows(s, origin)...)
	// The Jev jobs exist only while a decision backend is configured; without
	// one they are off and hidden, not greyed.
	if s.JevConfigured() {
		rows = append(rows, jevRows(s, origin)...)
		rows = append(rows, jevThresholdRows(s, origin)...)
	}
	decorateSettingsRows(rows, s)
	return rows
}

// jevRowPrefix marks the /settings rows of the Jev jobs; the rest of the key is
// the job name.
const jevRowPrefix = "jev:"

// jevJobLabels and jevJobHelp are the /settings wording of each job.
var jevJobLabels = map[config.JevJob]string{
	config.JevBashSwap:        "jev bash swap",
	config.JevPruneCompaction: "jev compaction prune",
	config.JevToolSelection:   "jev tool selection",
	config.JevToolSearch:      "jev tool search",
	config.JevLSPTriage:       "jev lsp triage",
	config.JevOptionOrder:     "jev option order",
	config.JevExploreLocate:   "jev explore locate",
	config.JevVoiceCommand:    "jev voice command",
	config.JevRequestScale:    "jev request scale",
	config.JevGoalJudge:       "jev goal judge",
	config.JevHandoffClarity:  "jev handoff clarity",
	config.JevGateAlignment:   "jev gate alignment",
	config.JevRequestCoverage: "jev request coverage",
	config.JevKnowledgeTopics: "jev knowledge topics",
	config.JevAgentPick:       "jev agent pick",
	config.JevTeleportVerify:  "jev teleport verify",
}

var jevJobHelp = map[config.JevJob]string{
	config.JevBashSwap:        "run a builtin tool instead of Bash when one is a clear match, and tell the model",
	config.JevPruneCompaction: "keep or clear tool results by relevance when compacting, before writing a summary",
	config.JevToolSelection:   "preload the tools and skills a request needs and list only the relevant skills",
	config.JevToolSearch:      "rank ToolSearch matches, dropping poor ones and adding strong ones",
	config.JevLSPTriage:       "file a board bug when another edit is unlikely to clear the language server errors",
	config.JevOptionOrder:     "put the most likely answer first, marked (Recommended), when the model asks you to choose",
	config.JevExploreLocate:   "rank the files a question is about, so explore subagents start where the code is",
	config.JevVoiceCommand:    "run a skill, crew, process, prompt, agent profile or mode you ask for by voice, only when exactly one is a very close match",
	config.JevRequestScale:    "size a request, so a simple one starts at once without a goal contract, file prefetch or test run",
	config.JevGoalJudge:       "rate a goal pass, ending it or restarting it only when clear, and otherwise ask the model judge with the scores as a hint",
	config.JevHandoffClarity:  "send a delivery handoff to review when it rates as unclear, instead of straight to backlog",
	config.JevGateAlignment:   "flag a runnable gate whose suite and test may not show its stated outcome, and send its card to review",
	config.JevRequestCoverage: "file a gap card for a request clause whose covering tasks do not seem to do it",
	config.JevKnowledgeTopics: "label indexed documents with the topics they are about, by showing the backend a sample of each document's text",
	config.JevAgentPick:       "in auto mode, engage one of your agent profiles when it is a clear fit for a general request",
	config.JevTeleportVerify:  "rate a teleport replay against the origin's summary, accepting it only when clear, and otherwise ask the model verifier with the scores as a hint",
}

// jevRows builds the toggle rows for the Jev jobs, one per job, in the
// documented order.
func jevRows(s config.Settings, origin map[string]config.Source) []settingsRow {
	rows := make([]settingsRow, 0, len(config.JevJobs))
	for _, j := range config.JevJobs {
		rows = append(rows, settingsRow{
			key:   jevRowPrefix + string(j),
			label: jevJobLabels[j],
			kind:  "toggle",
			value: boolLabel(s.JevJobSet(j)),
			src:   sourceLabel(origin["jev"]),
			help:  jevJobHelp[j],
		})
	}
	return rows
}

// setJevJob switches one Jev job. on nil removes the explicit switch, which
// returns the job to its default (on). The cached agent session is dropped so
// the next prompt runs with the new switch.
func (a *App) setJevJob(job config.JevJob, on *bool) error {
	err := a.mutateSetting(func(s *config.Settings) {
		if on == nil {
			if s.Jev != nil {
				delete(s.Jev.Jobs, string(job))
			}
			return
		}
		if s.Jev == nil {
			s.Jev = &config.JevSettings{}
		}
		if s.Jev.Jobs == nil {
			s.Jev.Jobs = map[string]bool{}
		}
		s.Jev.Jobs[string(job)] = *on
	})
	if err == nil {
		a.invalidateAgentSession()
	}
	return err
}

func lspSummary(a *App) string {
	if a.lspDetect.langs == nil {
		return "…"
	}
	installed := 0
	for _, v := range a.lspDetect.found {
		if v {
			installed++
		}
	}
	total := len(a.lspDetect.langs)
	if total == 0 {
		total = len(lsp.Languages())
	}
	return fmt.Sprintf("on · %d of %d detected", installed, total)
}

func sourceLabel(src config.Source) string {
	if src == "" {
		return "default"
	}
	return string(src)
}

func boolLabel(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

// showLabel is the display-toggle wording: a row that controls whether
// something is shown says shown/hidden, never on/off. Behaviour toggles keep
// boolLabel.
func showLabel(v bool) string {
	if v {
		return "shown"
	}
	return "hidden"
}

func (a *App) handleSettingsKey(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.settingsState.editMode {
		switch m.String() {
		case "esc":
			a.settingsState.editMode = false
			a.settingsState.errorMsg = ""
			a.editor.Masked = false
			a.editor.Reset()
			return a, nil
		case "enter":
			rows := a.settingsRows()
			if a.settingsState.selected >= len(rows) {
				a.settingsState.editMode = false
				return a, nil
			}
			row := rows[a.settingsState.selected]
			err := a.commitTextRow(row, a.editor.Value())
			a.editor.Masked = false
			a.editor.Reset()
			if err != nil {
				a.settingsState.errorMsg = err.Error()
				return a, nil
			}
			a.settingsState.editMode = false
			a.settingsState.errorMsg = ""
			a.settingsState.notice = a.shadowNotice(row.key)
			if row.key == "provider" || row.key == "model" {
				return a, a.syncProviderFromSettings()
			}
			return a, nil
		default:
			cmd := a.editor.Update(m)
			return a, cmd
		}
	}

	if a.settingsState.gl.key(m) {
		return a, nil
	}

	switch m.String() {
	case "up", "k", "down", "j":
		delta := 1
		if m.String() == "up" || m.String() == "k" {
			delta = -1
		}
		groups := a.settingsState.gl.visible(a.settingsGroups(a.settingsRows()))
		a.settingsState.selected = glStep(groups, glSnap(groups, a.settingsState.selected), delta)
		return a, nil
	case "[", "]", "tab", "shift+tab":
		delta := 1
		if m.String() == "[" || m.String() == "shift+tab" {
			delta = -1
		}
		return a, a.settingsStepGroup(delta)
	case "/":
		a.settingsState.gl.filtering = true
		a.settingsState.gl.scroll = 0
		return a, nil
	case "m":
		a.settingsState.gl.changed = !a.settingsState.gl.changed
		a.settingsState.gl.scroll = 0
		return a, nil
	case "left", "right", "h", "l", "shift+left", "shift+right", "H", "L":
		rows := a.settingsRows()
		if a.settingsState.selected >= len(rows) || rows[a.settingsState.selected].kind != "slider" {
			// Off a slider the arrows move between groups.
			if m.String() == "left" || m.String() == "right" {
				delta := 1
				if m.String() == "left" {
					delta = -1
				}
				return a, a.settingsStepGroup(delta)
			}
			return a, nil
		}
		step := sliderStep
		if strings.HasPrefix(m.String(), "shift+") || m.String() == "H" || m.String() == "L" {
			step = sliderFine
		}
		if strings.HasSuffix(m.String(), "left") || strings.EqualFold(m.String(), "h") {
			step = -step
		}
		key := strings.TrimPrefix(rows[a.settingsState.selected].key, jevThresholdRowPrefix)
		if err := a.stepJevThreshold(key, step); err != nil {
			a.settingsState.errorMsg = err.Error()
		} else {
			a.settingsState.errorMsg = ""
		}
		return a, nil
	case "esc":
		if a.settingsState.gl.active() {
			// A filter or the changed-only view is closed before the screen is.
			a.settingsState.gl = glState{}
			return a, nil
		}
		a.pop()
		return a, nil
	case "s":
		if a.settingsState.scope == config.ScopeGlobal {
			a.settingsState.scope = config.ScopeProject
		} else {
			a.settingsState.scope = config.ScopeGlobal
		}
		a.settingsState.scopeChosen = true
		a.settingsState.notice = ""
		return a, nil
	case "x":
		rows := a.settingsRows()
		if a.settingsState.selected < len(rows) {
			row := rows[a.settingsState.selected]
			if err := a.unsetSetting(row.key); err != nil {
				a.settingsState.errorMsg = err.Error()
			} else {
				a.settingsState.errorMsg = ""
				if row.key == "provider" || row.key == "model" {
					return a, a.syncProviderFromSettings()
				}
				if strings.HasPrefix(row.key, "voice.") {
					return a, a.voiceAfterSetting(row.key)
				}
			}
		}
		return a, nil
	case " ", "enter":
		rows := a.settingsRows()
		if a.settingsState.selected >= len(rows) {
			return a, nil
		}
		row := rows[a.settingsState.selected]
		switch row.kind {
		case "submenu":
			switch row.key {
			case "lsp":
				return a, a.push(viewLSP)
			case "token_budgets":
				return a, a.openBudgets()
			default:
				return a, a.push(viewPermissions)
			}
		case "toggle":
			if err := a.cycleToggle(row.key); err != nil {
				a.settingsState.errorMsg = err.Error()
			} else {
				a.settingsState.errorMsg = ""
				a.settingsState.notice = a.shadowNotice(row.key)
			}
			return a, a.voiceAfterSetting(row.key)
		case "choose":
			if err := a.cycleChoice(row.key, row.opts); err != nil {
				a.settingsState.errorMsg = err.Error()
			} else {
				a.settingsState.errorMsg = ""
				a.settingsState.notice = a.shadowNotice(row.key)
			}
			return a, a.voiceAfterSetting(row.key)
		case "text":
			a.settingsState.editMode = true
			a.settingsState.errorMsg = ""
			a.editor.Masked = false
			a.editor.SetValue(a.rawValue(row.key))
			_ = a.editor.Focus()
			return a, nil
		}
	}

	cmd := a.editor.Update(m)
	return a, cmd
}

// settingsStepGroup moves the cursor to the first row of the next or previous
// group. With a filter on there is one result list, so it does nothing.
func (a *App) settingsStepGroup(delta int) tea.Cmd {
	groups := a.settingsState.gl.visible(a.settingsGroups(a.settingsRows()))
	a.settingsState.selected = glStepGroup(groups, glSnap(groups, a.settingsState.selected), delta)
	a.settingsState.gl.scroll = 0
	return nil
}

func (a *App) rawValue(key string) string {
	if strings.HasPrefix(key, knowledgeRowPrefix) {
		return a.knowledgeRaw(key)
	}
	switch key {
	case "provider":
		return a.settings.Provider
	case "model":
		return a.settings.Model
	case "session_retention_days":
		if a.settings.SessionRetentionDays != nil {
			return strconv.Itoa(*a.settings.SessionRetentionDays)
		}
		return ""
	case "max_agents":
		if a.settings.Resilience != nil && a.settings.Resilience.MaxAgents != 0 {
			return strconv.Itoa(a.settings.Resilience.MaxAgents)
		}
		return ""
	case "budget_cycle_seconds":
		if a.settings.UI != nil && a.settings.UI.BudgetCycleSeconds != nil {
			return strconv.Itoa(*a.settings.UI.BudgetCycleSeconds)
		}
		return ""
	case "tests.command":
		if c := a.settings.TestsCommand(); len(c) > 0 {
			return strings.Join(c, " ")
		}
		return ""
	case "tests.max_fix_passes":
		if a.settings.Tests != nil && a.settings.Tests.MaxFixPasses > 0 {
			return strconv.Itoa(a.settings.Tests.MaxFixPasses)
		}
		return ""
	case "tests.timeout_seconds":
		if a.settings.Tests != nil && a.settings.Tests.TimeoutSeconds > 0 {
			return strconv.Itoa(a.settings.Tests.TimeoutSeconds)
		}
		return ""
	}
	return ""
}

func (a *App) commitTextRow(row settingsRow, raw string) error {
	val := strings.TrimSpace(raw)
	if strings.HasPrefix(row.key, knowledgeRowPrefix) {
		return a.knowledgeCommit(row.key, val)
	}
	switch row.key {
	case "provider":
		if val == "" {
			return a.unsetSetting("provider")
		}
		if !a.isProviderName(val) {
			return fmt.Errorf("unknown provider %q", val)
		}
		// A provider change invalidates the old provider's model, matching the
		// /model screen's provider-cycle tail.
		return a.mutateSetting(func(s *config.Settings) { s.Provider = val; s.Model = "" })
	case "model":
		return a.mutateSetting(func(s *config.Settings) { s.Model = val })
	case "session_retention_days":
		if val == "" {
			return a.unsetSetting("session_retention_days")
		}
		n, err := strconv.Atoi(val)
		if err != nil || n <= 0 {
			return fmt.Errorf("session retention must be a positive integer")
		}
		return a.mutateSetting(func(s *config.Settings) { s.SessionRetentionDays = &n })
	case "max_agents":
		if val == "" {
			return a.unsetSetting("max_agents")
		}
		n, err := strconv.Atoi(val)
		if err != nil || n <= 0 {
			return fmt.Errorf("max agents must be a positive integer")
		}
		return a.mutateSetting(func(s *config.Settings) {
			if s.Resilience == nil {
				s.Resilience = &config.ResilienceSettings{}
			}
			s.Resilience.MaxAgents = n
		})
	case "budget_cycle_seconds":
		if val == "" {
			return a.unsetSetting("budget_cycle_seconds")
		}
		n, err := strconv.Atoi(strings.TrimSuffix(val, "s"))
		if err != nil || n <= 0 {
			return fmt.Errorf("budget cycle must be a positive number of seconds")
		}
		// Stored as typed; BudgetCycle clamps below the minimum when read.
		return a.mutateSetting(func(s *config.Settings) {
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.BudgetCycleSeconds = &n
		})
	case "tests.command":
		if val == "" {
			return a.unsetSetting("tests.command")
		}
		argv := strings.Fields(val)
		if len(argv) == 0 {
			return fmt.Errorf("test command must name a command")
		}
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Tests == nil {
				s.Tests = &config.TestsSettings{}
			}
			s.Tests.Command = argv
		})
	case "tests.max_fix_passes":
		if val == "" {
			return a.unsetSetting("tests.max_fix_passes")
		}
		n, err := strconv.Atoi(val)
		if err != nil || n <= 0 {
			return fmt.Errorf("test fix passes must be a positive integer")
		}
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Tests == nil {
				s.Tests = &config.TestsSettings{}
			}
			s.Tests.MaxFixPasses = n
		})
	case "tests.timeout_seconds":
		if val == "" {
			return a.unsetSetting("tests.timeout_seconds")
		}
		n, err := strconv.Atoi(strings.TrimSuffix(val, "s"))
		if err != nil || n <= 0 {
			return fmt.Errorf("test timeout must be a positive number of seconds")
		}
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Tests == nil {
				s.Tests = &config.TestsSettings{}
			}
			s.Tests.TimeoutSeconds = n
		})
	}
	return fmt.Errorf("cannot edit %q", row.key)
}

func (a *App) cycleToggle(key string) error {
	if job, ok := strings.CutPrefix(key, jevRowPrefix); ok && config.ValidJevJob(job) {
		on := !a.settings.JevJobSet(config.JevJob(job))
		return a.setJevJob(config.JevJob(job), &on)
	}
	if key == "auto_commit_per_task" {
		// This toggle is global only: a repo-visible settings file must never
		// be able to make the harness commit on the user's behalf.
		return a.mutateGlobalSetting(func(s *config.Settings) {
			s.AutoCommitPerTask = nextBool(s.AutoCommitPerTask)
		})
	}
	if key == "commit_draft" {
		// A model sees the changed file names: the user decides, so global only.
		return a.mutateGlobalSetting(func(s *config.Settings) {
			s.CommitDraft = nextBool(s.CommitDraft)
		})
	}
	if key == "knowledge.source_index" {
		return a.knowledgeToggle(key)
	}
	if key == "agents.clone" {
		// Global only, like the daemon that reads it: on (unset) -> off -> on.
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Agents == nil {
				s.Agents = &config.AgentsSettings{}
			}
			if s.AgentsCloneEnabled() {
				f := false
				s.Agents.Clone = &f
			} else {
				s.Agents.Clone = nil
			}
		})
	}
	if key == "tests.report" {
		// The report is an extra model call, so it is opt-in and global only,
		// like the rest of the tests block's user-facing keys.
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Tests == nil {
				s.Tests = &config.TestsSettings{}
			}
			// The report defaults on, so the cycle is on (unset) -> off -> on.
			if s.Tests.Report == nil || *s.Tests.Report {
				f := false
				s.Tests.Report = &f
			} else {
				s.Tests.Report = nil
			}
		})
	}
	if key == "lint_loop.enabled" {
		// The loop runs a linter after every edit, so it is the user's opt-in
		// and global only: off (unset) -> on -> off.
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.LintLoop == nil {
				s.LintLoop = &config.LintLoopSettings{}
			}
			v := !s.LintLoopEnabled()
			s.LintLoop.Enabled = &v
		})
	}
	if key == "tests.each_turn" {
		// The pass runs commands after every edit turn, so it is the user's
		// opt-in and global only: off (unset) -> on -> off.
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Tests == nil {
				s.Tests = &config.TestsSettings{}
			}
			if s.TestsEachTurn() {
				f := false
				s.Tests.EachTurn = &f
			} else {
				t := true
				s.Tests.EachTurn = &t
			}
		})
	}
	if strings.HasPrefix(key, "voice.") {
		return a.voiceToggle(key)
	}
	if strings.HasPrefix(key, "tts.") {
		return a.ttsToggle(key)
	}
	if strings.HasPrefix(key, "firewall.") {
		return a.firewallPermToggle(key)
	}
	if key == "reply_cost" {
		// A repository cannot turn the line on, so the row is the user's:
		// off (unset) -> on -> off.
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.ReplyCost = nextBool(s.UI.ReplyCost)
		})
	}
	if key == "plan_limits" {
		// Global only: a repository must not change what a user learns about
		// their own account limits.
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Intel == nil {
				s.Intel = &config.IntelSettings{}
			}
			s.Intel.PlanLimits = nextBool(s.Intel.PlanLimits)
		})
	}
	return a.mutateSetting(func(s *config.Settings) {
		switch key {
		case "caveman":
			s.Caveman = nextBool(s.Caveman)
		case "read_only":
			s.ReadOnly = nextBool(s.ReadOnly)
		case "banner":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.Banner = nextBool(s.UI.Banner)
		case "colors":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.Colors = nextBool(s.UI.Colors)
		case "spinner":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.Spinner = nextBool(s.UI.Spinner)
		case "show_reasoning":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.ShowReasoning = nextBool(s.UI.ShowReasoning)
		case "show_tool_calls":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.ShowToolCalls = nextBool(s.UI.ShowToolCalls)
		case "show_edits":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.ShowEdits = nextBool(s.UI.ShowEdits)
		case "show_todos":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.ShowTodos = nextBool(s.UI.ShowTodos)
		case "show_a2a":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.ShowA2A = nextBool(s.UI.ShowA2A)
		case "a2a.enabled":
			if s.A2A == nil {
				s.A2A = &config.A2ASettings{}
			}
			s.A2A.Enabled = nextBool(s.A2A.Enabled)
		case "handoff.enabled":
			if s.Handoff == nil {
				s.Handoff = &config.HandoffSettings{}
			}
			s.Handoff.Enabled = nextBool(s.Handoff.Enabled)
		case "handoff.include_goal":
			if s.Handoff == nil {
				s.Handoff = &config.HandoffSettings{}
			}
			s.Handoff.IncludeGoal = nextBool(s.Handoff.IncludeGoal)
		case "side.enabled":
			if s.Side == nil {
				s.Side = &config.SideSettings{}
			}
			s.Side.Enabled = nextBool(s.Side.Enabled)
		case "review.enabled":
			if s.Review == nil {
				s.Review = &config.ReviewSettings{}
			}
			s.Review.Enabled = nextBool(s.Review.Enabled)
		case "mouse":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.Mouse = nextBool(s.UI.Mouse)
		case "mac_key_hints":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.MacKeyHints = nextBool(s.UI.MacKeyHints)
		case "show_session_names":
			s.ShowSessionNames = nextBool(s.ShowSessionNames)
		case "update_check":
			s.UpdateCheck = nextBool(s.UpdateCheck)
		case "plan_explore":
			if s.Resilience == nil {
				s.Resilience = &config.ResilienceSettings{}
			}
			s.Resilience.PlanExplore = nextBool(s.Resilience.PlanExplore)
		case "goal_explore":
			if s.Resilience == nil {
				s.Resilience = &config.ResilienceSettings{}
			}
			s.Resilience.GoalExplore = nextBool(s.Resilience.GoalExplore)
		case "budget_warn":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.BudgetWarn = nextBool(s.UI.BudgetWarn)
		case "intel":
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			s.UI.Intel = nextBool(s.UI.Intel)
		}
	})
}

func (a *App) cycleChoice(key string, opts []string) error {
	if strings.HasPrefix(key, "voice.") {
		return a.voiceChoose(key, opts)
	}
	if strings.HasPrefix(key, "tts.") {
		return a.ttsChoose(key, opts)
	}
	// The tests block runs commands, so its rows always write the global
	// scope; every other choice follows the scope the user selected.
	mutate := a.mutateSetting
	if strings.HasPrefix(key, "tests.") || key == "commit_mode" {
		mutate = a.mutateGlobalSetting
	}
	return mutate(func(s *config.Settings) {
		switch key {
		case "effort":
			cur := s.Effort
			idx := indexOfString(opts, cur)
			s.Effort = opts[(idx+1)%len(opts)]
		case "show_internal_work":
			cur := s.InternalWorkLevel()
			idx := indexOfString(opts, cur)
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			next := opts[(idx+1)%len(opts)]
			s.UI.ShowInternalWork = &next
		case "commit_mode":
			// Cycles from the effective value, so a legacy true starts at auto.
			s.CommitMode = opts[(indexOfString(opts, s.CommitModeEffective())+1)%len(opts)]
		case "a2a.filter":
			idx := indexOfString(opts, s.A2AFilter())
			if s.A2A == nil {
				s.A2A = &config.A2ASettings{}
			}
			s.A2A.Filter = opts[(idx+1)%len(opts)]
		case "layout":
			idx := indexOfString(opts, s.Layout())
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			next := opts[(idx+1)%len(opts)]
			s.UI.Layout = &next
		case "idle_pane":
			idx := indexOfString(opts, s.IdlePane())
			if s.UI == nil {
				s.UI = &config.UISettings{}
			}
			next := opts[(idx+1)%len(opts)]
			s.UI.IdlePane = &next
		case "tests.post_end":
			if s.Tests == nil {
				s.Tests = &config.TestsSettings{}
			}
			idx := indexOfString(opts, s.Tests.PostEnd)
			s.Tests.PostEnd = opts[(idx+1)%len(opts)]
		case "tests.scope":
			if s.Tests == nil {
				s.Tests = &config.TestsSettings{}
			}
			idx := indexOfString(opts, s.Tests.Scope)
			s.Tests.Scope = opts[(idx+1)%len(opts)]
		case "tests.on_fail":
			if s.Tests == nil {
				s.Tests = &config.TestsSettings{}
			}
			idx := indexOfString(opts, s.Tests.OnFail)
			s.Tests.OnFail = opts[(idx+1)%len(opts)]
		}
	})
}

func (a *App) unsetSetting(key string) error {
	if k, ok := strings.CutPrefix(key, jevThresholdRowPrefix); ok {
		return a.resetJevThreshold(k)
	}
	if job, ok := strings.CutPrefix(key, jevRowPrefix); ok && config.ValidJevJob(job) {
		return a.setJevJob(config.JevJob(job), nil)
	}
	if key == "auto_commit_per_task" {
		return a.mutateGlobalSetting(func(s *config.Settings) {
			s.AutoCommitPerTask = nil
		})
	}
	if key == "commit_mode" {
		return a.mutateGlobalSetting(func(s *config.Settings) {
			s.CommitMode = ""
		})
	}
	if key == "commit_draft" {
		return a.mutateGlobalSetting(func(s *config.Settings) {
			s.CommitDraft = nil
		})
	}
	if key == "agents.clone" {
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Agents != nil {
				s.Agents.Clone = nil
			}
		})
	}
	if key == "lint_loop.enabled" {
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.LintLoop != nil {
				s.LintLoop.Enabled = nil
			}
		})
	}
	if strings.HasPrefix(key, "tests.") {
		return a.unsetTestsKey(key)
	}
	if strings.HasPrefix(key, knowledgeRowPrefix) {
		return a.knowledgeUnset(key)
	}
	if strings.HasPrefix(key, "voice.") {
		return a.voiceUnset(key)
	}
	if strings.HasPrefix(key, "tts.") {
		return a.ttsUnset(key)
	}
	if strings.HasPrefix(key, "firewall.") {
		return a.firewallPermUnset(key)
	}
	if key == "reply_cost" {
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.UI != nil {
				s.UI.ReplyCost = nil
			}
		})
	}
	if key == "plan_limits" {
		return a.mutateGlobalSetting(func(s *config.Settings) {
			if s.Intel != nil {
				s.Intel.PlanLimits = nil
			}
		})
	}
	return a.mutateSetting(func(s *config.Settings) {
		switch key {
		case "provider":
			s.Provider = ""
			s.Model = ""
		case "model":
			s.Model = ""
		case "effort":
			s.Effort = ""
		case "caveman":
			s.Caveman = nil
		case "read_only":
			s.ReadOnly = nil
		case "session_retention_days":
			s.SessionRetentionDays = nil
		case "banner":
			if s.UI != nil {
				s.UI.Banner = nil
			}
		case "colors":
			if s.UI != nil {
				s.UI.Colors = nil
			}
		case "spinner":
			if s.UI != nil {
				s.UI.Spinner = nil
			}
		case "show_reasoning":
			if s.UI != nil {
				s.UI.ShowReasoning = nil
			}
		case "show_tool_calls":
			if s.UI != nil {
				s.UI.ShowToolCalls = nil
			}
		case "show_edits":
			if s.UI != nil {
				s.UI.ShowEdits = nil
			}
		case "show_internal_work":
			if s.UI != nil {
				s.UI.ShowInternalWork = nil
			}
		case "layout":
			if s.UI != nil {
				s.UI.Layout = nil
			}
		case "idle_pane":
			if s.UI != nil {
				s.UI.IdlePane = nil
			}
		case "show_todos":
			if s.UI != nil {
				s.UI.ShowTodos = nil
			}
		case "show_a2a":
			if s.UI != nil {
				s.UI.ShowA2A = nil
			}
		case "a2a.enabled":
			if s.A2A != nil {
				s.A2A.Enabled = nil
			}
		case "handoff.enabled":
			if s.Handoff != nil {
				s.Handoff.Enabled = nil
			}
		case "handoff.include_goal":
			if s.Handoff != nil {
				s.Handoff.IncludeGoal = nil
			}
		case "side.enabled":
			if s.Side != nil {
				s.Side.Enabled = nil
			}
		case "review.enabled":
			if s.Review != nil {
				s.Review.Enabled = nil
			}
		case "a2a.filter":
			if s.A2A != nil {
				s.A2A.Filter = ""
			}
		case "mouse":
			if s.UI != nil {
				s.UI.Mouse = nil
			}
		case "mac_key_hints":
			if s.UI != nil {
				s.UI.MacKeyHints = nil
			}
		case "show_session_names":
			s.ShowSessionNames = nil
		case "update_check":
			s.UpdateCheck = nil
		case "plan_explore":
			if s.Resilience != nil {
				s.Resilience.PlanExplore = nil
			}
		case "goal_explore":
			if s.Resilience != nil {
				s.Resilience.GoalExplore = nil
			}
		case "max_agents":
			if s.Resilience != nil {
				s.Resilience.MaxAgents = 0
			}
		case "budget_cycle_seconds":
			if s.UI != nil {
				s.UI.BudgetCycleSeconds = nil
			}
		case "budget_warn":
			if s.UI != nil {
				s.UI.BudgetWarn = nil
			}
		case "intel":
			if s.UI != nil {
				s.UI.Intel = nil
			}
		}
	})
}

// unsetTestsKey clears one tests.* setting in the global layer. The whole
// tests block is global-only for every key except the off/tighten project
// exemptions.
func (a *App) unsetTestsKey(key string) error {
	return a.mutateGlobalSetting(func(s *config.Settings) {
		if s.Tests == nil {
			return
		}
		switch key {
		case "tests.post_end":
			s.Tests.PostEnd = ""
		case "tests.scope":
			s.Tests.Scope = ""
		case "tests.on_fail":
			s.Tests.OnFail = ""
		case "tests.command":
			s.Tests.Command = nil
		case "tests.report":
			s.Tests.Report = nil
		case "tests.each_turn":
			s.Tests.EachTurn = nil
		case "tests.max_fix_passes":
			s.Tests.MaxFixPasses = 0
		case "tests.timeout_seconds":
			s.Tests.TimeoutSeconds = 0
		}
	})
}

func (a *App) mutateSetting(fn func(*config.Settings)) error {
	if err := config.Mutate(a.settingsState.scope, a.workdir, func(s *config.Settings) error {
		fn(s)
		return nil
	}); err != nil {
		return err
	}
	return a.reloadSettings()
}

// mutateGlobalSetting writes one setting to the global settings file,
// regardless of the /settings scope row. It is used by settings that are
// security-relevant and must never be project-overridable.
func (a *App) mutateGlobalSetting(fn func(*config.Settings)) error {
	if err := config.Mutate(config.ScopeGlobal, a.workdir, func(s *config.Settings) error {
		fn(s)
		return nil
	}); err != nil {
		return err
	}
	return a.reloadSettings()
}

// persistPref writes one project preference and reloads, so the next session
// in this project opens with it. It never touches global settings or the
// repository's own .vulnesis/settings.json, and it never reaches a session
// already running in another process — those read their settings at startup.
func (a *App) persistPref(fn func(*config.ProjectPrefs)) error {
	if err := config.MutateProjectPrefs(a.workdir, fn); err != nil {
		return err
	}
	return a.reloadSettings()
}

// prefHonestyNotice returns a system line when a just-toggled project pref did
// not resolve to the toggled value because a higher-precedence source won,
// naming that source; it returns "" when the pref stuck. Env, a CLI flag, or
// an explicit key in .vulnesis/settings.json all outrank the prefs layer.
func (a *App) prefHonestyNotice(key string, want, got bool) string {
	if want == got {
		return ""
	}
	src := string(a.eff.Origin[key])
	if src == "" {
		src = "default"
	}
	return fmt.Sprintf("%s: %s ignored — %s wins", key, boolLabel(want), src)
}

func nextBool(b *bool) *bool {
	if b == nil {
		t := true
		return &t
	}
	if *b {
		f := false
		return &f
	}
	return nil
}

func (a *App) isProviderName(name string) bool {
	for _, n := range a.providerNames() {
		if n == name {
			return true
		}
	}
	return false
}

// readOnlyNotice returns the system line shown when agent mode runs with the
// read_only setting on, naming the settings layer that turned it on, or "".
// Sessions showed agent turns silently unable to write or test because a
// project file had read_only set; the notice makes that visible, and it says
// what is unaffected so the user knows goal mode is the way through.
func (a *App) readOnlyNotice() string {
	if !a.settings.ReadOnlyEnabled() {
		return ""
	}
	return fmt.Sprintf("read-only tools: on (%s) — agent mode has no Write/Edit and Bash is allowlisted; goal mode and approved plans are unaffected", sourceLabel(a.eff.Origin["read_only"]))
}

// sourceRank orders settings layers by precedence, lowest first.
var sourceRank = map[string]int{
	string(config.SourceDefault):      0,
	string(config.SourceState):        1,
	string(config.SourceGlobal):       2,
	string(config.SourceProjectPrefs): 3,
	string(config.SourceProject):      4,
	string(config.SourceEnv):          5,
	string(config.SourceFlag):         6,
}

// shadowNotice explains a just-saved /settings edit that did not take effect
// because a higher-precedence layer sets the same key — the "I changed it and
// it didn't stick" report. It reads the row's provenance after the reload, so
// it names the layer that actually won and the value in force. It returns ""
// when the edit is what the row now shows.
func (a *App) shadowNotice(key string) string {
	written := string(config.SourceProject)
	if a.settingsState.scope == config.ScopeGlobal {
		written = string(config.SourceGlobal)
	}
	for _, row := range a.settingsRows() {
		if row.key != key {
			continue
		}
		if sourceRank[row.src] > sourceRank[written] {
			return fmt.Sprintf("%s: saved to %s, but %s wins (%s) — edit it there or switch scope with s", row.label, written, row.src, strings.TrimSpace(row.value))
		}
		return ""
	}
	return ""
}
