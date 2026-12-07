package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/decisions"
	"github.com/vulnesis/belai/internal/mlclassify"
	"github.com/vulnesis/belai/internal/modelfetch"
	"github.com/vulnesis/belai/internal/models"
	"github.com/vulnesis/belai/internal/provider"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/rolemanager/jev"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/tui/components"
)

// modelRole selects which role is being edited on the /model screen.
type modelRole string

const (
	roleAgent      modelRole = "agent"
	roleClassifier modelRole = "classifier"
	roleRouting    modelRole = "routing"
	// roleFast edits routing.fast_model: the fast tier that answers the
	// one-token sentinel roles.
	roleFast modelRole = "fast"
	// roleCode edits code.model: the model code-mode turns run on.
	roleCode modelRole = "code"
	// rolePosture groups the session posture toggles (guardrails, ask,
	// firewall, caveman). They always persist to the per-project preference
	// file, so the group carries a fixed save target, not the agent's.
	rolePosture modelRole = "posture"
)

// modelViewState tracks the /model role screen.
type modelViewState struct {
	selected int // row within modelRows()
	rows     []modelRow

	agentScope      string // session | global | project
	classifierScope string // global | project
	routingScope    string // global | project

	// routingUseCase names the use case whose model is being picked in the
	// embedded picker.
	routingUseCase string

	// classifierLastEffort preserves the classifier effort chip across
	// reasoning off/on; agentLastEffort does the same for the main model.
	classifierLastEffort string
	agentLastEffort      string

	// kindTried is the classifier kind the kind row last tried to move to, and
	// kindTriedFrom the saved kind it was leaving. A kind that selects a
	// backend is tested before it is saved, and a failed test saves nothing,
	// so without this the next press would try the same kind again and the
	// row could never move past it.
	kindTried, kindTriedFrom string
	// routingKindTried and routingKindTriedFrom do the same for the routing
	// kind row (routed is tested against OpenRouter before it is saved).
	routingKindTried, routingKindTriedFrom string

	// pendingProvider is a provider cycled to on a role's provider row but
	// not saved: the model picker opens on it, and the pick is tested and
	// saved together with it.
	pendingProvider map[modelRole]string

	// sub-picker state, shared by agent and classifier model rows.
	// provider picker: replaces cycling on the provider rows.
	pickingProvider bool
	providerRole    modelRole
	providerOpts    []string
	providerIdx     int

	picking     bool
	pickingRole modelRole
	modelIdx    int
	filter      string
	filtering   bool
	scroll      int

	// fieldScroll is the first visible field of the detail pane when a role's
	// fields outgrow it (the routing pool). roleLast remembers the row the
	// cursor was on in each role, so ←→ returns to it. showLog swaps the
	// panes for the full test log.
	fieldScroll int
	roleLast    map[modelRole]int
	showLog     bool
	// providerScroll is the first visible row of the provider picker.
	providerScroll int

	errorMsg string
}

func (a *App) enterModel() tea.Cmd {
	agentScope := a.modelState.agentScope
	if agentScope == "" {
		agentScope = "session"
	}
	clsScope := a.modelState.classifierScope
	if clsScope == "" {
		clsScope = "project"
	}
	last := a.modelState.classifierLastEffort
	if cls := a.settings.Classifier; cls != nil && reasoningEffort(cls.Effort) {
		last = cls.Effort
	}
	if last == "" {
		last = "medium"
	}
	agentLast := a.settings.Effort
	if agentLast == "none" {
		agentLast = ""
	}
	a.modelState = modelViewState{agentScope: agentScope, classifierScope: clsScope, classifierLastEffort: last, agentLastEffort: agentLast}
	return tea.Batch(a.fetchCatalogCmd(a.cfg.Provider), a.availabilityCmdIfStale())
}

// modelsFetchedMsg carries the result of an async live-catalogue fetch.
type modelsFetchedMsg struct {
	provider string
	models   []models.Model
	err      error
}

// catalogTarget resolves the modelfetch target for a provider's live model
// catalogue. The Cloudflare AI Gateway has no model-list endpoint of its own:
// its catalogue is the account's Workers AI model list, fetched with the
// Workers AI credentials (the Cloudflare API token) rather than the gateway
// token used for inference. When Workers AI credentials are absent the target
// falls back to the gateway name so the picker degrades to the static
// catalogue.
func catalogTarget(name string, src run.CredentialSource) modelfetch.Target {
	cfg, _ := run.Prepare("", name, src)
	target := modelfetch.Target{Name: name, BaseURL: cfg.BaseURL, APIKey: cfg.APIKey, Auth: cfg.Auth, API: cfg.API, Kind: cfg.Kind, Firewall: cfg.Firewall}
	if name == "cloudflare-ai-gateway" {
		if wcfg, wstatus := run.Prepare("", "cloudflare-workers-ai", src); wstatus.Configured {
			target = modelfetch.Target{Name: "cloudflare-workers-ai", BaseURL: wcfg.BaseURL, APIKey: wcfg.APIKey, Auth: wcfg.Auth, API: wcfg.API}
		}
	}
	return target
}

// fetchCatalogCmd fetches the live model catalogue for a provider off the UI
// thread, caching the result.
func (a *App) fetchCatalogCmd(name string) tea.Cmd {
	if a.catalogCache == nil {
		a.catalogCache = map[string][]models.Model{}
	}
	if a.catalogLoading == nil {
		a.catalogLoading = map[string]bool{}
	}
	if a.catalogURLs == nil {
		a.catalogURLs = map[string]string{}
	}
	if _, ok := a.catalogCache[name]; ok || a.catalogLoading[name] {
		return nil
	}

	src := run.CredentialSource(run.EnvSource(os.Getenv))
	if a.resolver != nil {
		src = a.resolver
	}
	// Resolve the target provider (not the currently-committed one) so
	// browsing previewed providers still fetches from the right endpoint.
	target := catalogTarget(name, src)
	endpoint, err := modelfetch.EndpointFor(target)
	if err != nil {
		// Unresolvable target (e.g. gateway without account_id): surface the
		// error on the picker rather than pretending a fetch is in flight.
		return func() tea.Msg { return modelsFetchedMsg{provider: name, err: err} }
	}
	if endpoint == "" {
		return nil // static-only: catalogue comes from the curated list/profile
	}

	return a.startCatalogFetch(name, target, endpoint)
}

// startCatalogFetch marks the provider as in flight and returns the command
// that performs the HTTP fetch. Both the picker's fetch and the startup
// prefetch funnel through here so the loading flag, the displayed URL and the
// resulting message are identical either way.
func (a *App) startCatalogFetch(name string, target modelfetch.Target, endpoint string) tea.Cmd {
	a.catalogLoading[name] = true
	a.catalogURLs[name] = endpoint
	client := a.client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		m, err := modelfetch.List(ctx, target, client)
		return modelsFetchedMsg{provider: name, models: m, err: err}
	}
}

// catalogTargetMsg carries a background-resolved fetch target back to the UI
// thread.
type catalogTargetMsg struct {
	provider string
	target   modelfetch.Target
	endpoint string
	err      error
}

// prefetchCatalogCmd warms a provider's live catalogue without opening the
// model picker. The footer's context meter needs the selected model's context
// window, which only the live catalogue carries for most providers, so the TUI
// fetches it on startup. Credential resolution can probe the host keychain, so
// it happens inside the command rather than on the UI thread; the resolved
// target comes back as a catalogTargetMsg.
func (a *App) prefetchCatalogCmd(name string) tea.Cmd {
	if name == "" {
		return nil
	}
	if _, ok := a.catalogCache[name]; ok || a.catalogLoading[name] {
		return nil
	}
	src := run.CredentialSource(run.EnvSource(os.Getenv))
	if a.resolver != nil {
		src = a.resolver
	}
	return func() tea.Msg {
		target := catalogTarget(name, src)
		endpoint, err := modelfetch.EndpointFor(target)
		return catalogTargetMsg{provider: name, target: target, endpoint: endpoint, err: err}
	}
}

// handleCatalogTarget starts the prefetch for a resolved target. It is silent:
// an unresolvable target or a static-only provider leaves the transcript
// untouched, and the error is recorded for the picker to show.
func (a *App) handleCatalogTarget(m catalogTargetMsg) tea.Cmd {
	if m.err != nil {
		if a.catalogErr == nil {
			a.catalogErr = map[string]string{}
		}
		a.catalogErr[m.provider] = m.err.Error()
		return nil
	}
	if m.endpoint == "" {
		return nil // static-only: the curated list already covers it
	}
	if _, ok := a.catalogCache[m.provider]; ok || a.catalogLoading[m.provider] {
		return nil
	}
	if a.catalogLoading == nil {
		a.catalogLoading = map[string]bool{}
	}
	if a.catalogURLs == nil {
		a.catalogURLs = map[string]string{}
	}
	return a.startCatalogFetch(m.provider, m.target, m.endpoint)
}

// handleModelsFetched fills the catalogue cache.
func (a *App) handleModelsFetched(m modelsFetchedMsg) tea.Cmd {
	if a.catalogCache == nil {
		a.catalogCache = map[string][]models.Model{}
	}
	if a.catalogErr == nil {
		a.catalogErr = map[string]string{}
	}
	delete(a.catalogLoading, m.provider)
	delete(a.catalogURLs, m.provider)
	if m.err != nil {
		a.catalogErr[m.provider] = m.err.Error()
		return nil
	}
	delete(a.catalogErr, m.provider)
	a.catalogCache[m.provider] = m.models
	// The catalogue carries the context window the footer meter scales to,
	// so the footer must re-read it the moment a fetch lands.
	a.refreshFooter()
	return nil
}

// filterModels narrows a catalogue by a case-insensitive substring match on
// the model id. An empty filter returns the catalogue unchanged. It mirrors
// agentCandidates (agentpick.go): the picker's index refers to the filtered
// slice, so every consumer must share one filtering function.
func filterModels(catalog []models.Model, q string) []models.Model {
	if q == "" {
		return catalog
	}
	lower := strings.ToLower(q)
	var out []models.Model
	for _, m := range catalog {
		if strings.Contains(strings.ToLower(m.ID), lower) {
			out = append(out, m)
		}
	}
	return out
}

// modelCatalog resolves the current provider name and its filtered catalogue.
// Render, cursor movement and commit must all read this so the model index
// always refers to the same (filtered) slice — commitModel indexing an
// unfiltered catalogue would set the wrong model whenever a filter is active.
// modelProviders is the provider list the picker offers: only those actually
// usable, plus the committed provider so a picker can never silently move the
// user off their own model. Every site in this view reads it, so the tab
// strip, the cursor and commitModel always index the same slice.
func (a *App) modelProviders() []string {
	// Decision backends (a self-hosted Jev profile) answer decisions, never
	// chat, so the chat roles never offer them.
	var out []string
	for _, name := range a.availableProviders(a.cfg.Provider) {
		if !a.providerIsDecisions(name) {
			out = append(out, name)
		}
	}
	return out
}

// windowStart clamps off so the cursor stays inside a rows-tall window over n
// items. rows >= n means everything fits and the window starts at 0; when the
// cursor is above the window the window jumps up to it, and when it is below
// the window the window slides down so the cursor sits on the last visible
// row. The result is finally clamped to [0, n-rows]. The up/down wrap-around
// needs no special case: jumping 0 -> n-1 trips the below rule and n-1 -> 0
// trips the above rule.
func windowStart(off, cursor, n, rows int) int {
	if rows >= n {
		return 0
	}
	start := off
	if off > cursor {
		start = cursor
	}
	if cursor >= off+rows {
		start = cursor - rows + 1
	}
	if start < 0 {
		start = 0
	}
	if start > n-rows {
		start = n - rows
	}
	return start
}

// modelSearchLine renders the filter box above the list: a muted hint when
// idle and unfiltered, the active filter with an `esc clears` hint when a
// filter is accepted, and the accented box with a block cursor while focused.
func (a *App) modelSearchLine() string {
	const label = "search  "
	switch {
	case a.modelState.filtering:
		return components.AccentStyle.Render(label + a.modelState.filter + "▌")
	case a.modelState.filter != "":
		return components.MutedStyle.Render(label) +
			components.EmphStyle.Render(a.modelState.filter) +
			components.MutedStyle.Render("  esc clears")
	default:
		return components.MutedStyle.Render(label + "/ to filter")
	}
}

// modelRow is one editable row belonging to a role.
type modelRow struct {
	role modelRole
	settingsRow
}

var defaultModelEfforts = []string{"low", "medium", "high"}

// classifierThresholdOptions are the attack-probability thresholds the phase
// threshold rows cycle through. They are written back to
// classifier.phaseN.threshold as numeric values.
// classifierKindOptions are the classifier stacks the kind row cycles. The
// decision kinds are their own: a decision backend is never a chat model, so
// it is not an llm choice.
var classifierKindOptions = []string{"llm", "models", run.ClassifierKindOpenRouterDecisions, run.ClassifierKindSystemOne}

var classifierThresholdOptions = []string{"0.50", "0.60", "0.70", "0.75", "0.80", "0.85", "0.90", "0.95"}

// scopeOptions lists the storage scopes each role may cycle through. The agent
// role can stay session-only; the classifier is global or project only.
var (
	agentScopeOptions      = []string{"session", "global", "project"}
	classifierScopeOptions = []string{"global", "project"}
)

// modelRows builds the declarative row table for both roles.
func (a *App) modelRows() []modelRow {
	origin := a.eff.Origin
	var rows []modelRow

	agentOn := a.settings.Effort != "none"
	agentEffortVal := a.settings.Effort
	if !agentOn {
		agentEffortVal = "none (reasoning off)"
	} else if agentEffortVal == "" {
		agentEffortVal = "—"
	}

	// Agent role — the global model settings.
	rows = append(rows, modelRow{roleAgent, settingsRow{
		key: "provider", label: "provider", kind: "choose",
		opts: a.modelProviders(), value: a.providerDisplayLabel(a.cfg.Provider),
		src: sourceLabel(origin["provider"]),
	}})
	rows = append(rows, modelRow{roleAgent, settingsRow{
		key: "model", label: "model", kind: "pick",
		value: a.cfg.Model, src: sourceLabel(origin["model"]),
	}})
	rows = append(rows, modelRow{roleAgent, settingsRow{
		key: "reasoning", label: "reasoning", kind: "toggle",
		value: boolLabel(agentOn), src: sourceLabel(origin["effort"]),
	}})
	rows = append(rows, modelRow{roleAgent, settingsRow{
		key: "effort", label: "effort", kind: "choose",
		opts: a.agentEffortOpts(), value: agentEffortVal,
		src:      sourceLabel(origin["effort"]),
		disabled: !agentOn,
	}})

	rows = append(rows, a.fastRows()...)
	rows = append(rows, a.codeRows()...)

	// Classifier role.
	cls := a.settings.Classifier
	src := sourceLabel(origin["classifier"])
	providerVal := fmt.Sprintf("— (main: %s)", a.providerDisplayLabel(a.cfg.Provider))
	if cls != nil && cls.Provider != "" {
		providerVal = a.providerDisplayLabel(cls.Provider)
	}
	modelVal := fmt.Sprintf("— (main: %s)", a.cfg.Model)
	if cls != nil && cls.Model != "" {
		modelVal = cls.Model
	}
	on := cls != nil && reasoningEffort(cls.Effort)
	effortVal := "none (reasoning off)"
	if on {
		effortVal = cls.Effort
	}
	var chunkVal string
	if cls != nil {
		c := cls.Chunk
		chunkVal = fmt.Sprintf("%s ×%d", humanizeBytes(c.MaxBytesOr()), c.ConcurrencyOr())
	} else {
		chunkVal = fmt.Sprintf("%s ×%d", humanizeBytes(config.ClassifierChunkSettings{}.MaxBytesOr()), config.ClassifierChunkSettings{}.ConcurrencyOr())
	}
	kind := a.classifierKind()
	// Selectable on every build: an embedded model only changes the default.
	kindRow := settingsRow{
		key: "kind", label: "kind", kind: "choose",
		opts: classifierKindOptions, value: kind, src: src,
	}

	rows = append(rows, modelRow{roleClassifier, kindRow})
	rows = append(rows, modelRow{roleClassifier, settingsRow{
		key: "provider", label: "provider", kind: "choose",
		opts: a.classifierProviders(), value: providerVal, src: src,
	}})
	rows = append(rows, modelRow{roleClassifier, settingsRow{
		key: "model", label: "model", kind: "pick",
		value: modelVal, src: src,
	}})
	if kind == "models" {
		rows = append(rows, modelRow{roleClassifier, a.classifierPhaseRow(1)})
		rows = append(rows, modelRow{roleClassifier, a.classifierPhaseThresholdRow(1)})
		rows = append(rows, modelRow{roleClassifier, a.classifierPhaseRow(2)})
		rows = append(rows, modelRow{roleClassifier, a.classifierPhaseThresholdRow(2)})
		rows = append(rows, modelRow{roleClassifier, a.classifierPhase3Row()})
	}
	rows = append(rows, modelRow{roleClassifier, settingsRow{
		key: "reasoning", label: "reasoning", kind: "toggle",
		value: boolLabel(on), src: src,
	}})
	rows = append(rows, modelRow{roleClassifier, settingsRow{
		key: "effort", label: "effort", kind: "choose",
		opts: a.classifierEffortOpts(), value: effortVal, src: src,
		disabled: !on,
	}})
	rows = append(rows, modelRow{roleClassifier, a.classifierTierRow()})
	rows = append(rows, modelRow{roleClassifier, settingsRow{
		key: "chunk", label: "chunk", kind: "text",
		value: chunkVal, src: src,
	}})

	// Routing role — the global model-routing choice.
	routingSrc := sourceLabel(origin["routing"])
	routing := a.settings.Routing
	kindVal := config.RoutingDefined
	if routing != nil && routing.Kind != "" {
		kindVal = routing.Kind
	}
	rows = append(rows, modelRow{roleRouting, settingsRow{
		key: "kind", label: "kind", kind: "choose",
		opts: routingKindOptions, value: kindVal, src: routingSrc,
	}})
	for _, uc := range routingUseCaseKeys() {
		rows = append(rows, modelRow{roleRouting, settingsRow{
			key: "route:" + uc, label: uc, kind: "pick",
			value: a.routeValue(uc), src: routingSrc,
		}})
	}

	// Session posture — per-project preferences whatever the role scopes say.
	rows = append(rows, modelRow{rolePosture, settingsRow{
		key: "guardrails", label: "guardrails", kind: "toggle",
		value: boolLabel(a.guardrailsEnabled()), src: sourceLabel(origin["guardrails"]),
	}})
	rows = append(rows, modelRow{rolePosture, settingsRow{
		key: "ask", label: "ask", kind: "toggle",
		value: boolLabel(a.askEnabled()), src: sourceLabel(origin["ask_permission"]),
	}})
	rows = append(rows, modelRow{rolePosture, settingsRow{
		key: "firewall", label: "firewall", kind: "toggle",
		value: boolLabel(a.firewallEnabled()), src: sourceLabel(origin["firewall_enabled"]),
	}})
	rows = append(rows, modelRow{rolePosture, settingsRow{
		key: "caveman", label: "caveman", kind: "toggle",
		value: boolLabel(a.settings.CavemanEnabled()), src: sourceLabel(origin["caveman"]),
	}})

	// The servers Belai offers itself, saved to the global mcp.builtin key.
	rows = append(rows, a.mcpRows()...)

	return rows
}

// routeValue renders one routing pool entry. run.ResolveRouting builds the
// pool from the use cases that have an entry, so an unset one is "not in
// pool" rather than an inherited main model; an unset field inside an entry
// inherits at resolution time.
func (a *App) routeValue(useCase string) string {
	prov, model := a.routingUseCaseTarget(useCase)
	if prov == "" && model == "" {
		return "— not in pool"
	}
	p := "main provider"
	if prov != "" {
		p = a.providerDisplayLabel(prov)
	}
	if model == "" {
		model = "(default model)"
	}
	return p + " · " + model
}

// routingKindOptions are the choices the routing kind row cycles through.
var routingKindOptions = []string{config.RoutingDefined, config.RoutingRouted}

// routingUseCaseKeys returns the known routing use cases in display order.
func routingUseCaseKeys() []string {
	return []string{
		rolemanager.UseCaseMain,
		rolemanager.UseCaseModeEval,
		rolemanager.UseCaseGoalEval,
		rolemanager.UseCasePlanEval,
		rolemanager.UseCaseGoalContract,
		rolemanager.UseCaseClarify,
		rolemanager.UseCaseCompaction,
		rolemanager.UseCaseHandoffDraft,
		rolemanager.UseCaseSessionHandoff,
		rolemanager.UseCaseCommitDraft,
		rolemanager.UseCaseSessionName,
		rolemanager.UseCaseAgentEval,
		rolemanager.UseCaseDepChange,
		rolemanager.UseCaseWebFetch,
		rolemanager.UseCaseTestReport,
		rolemanager.UseCaseVoiceCleanup,
		rolemanager.UseCaseGateDraft,
		rolemanager.UseCaseDeliveryReport,
		rolemanager.UseCaseTeleportDistill,
		rolemanager.UseCaseTeleportVerify,
		rolemanager.UseCaseFirewallPermDetect,
		rolemanager.UseCaseFirewallPermWrite,
	}
}

// routedModelCount returns how many distinct provider/model pairs the smart
// router is working across, or 0 when routing is not engaged. It mirrors
// run.NewRoleClassifier, which only routes under "routed" with a non-empty
// pool, so the footer never advertises a router that is not running. The main
// config counts: it serves the main turn, inheriting use cases, and the
// router's fallback.
func routedModelCount(cfg run.Config) int {
	if cfg.Routing.Kind != config.RoutingRouted || len(cfg.Routing.Candidates) == 0 {
		return 0
	}
	seen := map[string]bool{cfg.Provider + "/" + cfg.Model: true}
	for _, c := range cfg.Routing.Candidates {
		seen[c.Cfg.Provider+"/"+c.Cfg.Model] = true
	}
	return len(seen)
}

// routingUseCaseTarget returns the configured provider/model for one use case.
// Empty provider/model mean "inherit the main config".
func (a *App) routingUseCaseTarget(useCase string) (string, string) {
	if a.settings.Routing == nil {
		return "", ""
	}
	t, ok := a.settings.Routing.UseCases[useCase]
	if !ok {
		return "", ""
	}
	return t.Provider, t.Model
}

func safeRow(rows []modelRow, i int) modelRow {
	if i < 0 || i >= len(rows) {
		return modelRow{roleAgent, settingsRow{key: "", kind: "text"}}
	}
	return rows[i]
}

// The /model screen speaks of two different places, and keeps a separate word
// for each so they cannot be read as one:
//
//   - "saves to" is where an edit on a group is written: the group's scope
//     (session, global, project) or, for the posture toggles, the per-project
//     preference file. It appears once, on the group header.
//   - "set in" is where a displayed value was loaded from: its provenance in
//     the merged settings (config.Source). It appears only when it differs
//     from the save target, because that is when it tells the user something
//     — usually that a higher layer will override the edit.

// postureScope is the fixed save target of the posture group.
const postureScope = "project prefs"

// roleScope returns the save target of a role group.
func (a *App) roleScope(role modelRole) string {
	switch role {
	case roleAgent:
		if a.modelState.agentScope != "" {
			return a.modelState.agentScope
		}
		return "session"
	case roleClassifier:
		if a.modelState.classifierScope != "" {
			return a.modelState.classifierScope
		}
	case roleRouting, roleFast, roleCode:
		if a.modelState.routingScope != "" {
			return a.modelState.routingScope
		}
	case rolePosture:
		return postureScope
	case roleMCP:
		return "global"
	}
	return "project"
}

// saveLayer maps a save target onto the settings layer it writes, so a
// value's provenance can be ranked against it. Session edits persist to
// state.json, the lowest layer.
func saveLayer(scope string) config.Source {
	switch scope {
	case "session":
		return config.SourceState
	case "global":
		return config.SourceGlobal
	case postureScope:
		return config.SourceProjectPrefs
	}
	return config.SourceProject
}

// setIn returns a row's provenance when it is worth showing: not the default
// and not the layer the group saves to.
func setIn(src, scope string) string {
	if src == "" || config.Source(src) == config.SourceDefault || config.Source(src) == saveLayer(scope) {
		return ""
	}
	return src
}

// outranks reports whether a value set in src wins over an edit saved to
// scope once settings are reloaded.
func outranks(src, scope string) bool {
	return sourceRank[src] > sourceRank[string(saveLayer(scope))]
}

// scopeTarget returns the human-readable storage location for a save target.
// Project paths are shown relative to the working directory.
func (a *App) scopeTarget(scope string) string {
	switch scope {
	case "session":
		return "not written to any file"
	case postureScope:
		return "per-user, never committed"
	case "global":
		if p, _ := config.GlobalSettingsPath(); p != "" {
			return p
		}
	}
	return relToWorkdir(a.workdir, config.ProjectSettingsPath(a.workdir))
}

// relToWorkdir shortens p to a path relative to workdir when it lies inside.
func relToWorkdir(workdir, p string) string {
	if workdir == "" {
		return p
	}
	if rel, err := filepath.Rel(workdir, p); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return p
}

// modelGroup is one role's rows plus the provenance the header carries when
// every row shares it.
type modelGroup struct {
	role   modelRole
	scope  string
	shared string // common "set in" value, hoisted into the header
	perRow bool   // rows disagree: each shows its own "set in"
}

// modelGroupFor inspects a role's rows and decides where "set in" is shown.
func (a *App) modelGroupFor(role modelRole, rows []modelRow) modelGroup {
	g := modelGroup{role: role, scope: a.roleScope(role)}
	seen := map[string]bool{}
	for _, r := range rows {
		if r.role != role {
			continue
		}
		if s := setIn(r.src, g.scope); s != "" {
			seen[s] = true
			g.shared = s
		}
	}
	if len(seen) > 1 {
		g.shared, g.perRow = "", true
	}
	return g
}

// modelGroupHeader renders a role group's header: its name, where its edits
// are saved, and — when every row shares it — where its values are set.
func (a *App) modelGroupHeader(g modelGroup, w int) string {
	name := strings.ToUpper(string(g.role))
	switch g.role {
	case roleFast:
		name = "FAST TIER"
	case roleCode:
		name = "CODE MODE"
	case rolePosture:
		name = "SESSION POSTURE"
	case roleMCP:
		name = "BUILT-IN MCP"
	}
	chipColor := components.ColorTealSoft
	if g.role == rolePosture || g.role == roleMCP {
		chipColor = components.ColorCream // fixed: `s` cannot cycle it
	}
	b := strings.Builder{}
	b.WriteString(components.EmphStyle.Render(name))
	b.WriteString("   " + components.MutedStyle.Render("saves to") + " ")
	b.WriteString(components.Chip(g.scope, chipColor))
	note := a.scopeTarget(g.scope)
	if g.role == roleFast {
		note = "with routing · " + note
	}
	b.WriteString("  " + components.MutedStyle.Render(note))
	if g.shared != "" {
		style := components.MutedStyle
		if outranks(g.shared, g.scope) {
			style = components.WarnStyle
		}
		b.WriteString(components.MutedStyle.Render("  ·  ") + style.Render("set in "+g.shared))
	}
	header := ansi.Truncate(b.String(), w, "…")
	if blurb := a.modelRoleBlurb(g.role); blurb != "" {
		header += "\n" + components.MutedStyle.Render(ansi.Truncate(blurb, w, "…"))
	}
	if g.role == roleClassifier {
		header += "\n" + components.WarnStyle.Render(ansi.Truncate(
			"! the classifier is the security gate for tool output; a weaker model means weaker detection", w, "…"))
	}
	if g.shared != "" && outranks(g.shared, g.scope) {
		header += "\n" + components.WarnStyle.Render(ansi.Truncate(fmt.Sprintf(
			"⚠ set in %s, which outranks %s: edits here last only until restart", g.shared, g.scope), w, "…"))
	}
	return header
}

// modelIndent is the left margin of every row and summary line, after the
// two-cell cursor.
const modelIndent = "  "

// truncTail shortens s to w cells keeping its end: model ids differ in their
// tails (…-pro-0813 vs …-flash-0731), so the provider prefix goes first.
func truncTail(s string, w int) string {
	n := ansi.StringWidth(s)
	if n <= w {
		return s
	}
	if w <= 1 {
		return ansi.Truncate(s, w, "")
	}
	return "…" + ansi.TruncateLeft(s, n-(w-1), "")
}

// padRight pads s with spaces to w cells.
func padRight(s string, w int) string {
	if n := ansi.StringWidth(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

func (a *App) modelView() string {
	w := a.contentWidth()
	rows := a.modelRows()
	a.modelState.rows = rows

	if a.modelState.pickingProvider {
		var b strings.Builder
		b.WriteString(components.SectionHeader("Model Roles", "esc back", w))
		b.WriteString("\n")
		b.WriteString(a.providerPicker())
		return lipgloss.NewStyle().Padding(1).Render(b.String())
	}

	if a.modelState.picking {
		var b strings.Builder
		b.WriteString(components.SectionHeader("Model Roles", "esc back", w))
		b.WriteString("\n")
		b.WriteString(a.modelPicker())
		return lipgloss.NewStyle().Padding(1).Render(b.String())
	}

	if a.modelTest == nil {
		a.modelState.showLog = false
	}
	if a.modelState.showLog {
		return lipgloss.NewStyle().Padding(1).Render(a.modelLogScreen(w, a.height))
	}
	return lipgloss.NewStyle().Padding(1).Render(a.modelScreen(rows, w, a.height))
}

// modelPicker renders the embedded model sub-picker.
func (a *App) modelPicker() string {
	name, catalog := a.modelPickerCatalog()
	var b strings.Builder
	b.WriteString(components.MutedStyle.Render("model for ") + components.Chip(name, components.ColorTeal) + "\n")
	if a.modelState.pickingRole == roleClassifier && a.classifierProviderNeedsWarning(name) {
		b.WriteString(components.WarnStyle.Render(
			"Classifier provider: choose a classifier-specific model or switch to kind LLM for general chat models.") + "\n")
	}
	b.WriteString(a.modelSearchLine() + "\n")

	// The list yields to a short terminal: the header, filter line, counter and
	// help keep their rows so every key stays on screen.
	rows := 10
	if a.height > 0 {
		rows = min(10, max(a.height-12, 3))
	}
	if len(catalog) == 0 {
		switch {
		case a.modelState.filter != "":
			b.WriteString("\n" + components.MutedStyle.Render("  no model matches the filter") + "\n")
		case a.catalogLoading[name]:
			msg := "  loading models…"
			if u := a.catalogURLs[name]; u != "" {
				msg = "  loading models from " + u + "…"
			}
			b.WriteString("\n" + components.AccentStyle.Render(msg) + "\n")
		case a.catalogErr[name] != "":
			b.WriteString("\n" + components.DangerStyle.Render("  ✗ could not list models: "+a.catalogErr[name]) + "\n")
			b.WriteString(components.MutedStyle.Render("  check the provider in providers (p), or esc to cancel") + "\n")
		default:
			b.WriteString("\n" + components.MutedStyle.Render("  no catalogue for this provider — esc to cancel") + "\n")
		}
	} else {
		midx := clampIdx(a.modelState.modelIdx, len(catalog))
		start := windowStart(a.modelState.scroll, midx, len(catalog), rows)
		a.modelState.scroll = start
		end := min(start+rows, len(catalog))
		for i := start; i < end; i++ {
			selected := i == midx
			line := fmt.Sprintf("%-40s", catalog[i].ID)
			if selected {
				line = components.EmphStyle.Render(line)
			} else {
				line = components.MutedStyle.Render(line)
			}
			// Curated classifier models carry a brief efficacy/benefit note that
			// renders to the right of the id, subtly muted so the id stays the
			// prominent column.
			if catalog[i].Label != "" {
				line += "  " + components.MutedStyle.Render(catalog[i].Label)
			}
			b.WriteString(components.Cursor(selected) + line + "\n")
		}
		b.WriteString(components.MutedStyle.Render(fmt.Sprintf("  %d/%d", midx+1, len(catalog))) + "\n")
	}

	if a.modelState.filtering {
		b.WriteString("\n" + components.HelpBar("type", "filter", "enter", "accept", "esc", "clear") + "\n")
	} else {
		b.WriteString("\n" + components.HelpBar("↑↓", "model", "/", "filter", "enter", "set", "esc", "cancel") + "\n")
	}
	return b.String()
}

func (a *App) modelPickerCatalog() (string, []models.Model) {
	name := a.pickerProvider(a.modelState.pickingRole)
	if name == "" {
		return name, nil
	}
	if a.modelState.pickingRole == roleClassifier && a.providerIsDecisions(name) {
		return name, filterModels(a.decisionCatalog(name), a.modelState.filter)
	}
	// Under the systemone kind a Cloudflare provider offers Clef, its
	// decision models, and nothing else.
	if a.modelState.pickingRole == roleClassifier && a.classifierKind() == run.ClassifierKindSystemOne && decisions.IsCloudflareProvider(name) {
		return name, filterModels(clefCatalog(), a.modelState.filter)
	}
	// Under the systemone kind Together offers Tev1, and Ollama the Tev1 tags
	// it has pulled, and nothing else.
	if a.modelState.pickingRole == roleClassifier && a.classifierKind() == run.ClassifierKindSystemOne && name == decisions.TogetherProvider {
		return name, filterModels(tev1HostedCatalog(), a.modelState.filter)
	}
	if a.modelState.pickingRole == roleClassifier && a.classifierKind() == run.ClassifierKindSystemOne && name == decisions.OllamaProvider {
		return name, filterModels(a.ollamaTev1Catalog(), a.modelState.filter)
	}
	catalog := a.catalogFor(name)
	// The classifier-only filter (curated BERT ids on huggingface, Jev on
	// openrouter) applies to the models path, where the picker offers
	// classifier-appropriate models. On the llm path the classifier is the LLM
	// sentinel, so the provider's full chat catalogue stays selectable, less
	// the Jev models: Jev answers decision questions and cannot chat, so it is
	// picked under kind jev, which offers nothing else.
	if a.modelState.pickingRole == roleClassifier {
		switch a.classifierKind() {
		case "models":
			catalog = a.classifierCatalogFor(name, catalog)
		case run.ClassifierKindOpenRouterDecisions:
			if name != "openrouter" {
				return name, nil
			}
			catalog = a.classifierCatalogFor(name, catalog)
		case run.ClassifierKindSystemOne:
			// systemone backends are decision providers, answered above.
			return name, nil
		default:
			catalog = filterOutDecisionsModels(name, catalog)
		}
	}
	// Routed use cases and the agent are chat activities, so their pickers
	// never offer a decision model (Jev, Clef), which cannot chat. Stored
	// Jev routing targets still load, but resolve to the main model at
	// runtime.
	if a.modelState.pickingRole == roleRouting || a.modelState.pickingRole == roleFast || a.modelState.pickingRole == roleCode || a.modelState.pickingRole == roleAgent {
		catalog = filterOutDecisionsModels(name, catalog)
	}
	return name, filterModels(catalog, a.modelState.filter)
}

// filterOutDecisionsModels drops decision models (OpenRouter's Jev, Clef on
// Workers AI) from a chat picker catalogue. A decision model cannot chat: it
// is only ever asked decision questions.
func filterOutDecisionsModels(providerName string, catalog []models.Model) []models.Model {
	out := make([]models.Model, 0, len(catalog))
	for _, m := range catalog {
		if _, decision := decisions.BackendOf(providerName, "", m.ID); !decision {
			out = append(out, m)
		}
	}
	return out
}

// clefCatalog is the Clef picker of a Cloudflare provider.
func clefCatalog() []models.Model {
	out := make([]models.Model, 0, len(decisions.ClefModels))
	for _, m := range decisions.ClefModels {
		out = append(out, models.Model{ID: m.ID, Label: m.Label + " · " + m.Blurb})
	}
	return out
}

// tev1HostedCatalog is the Tev1 picker of the together provider.
func tev1HostedCatalog() []models.Model {
	return []models.Model{{ID: decisions.Tev1HostedModel, Label: "Tev1 4B · Together AI · one token a check · $0.04/M input tokens · experimental"}}
}

// ollamaTev1Catalog is the Tev1 tags the ollama provider lists.
func (a *App) ollamaTev1Catalog() []models.Model {
	var out []models.Model
	for _, m := range a.catalogFor(decisions.OllamaProvider) {
		if decisions.IsOllamaTev1(decisions.OllamaProvider, m.ID) {
			out = append(out, models.Model{ID: m.ID, Label: "Tev1 · Ollama /v1/systemone · experimental"})
		}
	}
	return out
}

// tev1Ready reports whether a provider can run Tev1: together with a key,
// or ollama listing a Tev1 tag.
func (a *App) tev1Ready(name string) bool {
	switch name {
	case decisions.TogetherProvider:
		return a.resolver != nil && a.resolver.Configured(name)
	case decisions.OllamaProvider:
		return len(a.ollamaTev1Catalog()) > 0
	}
	return false
}

// cloudflareClefReady reports whether a Cloudflare provider can run Clef:
// its credentials resolve (the API token and account for Workers AI; the
// account or base URL for AI Gateway).
func (a *App) cloudflareClefReady(name string) bool {
	return a.resolver != nil && a.resolver.Configured(name)
}

// classifierCatalogFor restricts a provider's catalogue to the models the
// classifier role may pick on the models path. It is a UX filter, not a
// security boundary: run.Prepare remains the fail-closed gate on actually
// using a model.
func (a *App) classifierCatalogFor(providerName string, catalog []models.Model) []models.Model {
	switch providerName {
	case "huggingface":
		// The five curated BERT classifier ids are seeded first so the picker
		// is never empty (huggingface has no static chat catalogue), then any
		// matching entries the live catalogue happens to return. Each seeded
		// model carries its efficacy/benefit blurb for the picker's right
		// column.
		out := make([]models.Model, 0, len(mlclassify.ClassifierModelIDs()))
		for _, id := range mlclassify.ClassifierModelIDs() {
			label, _ := mlclassify.BlurbFor(id)
			out = append(out, models.Model{ID: id, Label: label})
		}
		for _, m := range catalog {
			if mlclassify.IsKnownClassifierModel(m.ID) && indexOfModel(out, m.ID) < 0 {
				out = append(out, m)
			}
		}
		return out
	case "openrouter":
		// Jev is a Decisions API model, not a chat model, so it never appears in
		// the live chat model list. Seed the known Jev model id so the
		// classifier picker always offers it, then keep any additional
		// typesafe/jev* ids the catalogue happens to return.
		out := []models.Model{{ID: jev.DefaultModel, Label: "tool-call gatekeeper · probability verdicts"}}
		for _, m := range catalog {
			if jev.IsDecisionsModel("openrouter", m.ID) && m.ID != jev.DefaultModel {
				out = append(out, m)
			}
		}
		return out
	default:
		// Custom providers, llama-server and ollama are broad-model
		// providers: every model stays selectable and the picker shows the
		// classifier-specific warning instead of filtering.
		return catalog
	}
}

// classifierProviderNeedsWarning reports whether the classifier model picker
// must show the broad-model warning for a provider: custom profiles and the
// built-in local servers can serve any model, so the user must choose a
// classifier-appropriate one themselves.
func (a *App) classifierProviderNeedsWarning(name string) bool {
	switch name {
	case "llama-server", "ollama":
		return true
	}
	return name != "" && !provider.Builtin(name)
}

func (a *App) handleModelKey(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.modelState.pickingProvider {
		return a.handleProviderPickerKey(m)
	}
	if a.modelState.picking {
		return a.handleModelPickerKey(m)
	}
	if cmd, ok := a.modelTestKey(m.String()); ok {
		return a, cmd
	}
	rows := a.modelRows()
	a.modelState.rows = rows
	if a.modelState.selected >= len(rows) {
		a.modelState.selected = max(len(rows)-1, 0)
	}

	if a.modelState.showLog {
		switch m.String() {
		case "esc", "d", "q":
			a.modelState.showLog = false
		}
		return a, nil
	}

	// The cursor moves inside the selected role; ←→ change role.
	lo, hi := modelRoleRange(rows, safeRow(rows, a.modelState.selected).role)

	switch m.String() {
	case "esc":
		a.pop()
		return a, nil
	case "up", "k":
		if a.modelState.selected > lo {
			a.modelState.selected--
		}
		return a, nil
	case "down", "j":
		if a.modelState.selected < hi {
			a.modelState.selected++
		}
		return a, nil
	case "left", "h":
		a.moveModelRole(rows, -1)
		return a, nil
	case "right", "l":
		a.moveModelRole(rows, 1)
		return a, nil
	case "d":
		if a.modelTest != nil {
			a.modelState.showLog = true
		}
		return a, nil
	case "p":
		return a, a.push(viewProviders)
	case "s":
		return a, a.cycleScope()
	case "c", "x":
		return a, a.unsetModelRow()
	case " ", "enter":
		return a, a.changeModelRow()
	case "tab":
		// Tab cycles the model mode between routed and defined from anywhere on
		// the screen, updating the footer's router chip to match.
		return a, a.cycleRoutingKind(routingKindOptions)
	}
	return a, nil
}

// moveModelRole moves the cursor to the previous or next role, wrapping at the
// ends, and lands on the row it last held there (else the role's first row).
func (a *App) moveModelRole(rows []modelRow, dir int) {
	order := modelRoleOrder(rows)
	if len(order) == 0 {
		return
	}
	cur := safeRow(rows, a.modelState.selected).role
	if a.modelState.roleLast == nil {
		a.modelState.roleLast = map[modelRole]int{}
	}
	a.modelState.roleLast[cur] = a.modelState.selected
	next := order[(indexOfRole(order, cur)+dir+len(order))%len(order)]
	lo, hi := modelRoleRange(rows, next)
	sel := lo
	if last, ok := a.modelState.roleLast[next]; ok && last >= lo && last <= hi {
		sel = last
	}
	a.modelState.selected = sel
	a.modelState.fieldScroll = 0
}

func indexOfRole(list []modelRole, r modelRole) int {
	for i, v := range list {
		if v == r {
			return i
		}
	}
	return 0
}

func (a *App) handleModelPickerKey(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.modelState.filtering {
		switch m.Type {
		case tea.KeyEsc:
			a.modelState.filtering = false
			a.modelState.filter = ""
			a.modelState.modelIdx = 0
			a.modelState.scroll = 0
		case tea.KeyEnter:
			a.modelState.filtering = false
		case tea.KeyRunes:
			a.modelState.filter += string(m.Runes)
			a.modelState.modelIdx = 0
			a.modelState.scroll = 0
		case tea.KeySpace:
			a.modelState.filter += " "
			a.modelState.modelIdx = 0
			a.modelState.scroll = 0
		case tea.KeyBackspace:
			a.modelState.filter = trimLastRune(a.modelState.filter)
			a.modelState.modelIdx = 0
			a.modelState.scroll = 0
		}
		return a, nil
	}

	_, catalog := a.modelPickerCatalog()
	switch m.String() {
	case "esc":
		a.modelState.picking = false
		a.modelState.filter = ""
		delete(a.modelState.pendingProvider, a.modelState.pickingRole)
		return a, nil
	case "/":
		a.modelState.filtering = true
		return a, nil
	case "up", "k":
		if a.modelState.modelIdx > 0 {
			a.modelState.modelIdx--
		} else if len(catalog) > 0 {
			a.modelState.modelIdx = len(catalog) - 1
		}
		return a, nil
	case "down", "j":
		if len(catalog) > 0 && a.modelState.modelIdx < len(catalog)-1 {
			a.modelState.modelIdx++
		} else {
			a.modelState.modelIdx = 0
		}
		return a, nil
	case " ", "enter":
		if len(catalog) == 0 {
			a.modelState.picking = false
			return a, nil
		}
		id := catalog[clampIdx(a.modelState.modelIdx, len(catalog))].ID
		a.modelState.picking = false
		a.modelState.filter = ""
		role := a.modelState.pickingRole
		prov := a.pickerProvider(role)
		_, cycled := a.modelState.pendingProvider[role]
		delete(a.modelState.pendingProvider, role)
		// Every pick is tested before it is written (stage*).
		switch role {
		case roleAgent:
			return a, a.stageAgent("model", prov, id,
				func(s *config.Settings) {
					if cycled {
						s.Provider = prov
					}
					s.Model = id
				},
				func() { a.cfg.Provider, a.cfg.Model = prov, id })
		case roleCode:
			return a, a.setCodePick(prov, id)
		case roleFast:
			return a, a.stageRouting(roleFast, "model", "fast = "+prov+" · "+id, func(r *config.RoutingSettings) {
				t := config.RoutingTarget{Model: id}
				if cycled {
					t.Provider = prov
				} else if r.Fast != nil {
					t.Provider = r.Fast.Provider
				}
				r.Fast = &t
			})
		case roleClassifier:
			// The provider is written only when one was chosen here or is
			// already set; a model picked on the inherited main provider
			// keeps the provider inherited, as before.
			explicit := cycled || (a.settings.Classifier != nil && a.settings.Classifier.Provider != "")
			return a, a.stageClassifier("model", "classifier = "+prov+" · "+id, func(c *config.ClassifierSettings) {
				if explicit {
					c.Provider = prov
				}
				c.Model = id
			})
		case roleRouting:
			useCase := a.modelState.routingUseCase
			return a, a.stageRouting(roleRouting, "route:"+useCase, "route "+useCase+" = "+prov+" · "+id, func(r *config.RoutingSettings) {
				t := r.UseCases[useCase]
				if cycled {
					t.Provider = prov
				}
				t.Model = id
				r.UseCases[useCase] = t
			})
		}
	}
	return a, nil
}

// pickerProvider is the provider a role's model picker lists: a provider the
// user just cycled to (pending until a model is picked and tested), else the
// role's current provider.
func (a *App) pickerProvider(role modelRole) string {
	if p, ok := a.modelState.pendingProvider[role]; ok {
		return p
	}
	switch role {
	case roleAgent:
		if a.cfg.Provider == "" {
			if providers := a.modelProviders(); len(providers) > 0 {
				return providers[0]
			}
		}
		return a.cfg.Provider
	case roleFast:
		return a.fastProvider()
	case roleCode:
		return a.codeProvider()
	case roleClassifier:
		return a.classifierProvider()
	case roleRouting:
		name, _ := a.routingUseCaseTarget(a.modelState.routingUseCase)
		if name == "" {
			name = a.cfg.Provider
		}
		return name
	}
	return ""
}

// setPendingProvider records a provider cycled to but not yet saved.
func (a *App) setPendingProvider(role modelRole, name string) {
	if a.modelState.pendingProvider == nil {
		a.modelState.pendingProvider = map[modelRole]string{}
	}
	a.modelState.pendingProvider[role] = name
}

// cycleScope advances the storage scope for the selected role. It reads the
// role's own scope options, never the selected row's options: the row is
// whatever the cursor happens to be on (provider, model, effort, …), and its
// opts are provider names or effort chips, not scopes. Using them here let a
// press of `s` on the provider row write a provider name into the scope field.
func (a *App) cycleScope() tea.Cmd {
	row := safeRow(a.modelState.rows, a.modelState.selected)
	var opts []string
	var cur string
	switch row.role {
	case roleAgent:
		opts = agentScopeOptions
		cur = a.modelState.agentScope
	case roleClassifier:
		opts = classifierScopeOptions
		cur = a.modelState.classifierScope
	case roleRouting, roleFast, roleCode:
		opts = classifierScopeOptions
		cur = a.modelState.routingScope
	default:
		// The posture group always saves to the per-project preferences.
		return nil
	}
	next := opts[(indexOfString(opts, cur)+1)%len(opts)]
	switch row.role {
	case roleAgent:
		a.modelState.agentScope = next
	case roleClassifier:
		a.modelState.classifierScope = next
	case roleRouting, roleFast, roleCode:
		a.modelState.routingScope = next
	}
	return nil
}

func (a *App) changeModelRow() tea.Cmd {
	row := safeRow(a.modelState.rows, a.modelState.selected)
	if row.disabled {
		return nil
	}
	if row.role == roleMCP {
		return a.changeMCPRow(row.key)
	}
	if row.role == roleCode {
		switch row.key {
		case "use":
			return a.cycleCodeUse(row.opts)
		case "provider":
			return a.openProviderPicker(roleCode, row.opts, a.codeProvider())
		case "model":
			return a.openCodeModelPicker()
		}
		return nil
	}
	if row.role == roleFast {
		switch row.key {
		case "provider":
			return a.openProviderPicker(roleFast, row.opts, a.fastProvider())
		case "model":
			return a.openFastModelPicker()
		}
		return nil
	}
	if row.key == "tier" {
		return a.cycleClassifierTier(row.opts)
	}
	switch row.key {
	case "kind":
		if row.role == roleRouting {
			return a.cycleRoutingKind(row.opts)
		}
		return a.cycleClassifierKind(row.opts)
	case "phase1":
		return a.cycleClassifierPhase(1, row.opts)
	case "phase2":
		return a.cycleClassifierPhase(2, row.opts)
	case "phase1-threshold":
		return a.cycleClassifierPhaseThreshold(1, row.opts)
	case "phase2-threshold":
		return a.cycleClassifierPhaseThreshold(2, row.opts)
	case "provider":
		if row.role == roleAgent {
			return a.openProviderPicker(roleAgent, row.opts, a.cfg.Provider)
		}
		cur := ""
		if cls := a.settings.Classifier; cls != nil {
			cur = cls.Provider
		}
		opts := row.opts
		if !run.IsDecisionKind(a.classifierKind()) {
			// Inheriting the main model is a chat choice; a decision backend has
			// no main model to inherit.
			opts = append([]string{""}, opts...)
		}
		return a.openProviderPicker(roleClassifier, opts, cur)
	case "model":
		if row.role == roleAgent {
			return a.openAgentModelPicker()
		}
		return a.openClassifierModelPicker()
	case "effort":
		if row.role == roleAgent {
			return a.cycleAgentEffort(row.opts)
		}
		return a.cycleClassifierEffort(row.opts)
	case "reasoning":
		if row.role == roleAgent {
			return a.toggleAgentReasoning()
		}
		return a.toggleClassifierReasoning()
	case "caveman":
		return a.toggleCaveman()
	case "guardrails":
		return a.toggleGuardrails()
	case "ask":
		return a.toggleAsk()
	case "firewall":
		return a.toggleFirewall()
	}
	if strings.HasPrefix(row.key, "route:") {
		return a.changeRoutingUseCase(strings.TrimPrefix(row.key, "route:"))
	}
	return nil
}

func (a *App) unsetModelRow() tea.Cmd {
	row := safeRow(a.modelState.rows, a.modelState.selected)
	switch row.role {
	case roleAgent:
		switch row.key {
		case "model":
			return a.mutateAgent(func(s *config.Settings) { s.Model = "" }, func() { a.cfg.Model = "" })
		case "effort":
			return a.mutateAgent(func(s *config.Settings) { s.Effort = "" }, func() {
				a.cfg.Effort = ""
				a.settings.Effort = ""
			})
		case "provider":
			return a.mutateAgent(func(s *config.Settings) {
				s.Provider = ""
				s.Model = ""
				s.Effort = ""
			}, func() {
				a.cfg.Provider = ""
				a.cfg.Model = ""
				a.cfg.Effort = ""
				a.settings.Effort = ""
			})
		case "reasoning":
			return a.mutateAgent(func(s *config.Settings) { s.Effort = "" }, func() {
				a.cfg.Effort = ""
				a.settings.Effort = ""
			})
		}
	case roleMCP:
		return a.unsetMCPRow(row.key)
	case rolePosture:
		switch row.key {
		case "caveman":
			return a.clearCaveman()
		case "guardrails":
			return a.clearGuardrails()
		case "ask":
			return a.clearAsk()
		case "firewall":
			return a.clearFirewall()
		}
	case roleFast:
		return a.unsetFastRow(row.key)
	case roleCode:
		return a.unsetCodeRow()
	case roleClassifier:
		return a.unsetClassifierRow(row.key)
	case roleRouting:
		if strings.HasPrefix(row.key, "route:") {
			return a.unsetRoutingUseCase(strings.TrimPrefix(row.key, "route:"))
		}
	}
	return nil
}

// cycleClassifierKind toggles the classifier stack between llm and models.
func (a *App) cycleClassifierKind(opts []string) tea.Cmd {
	if len(opts) == 0 {
		return nil
	}
	from := a.classifierKind()
	cur := from
	if a.modelState.kindTriedFrom == from && a.modelState.kindTried != "" {
		// The last press did not save (its test failed): move on from the
		// kind it tried, not from the saved one.
		cur = a.modelState.kindTried
	}
	next := opts[(indexOfString(opts, cur)+1)%len(opts)]
	a.modelState.kindTried, a.modelState.kindTriedFrom = next, from
	return a.stageClassifier("kind", "classifier.kind = "+next, func(c *config.ClassifierSettings) {
		c.Kind = next
		decision := a.classifierSelectsDecision(c)
		fits := decision && run.ClassifierKind(c) == next
		switch {
		case next == run.ClassifierKindOpenRouterDecisions && !fits:
			// A decision kind needs a decision backend: start on OpenRouter's,
			// the one most people have a key for. The provider row moves it.
			c.Provider, c.Model = "openrouter", jev.DefaultModel
		case next == run.ClassifierKindSystemOne && !fits:
			// Clef on Workers AI first when Cloudflare is configured (the
			// fastest backend), then Strands Decider-2B on this machine when
			// it is detected, then TypeSafe's hosted API.
			switch {
			case a.cloudflareClefReady(decisions.CloudflareWorkersAIProvider):
				c.Provider, c.Model = decisions.CloudflareWorkersAIProvider, decisions.ClefModels[0].ID
			case a.cloudflareClefReady(decisions.CloudflareGatewayProvider):
				c.Provider, c.Model = decisions.CloudflareGatewayProvider, decisions.ClefModels[0].ID
			case a.tev1Ready(decisions.TogetherProvider):
				c.Provider, c.Model = decisions.TogetherProvider, decisions.Tev1HostedModel
			case a.deciderDetected():
				c.Provider, c.Model = decisions.DeciderProvider, decisions.Decider2B.ID
			default:
				c.Provider, c.Model = decisions.TypeSafeProvider, decisions.TypeSafeDefaultModel
			}
		case !run.IsDecisionKind(next) && decision:
			// A decision backend cannot chat, so leaving a decision kind hands
			// the guard back to the main model instead of keeping a selection
			// the new kind cannot use.
			c.Provider, c.Model = "", ""
		}
	})
}

// classifierSelectsDecision reports whether a classifier selection names a Jev
// decision backend: the local decision model, a self-hosted Jev profile, or
// OpenRouter's Jev model.
func (a *App) classifierSelectsDecision(c *config.ClassifierSettings) bool {
	return c != nil && (a.providerIsDecisions(c.Provider) || jev.IsDecisionsModel(c.Provider, c.Model) || decisions.IsHostedClef(c.Provider, c.Model) ||
		decisions.IsHostedTev1(c.Provider, c.Model) || decisions.IsOllamaTev1(c.Provider, c.Model))
}

// cycleClassifierPhase advances one phase gate's source through the choices the
// row offered. The value committed is a source token ("embedded",
// "huggingface", or "disabled" for phase 2).
func (a *App) cycleClassifierPhase(phase int, opts []string) tea.Cmd {
	if len(opts) == 0 {
		return nil
	}
	cur := a.classifierPhaseSource(phase)
	next := opts[(indexOfString(opts, cur)+1)%len(opts)]
	return a.stageClassifier(fmt.Sprintf("phase%d", phase), fmt.Sprintf("phase %d = %s", phase, next), func(c *config.ClassifierSettings) {
		if phase == 1 {
			c.Phase1.Source = next
		} else {
			c.Phase2.Source = next
		}
	})
}

// cycleClassifierPhaseThreshold advances one phase gate's attack threshold
// through the choices the threshold row offered.
func (a *App) cycleClassifierPhaseThreshold(phase int, opts []string) tea.Cmd {
	if len(opts) == 0 {
		return nil
	}
	cur := a.classifierPhaseThresholdValue(phase)
	next := opts[(indexOfString(opts, cur)+1)%len(opts)]
	val, err := strconv.ParseFloat(next, 64)
	if err != nil {
		return nil
	}
	return a.mutateClassifier(func(c *config.ClassifierSettings) {
		if phase == 1 {
			c.Phase1.Threshold = val
		} else {
			c.Phase2.Threshold = val
		}
	})
}

// applyModelProvider commits a provider/model/effort to the running session
// without touching settings files (the picker's "session" scope). It is the
// shared tail of the model picker and resume restore so the two cannot drift.
func (a *App) applyModelProvider(provider, model, effort string) tea.Cmd {
	a.cfg.Provider = provider
	a.cfg.Model = model
	if effort != "" {
		a.settings.Effort = effort
	}
	return a.refreshProvider()
}

func modelEfforts(catalog []models.Model, midx int) []string {
	if len(catalog) == 0 {
		return nil
	}
	midx = clampIdx(midx, len(catalog))
	return catalog[midx].Efforts
}

func clampIdx(idx, n int) int {
	if n <= 0 {
		return 0
	}
	if idx < 0 || idx >= n {
		return 0
	}
	return idx
}

func indexOfString(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func indexOfModel(list []models.Model, id string) int {
	for i, m := range list {
		if m.ID == id {
			return i
		}
	}
	return -1
}

// trimLastRune removes the final UTF-8 rune from s, leaving s untouched when
// it is empty. Used by the filter box's backspace.
func trimLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(r[:len(r)-1])
}

// reasoningEffort reports whether an effort string means reasoning is on.
// ResolveClassifier treats both "" and "none" as off.
func reasoningEffort(effort string) bool {
	e := strings.ToLower(strings.TrimSpace(effort))
	return e != "" && e != "none"
}

// classifierProvider is the provider the classifier actually uses: its own
// when set, the main one otherwise.
func (a *App) classifierProvider() string {
	if cls := a.settings.Classifier; cls != nil && cls.Provider != "" {
		return cls.Provider
	}
	return a.cfg.Provider
}

// classifierModel is the model the classifier actually uses.
func (a *App) classifierModel() string {
	if cls := a.settings.Classifier; cls != nil && cls.Model != "" {
		return cls.Model
	}
	return a.cfg.Model
}

// classifierKind resolves the effective classifier stack kind.
func (a *App) classifierKind() string {
	return run.ClassifierKind(a.settings.Classifier)
}

// resolvedClassifierPhase returns the effective phase model config using the
// same resolution the pipeline uses (run.ResolveSecurityClassifier), never a
// parallel guess.
func (a *App) resolvedClassifierPhase(phase int) *mlclassify.ModelConfig {
	sc := a.resolvedSecurityClassifier()
	if phase == 1 {
		return sc.Phase1
	}
	return sc.Phase2
}

// resolvedSecurityClassifier returns the effective security classifier config
// for the current settings, using the same resolution the pipeline uses.
func (a *App) resolvedSecurityClassifier() run.SecurityClassifierConfig {
	return run.ResolveSecurityClassifier(a.settings.Classifier)
}

// mlPhase maps the /model row's int phase to the mlclassify.Phase the
// threshold helpers need.
func mlPhase(phase int) mlclassify.Phase {
	if phase == 2 {
		return mlclassify.Phase2
	}
	return mlclassify.Phase1
}

// classifierPhaseRow builds the status/selector row for one local phase gate.
// Embedded phase 1 is locked (the binary choice cannot be overridden); remote
// phases are selectable so the source can cycle; a phase with no usable model
// reports why it is off.
func (a *App) classifierPhaseRow(phase int) settingsRow {
	key, label := "phase1", "phase 1"
	if phase == 2 {
		key, label = "phase2", "phase 2"
	}

	mc := a.resolvedClassifierPhase(phase)
	if mc == nil {
		if phase == 1 {
			// A no-classifier binary with no explicit phase model: this build
			// embeds none, and a HuggingFace token is not enough (HF serverless
			// inference cannot serve the known saturation model), so the row
			// names the ways out instead of a key.
			return settingsRow{key: key, label: label, kind: "text",
				value: "off — no model in this build; the LLM sentinel classifies (just build-bert or set phase1.model)", disabled: true}
		}
		// An explicit turn-off keeps its selector below, so a remote gate is
		// still one choice away.
		if cls := a.settings.Classifier; a.resolvedSecurityClassifier().Fallback != "" && (cls == nil || cls.Phase2.Source != "disabled") {
			return settingsRow{key: key, label: label, kind: "text",
				value: "deferred to the LLM sentinel", disabled: true}
		}
		if a.resolvedSecurityClassifier().Phase2Deferred {
			return settingsRow{key: key, label: label, kind: "text",
				value: "deferred to phase 3", disabled: true}
		}
		return settingsRow{key: key, label: label, kind: "choose",
			opts: a.classifierPhaseOpts(phase), value: "disabled"}
	}

	// Phase 1 is always on when embedded and is not cyclable. Phase 2 stays
	// cyclable even when its embedded model is resolved, so the jailbreak gate
	// can still be turned back off from the TUI.
	if mc.Source == mlclassify.SourceEmbedded && phase == 1 {
		return settingsRow{key: key, label: label, kind: "text", value: mc.ID, disabled: true}
	}
	if mc.Source == mlclassify.SourceEmbedded {
		return settingsRow{key: key, label: label, kind: "choose",
			opts: a.classifierPhaseOpts(phase), value: mc.ID + " (embedded)"}
	}
	return settingsRow{key: key, label: label, kind: "choose",
		opts: a.classifierPhaseOpts(phase), value: mc.ID + " via huggingface"}
}

// classifierPhaseThresholdRow builds the user-adjustable threshold row for one
// phase gate. It is hidden (disabled) when the phase has no model.
func (a *App) classifierPhaseThresholdRow(phase int) settingsRow {
	// The label is indented under its phase row, which already names the
	// phase, so it stays inside the label column.
	key, label := "phase1-threshold", "  threshold"
	if phase == 2 {
		key = "phase2-threshold"
	}
	mc := a.resolvedClassifierPhase(phase)
	if mc == nil {
		return settingsRow{key: key, label: label, kind: "text", value: "—", disabled: true}
	}
	return settingsRow{key: key, label: label, kind: "choose",
		opts: classifierThresholdOptions, value: fmt.Sprintf("%.2f", mc.ThresholdOr(mlPhase(phase)))}
}

// classifierPhaseThresholdValue returns the effective threshold for one phase
// formatted the same way the threshold row renders it, so cycling can find the
// current value in the options list.
func (a *App) classifierPhaseThresholdValue(phase int) string {
	mc := a.resolvedClassifierPhase(phase)
	if mc == nil {
		return ""
	}
	return fmt.Sprintf("%.2f", mc.ThresholdOr(mlPhase(phase)))
}

// classifierPhaseSource returns the effective source token for one phase, for
// the source cycle to advance from.
func (a *App) classifierPhaseSource(phase int) string {
	mc := a.resolvedClassifierPhase(phase)
	if mc == nil {
		if phase == 2 {
			return "disabled"
		}
		return ""
	}
	return string(mc.Source)
}

// classifierPhaseOpts returns the source choices a phase row cycles through.
func (a *App) classifierPhaseOpts(phase int) []string {
	if phase == 1 {
		return []string{"huggingface"}
	}
	var opts []string
	if _, ok := mlclassify.EmbeddedPhase2(); ok {
		opts = append(opts, "embedded")
	}
	if a.hfToken() != "" {
		opts = append(opts, "huggingface")
	}
	// "disabled" appears only when the gate is currently on, so it is a
	// turn-off stop rather than a state the deferred/off row can reach.
	if a.resolvedClassifierPhase(2) != nil {
		opts = append(opts, "disabled")
	}
	return opts
}

// classifierPhase3Row builds the derived phase-3 status row. Phase 3 is not
// separately editable: it is on iff the classifier provider and model rows are
// both explicitly set, and this row makes that consequence visible. When the
// jailbreak gate is deferred, phase 3 also covers JAILBREAK.
func (a *App) classifierPhase3Row() settingsRow {
	cls := a.settings.Classifier
	sc := a.resolvedSecurityClassifier()
	value := "off: set both classifier provider and model, or clear both to inherit the main model"
	if sc.Phase3On || sc.Fallback != "" {
		scope := "injection + extraction"
		switch {
		case sc.Fallback != "":
			// No phase model: the full LLM sentinel covers every category.
			scope = "every category (LLM sentinel)"
		case sc.Phase2Deferred:
			scope = "injection + jailbreak + extraction"
		}
		if cls != nil && cls.Provider != "" && cls.Model != "" {
			value = scope + " · " + a.providerDisplayLabel(cls.Provider) + "/" + cls.Model
		} else {
			value = scope + " · main: " + a.providerDisplayLabel(a.cfg.Provider) + "/" + a.cfg.Model
		}
	}
	return settingsRow{key: "phase3", label: "phase 3", kind: "text", value: value, disabled: true}
}

// classifierProviders are the providers the classifier page may offer for the
// current kind. The decision kinds offer only decision backends:
// openrouter-decisions offers OpenRouter (always, since a missing key is
// reported by the test with a way out, not hidden) and the local decision
// model; systemone offers hosted Clef and Tev1 (together with a key, ollama
// with a Tev1 tag) when their providers are set up, then TypeSafe, Strands
// Decider-2B on this machine (first of those when it is detected) and every
// provider profile of kind systemone. The
// other kinds offer
// chat providers: custom profiles, the built-in local servers, openrouter when
// it is configured, and huggingface when a token is configured. Other
// built-ins (openai, anthropic, …) are general-chat providers and are not
// classifier-capable, so they never appear for this role. A decision backend
// is never a chat provider, so kind llm never offers one; kind models keeps
// offering the local decision model, which selecting tests and, after
// confirmation, downloads.
func (a *App) classifierProviders() []string {
	kind := a.classifierKind()
	if kind == run.ClassifierKindOpenRouterDecisions {
		return []string{"openrouter", decisions.LocalProvider}
	}
	if kind == run.ClassifierKindSystemOne {
		// Clef on Workers AI leads when Cloudflare is configured (directly,
		// then through AI Gateway). Strands Decider-2B on this machine comes
		// next when it is detected; it is always offered, and its test says
		// how to install it.
		var out []string
		for _, cf := range []string{decisions.CloudflareWorkersAIProvider, decisions.CloudflareGatewayProvider} {
			if a.cloudflareClefReady(cf) {
				out = append(out, cf)
			}
		}
		// Tev1 follows: on Together when it has a key, on Ollama when it has
		// pulled a Tev1 tag.
		for _, p := range []string{decisions.TogetherProvider, decisions.OllamaProvider} {
			if a.tev1Ready(p) {
				out = append(out, p)
			}
		}
		if a.deciderDetected() {
			out = append(out, decisions.DeciderProvider, decisions.TypeSafeProvider)
		} else {
			out = append(out, decisions.TypeSafeProvider, decisions.DeciderProvider)
		}
		for _, name := range a.providerNames() {
			if a.providerIsDecisions(name) && name != decisions.LocalProvider && name != decisions.TypeSafeProvider && name != decisions.DeciderProvider {
				out = append(out, name)
			}
		}
		return out
	}
	allowed := func(name string) bool {
		if kind == "llm" && a.providerIsDecisions(name) {
			return false
		}
		switch name {
		case "huggingface":
			return a.hfToken() != ""
		case "openrouter":
			return a.classifierOpenRouterAvailable()
		case "llama-server", "ollama":
			return true
		default:
			return !provider.Builtin(name) // custom profiles only
		}
	}
	var out []string
	for _, name := range a.providerNames() {
		if allowed(name) {
			out = append(out, name)
		}
	}
	if kind == "llm" {
		return out
	}
	return append(out, decisions.LocalProvider)
}

// classifierOpenRouterAvailable reports whether openrouter is offered to the
// classifier role. It needs only that the provider is configured: the model
// picker filters to typesafe/jev* when it is selected. Requiring the Jev model
// to already be in the (not-yet-fetched) catalogue would make the provider
// unreachable — the live fetch that surfaces typesafe/jev only happens after
// openrouter is chosen.
func (a *App) classifierOpenRouterAvailable() bool {
	return a.providerConfigured("openrouter")
}

// providerConfigured reports whether a provider's credentials resolve through
// the resolver, falling back to the environment source when no resolver is
// set (the non-interactive construction path and most tests).
func (a *App) providerConfigured(name string) bool {
	if a.resolver != nil {
		return a.resolver.Configured(name)
	}
	_, status := run.Prepare("", name, run.CredentialSource(run.EnvSource(os.Getenv)))
	return status.Configured
}

// classifierEffortOpts returns the effort chips for the classifier's model.
func (a *App) classifierEffortOpts() []string {
	catalog := a.catalogFor(a.classifierProvider())
	if efforts := modelEfforts(catalog, indexOfModel(catalog, a.classifierModel())); len(efforts) > 0 {
		return efforts
	}
	return defaultModelEfforts
}

// agentEffortOpts returns the effort chips for the agent's model.
func (a *App) agentEffortOpts() []string {
	catalog := a.catalogFor(a.cfg.Provider)
	if efforts := modelEfforts(catalog, indexOfModel(catalog, a.cfg.Model)); len(efforts) > 0 {
		return efforts
	}
	return defaultModelEfforts
}

func (a *App) openAgentModelPicker() tea.Cmd {
	a.modelState.picking = true
	a.modelState.pickingRole = roleAgent
	name := a.pickerProvider(roleAgent)
	a.modelState.filter = ""
	a.modelState.filtering = false
	a.modelState.scroll = 0
	a.modelState.modelIdx = 0
	if _, pending := a.modelState.pendingProvider[roleAgent]; !pending {
		a.modelState.modelIdx = indexOfModel(a.catalogFor(name), a.cfg.Model)
	}
	return a.fetchCatalogCmd(name)
}

func (a *App) openClassifierModelPicker() tea.Cmd {
	name := a.pickerProvider(roleClassifier)
	a.modelState.picking = true
	a.modelState.pickingRole = roleClassifier
	a.modelState.filter = ""
	a.modelState.filtering = false
	a.modelState.scroll = 0
	a.modelState.modelIdx = indexOfModel(a.catalogFor(name), a.classifierModel())
	return a.fetchCatalogCmd(name)
}

func (a *App) cycleAgentEffort(opts []string) tea.Cmd {
	if len(opts) == 0 {
		return nil
	}
	cur := a.cfg.Effort
	next := opts[(indexOfString(opts, cur)+1)%len(opts)]
	return a.mutateAgent(func(s *config.Settings) { s.Effort = next }, func() {
		a.cfg.Effort = next
		a.settings.Effort = next
	})
}

// selectClassifierProvider applies the provider chosen in the provider
// picker; "" means inherit the main model.
func (a *App) selectClassifierProvider(next string) tea.Cmd {
	if next == "" {
		// Back to inheriting the main model: test it as the classifier.
		delete(a.modelState.pendingProvider, roleClassifier)
		return a.stageClassifier("provider", "classifier = main model", func(c *config.ClassifierSettings) {
			c.Provider = ""
			c.Model = ""
		})
	}
	if a.providerIsDecisions(next) {
		// A decision provider needs a model choice (and maybe a download):
		// open the picker on it; the pick is tested and saved together.
		a.setPendingProvider(roleClassifier, next)
		return a.openClassifierModelPicker()
	}
	delete(a.modelState.pendingProvider, roleClassifier)
	if a.classifierKind() == run.ClassifierKindOpenRouterDecisions && next == "openrouter" {
		// OpenRouter serves Jev through its Decisions API: the model is not a
		// separate choice, so it travels with the provider.
		return a.stageClassifier("provider", "classifier = openrouter · "+jev.DefaultModel, func(c *config.ClassifierSettings) {
			c.Provider = next
			c.Model = jev.DefaultModel
		})
	}
	return a.stageClassifier("provider", "classifier = "+next, func(c *config.ClassifierSettings) {
		c.Provider = next
		c.Model = ""
	})
}

func (a *App) cycleClassifierEffort(opts []string) tea.Cmd {
	if len(opts) == 0 {
		return nil
	}
	cur := ""
	if cls := a.settings.Classifier; cls != nil {
		cur = cls.Effort
	}
	next := opts[(indexOfString(opts, cur)+1)%len(opts)]
	a.modelState.classifierLastEffort = next
	return a.mutateClassifier(func(c *config.ClassifierSettings) { c.Effort = next })
}

// toggleClassifierReasoning drives the effort field: off stores "none", on
// restores the remembered chip.
func (a *App) toggleClassifierReasoning() tea.Cmd {
	cls := a.settings.Classifier
	if cls != nil && reasoningEffort(cls.Effort) {
		a.modelState.classifierLastEffort = cls.Effort
		return a.mutateClassifier(func(c *config.ClassifierSettings) { c.Effort = "none" })
	}
	restore := a.modelState.classifierLastEffort
	if !reasoningEffort(restore) {
		opts := a.classifierEffortOpts()
		restore = opts[0]
	}
	return a.mutateClassifier(func(c *config.ClassifierSettings) { c.Effort = restore })
}

// toggleAgentReasoning drives the main model's reasoning: off stores "none"
// (the single value that suppresses the reasoning hint), on restores the
// remembered effort, defaulting to the provider default ("").
func (a *App) toggleAgentReasoning() tea.Cmd {
	if a.settings.Effort != "none" {
		a.modelState.agentLastEffort = a.settings.Effort
		return a.mutateAgent(func(s *config.Settings) { s.Effort = "none" }, func() {
			a.cfg.Effort = "none"
			a.settings.Effort = "none"
		})
	}
	restore := a.modelState.agentLastEffort
	return a.mutateAgent(func(s *config.Settings) { s.Effort = restore }, func() {
		a.cfg.Effort = restore
		a.settings.Effort = restore
	})
}

// clearCaveman resets the caveman project preference, falling back to the
// settings-file value.
func (a *App) clearCaveman() tea.Cmd {
	if err := a.persistPref(func(p *config.ProjectPrefs) { p.Caveman = nil }); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	a.invalidateAgentSession()
	return nil
}

// clearGuardrails resets the guardrails project preference and override.
func (a *App) clearGuardrails() tea.Cmd {
	a.guardrailsOverride = nil
	if err := a.persistPref(func(p *config.ProjectPrefs) { p.Guardrails = nil }); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	a.invalidateAgentSession()
	a.syncPosture()
	return nil
}

// clearAsk resets the ask-permission project preference and override.
func (a *App) clearAsk() tea.Cmd {
	a.askOverride = nil
	if err := a.persistPref(func(p *config.ProjectPrefs) { p.AskPermission = nil }); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	a.invalidateAgentSession()
	a.syncPosture()
	return nil
}

// clearFirewall resets the firewall project preference and override, then
// re-resolves the gateway routing so the session stops routing through it.
func (a *App) clearFirewall() tea.Cmd {
	a.firewallOverride = nil
	if err := a.persistPref(func(p *config.ProjectPrefs) { p.FirewallEnabled = nil }); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	if a.resolver != nil {
		if cfg, err := a.resolveConfig(); err == nil {
			a.cfg = cfg
		}
	}
	a.refreshFooter()
	return nil
}

// cycleRoutingKind toggles the routing kind between defined and routed.
func (a *App) cycleRoutingKind(opts []string) tea.Cmd {
	cur := config.RoutingDefined
	if a.settings.Routing != nil && a.settings.Routing.Kind != "" {
		cur = a.settings.Routing.Kind
	}
	from := cur
	if a.modelState.routingKindTriedFrom == from && a.modelState.routingKindTried != "" {
		// The last press did not save (its test failed): move on from the
		// kind it tried.
		cur = a.modelState.routingKindTried
	}
	next := opts[(indexOfString(opts, cur)+1)%len(opts)]
	a.modelState.routingKindTried, a.modelState.routingKindTriedFrom = next, from
	return a.stageRouting(roleRouting, "kind", "routing.kind = "+next, func(r *config.RoutingSettings) { r.Kind = next })
}

// changeRoutingUseCase edits one use-case candidate: the first press assigns a
// provider (cycling the provider list, model inherited); once a provider is
// set, enter opens the model picker for it.
func (a *App) changeRoutingUseCase(useCase string) tea.Cmd {
	prov, _ := a.routingUseCaseTarget(useCase)
	if prov == "" {
		providers := a.modelProviders()
		if len(providers) == 0 {
			return nil
		}
		next := providers[0]
		if idx := indexOfString(providers, a.cfg.Provider); idx >= 0 {
			next = providers[(idx+1)%len(providers)]
		}
		return a.stageRouting(roleRouting, "route:"+useCase, "route "+useCase+" = "+next, func(r *config.RoutingSettings) {
			t := r.UseCases[useCase]
			t.Provider = next
			t.Model = ""
			r.UseCases[useCase] = t
		})
	}
	return a.openRoutingModelPicker(useCase)
}

// unsetRoutingUseCase removes one use-case candidate, so it inherits the main
// config again.
func (a *App) unsetRoutingUseCase(useCase string) tea.Cmd {
	return a.mutateRouting(func(r *config.RoutingSettings) {
		delete(r.UseCases, useCase)
	})
}

// openRoutingModelPicker opens the model picker for one use-case candidate.
func (a *App) openRoutingModelPicker(useCase string) tea.Cmd {
	prov, _ := a.routingUseCaseTarget(useCase)
	a.modelState.picking = true
	a.modelState.pickingRole = roleRouting
	a.modelState.routingUseCase = useCase
	a.modelState.filter = ""
	a.modelState.filtering = false
	a.modelState.scroll = 0
	a.modelState.modelIdx = indexOfModel(a.catalogFor(prov), "")
	return a.fetchCatalogCmd(prov)
}

// mutateRouting applies fn to the routing block in the page's scope, reloads
// the merged settings, and re-resolves the routing config.
func (a *App) mutateRouting(fn func(*config.RoutingSettings)) tea.Cmd {
	scope := a.modelState.routingScope
	if scope == "" {
		scope = "project"
	}
	cfgScope := config.ScopeProject
	if scope == "global" {
		cfgScope = config.ScopeGlobal
	}
	if err := config.Mutate(cfgScope, a.workdir, func(s *config.Settings) error {
		if s.Routing == nil {
			s.Routing = &config.RoutingSettings{}
		}
		if s.Routing.UseCases == nil {
			s.Routing.UseCases = map[string]config.RoutingTarget{}
		}
		fn(s.Routing)
		return nil
	}); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	if err := a.reloadSettings(); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	a.modelState.errorMsg = ""
	return a.refreshProvider()
}

// unsetClassifierRow clears one classifier field. Clearing provider/model drops
// the block.
func (a *App) unsetClassifierRow(key string) tea.Cmd {
	return a.mutateClassifier(func(c *config.ClassifierSettings) {
		switch key {
		case "kind":
			c.Kind = ""
		case "phase1":
			c.Phase1 = config.ClassifierPhaseSettings{}
		case "phase1-threshold":
			c.Phase1.Threshold = 0
		case "phase2":
			c.Phase2 = config.ClassifierPhaseSettings{}
		case "phase2-threshold":
			c.Phase2.Threshold = 0
		case "provider":
			c.Provider = ""
			c.Model = ""
		case "model":
			c.Model = ""
		case "reasoning", "effort":
			c.Effort = ""
		case "tier":
			c.Tier = ""
		}
	})
}

// mutateAgent applies a settings change according to the agent role scope.
// fn mutates the settings structure (written for global/project scope);
// sessionFn mirrors the change onto the running config. Every path ends in
// refreshProvider: a provider or model edit must re-resolve the base URL and
// API key, otherwise the session keeps sending to the previous provider's
// endpoint (an openrouter edit after a gateway provider kept routing to the
// gateway, and a llama-server edit kept routing its model id to the gateway).
func (a *App) mutateAgent(fn func(*config.Settings), sessionFn func()) tea.Cmd {
	scope := a.modelState.agentScope
	if scope == "" {
		scope = "session"
	}
	if scope == "session" {
		if sessionFn != nil {
			sessionFn()
		}
		a.state.Provider = a.cfg.Provider
		a.state.Model = a.cfg.Model
		a.state.Effort = a.settings.Effort
		a.state.LastMode = a.mode
		_ = config.SaveState(a.state)
		a.modelState.errorMsg = ""
		return a.refreshProvider()
	}
	cfgScope := config.ScopeProject
	if scope == "global" {
		cfgScope = config.ScopeGlobal
	}
	if err := config.Mutate(cfgScope, a.workdir, func(s *config.Settings) error {
		fn(s)
		return nil
	}); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	if err := a.reloadSettings(); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	// reloadSettings refreshes a.settings but not a.cfg; mirror the persisted
	// change onto the running config before re-resolving the wire settings.
	if sessionFn != nil {
		sessionFn()
	}
	a.modelState.errorMsg = ""
	return a.refreshProvider()
}

// mutateClassifier applies fn to the classifier block in the page's scope,
// reloads the merged settings, and reinstalls the live classifier.
func (a *App) mutateClassifier(fn func(*config.ClassifierSettings)) tea.Cmd {
	scope := a.modelState.classifierScope
	if scope == "" {
		scope = "project"
	}
	cfgScope := config.ScopeProject
	if scope == "global" {
		cfgScope = config.ScopeGlobal
	}
	if err := config.Mutate(cfgScope, a.workdir, func(s *config.Settings) error {
		if s.Classifier == nil {
			s.Classifier = &config.ClassifierSettings{}
		}
		fn(s.Classifier)
		return nil
	}); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	if err := a.reloadSettings(); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	return a.applyClassifierChange()
}

// applyClassifierChange re-resolves the classifier and reports a resolve
// failure on the page instead of silently falling back.
func (a *App) applyClassifierChange() tea.Cmd {
	src := run.CredentialSource(run.EnvSource(os.Getenv))
	if a.resolver != nil {
		src = a.resolver
	}
	if _, err := run.ResolveClassifier(a.cfg, a.settings.Classifier, src); err != nil {
		a.modelState.errorMsg = err.Error()
		return nil
	}
	a.modelState.errorMsg = ""
	return a.refreshProvider()
}

func humanizeBytes(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%d MiB", n/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%d KiB", n/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
