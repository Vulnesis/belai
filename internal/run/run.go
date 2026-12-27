// Package run implements the noninteractive prompt path: resolve a provider
// from environment variables the same way Pi Coding Agent does, run the Role
// Manager pipeline over the user prompt, and return the completion text.
package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vulnesis/belai/internal/brand"
	"github.com/vulnesis/belai/internal/budget"
	"github.com/vulnesis/belai/internal/calltrace"
	"github.com/vulnesis/belai/internal/clarify"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/decisions"
	"github.com/vulnesis/belai/internal/firewall"
	"github.com/vulnesis/belai/internal/httpclient"
	"github.com/vulnesis/belai/internal/kiroauth"
	"github.com/vulnesis/belai/internal/mlclassify"
	"github.com/vulnesis/belai/internal/models"
	"github.com/vulnesis/belai/internal/modes"
	"github.com/vulnesis/belai/internal/nonce"
	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/prompt"
	"github.com/vulnesis/belai/internal/proserules"
	"github.com/vulnesis/belai/internal/provider"
	"github.com/vulnesis/belai/internal/resilience"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/rolemanager/jev"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/transcript"
	"github.com/vulnesis/belai/internal/wire"
)

// Config is a resolved provider + model + credentials.
type Config struct {
	Provider string
	BaseURL  string
	APIKey   string
	Model    string
	Effort   string        // empty means provider default thinking level
	API      wire.Surface  // empty for built-ins; custom providers carry their surface
	Auth     provider.Auth // empty for built-ins; custom providers carry their auth style
	// Kind is the descriptor kind of a custom instance ("ollama",
	// "llama-server", "", or "openai-compatible"). Empty for built-ins.
	// Downstream consumers (modelfetch, availability) dispatch on it without
	// re-reading settings.
	Kind string
	// Vision is the provider profile's declaration that this model does or
	// does not accept image input. nil means decide from the model id.
	Vision *bool
	// ToolMethod is the session-stored tool calling method; ToolMethodNone
	// (zero) means detect. It is resolved once per session and carried on
	// every request so the model's method is not re-checked per turn.
	ToolMethod ToolMethod
	// MaxTokens overrides the completion cap. Zero means the surface default.
	// The classifier sets a bounded cap sized for its reply: a single sentinel
	// token for sentinel calls, or larger for structured-output calls.
	MaxTokens int
	// Classifier holds the resolved classifier config. When zero (no provider
	// and no model), NewClassifier derives it from this config with reasoning
	// off.
	Classifier ClassifierConfig
	// Security holds the resolved ML classifier-stack config (kind, phases,
	// phase-3 on/off). A Kind of "" or "llm" means the LLM sentinel path; the
	// ML stack only engages when Kind == "models".
	Security SecurityClassifierConfig
	// Routing holds the resolved model-routing config. Kind "defined" (zero)
	// routes every model call to this config; Kind "routed" routes each
	// role-manager use case through the Jev routing activity over Candidates.
	Routing RoutingConfig
	// Firewall is the AI Firewall route this config's calls take; nil for a
	// direct call. BaseURL (and, outside transparent mode, APIKey) already
	// carry the route's values.
	Firewall *firewall.Route
	// CacheTTL is the prompt-cache lifetime requested on every breakpoint of a
	// native Anthropic request: "1h", or empty for the provider's default of
	// five minutes (prompt_cache.ttl, docs/prompt-cache.md).
	CacheTTL string
	// KeepAlive, when set, remembers each main-turn request so an idle session
	// can refresh its cache. Only the interactive session sets it.
	KeepAlive *KeepAlive
	// Fallbacks are the models asked, in order, when this one fails over
	// (internal/modelhealth); each is a resolved config of its own.
	Fallbacks []Config
	// FallbackLatency is how long a model with a fallback after it may take
	// before the next is asked; 0 means modelhealth.DefaultLatency.
	FallbackLatency time.Duration
}

// ClassifierConfig is a provider/model/credentials tuple scoped to the
// security classifier. The classifier emits a single sentinel token, so its
// effort defaults to "none" (reasoning off) and its completion is capped.
type ClassifierConfig struct {
	Provider string
	BaseURL  string
	APIKey   string
	Model    string
	Effort   string
	API      wire.Surface
	Auth     provider.Auth
	// Kind is the provider profile's kind. A keleustes-broker relay provider
	// is rebuilt from it, so a copy that drops it cannot reach the model.
	Kind      string
	MaxTokens int
	Chunk     ChunkConfig
	// Tier is classifier.tier; Explicit is true when classifier.provider or
	// classifier.model was set, which outranks the tier. See GuardConfig.
	Tier     string
	Explicit bool
	// Firewall is the AI Firewall route the classifier's calls take.
	Firewall *firewall.Route
	// Decisions is the local or self-hosted decision backend named by
	// classifier.provider. When set, Provider/Model stay the main chat model:
	// it is the fallback the decision checks hand off to.
	Decisions DecisionsConfig
	// CodeScanFull is classifier.code_scan "full": the security classifier
	// reads whole code files, not only their comments.
	CodeScanFull bool
	// Fallbacks are classifier.fallbacks resolved: decision models extend a
	// decision classifier's list, chat models an llm classifier's.
	Fallbacks       []Config
	FallbackLatency time.Duration
}

// SecurityClassifierConfig is the resolved ML classifier-stack config. It is
// separate from ClassifierConfig because the LLM classifier that serves mode
// select, goal contract, clarify, plan eval, goal eval and compaction keeps
// its today behaviour (inherit the main model), while the ML stack is
// fail-closed: no inheritance, and phase 3 only when a classifier provider
// and model are both explicitly set.
type SecurityClassifierConfig struct {
	// Kind is "llm", "models", "openrouter-decisions" or "systemone".
	Kind string
	// Phase1 and Phase2 configure the two local gates; nil disables that gate.
	Phase1 *mlclassify.ModelConfig
	Phase2 *mlclassify.ModelConfig
	// Phase2Deferred reports that the jailbreak gate is not running locally
	// (this build variant has no embedded jailbreak model and no remote model
	// was configured) and its JAILBREAK responsibility is deferred to phase 3.
	// It is false when the user explicitly set phase2.source: "disabled".
	Phase2Deferred bool
	// Phase3On reports whether phase 3 is enabled on the models path: when
	// classifier provider and model are both unset (it inherits the main
	// model), or both set to a model that provider can serve.
	Phase3On bool
	// Fallback is set when classifier.kind "models" resolved no phase model
	// in this build, so the full LLM sentinel (Kind "llm") classifies
	// instead. It is harness text for a startup notice, never model input.
	Fallback string
}

// SecurityFallbackNote is the notice every entry point shows when
// classifier.kind "models" falls back to the LLM sentinel.
const SecurityFallbackNote = `classifier.kind "models" has no phase model in this build, so the LLM sentinel classifies instead (build with just build-bert for the local gates, or set classifier.kind to "llm" to silence this)`

// ChunkConfig bounds the chunked classify-all path for oversized payloads.
type ChunkConfig struct {
	MaxBytes    int
	Concurrency int
}

// ClassifierMaxTokens caps a single-token sentinel classifier completion
// (security, mode, goal-evaluation, agent-evaluation). The reply itself is one
// token, but reasoning models spend output tokens on reasoning_content before
// they emit the final sentinel in content. A 16-token cap starved reasoning
// models mid-thought, leaving content empty and the verdict malformed, so the
// budget is large enough for a short reasoning preamble plus the token.
// Non-reasoning models still stop after the single token, so the wider cap
// costs them nothing. Structured-output builders (compaction, clarification,
// agent profiles) override this with ClassifierStructuredMaxTokens.
const ClassifierMaxTokens = 1024

// config converts a classifier config back to a plain request Config.
func (c ClassifierConfig) config() Config {
	return Config{
		Provider:  c.Provider,
		BaseURL:   c.BaseURL,
		APIKey:    c.APIKey,
		Model:     c.Model,
		Effort:    c.Effort,
		API:       c.API,
		Auth:      c.Auth,
		Kind:      c.Kind,
		MaxTokens: c.MaxTokens,
		Firewall:  c.Firewall,
		// A decision model never answers a chat request, so only chat
		// fallbacks ride on the chat config.
		Fallbacks:       chatFallbacks(c.Fallbacks),
		FallbackLatency: c.FallbackLatency,
	}
}

// ResolveClassifier derives the classifier config from the main config and an
// optional classifier settings block. Unset fields fall back to the main
// config; effort defaults to "none" so the sentinel call never pays for
// extended thinking. A classifier provider that differs from the main provider
// is resolved through src (nil means environment only).
func ResolveClassifier(main Config, cls *config.ClassifierSettings, src CredentialSource) (ClassifierConfig, error) {
	out := ClassifierConfig{
		Provider:  main.Provider,
		BaseURL:   main.BaseURL,
		APIKey:    main.APIKey,
		Model:     main.Model,
		Effort:    "none",
		API:       main.API,
		Auth:      main.Auth,
		Kind:      main.Kind,
		MaxTokens: ClassifierMaxTokens,
		Firewall:  main.Firewall,
		Chunk:     ChunkConfig{MaxBytes: 1 << 20, Concurrency: 4},
	}
	if cls == nil {
		return out, nil
	}
	if cls.Effort != "" {
		out.Effort = cls.Effort
	}
	out.Tier = cls.Tier
	out.CodeScanFull = cls.CodeScan == config.CodeScanFull
	out.Explicit = cls.Provider != "" || cls.Model != ""
	if cls.Chunk.MaxBytesOr() > 0 {
		out.Chunk.MaxBytes = cls.Chunk.MaxBytesOr()
	}
	if cls.Chunk.ConcurrencyOr() > 0 {
		out.Chunk.Concurrency = cls.Chunk.ConcurrencyOr()
	}

	// A decision backend (the local decision model or a self-hosted Jev) is
	// never a chat provider: it is recorded as the Jev backend, and the chat
	// fields stay on the main model, which answers what the backend hands
	// off (an undecided check, a timeout, content too large to send).
	if d, ok, err := resolveDecisions(cls, src); ok {
		if err != nil {
			return ClassifierConfig{}, err
		}
		out.Decisions = d
		out.Explicit = false
		return out, nil
	}

	// A decision kind is a decision backend and nothing else: a provider and
	// model that would chat are refused rather than quietly classified by a
	// model the user did not ask for.
	if IsDecisionKind(config.CanonicalKind(cls.Kind)) && !jev.IsDecisionsModel(cls.Provider, cls.Model) {
		return ClassifierConfig{}, fmt.Errorf(`classifier.kind %q needs provider openrouter with a typesafe/jev model, %s, %s, Clef on cloudflare-workers-ai or cloudflare-ai-gateway, a provider profile of kind systemone, or %s`, cls.Kind, decisions.TypeSafeProvider, decisions.DeciderProvider, decisions.LocalProvider)
	}

	// ResolveClassifier produces the guardrail classifier config: the LLM
	// sentinel on the llm path, and phase 3 on the models path. On both paths
	// classifier.provider/model override the main config. The role classifier
	// (mode select, goal/plan eval, compaction, …) is resolved separately by
	// NewRoleClassifier from the main config or the routing table, so a stale
	// classifier.provider can no longer move the role classifier off the main
	// model.
	if cls.Model != "" {
		out.Model = cls.Model
	}
	// OpenRouter's Decisions API is a decision backend: it is never routed
	// through a firewall, and it needs the user's own OpenRouter key. With a
	// firewall active, resolving openrouter normally would hand back the
	// firewall's key and route, and the direct Decisions call would send that
	// key to OpenRouter. So it is resolved with routing off, even when the
	// provider is the main one.
	decisionsModel := jev.IsDecisionsModel(cls.Provider, cls.Model)
	if cls.Provider != "" && (cls.Provider != main.Provider || (decisionsModel && main.Firewall != nil)) {
		psrc := src
		if decisionsModel {
			psrc = unroutedSource(src)
		}
		cfg, status := Prepare(cls.Model, cls.Provider, psrc)
		if !status.Configured {
			envHints := envHintsFor(cfg.Provider, status.Missing)
			return ClassifierConfig{}, &NotConfiguredError{
				Provider: cfg.Provider,
				Missing:  status.Missing,
				EnvHints: envHints,
				Searched: []string{"environment", "settings classifiers block"},
			}
		}
		out.Provider = cfg.Provider
		out.BaseURL = cfg.BaseURL
		out.APIKey = cfg.APIKey
		out.API = cfg.API
		out.Auth = cfg.Auth
		out.Kind = cfg.Kind
		out.Firewall = cfg.Firewall
		if cls.Model == "" {
			out.Model = cfg.Model
		}
	}
	// A model whose leading path segment is a different built-in provider can
	// never be served by the resolved classifier provider. Drop it: fall back
	// to the main model on an inherited provider, or the provider's own default
	// on an explicit one. This is the stale fresh-install default
	// ("openrouter/free") left behind after the provider moved.
	if out.Model != "" && !classifierModelApplies(out.Provider, out.Model) {
		if cls.Provider == "" {
			out.Model = main.Model
		} else {
			out.Model = DefaultModel(out.Provider)
		}
	}
	return out, nil
}

// classifierModelApplies reports whether a model id may be served by a
// classifier provider. The only unambiguous mismatch it rejects is a model id
// whose leading path segment is a different built-in provider name:
// "openrouter/free" can never be served by cloudflare-ai-gateway, anthropic,
// or huggingface. Un-namespaced ids ("gpt-5-mini") and the Workers AI
// namespace ("@cf/...") pass through, and a custom provider (which may proxy
// any model id) is never rejected.
func classifierModelApplies(providerName, model string) bool {
	if model == "" {
		return true
	}
	// A typesafe/jev* model exists only on OpenRouter's Decisions API. On any
	// other provider it is a stale or half-written setting (a model with no
	// provider inherits the main one, for example Cloudflare), and sending it
	// there as a chat model is rejected by the provider on every check.
	// Decision providers (decision-local, kind jev) are resolved before this
	// runs and never reach it.
	if strings.HasPrefix(strings.ToLower(model), "typesafe/jev") {
		return providerName == "openrouter"
	}
	// A custom provider can serve any model id, so a namespaced id cannot be
	// attributed to a foreign built-in provider. OpenRouter names every model
	// vendor/model ("anthropic/claude-haiku-5.5", "deepseek/..."), so on it a
	// vendor that is also a built-in provider is still one of its models.
	if !provider.Builtin(providerName) || strings.EqualFold(strings.TrimSpace(providerName), "openrouter") {
		return true
	}
	head := model
	if i := strings.IndexByte(model, '/'); i >= 0 {
		head = model[:i]
	}
	head = strings.ToLower(strings.TrimSpace(head))
	if head == "" || !provider.Builtin(head) {
		return true
	}
	return head == strings.ToLower(strings.TrimSpace(providerName))
}

// ProfileOverride carries the provider/model/effort pins an engaged agent
// profile applies to a session's main config. It is the subset of
// agentprofile.AgentProfile shared by the TUI's engaged profile and background
// agents, kept in run so both callers resolve the override the same way.
type ProfileOverride struct {
	Provider string
	Model    string
	Effort   string
}

// ApplyProfileOverride returns the session's main config after applying an
// agent profile's provider/model/effort pins. A provider change re-resolves
// the provider through src so the new provider's credentials, base URL, auth
// style and wire surface replace the inherited ones: the previous provider's
// API key must never be sent to a different provider. The classifier config is
// then re-derived from the new main config — a stale Classifier would keep
// calling the previous provider/model at every role-manager activity.
//
// A provider that cannot be configured is an error (the session cannot be
// built). A classifier that cannot be resolved is left empty so
// ClassifierOrDefault re-derives it from the main config at pipeline build,
// matching the TUI's existing fail-open handling of classifier resolution.
func ApplyProfileOverride(cfg Config, o ProfileOverride, cls *config.ClassifierSettings, src CredentialSource) (Config, error) {
	if o.Provider == "" && o.Model == "" && o.Effort == "" {
		return cfg, nil
	}
	if src == nil {
		src = EnvSource(os.Getenv)
	}

	out := cfg
	if o.Effort != "" {
		out.Effort = o.Effort
	}
	if o.Provider != "" && o.Provider != cfg.Provider {
		prepared, err := ResolveWithSource(o.Model, o.Provider, os.Getenv, src)
		if err != nil {
			return Config{}, err
		}
		out = prepared
		out.Effort = cfg.Effort
		if o.Effort != "" {
			out.Effort = o.Effort
		}
	}
	if o.Model != "" {
		out.Model = o.Model
		// Mirror the classifier guard for the main model: a model id
		// namespaced to a different built-in provider must not ride on an
		// inherited provider. A profile that pins the provider explicitly
		// keeps the pair as written.
		if o.Provider == "" && !classifierModelApplies(out.Provider, out.Model) {
			out.Model = cfg.Model
		}
	}

	// Re-derive the role-manager config from the new main config. On the
	// models path ResolveClassifier already returns the main-inheriting LLM
	// classifier, and ResolveSecurityClassifier recomputes phase 3.
	out.Classifier = ClassifierConfig{}
	if cc, err := ResolveClassifier(out, cls, src); err == nil {
		out.Classifier = cc
	}
	out.Security = ResolveSecurityClassifier(cls)
	return out, nil
}

// ClassifierKindOpenRouterDecisions is the classifier kind that answers
// through OpenRouter's Decisions API (or the local decision model). A
// decision model is never a chat model, so it is a kind of its own and never
// "llm".
const ClassifierKindOpenRouterDecisions = "openrouter-decisions"

// ClassifierKindSystemOne is the classifier kind that answers through a
// server speaking the /v1/systemone decision API: the hosted typesafe
// provider, Strands Decider-2B, or a provider profile of kind systemone. It
// was named "jev" before the protocol was named for itself, and
// config.CanonicalKind still reads that name as this kind. Before the kinds
// were split, "jev" also named the OpenRouter and local backends;
// ClassifierKind reads such a file as ClassifierKindOpenRouterDecisions.
const ClassifierKindSystemOne = "systemone"

// IsDecisionKind reports whether a classifier kind is a decision backend.
func IsDecisionKind(kind string) bool {
	return kind == ClassifierKindOpenRouterDecisions || kind == ClassifierKindSystemOne
}

// ClassifierKind resolves the effective classifier kind: an explicit setting,
// else "models" when the binary embeds a model, else "llm". Embedding a model
// only changes the default, as -classifier-kind documents; an explicit "llm"
// selects the full five-way LLM sentinel on every build. A selection that
// names a Jev decision backend is "jev" whether or not the file says so, so
// a file written before the kind existed (kind "llm" with an openrouter Jev
// model) reads as what it is.
func ClassifierKind(cls *config.ClassifierSettings) string {
	kind := ""
	if cls != nil {
		kind = config.CanonicalKind(cls.Kind)
	}
	if kind == "" && mlclassify.Embedded() {
		return "models"
	}
	if kind == "" || kind == "llm" {
		if cls != nil {
			switch {
			case cls.Provider == decisions.LocalProvider || jev.IsDecisionsModel(cls.Provider, cls.Model):
				return ClassifierKindOpenRouterDecisions
			case cls.Provider == decisions.TypeSafeProvider, cls.Provider == decisions.DeciderProvider, decisions.IsHostedClef(cls.Provider, cls.Model),
				decisions.IsHostedTev1(cls.Provider, cls.Model), decisions.IsOllamaTev1(cls.Provider, cls.Model):
				return ClassifierKindSystemOne
			}
		}
		return "llm"
	}
	// Files written before the split say "jev" for the OpenRouter and local
	// backends too.
	if kind == ClassifierKindSystemOne && cls != nil && (cls.Provider == decisions.LocalProvider || jev.IsDecisionsModel(cls.Provider, cls.Model)) {
		return ClassifierKindOpenRouterDecisions
	}
	return kind
}

const (
	phase1ModelID     = "GuardrailsAI/prompt-saturation-attack-detector"
	phase2ModelID     = "leomaurodesenv/bert-base-uncased-trustairlab-jailbreak"
	phase1AttackLabel = "LABEL_1" // the phase-1 model has no id2label; LABEL_1 is the saturation-attack class
	phase2AttackLabel = "unsafe"  // id2label: 0 = "safe", 1 = "unsafe"
)

// Phase1ModelID returns the default phase-1 model id.
func Phase1ModelID() string { return phase1ModelID }

// Phase2ModelID returns the default phase-2 model id.
func Phase2ModelID() string { return phase2ModelID }

// ResolveSecurityClassifier resolves the ML classifier-stack config from the
// raw settings. It carries no credentials: phase 3 reuses the already-resolved
// LLM classifier on Config, and remote phases resolve the HuggingFace token at
// pipeline construction. A Kind of "" or "llm" means the LLM sentinel path.
func ResolveSecurityClassifier(cls *config.ClassifierSettings) SecurityClassifierConfig {
	sc := SecurityClassifierConfig{Kind: ClassifierKind(cls)}
	if sc.Kind != "models" {
		return sc
	}
	// A no-classifier binary has a phase model only when the user names one.
	// A HuggingFace token alone never fabricates a remote default: HF
	// serverless inference cannot serve the known saturation model (its repo
	// ships no tokenizer files), so defaulting to it 400'd every prompt.
	sc.Phase1 = resolveSecurityPhase(cls, 1)
	sc.Phase2 = resolveSecurityPhase(cls, 2)
	// With no phase model at all the models stack cannot be built, and every
	// classified call would fail: in the TUI and in every agent process
	// alike, whichever binary shares these settings. The full LLM sentinel
	// takes over instead. It covers every threat category the models stack
	// does (phase 3 alone is a narrowed sentinel), so this is not a relaxed
	// posture, and Fallback says so wherever the session starts.
	if sc.Phase1 == nil && sc.Phase2 == nil {
		return SecurityClassifierConfig{Kind: "llm", Fallback: SecurityFallbackNote}
	}
	// Phase 2 is deferred to phase 3 when no local jailbreak gate can run:
	// this build variant embeds no jailbreak model and no remote model was
	// configured. On the jailbreak variant the gate is embedded but opt-in, so
	// an unset phase 2 is "available but off" (disabled), never deferred — the
	// user can turn it on locally. An explicit source: "disabled" is also not
	// deferred: it is a deliberate turn-off, so JAILBREAK is not handed to
	// phase 3.
	_, phase2Embedded := mlclassify.EmbeddedPhase2()
	sc.Phase2Deferred = sc.Phase2 == nil && !phase2Embedded && (cls == nil || cls.Phase2.Source != "disabled")
	// Phase 3 is on by default. With classifier.provider and classifier.model
	// both unset it inherits the main (defined or routed) model, as the llm
	// path does: the embedded phase-1 model scores length, not intent, so
	// once it is windowed below its length cliff it flags nothing, and phase 3
	// is what classifies tool output on the models path. An explicit pair runs
	// iff the model can actually be served by that provider; a half-set pair
	// is a misconfiguration and stays off. The guardrails switch still
	// overrides all of it: off means the classifier is never called.
	inherit := cls == nil || (cls.Provider == "" && cls.Model == "")
	sc.Phase3On = inherit || (cls.Provider != "" && cls.Model != "" &&
		classifierModelApplies(cls.Provider, cls.Model))
	return sc
}

// resolveSecurityPhase resolves one phase gate to an mlclassify.ModelConfig.
func resolveSecurityPhase(cls *config.ClassifierSettings, phase int) *mlclassify.ModelConfig {
	var ps config.ClassifierPhaseSettings
	if cls != nil {
		if phase == 1 {
			ps = cls.Phase1
		} else {
			ps = cls.Phase2
		}
	}
	if ps.Source == "disabled" {
		return nil
	}

	// Phase 2 (jailbreak) is opt-in even when the model is embedded. The
	// embedded jailbreak classifier over-triggers on ordinary tool results —
	// code, listings, JSON, help text and test output all score as "jailbreak"
	// above 0.95, higher than the canonical DAN jailbreak — so no threshold
	// separates them. Embedding the weights only makes the gate *available*,
	// never *on*. An explicit phase2.source or phase2.model turns it on. Phase
	// 1 stays on by default: the saturation gate is precise on tool output.
	if phase == 2 && ps.Source == "" && ps.Model == "" {
		return nil
	}

	var embeddedID string
	var embeddedOK bool
	if phase == 1 {
		embeddedID, embeddedOK = mlclassify.EmbeddedPhase1()
	} else {
		embeddedID, embeddedOK = mlclassify.EmbeddedPhase2()
	}

	model := ps.Model
	if model == "" && !embeddedOK {
		// No embedded model and no explicit id: this phase has no model. A
		// HuggingFace token is not enough to make a remote default — the
		// inference API cannot serve the known saturation model, so one must
		// be named explicitly (phaseN.model) or the build must embed it.
		return nil
	}
	if model == "" {
		model = embeddedID
	}

	// Resolve the attack label from the curated catalogue when the model is
	// known; fall back to the per-phase embedded default otherwise. The
	// catalogue is the single source of truth for the five supported models,
	// so a curated remote model always resolves its documented label.
	attack := phase1AttackLabel
	if phase == 2 {
		attack = phase2AttackLabel
	}
	if label, ok := mlclassify.AttackLabelFor(model); ok {
		attack = label
	}

	source := ps.Source
	if source == "" {
		if embeddedOK && model == embeddedID {
			source = string(mlclassify.SourceEmbedded)
		} else {
			source = string(mlclassify.SourceHuggingFace)
		}
	}

	return &mlclassify.ModelConfig{
		ID:          model,
		Source:      mlclassify.ModelSource(source),
		Threshold:   ps.Threshold,
		AttackLabel: attack,
	}
}

// ClassifierOrDefault returns the resolved classifier config, deriving one
// from the main config when none was stored.
func (c Config) ClassifierOrDefault() ClassifierConfig {
	if c.Classifier.Provider == "" && c.Classifier.Model == "" {
		cc, _ := ResolveClassifier(c, nil, nil)
		// The resolved defaults know nothing of the settings already folded
		// in: a user who asked for whole-file code scanning keeps it.
		cc.CodeScanFull = cc.CodeScanFull || c.Classifier.CodeScanFull
		return cc
	}
	return c.Classifier
}

// RoutingCandidate is one resolved provider/model option in the routing pool.
// Key is the use-case label from the settings map; Cfg is the fully resolved
// provider config (credentials, base URL, auth, surface, model).
type RoutingCandidate struct {
	Key string
	Cfg Config
}

// RoutingConfig is the resolved model-routing configuration carried on Config.
// The zero value is Kind "defined": every model call uses the main config.
type RoutingConfig struct {
	// Kind is "defined" (default) or "routed".
	Kind string
	// Candidates is the routing pool for Kind "routed": every use_cases entry
	// resolved into a provider config. The Jev routing activity selects one
	// candidate per role-manager use case.
	Candidates []RoutingCandidate
	// JevToken resolves the OpenRouter API key the Jev Decisions call uses. It
	// is a func so a lazily-fetched key (keychain/netrc) stays fresh per call.
	JevToken func() (string, error)
	// ModeDetection selects the intent-detection backend. Empty means "auto".
	ModeDetection string
	// Fast is the resolved fast-tier model (routing.fast_model, else the main
	// provider's registry fast model). It answers the sentinel roles when no
	// routing candidate does, and the security guard under classifier.tier
	// "fast". Nil when there is no fast tier, or when it is the main model.
	Fast *Config
	// Code is the model code-mode turns run on (code.model). Nil means the
	// main model: unset, tier "smart", or a pick equal to the main model.
	Code *Config
}

// fastUseCases are the role-manager activities that default to the fast tier.
// The one-token sentinel roles belong here: the answer is one word, and the
// full-size model adds cost and latency without changing it. The goal contract
// belongs here too: its draft runs under a short deadline alongside
// exploration, and a slow reasoning model on the main tier misses that
// deadline and costs the goal its contract. Clarify belongs here as well: it
// emits one short structured questionnaire, and the user is waiting for it in
// plan mode — a slow reasoning model answering "which file?" is the bulk of
// plan mode's pre-planning latency. Compaction stays on the main model, whose
// quality shapes the agent's later work.
var fastUseCases = map[string]bool{
	rolemanager.UseCaseModeEval:        true,
	rolemanager.UseCaseSessionName:     true,
	rolemanager.UseCaseGoalEval:        true,
	rolemanager.UseCasePlanEval:        true,
	rolemanager.UseCaseAgentEval:       true,
	rolemanager.UseCaseGoalContract:    true,
	rolemanager.UseCaseClarify:         true,
	rolemanager.UseCaseDepChange:       true,
	rolemanager.UseCaseWebFetch:        true,
	rolemanager.UseCaseBashReplan:      true,
	rolemanager.UseCaseTestReport:      true,
	rolemanager.UseCaseVoiceCleanup:    true,
	rolemanager.UseCaseGateDraft:       true,
	rolemanager.UseCaseDeliveryReport:  true,
	rolemanager.UseCaseTeleportDistill: true,
	rolemanager.UseCaseTeleportVerify:  true,
	// The permission detector is a one-word sentinel; the writer stays on the
	// main model because its rules become org policy.
	rolemanager.UseCaseFirewallPermDetect: true,
}

// IsFastUseCase reports whether a use case defaults to the fast tier.
func IsFastUseCase(useCase string) bool { return fastUseCases[useCase] }

// resolveFast resolves the fast tier. An explicit routing.fast_model that
// cannot be configured is an error; the implicit registry default is simply
// absent when its provider is not configured.
func resolveFast(main Config, rs *config.RoutingSettings, src CredentialSource) (*Config, error) {
	var t config.RoutingTarget
	explicit := rs != nil && rs.Fast != nil
	if explicit {
		t = *rs.Fast
	}
	providerName := t.Provider
	if providerName == "" {
		providerName = main.Provider
	}
	model := t.Model
	if model == "" {
		if d, ok := provider.Lookup(providerName); ok {
			model = d.FastModel
		}
	}
	if model == "" {
		if explicit {
			return nil, fmt.Errorf("routing.fast_model: provider %q has no fast model; name one", providerName)
		}
		return nil, nil
	}
	if providerName == main.Provider && model == main.Model {
		return nil, nil
	}
	if providerName == main.Provider {
		// Same provider: reuse the resolved credentials rather than
		// resolving them again.
		c := main
		c.Model = model
		return &c, nil
	}
	c, err := ResolveWithSource(model, providerName, os.Getenv, src)
	if err != nil {
		if explicit {
			return nil, fmt.Errorf("routing.fast_model: %w", err)
		}
		return nil, nil
	}
	return &c, nil
}

// ResolveCode resolves code.model against the main config and the already
// resolved fast tier. It returns nil when code mode runs on the main model. An
// explicit pick that cannot be configured is an error, so a broken pick never
// silently falls back to a different model.
func ResolveCode(main Config, cs *config.CodeSettings, fast *Config, src CredentialSource) (*Config, error) {
	if cs == nil || cs.Model == nil {
		return nil, nil
	}
	m := cs.Model
	switch {
	case m.Tier == config.CodeTierFast:
		return fast, nil
	case !m.Explicit():
		return nil, nil
	}
	if src == nil {
		src = EnvSource(os.Getenv)
	}
	providerName := m.Provider
	if providerName == "" {
		providerName = main.Provider
	}
	model := m.Model
	if model == "" {
		if d, ok := provider.Lookup(providerName); ok {
			model = d.DefaultModel
		}
	}
	if model == "" {
		return nil, fmt.Errorf("code.model: provider %q has no default model; name one", providerName)
	}
	if providerName == main.Provider && model == main.Model {
		return nil, nil
	}
	if providerName == main.Provider {
		c := main
		c.Model = model
		return &c, nil
	}
	c, err := ResolveWithSource(model, providerName, os.Getenv, src)
	if err != nil {
		return nil, fmt.Errorf("code.model: %w", err)
	}
	return &c, nil
}

// WithCode resolves code.model into rc.Code. Callers that hold both the
// routing and the code settings call it after ResolveRouting.
func WithCode(rc RoutingConfig, main Config, cs *config.CodeSettings, src CredentialSource) (RoutingConfig, error) {
	c, err := ResolveCode(main, cs, rc.Fast, src)
	if err != nil {
		return rc, err
	}
	rc.Code = c
	return rc, nil
}

// ResolveRouting resolves the routing settings into a RoutingConfig. A nil or
// non-routed settings block resolves to Kind "defined" (no candidates, no Jev
// token): the main config serves every role-manager activity.
//
// Under "routed", every use_cases entry resolves to a provider config through
// src, with unset provider/model fields inheriting the main config. A
// candidate that cannot be configured is an error, not a silent skip: a broken
// routing table must not route traffic to the wrong model.
func ResolveRouting(main Config, rs *config.RoutingSettings, src CredentialSource) (RoutingConfig, error) {
	if src == nil {
		src = EnvSource(os.Getenv)
	}
	fast, err := resolveFast(main, rs, src)
	if err != nil {
		return RoutingConfig{}, err
	}
	modeDetection := ""
	if rs != nil {
		modeDetection = rs.ModeDetection
	}
	if rs == nil || rs.Kind != config.RoutingRouted {
		return RoutingConfig{Kind: config.RoutingDefined, ModeDetection: modeDetection, Fast: fast}, nil
	}
	out := RoutingConfig{Kind: config.RoutingRouted, ModeDetection: modeDetection, Fast: fast}
	keys := make([]string, 0, len(rs.UseCases))
	for k := range rs.UseCases {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		t := rs.UseCases[key]
		candidate, err := resolveRouteCandidate(main, t, src)
		if err != nil {
			return RoutingConfig{}, fmt.Errorf("routing.use_cases.%s: %w", key, err)
		}
		out.Candidates = append(out.Candidates, RoutingCandidate{Key: key, Cfg: candidate})
	}
	out.JevToken = func() (string, error) {
		v, _, ok := src.Lookup("openrouter", "api_key")
		if !ok || strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("openrouter api key not configured for Jev routing")
		}
		return strings.TrimSpace(v), nil
	}
	return out, nil
}

// resolveRouteCandidate resolves one routing use-case entry to a provider
// config. An unset provider inherits the main provider; an unset model
// inherits the main model, or the new provider's default when the provider
// changed and no model was named.
func resolveRouteCandidate(main Config, t config.RoutingTarget, src CredentialSource) (Config, error) {
	providerName := t.Provider
	if providerName == "" {
		providerName = main.Provider
	}
	model := t.Model
	if model == "" && t.Provider != "" && t.Provider != main.Provider {
		model = DefaultModel(providerName)
	}
	if model == "" {
		model = main.Model
	}
	return ResolveWithSource(model, providerName, os.Getenv, src)
}

// NewModeDetector returns the intent detector for a resolved config. It
// returns nil when mode detection is disabled or no Jev token is available,
// so the caller falls back to the LLM classifier.
func NewModeDetector(cfg Config) rolemanager.IntentDetector {
	mode := cfg.Routing.ModeDetection
	if mode == "" {
		mode = config.ModeDetectionAuto
	}
	if mode == config.ModeDetectionLlm {
		return nil
	}
	if mode != config.ModeDetectionJev && mode != config.ModeDetectionAuto {
		return nil
	}
	// A local or self-hosted decision backend serves intent detection on its
	// own; it needs neither an OpenRouter key nor routing.kind "routed".
	if cfg.ClassifierOrDefault().Decisions.On() {
		return jevClientFor(cfg, nil, nil)
	}
	if mode == config.ModeDetectionAuto && !jevTrafficLikely(cfg) {
		return nil
	}
	if cfg.Routing.JevToken == nil {
		return nil
	}
	return jev.New(cfg.Routing.JevToken)
}

func jevTrafficLikely(cfg Config) bool {
	if cfg.ClassifierOrDefault().Decisions.On() {
		return true
	}
	if cfg.Provider == "openrouter" {
		return true
	}
	if cfg.Classifier.Provider == "openrouter" || strings.HasPrefix(cfg.Classifier.Model, "typesafe/jev") {
		return true
	}
	if cfg.Routing.Kind == config.RoutingRouted {
		return true
	}
	return false
}

func (c Config) String() string {
	return fmt.Sprintf("{Provider:%s BaseURL:%s APIKey:<redacted> Model:%s}", c.Provider, c.BaseURL, c.Model)
}

func (c Config) GoString() string {
	return fmt.Sprintf("run.Config{Provider:%q, BaseURL:%q, APIKey:%q, Model:%q}", c.Provider, c.BaseURL, "<redacted>", c.Model)
}

// ProviderError is a structured provider failure. It carries enough metadata
// for the resilience layer to classify retryable vs fatal errors while keeping
// the Error() string byte-identical to the legacy format.
type ProviderError struct {
	Provider   string
	Op         string
	Status     int    // 0 for a pre-response transport error
	Body       string // redacted at construction
	retryAfter time.Duration
	Err        error
}

// Error keeps the same text as the pre-resilience implementation so existing
// tests and CLI output stay unchanged.
func (e *ProviderError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("provider returned %d: %s", e.Status, e.Body)
	}
	if e.Err != nil {
		return fmt.Sprintf("request: %v", e.Err)
	}
	return "provider error"
}

func (e *ProviderError) Unwrap() error             { return e.Err }
func (e *ProviderError) StatusCode() int           { return e.Status }
func (e *ProviderError) RetryAfter() time.Duration { return e.retryAfter }

// newProviderError builds a ProviderError and redacts the API key from the
// raw response body before storing it.
func newProviderError(op string, cfg Config, resp *http.Response, body []byte, redact func(string) string) *ProviderError {
	msg := strings.TrimSpace(string(body))
	if redact != nil {
		msg = redact(msg)
	}
	if cfg.Provider == "cloudflare-ai-gateway" && resp.StatusCode == http.StatusUnauthorized {
		msg += " (hint: CF_AIG_TOKEN may be invalid or the gateway base URL may not exist)"
	}
	retryAfter := parseRetryAfter(resp.Header.Get("retry-after"))
	return &ProviderError{
		Provider:   cfg.Provider,
		Op:         op,
		Status:     resp.StatusCode,
		Body:       msg,
		retryAfter: retryAfter,
	}
}

// parseRetryAfter parses a Retry-After header value using the shared
// resilience logic. It ignores failures and returns 0 so a bogus header never
// aborts the turn.
func parseRetryAfter(header string) time.Duration {
	return resilience.ParseRetryAfter(header, time.Now())
}

// reasoningEnabled reports whether an effort value should attach a
// reasoning_effort hint. "none" is the classifier's default: the sentinel call
// must not pay for extended thinking, and OpenAI rejects "none" as a
// reasoning_effort value, so it is omitted rather than sent verbatim.
func reasoningEnabled(effort string) bool {
	e := strings.ToLower(strings.TrimSpace(effort))
	return e != "" && e != "none"
}

// maxTokensOr returns v when positive, else the surface default.
// toolChoice is "auto" when the request carries tools and empty otherwise:
// several gateways (Workers AI's OpenAI route among them) refuse a request
// that names a tool_choice with no tools, and a tool-less request is what a
// classifier, a title or a summary sends.
func toolChoice(tools int) string {
	if tools == 0 {
		return ""
	}
	return "auto"
}

// anthropicToolChoice is toolChoice in the shape the Messages API takes.
func anthropicToolChoice(tools int) *wire.AnthropicToolChoice {
	if choice := toolChoice(tools); choice != "" {
		return &wire.AnthropicToolChoice{Type: choice}
	}
	return nil
}

func maxTokensOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// Completion caps for requests that do not set Config.MaxTokens (the main
// agent; every role call sets its own small cap).
const (
	// streamMaxTokens bounds a streamed turn. A large Write or Edit is a
	// single tool_use block; a cap below it truncates the arguments and costs
	// the turn a "re-issue with complete arguments" round trip.
	streamMaxTokens = 64000
	// blockingMaxTokens bounds a non-streamed turn, which holds the whole
	// response in one HTTP read.
	blockingMaxTokens = 16384
	// unknownAnthropicMaxTokens is the cap for a model no catalogue or id rule
	// knows, which is every custom Anthropic-surface provider's model.
	unknownAnthropicMaxTokens = 4096
	// minThinkingBudget is the smallest budget_tokens Anthropic accepts.
	minThinkingBudget = 1024
)

// anthropicDefaultMaxTokens is the completion cap for a messages request that
// did not set one: the model's ceiling, bounded by the transport.
func anthropicDefaultMaxTokens(cfg Config, stream bool) int {
	ceiling := models.MaxOutput(cfg.Provider, cfg.Model)
	if ceiling <= 0 {
		return unknownAnthropicMaxTokens
	}
	if stream {
		return min(ceiling, streamMaxTokens)
	}
	return min(ceiling, blockingMaxTokens)
}

// anthropicThinking builds the thinking and output_config fields for the
// model's thinking style. Only the native Anthropic dialect sends either.
//
//   - budget models get {type:"enabled", budget_tokens}, clamped below
//     max_tokens (the API rejects a budget that is not smaller).
//   - adaptive models get {type:"adaptive"} + output_config.effort; they
//     reject budget_tokens. Effort "none" or unset leaves thinking off.
//   - always-on models cannot turn thinking off, so effort is the only
//     field. A role call's "none" asks for low effort, which keeps a
//     one-token sentinel reply from spending its small cap on thinking.
func anthropicThinking(cfg Config, d dialect, maxTokens int) (*wire.AnthropicThinking, *wire.AnthropicOutputConfig) {
	if !d.thinking {
		return nil, nil
	}
	effort := strings.ToLower(strings.TrimSpace(cfg.Effort))
	switch models.Thinking(cfg.Provider, cfg.Model) {
	case models.StyleBudget:
		budget := min(models.ThinkingBudget(effort), maxTokens-minThinkingBudget)
		if budget < minThinkingBudget {
			return nil, nil
		}
		return &wire.AnthropicThinking{Type: "enabled", BudgetTokens: budget}, nil
	case models.StyleAdaptive:
		if !reasoningEnabled(effort) {
			return nil, nil
		}
		return &wire.AnthropicThinking{Type: "adaptive"}, &wire.AnthropicOutputConfig{Effort: effort}
	case models.StyleAlways:
		switch {
		case reasoningEnabled(effort):
			return nil, &wire.AnthropicOutputConfig{Effort: effort}
		case effort == "none":
			return nil, &wire.AnthropicOutputConfig{Effort: "low"}
		}
	}
	return nil, nil
}

// ThinkingSource names the provider and model a signed thinking block belongs
// to. A block is replayed only to the same source: a signature is bound to the
// model that produced it, and another model rejects it.
func ThinkingSource(cfg Config) string {
	return cfg.Provider + "/" + cfg.Model
}

// applyCacheBreakpoints marks Anthropic's four cache breakpoints: the last
// tool definition, the first sealed system block (the stable part, see
// prompt.SystemParts), the last system block, and the last content block of
// the newest message. The system prompt goes out as one text block per
// sealed block, so a change to the session block or the tools briefing still
// reads the tools and the stable block from cache; the message breakpoint
// caches the conversation so far for the next iteration of the tool loop.
// The shared tool slice is copied, never marked in place. Every breakpoint
// carries the same ttl, so a longer lifetime never follows a shorter one
// (the provider requires the longer entries first).
func applyCacheBreakpoints(req *wire.AnthropicMessagesRequest, ttl string) {
	if s, ok := req.System.(string); ok && s != "" {
		parts := splitSealedBlocks(s)
		blocks := make([]wire.AnthropicSystemBlock, len(parts))
		for i, p := range parts {
			blocks[i] = wire.AnthropicSystemBlock{Type: "text", Text: p}
		}
		blocks[0].CacheControl = wire.EphemeralCacheTTL(ttl)
		blocks[len(blocks)-1].CacheControl = wire.EphemeralCacheTTL(ttl)
		req.System = blocks
	}
	if n := len(req.Tools); n > 0 {
		tools := make([]wire.AnthropicToolDef, n)
		copy(tools, req.Tools)
		tools[n-1].CacheControl = wire.EphemeralCacheTTL(ttl)
		req.Tools = tools
	}
	if n := len(req.Messages); n > 0 {
		last := &req.Messages[n-1]
		switch c := last.Content.(type) {
		case string:
			if c != "" {
				last.Content = []wire.AnthropicRequestBlock{{Type: "text", Text: c, CacheControl: wire.EphemeralCacheTTL(ttl)}}
			}
		case []wire.AnthropicRequestBlock:
			if k := len(c); k > 0 {
				blocks := make([]wire.AnthropicRequestBlock, k)
				copy(blocks, c)
				blocks[k-1].CacheControl = wire.EphemeralCacheTTL(ttl)
				last.Content = blocks
			}
		}
	}
}

// sealedBlockEnd matches the close of a sealed system-prompt block as
// rolemanager.BuildSystemPrompt writes it, newline included.
var sealedBlockEnd = regexp.MustCompile(`</(?:system|tools)>\n`)

// splitSealedBlocks cuts a sealed system prompt after each block, so the
// pieces concatenate back to s exactly. Text with no block close is one piece.
func splitSealedBlocks(s string) []string {
	var parts []string
	start := 0
	for _, loc := range sealedBlockEnd.FindAllStringIndex(s, -1) {
		parts = append(parts, s[start:loc[1]])
		start = loc[1]
	}
	if start < len(s) {
		parts = append(parts, s[start:])
	}
	return parts
}

// sealNonceAttr matches a sealed block's nonce attribute.
var sealNonceAttr = regexp.MustCompile(` nonce="[^"]*"`)

// promptCacheKey derives an OpenAI prompt_cache_key from the stable block of
// a sealed system prompt (prompt.SystemParts), nonce removed: every session,
// fleet worker and explore subagent in one repository that shares the stable
// block shares the key, so OpenAI routes them to the cache that holds it. It
// is a hash, so no prompt text leaves in the key. Empty for no system prompt.
func promptCacheKey(system string) string {
	parts := splitSealedBlocks(system)
	if len(parts) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(sealNonceAttr.ReplaceAllString(parts[0], "")))
	return "belai-" + hex.EncodeToString(sum[:8])
}

// WireModel returns the model id as it is sent on the wire for a provider.
// Workers AI models (the @cf/ namespace) routed through the Cloudflare AI
// Gateway are prefixed with "workers-ai/" so the gateway dispatches them to
// the Workers AI backend; other providers and other gateway-routed models are
// sent verbatim. This is the single source of truth shared by request
// construction and the TUI footer so the two can never disagree.
func WireModel(provider, model string) string {
	if provider == "cloudflare-ai-gateway" && strings.HasPrefix(model, "@cf/") {
		return "workers-ai/" + model
	}
	// Hugging Face Inference Providers route OpenAI-compatible chat requests
	// through a provider suffix on the model id. The API default is the
	// "fastest" policy, but the raw endpoint expects the suffix to be
	// present (e.g. "deepseek-ai/DeepSeek-R1:fastest"). Preserve an
	// already-qualified model id so users can override with a specific
	// provider or policy.
	if provider == "huggingface" && model != "" && !strings.Contains(model, ":") {
		return model + ":fastest"
	}
	return model
}

// Attachment is user-referenced content that has already been sanitised and
// classified SAFE by the caller. It is sealed into its turn at egress, with a
// nonce from the live pool, so the seal survives the sanitise pass every turn
// body goes through.
type Attachment struct {
	Kind  string // "file" | "directory" | "shell" | "image"
	Label string // the @path the user typed, or the ! command
	Body  string
	// MediaType and Data carry an "image" attachment (image/png, image/jpeg,
	// image/gif or image/webp). Egress never folds image bytes into the text
	// body; only a surface with an image seat (Kiro) sends them, and only to
	// a model that declares image input. Nothing in the harness produces an
	// image attachment yet (docs/image-attachments.md).
	MediaType string
	Data      []byte
}

// AttachmentImage is the Kind of an image attachment.
const AttachmentImage = "image"

// Turn is one message in a multi-turn conversation.
type Turn struct {
	Role        string // "user" | "assistant" | "tool"
	Content     string
	ToolCalls   []rolemanager.ToolCall
	ToolCallID  string
	ToolName    string
	Attachments []Attachment
	// Directive is a harness-authored continuation instruction sealed into this
	// turn at egress as a <directive> block. It is a separate field rather than
	// part of Content because egressTurns sanitizes Content — which strips every
	// known harness kind — before sealing, so a directive written into Content
	// would be silently deleted on its way to the provider.
	Directive string
	// Thinking holds an assistant turn's signed thinking blocks, opaque
	// provider data replayed verbatim to the model that produced them
	// (ThinkingModel, see ThinkingSource) and dropped for any other. It is
	// model output: it is never sanitised into, promoted into, or rendered
	// as a system, tools or agent block.
	Thinking      []ThinkingBlock
	ThinkingModel string
	// egrossed memoises the sanitised, sealed and egress-verified content for
	// this turn. Turns are immutable once appended to a conversation and the
	// nonce pool never rotates mid-session, so the memo stays valid. Empty
	// means not yet computed. It is unexported so it never reaches the wire
	// shape.
	egrossed string
}

// ThinkingBlock is one Anthropic thinking or redacted_thinking block. Within a
// tool loop the API requires the assistant turn's signed thinking to come
// back unchanged, so the fields are kept byte-for-byte.
type ThinkingBlock struct {
	Redacted  bool   `json:"redacted,omitempty"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

// requestBlock renders the block in its wire shape.
func (b ThinkingBlock) requestBlock() wire.AnthropicRequestBlock {
	if b.Redacted {
		return wire.AnthropicRequestBlock{Type: "redacted_thinking", Data: b.Data}
	}
	text := b.Thinking
	return wire.AnthropicRequestBlock{Type: "thinking", Thinking: &text, Signature: b.Signature}
}

// ErrNotConfigured is returned when provider credentials are missing.
var ErrNotConfigured = errors.New("provider credentials not configured")

// NotConfiguredError carries the details of a missing credential.
type NotConfiguredError struct {
	Provider string
	Missing  []string
	EnvHints []string
	Searched []string
}

func (e *NotConfiguredError) Error() string {
	if len(e.Missing) == 1 && e.Missing[0] == "provider" {
		return fmt.Sprintf("%s is not a built-in provider and no custom profile is defined (add it under the providers block in settings.json)", e.Provider)
	}
	need := strings.Join(e.EnvHints, ", ")
	if need == "" {
		need = strings.Join(e.Missing, ", ")
	}
	if need == "" {
		need = "credentials"
	}
	return fmt.Sprintf("%s requires %s (looked in: %s)", e.Provider, need, strings.Join(e.Searched, ", "))
}

func (e *NotConfiguredError) Is(target error) bool { return target == ErrNotConfigured }

// CredentialSource resolves one provider field.
type CredentialSource interface {
	Lookup(provider, field string) (value, origin string, ok bool)
}

// ProviderSource resolves a custom provider profile by name. A CredentialSource
// that does not implement it has no custom providers.
type ProviderSource interface {
	Profile(name string) (provider.Profile, bool)
}

// AliasSource resolves a user-facing provider label to its canonical slug. It
// is optional: a CredentialSource that does not implement it resolves no
// aliases, which is the fail-closed default.
type AliasSource interface {
	CanonicalProvider(label string) (string, bool)
}

// EnvSource adapts an environment-lookup function to CredentialSource.
type EnvSource func(string) string

// Lookup implements CredentialSource. It derives the environment-variable
// list for each field from the provider registry so the table cannot drift
// from the run-time resolution path.
func (f EnvSource) Lookup(providerName, field string) (value, origin string, ok bool) {
	if providerName == decisions.TypeSafeProvider {
		// A decision provider has no registry descriptor.
		if v := f(decisions.TypeSafeKeyEnv); field == "api_key" && v != "" {
			return v, "$" + decisions.TypeSafeKeyEnv, true
		}
		return "", "", false
	}
	if d, ok := provider.Lookup(providerName); ok {
		for _, fld := range d.Fields {
			if fld.Name != field {
				continue
			}
			for _, ev := range fld.EnvVars {
				if v := f(ev); v != "" {
					return v, "$" + ev, true
				}
			}
			break
		}
		return "", "", false
	}
	// Custom providers resolve from their derived variable; EnvSource
	// fails closed rather than falling back to an unrelated provider's key.
	if field == "api_key" {
		if v := f(envVarForProvider(providerName)); v != "" {
			return v, "$" + envVarForProvider(providerName), true
		}
	}
	return "", "", false
}

// Status reports how a provider's credentials resolved.
type Status struct {
	Configured bool
	Missing    []string
	Origins    map[string]string // field -> origin description
	Notes      []string
}

// DefaultProvider is the provider a fresh install resolves to when nothing —
// settings, state, environment or flag — names one. OpenRouter is the default
// because its free tier is the only one a new user can reach with a signup
// credit alone; DefaultModel("openrouter") is the zero-cost router.
const DefaultProvider = "openrouter"

// DefaultModel returns a sensible model for a provider when none is given.
func DefaultModel(providerName string) string {
	name := strings.ToLower(strings.TrimSpace(providerName))
	if name == "" {
		name = DefaultProvider
	}
	if d, ok := provider.Lookup(name); ok {
		return d.DefaultModel
	}
	// An unknown name is a custom profile whose model the user names itself;
	// fall back to the default provider's model rather than a paid one.
	return DefaultModel(DefaultProvider)
}

func normalizeProvider(providerName string) string {
	name := strings.ToLower(strings.TrimSpace(providerName))
	if name == "" {
		return DefaultProvider
	}
	return name
}

// Prepare resolves a provider configuration from a CredentialSource.
func Prepare(model, providerName string, src CredentialSource) (Config, Status) {
	name := normalizeProvider(providerName)
	if model == "" && provider.Builtin(name) {
		model = DefaultModel(name)
	}

	cfg := Config{Provider: name, Model: model}
	status := Status{Origins: map[string]string{}}

	if d, ok := provider.Lookup(name); ok {
		resolveBuiltin(&cfg, &status, d, src)
	} else {
		// Custom path: an unknown name must resolve to a configured profile.
		// Built-in lookup is checked first, so a profile named "openai" is never
		// consulted — the second layer of the shadowing defence.
		ps, ok := src.(ProviderSource)
		if !ok {
			status.Missing = append(status.Missing, "provider")
		} else {
			prof, ok := ps.Profile(name)
			if !ok {
				// A display label resolves only after both the built-in and the
				// slug lookups miss, so a label can never shadow either.
				alias, isAlias := src.(AliasSource)
				if isAlias {
					if slug, found := alias.CanonicalProvider(name); found {
						if p2, ok2 := ps.Profile(slug); ok2 {
							name = slug
							cfg.Provider = slug
							prof = p2
							ok = true
						}
					}
				}
			}
			if !ok {
				status.Missing = append(status.Missing, "provider")
			} else {
				resolveCustom(&cfg, &status, name, prof, src)
			}
		}
	}

	if fw, ok := src.(FirewallSource); ok {
		if route, on := fw.Firewall(name); on {
			origin := "firewall:" + route.Instance
			cfg.BaseURL = route.BaseURL
			status.Origins["base_url"] = origin
			if !route.KeepProviderKey {
				// BYOK: the firewall holds the provider key, so a missing
				// one is not missing.
				cfg.APIKey = route.APIKey
				status.Origins["api_key"] = origin
				status.Missing = nil
			}
			cfg.Firewall = &route
			status.Notes = append(status.Notes, "routed through the "+route.Label)
		}
	}
	// Only now: a BYOK route above can clear Missing.
	status.Configured = len(status.Missing) == 0

	if override := strings.TrimSpace(os.Getenv("BELAI_BASE_URL")); override != "" {
		if cfg.BaseURL != "" && cfg.BaseURL != override {
			status.Notes = append(status.Notes, fmt.Sprintf("BELAI_BASE_URL overrides the base URL for %s", name))
		}
		cfg.BaseURL = override
		status.Origins["base_url"] = "$BELAI_BASE_URL"
	}
	// A saved profile or variable can hold a host from before the domain changed.
	cfg.BaseURL = brand.URL(cfg.BaseURL)

	return cfg, status
}

// resolveBuiltin fills cfg and status from the descriptor table. It keeps
// the exact origins and missing-field behavior of the previous switch arms.
func resolveBuiltin(cfg *Config, status *Status, d provider.Descriptor, src CredentialSource) {
	// cfg.API stays empty for built-in providers; only custom profiles carry
	// their surface so that request construction picks provider.New.
	cfg.Auth = d.Auth

	resolved := make(map[string]string, len(d.Fields))
	for _, f := range d.Fields {
		if v, origin, ok := src.Lookup(cfg.Provider, f.Name); ok {
			resolved[f.Name] = v
			status.Origins[f.Name] = origin
		} else if !f.Optional {
			status.Missing = append(status.Missing, f.Name)
		}
	}

	cfg.BaseURL = d.BaseURL
	if d.BaseURLBuilder != nil {
		cfg.BaseURL = d.BaseURLBuilder(resolved)
	}
	if d.BaseURLField != "" {
		if override, ok := resolved[d.BaseURLField]; ok && override != "" {
			cfg.BaseURL = override
			status.Origins["base_url"] = status.Origins[d.BaseURLField]
		} else if cfg.Provider == "cloudflare-ai-gateway" && cfg.BaseURL != "" {
			status.Origins["base_url"] = "default"
		}
	}

	// Preserve legacy base_url origins for local servers.
	switch cfg.Provider {
	case "ollama":
		if resolved["host"] == "" && resolved["port"] == "" && resolved["protocol"] == "" {
			status.Origins["base_url"] = "$OLLAMA_HOST"
		}
	case "llama-server":
		if resolved["host"] == "" && resolved["port"] == "" && resolved["protocol"] == "" {
			status.Origins["base_url"] = "default"
		}
	}

	// The first secret field is the provider's API key; local servers use a
	// placeholder because they do not authenticate over the wire.
	for _, f := range d.Fields {
		if f.Secret {
			cfg.APIKey = resolved[f.Name]
			break
		}
	}
	switch cfg.Provider {
	case "ollama":
		if cfg.APIKey == "" {
			cfg.APIKey = "ollama" // nosec GOSEC-G101 -- not a credential: the placeholder key local OpenAI-compatible servers expect
		}
	case "llama-server":
		if cfg.APIKey == "" {
			cfg.APIKey = "llama" // nosec GOSEC-G101 -- not a credential: the placeholder key local OpenAI-compatible servers expect
		}
	}
}

// resolveCustom fills cfg and status for a custom profile. When the profile
// carries a kind, its auth style, wire surface and tool method default from the
// template descriptor, and an optional template api_key does not make the
// provider unconfigured — the same placeholder the built-in local providers
// use is injected so newProvider's non-empty-key check still passes.
func resolveCustom(cfg *Config, status *Status, name string, prof provider.Profile, src CredentialSource) {
	cfg.BaseURL = prof.BaseURL
	cfg.Kind = prof.Kind
	cfg.API = prof.API
	cfg.Auth = prof.Auth

	if d, ok := provider.Template(prof.Kind); ok && prof.Kind != "" {
		if prof.Auth == "" {
			cfg.Auth = d.Auth
		}
		if prof.API == "" {
			cfg.API = d.Surface
		}
		// Only inherit the template's tool method when the surface actually
		// matches it; a hand-edited kind with a different surface keeps the
		// dialect's own detection.
		if prof.API == d.Surface {
			cfg.ToolMethod = d.ToolMethod
		}
	}
	if cfg.Model == "" && len(prof.Models) > 0 {
		cfg.Model = prof.Models[0]
	}
	if v, ok := prof.Vision[cfg.Model]; ok {
		cfg.Vision = &v
	}
	if key, origin, ok := src.Lookup(name, "api_key"); ok {
		cfg.APIKey = key
		status.Origins["api_key"] = origin
	} else {
		// Keyless custom provider: inject a harmless placeholder so the wire
		// layer's non-empty-key check passes. Whether the endpoint is actually
		// usable is the availability probe's call (its models endpoint must
		// answer); a server that really requires a key rejects the request
		// with a clear 401 at runtime instead of being gated here.
		cfg.APIKey = placeholderKey(prof.Kind)
	}
}

// placeholderKey returns the placeholder the keyless path injects. Local
// templates reuse the built-in local providers' placeholders; generic
// OpenAI-compatible endpoints get a neutral value keyless servers ignore.
func placeholderKey(kind string) string {
	switch kind {
	case "llama-server":
		return "llama"
	case "ollama":
		return "ollama"
	default:
		return "belai"
	}
}

// Resolve reads provider configuration from environment variables, mirroring
// Pi's resolution order: explicit provider flag, then BELAI_PROVIDER, then
// PI_PROVIDER, then a default of openai. BELAI_BASE_URL overrides the base
// URL for any provider (used by tests and proxies).
func Resolve(model, providerName string, env func(string) string) (Config, error) {
	return ResolveWithSource(model, providerName, env, EnvSource(env))
}

// ResolveWithSource is Resolve with an explicit CredentialSource. Passing a
// source that implements ProviderSource enables custom providers.
func ResolveWithSource(model, providerName string, env func(string) string, src CredentialSource) (Config, error) {
	name := strings.ToLower(strings.TrimSpace(providerName))
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(env("BELAI_PROVIDER")))
	}
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(env("PI_PROVIDER")))
	}
	if name == "" {
		name = "openai"
	}

	cfg, status := Prepare(model, name, src)
	if !status.Configured {
		envHints := envHintsFor(cfg.Provider, status.Missing)
		searched := []string{"environment"}
		if len(status.Missing) == 1 && status.Missing[0] == "provider" {
			searched = []string{"settings providers block"}
		}
		return Config{}, &NotConfiguredError{
			Provider: cfg.Provider,
			Missing:  status.Missing,
			EnvHints: envHints,
			Searched: searched,
		}
	}

	return cfg, nil
}

// ollamaBaseURL returns the effective Ollama base URL from the environment,
// or the localhost default. It is kept as a test seam.
func ollamaBaseURL() string {
	host := strings.TrimSpace(os.Getenv("OLLAMA_HOST"))
	if host == "" {
		return "http://localhost:11434/v1"
	}
	if !strings.Contains(host, "://") {
		host = "http://" + host
	}
	return strings.TrimRight(host, "/") + "/v1"
}

// buildOllamaBaseURL constructs an Ollama base URL from decomposed host, port,
// and protocol. Empty values default to localhost, 11434, and http. It is
// kept as a test seam.
func buildOllamaBaseURL(host, port, protocol string) string {
	if protocol == "" {
		protocol = "http"
	}
	if host == "" {
		host = "localhost"
	}
	if port == "" {
		port = "11434"
	}
	return protocol + "://" + host + ":" + port + "/v1"
}

// buildLlamaBaseURL constructs a llama.cpp base URL from decomposed host,
// port, and protocol. Empty values default to localhost, 8080, and http. It
// is kept as a test seam.
func buildLlamaBaseURL(host, port, protocol string) string {
	if protocol == "" {
		protocol = "http"
	}
	if host == "" {
		host = "localhost"
	}
	if port == "" {
		port = "8080"
	}
	return protocol + "://" + host + ":" + port + "/v1"
}

// chat sends a raw system+user exchange and returns the assistant reply text.
func chat(ctx context.Context, cfg Config, system, user string, client *http.Client) (string, error) {
	return doChat(ctx, cfg, system, []Turn{{Role: "user", Content: user}}, client)
}

// doChat is the blocking, non-tool classifier/chat shim.
func doChat(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client) (string, error) {
	return doChatWithPool(ctx, cfg, system, turns, client, nil)
}

func doChatWithPool(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, pool *nonce.Pool) (string, error) {
	a, err := SendTurnsWithTools(ctx, cfg, system, turns, client, pool, nil, nil)
	if err != nil {
		return "", err
	}
	return a.Text, nil
}

// NewClassifier returns a rolemanager.Classifier backed by the configured
// provider. The classifier uses cfg.Classifier when one was resolved, else the
// main config with reasoning off.
func NewClassifier(cfg Config, client *http.Client) rolemanager.Classifier {
	return NewClassifierWithRetry(cfg, client, nil)
}

// classifierFromConfig builds a rolemanager.Classifier that sends
// ClassifierPayload calls through the given resolved provider config. It is
// the single construction point shared by the guardrail classifier, the
// defined role classifier and every routed candidate classifier.
func classifierFromConfig(c Config, client *http.Client, onRetry func(resilience.Attempt)) rolemanager.Classifier {
	return &chatClassifier{cfg: c, client: client, onRetry: onRetry}
}

// chatClassifier is the tool-less chat call every role uses. It answers in one
// piece (Classify) or as the model writes (ClassifyStream), through the same
// request factory, retry policy and usage accounting as the main turn.
type chatClassifier struct {
	cfg     Config
	client  *http.Client
	onRetry func(resilience.Attempt)
}

// prepare applies the payload's budget and notes the model that will be asked.
// It is noted before the call, so a timeout or a provider error still names
// the model that was asked rather than the agent model. It also closes the
// payload's system prompt with the prose rules: every role prompt reaches a
// model through here, so this is the one place they are added, except for a
// payload whose reply is a single token.
func (c *chatClassifier) prepare(ctx context.Context, p rolemanager.ClassifierPayload) (context.Context, Config, rolemanager.ClassifierPayload) {
	if !repliesWithToken(p) {
		p.System = proserules.Append(p.System)
	}
	cfg := c.cfg
	if p.MaxTokens > 0 {
		cfg.MaxTokens = p.MaxTokens
	}
	rolemanager.NoteServedModel(ctx, cfg.Provider+"/"+cfg.Model)
	role := p.UseCase
	if role == "" {
		role = RoleSecurity
	}
	return withUsageRole(ctx, role), cfg, p
}

// repliesWithToken reports whether the payload's reply is parsed as one
// sentinel token. Those prompts stay as written: with the prose rules after
// "reply with a single token and nothing else", prompts were refused as a
// malformed classifier reply. Security payloads leave UseCase empty; the
// sentinel evaluators set AllowReasoningFallback.
func repliesWithToken(p rolemanager.ClassifierPayload) bool {
	return p.UseCase == "" || p.AllowReasoningFallback
}

func (c *chatClassifier) Classify(ctx context.Context, p rolemanager.ClassifierPayload) (string, error) {
	ctx, cfg, p := c.prepare(ctx, p)
	a, err := chatWithRetryAssistant(ctx, cfg, p.System, p.User, c.client, c.onRetry)
	if err != nil {
		return "", err
	}
	text := a.Text
	if p.AllowReasoningFallback && strings.TrimSpace(text) == "" {
		text = a.Reasoning
	}
	return text, nil
}

// ClassifyStream is Classify over the streaming transport: onText gets each
// piece of text as it arrives and the whole text is returned at the end. Only
// the answer text streams; reasoning is not shown.
func (c *chatClassifier) ClassifyStream(ctx context.Context, p rolemanager.ClassifierPayload, onText func(string)) (string, error) {
	ctx, cfg, p := c.prepare(ctx, p)
	ch, err := StreamTurnsWithTools(ctx, cfg, p.System, []Turn{{Role: "user", Content: p.User}}, c.client, nil, nil, nil, c.onRetry)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	var final *Assistant
	for chunk := range ch {
		if chunk.Err != nil {
			// Drain so the stream's goroutine can finish and close.
			go func() {
				for range ch {
				}
			}()
			return "", chunk.Err
		}
		if chunk.Text != "" {
			sb.WriteString(chunk.Text)
			if onText != nil {
				onText(chunk.Text)
			}
		}
		if chunk.Done && chunk.Assistant != nil {
			final = chunk.Assistant
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if sb.Len() == 0 && final != nil {
		// A transport that delivered the answer only in the closing chunk.
		if onText != nil && final.Text != "" {
			onText(final.Text)
		}
		return final.Text, nil
	}
	return sb.String(), nil
}

// mainClassifierConfig returns the main config with reasoning off, the shape
// the role classifier uses under "defined": the global provider/model serves
// every non-guardrail role-manager activity.
func mainClassifierConfig(cfg Config) Config {
	return Config{
		Provider: cfg.Provider,
		BaseURL:  cfg.BaseURL,
		APIKey:   cfg.APIKey,
		Model:    cfg.Model,
		Effort:   "none",
		API:      cfg.API,
		Auth:     cfg.Auth,
		Kind:     cfg.Kind,
		Firewall: cfg.Firewall,
		// The role calls on a tier ride that tier's fallbacks.
		Fallbacks:       cfg.Fallbacks,
		FallbackLatency: cfg.FallbackLatency,
	}
}

// NewClassifierWithRetry is NewClassifier with an onRetry callback invoked
// before each L1 backoff. A classifier config whose provider and model form a
// Jev Decisions model falls back to the main config: Jev is a Decisions model,
// never a chat model, so it must never receive chat/completions. The Jev
// security path wires the Decisions call separately in NewPipelineWithRetry.
func NewClassifierWithRetry(cfg Config, client *http.Client, onRetry func(resilience.Attempt)) rolemanager.Classifier {
	cc := GuardConfig(cfg)
	if isDecisionsTarget(cc.Provider, cc.Kind, cc.Model) {
		cc = mainClassifierConfig(cfg)
	}
	return classifierFromConfig(cc, client, onRetry)
}

// GuardConfig is the request config the security guard answers with. The
// order is: an explicit classifier.provider/model; else, under
// classifier.tier "fast", the fast-tier model; else the main model. The tier
// only changes which model answers — every required kind is still
// classified — and it is an explicit opt-in, because a smaller guard is less
// robust against prompt injection.
func GuardConfig(cfg Config) Config {
	cc := cfg.ClassifierOrDefault()
	out := cc.config()
	if cc.Tier == config.ClassifierTierFast && !cc.Explicit && cfg.Routing.Fast != nil {
		f := *cfg.Routing.Fast
		out.Provider, out.BaseURL, out.APIKey = f.Provider, f.BaseURL, f.APIKey
		out.Model, out.API, out.Auth, out.Kind = f.Model, f.API, f.Auth, f.Kind
	}
	return out
}

// NewRoleClassifier builds the classifier that serves the non-guardrail
// role-manager activities (mode select, goal/plan eval, compaction, goal
// contract, clarify, session name, agent eval). A fast use case (the sentinel
// roles and the goal contract) goes to the fast-tier model whenever one
// exists, under "defined" and "routed" alike, and never reaches Jev. Every
// other use case, and a fast one with no fast tier, takes the Jev-selected
// candidate under "routed", else the main config with reasoning off.
func NewRoleClassifier(cfg Config, client *http.Client, onRetry func(resilience.Attempt)) rolemanager.Classifier {
	main := classifierFromConfig(mainClassifierConfig(cfg), client, onRetry)
	var fast rolemanager.Classifier
	if cfg.Routing.Fast != nil {
		fast = classifierFromConfig(mainClassifierConfig(*cfg.Routing.Fast), client, onRetry)
	}
	if cfg.Routing.Kind != config.RoutingRouted || len(cfg.Routing.Candidates) == 0 {
		if fast == nil {
			return main
		}
		return tieredClassifier{main: main, fast: fast}
	}
	r := newRoutedClassifier(cfg, client, onRetry)
	r.fast = fast
	return r
}

// NewFastClassifier is the fast tier on its own, for a caller that runs it
// beside the main model whatever the use case. It is nil when there is no fast
// tier, or when the fast tier is the main model, which a second call would only
// repeat.
func NewFastClassifier(cfg Config, client *http.Client, onRetry func(resilience.Attempt)) rolemanager.Classifier {
	f := cfg.Routing.Fast
	if f == nil || (f.Provider == cfg.Provider && f.Model == cfg.Model) {
		return nil
	}
	return classifierFromConfig(mainClassifierConfig(*f), client, onRetry)
}

// tieredClassifier sends fast use cases to the fast tier and everything else
// to the main model.
type tieredClassifier struct {
	main, fast rolemanager.Classifier
}

func (t tieredClassifier) Classify(ctx context.Context, p rolemanager.ClassifierPayload) (string, error) {
	if IsFastUseCase(p.UseCase) {
		return t.fast.Classify(ctx, p)
	}
	return t.main.Classify(ctx, p)
}

// routedClassifier resolves a per-use-case classifier through Jev once, caches
// it, and delegates every later call for that use case to the cached winner.
// A fast use case never reaches Jev when a fast tier exists: it goes straight
// to the fast tier, so a one-token verdict or a deadline-bound draft is never
// handed to a slower pool model. A transport error, an inconclusive verdict,
// or a winner missing from the pool falls back to the defined main
// classifier.
type routedClassifier struct {
	main    rolemanager.Classifier
	fast    rolemanager.Classifier // nil when there is no fast tier
	pool    []RoutingCandidate
	jev     *jev.Client
	client  *http.Client
	onRetry func(resilience.Attempt)

	mu    sync.Mutex
	cache map[string]rolemanager.Classifier
}

func newRoutedClassifier(cfg Config, client *http.Client, onRetry func(resilience.Attempt)) *routedClassifier {
	return &routedClassifier{
		main:    classifierFromConfig(mainClassifierConfig(cfg), client, onRetry),
		pool:    cfg.Routing.Candidates,
		jev:     jevClientFor(cfg, cfg.Routing.JevToken, client),
		client:  client,
		onRetry: onRetry,
		cache:   map[string]rolemanager.Classifier{},
	}
}

func (r *routedClassifier) Classify(ctx context.Context, p rolemanager.ClassifierPayload) (string, error) {
	if r.fast != nil && IsFastUseCase(p.UseCase) {
		return r.fast.Classify(ctx, p)
	}
	c := r.forUseCase(ctx, p.UseCase)
	return c.Classify(ctx, p)
}

// forUseCase returns the cached classifier for a use case, resolving it once
// through Jev on first use. The empty use case resolves as "main".
func (r *routedClassifier) forUseCase(ctx context.Context, useCase string) rolemanager.Classifier {
	if useCase == "" {
		useCase = rolemanager.UseCaseMain
	}
	r.mu.Lock()
	if c, ok := r.cache[useCase]; ok {
		r.mu.Unlock()
		return c
	}
	r.mu.Unlock()

	candidates := make([]jev.Candidate, len(r.pool))
	for i, pc := range r.pool {
		candidates[i] = jev.Candidate{
			Key:      pc.Key,
			Provider: pc.Cfg.Provider,
			Model:    pc.Cfg.Model,
		}
	}
	if r.jev == nil {
		return r.cacheAndReturn(useCase, r.main)
	}
	start := time.Now()
	decision, err := r.jev.Route(ctx, useCase, candidates)
	if err != nil || decision.Key == "" {
		// Record why Jev did not settle it: a failed call carries its HTTP
		// status, so a failing Decisions endpoint is visible rather than a
		// silent switch to the default model.
		var status *int
		if err != nil {
			s := 0
			var de *jev.DecisionsError
			if errors.As(err, &de) {
				s = de.Status
			} else if st := decisions.StatusOf(err); st != 0 {
				s = st
			}
			status = &s
		}
		rolemanager.RecordRouteFallback(useCase, status, r.jev.Identity(), time.Since(start))
		return r.cacheAndReturn(useCase, r.main)
	}
	for _, pc := range r.pool {
		if pc.Key == decision.Key {
			// A Jev Decisions model is not a chat model: a routed winner that
			// is a Jev model falls back to the main classifier rather than
			// ever being asked to chat.
			if isDecisionsTarget(pc.Cfg.Provider, pc.Cfg.Kind, pc.Cfg.Model) {
				return r.cacheAndReturn(useCase, r.main)
			}
			return r.cacheAndReturn(useCase, classifierFromConfig(pc.Cfg, r.client, r.onRetry))
		}
	}
	return r.cacheAndReturn(useCase, r.main)
}

func (r *routedClassifier) cacheAndReturn(useCase string, c rolemanager.Classifier) rolemanager.Classifier {
	r.mu.Lock()
	r.cache[useCase] = c
	r.mu.Unlock()
	return c
}

func chatWithRetryAssistant(ctx context.Context, cfg Config, system, user string, client *http.Client, onRetry func(resilience.Attempt)) (Assistant, error) {
	return doChatWithPoolRetry(ctx, cfg, system, []Turn{{Role: "user", Content: user}}, client, nil, onRetry)
}

func doChatWithPoolRetry(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, pool *nonce.Pool, onRetry func(resilience.Attempt)) (Assistant, error) {
	if pool == nil {
		pool = nonce.New()
	}
	turns = egressTurns(turns, pool)
	a, err := sendTurnsWithTools(ctx, cfg, system, turns, client, nil, nil, onRetry)
	if err != nil {
		return Assistant{}, err
	}
	return a, nil
}

// NewPipeline builds a rolemanager.Pipeline from the resolved classifier
// config: the classifier (reasoning off by default) plus the chunked
// classify-all bounds and an optional verdict cache.
func NewPipeline(cfg Config, client *http.Client, cache *rolemanager.Cache) *rolemanager.Pipeline {
	return NewPipelineWithRetry(cfg, client, cache, nil)
}

// NewPipelineWithRetry is NewPipeline with an onRetry callback forwarded to
// the underlying classifiers so retries are visible to observers.
func NewPipelineWithRetry(cfg Config, client *http.Client, cache *rolemanager.Cache, onRetry func(resilience.Attempt)) *rolemanager.Pipeline {
	cc := cfg.ClassifierOrDefault()
	gc := GuardConfig(cfg)
	guardLabel := gc.Provider + "/" + gc.Model
	if cc.Decisions.On() {
		guardLabel = cc.Decisions.Label()
	}
	// The role classifier serves the non-guardrail role-manager activities and
	// follows the routing config (defined: main; routed: Jev). The guardrail
	// classifier serves security and always follows classifier.provider/model.
	role := NewRoleClassifier(cfg, client, onRetry)
	guard := securityGuard(cfg, client, onRetry)
	p := rolemanager.NewPipelineWithChunk(role, rolemanager.ChunkConfig{
		MaxBytes:    cc.Chunk.MaxBytes,
		Concurrency: cc.Chunk.Concurrency,
	})
	p.Cache = cache
	p.SetSecurityModelLabel(guardLabel)
	// Code comments and prose are read by the guardrail sentinel, which a
	// decision backend answers when one is set; never by the ML stack.
	p.SetText(guard, guardLabel, cc.Decisions.Backend == decisions.BackendSystemOne)
	p.SetTextBatched(cc.Decisions.Batch)
	if cfg.Security.Kind == "models" {
		var phase3 rolemanager.Classifier
		if cfg.Security.Phase3On {
			phase3 = guard
		}
		var sec rolemanager.Classifier
		if ml, err := buildSecurityClassifier(cfg.Security, phase3, guardLabel); err != nil {
			// Fail closed: a stack that failed to build is a classifier that
			// errors on every call, never a silent downgrade to the LLM path.
			sec = failingClassifier{err: err}
		} else {
			sec = ml
		}
		p.Security = sec
		p.SetMLSecurity(true)
		p.SetClassifierIdentity(mlclassify.OptionsIdentity(cfg.Security.Phase1, cfg.Security.Phase2, cfg.Security.Phase3On, cfg.Security.Phase2Deferred))
	} else {
		// LLM sentinel path: the guardrail is the classifier.provider/model
		// sentinel, separate from the role classifier.
		p.Security = guard
		p.SetMLSecurity(false)
	}
	return p
}

// securityGuard builds the guardrail security classifier. It follows
// classifier.provider/model: the full five-token LLM sentinel on the llm path,
// or phase 3 on the models path. When the classifier is a Jev Decisions model
// the guard sends its security checks to the Decisions API (one noul question
// per threat category) and falls back to the agent model — the chat
// classifier NewClassifierWithRetry already resolved to main — on an
// inconclusive verdict.
func securityGuard(cfg Config, client *http.Client, onRetry func(resilience.Attempt)) rolemanager.Classifier {
	cc := cfg.ClassifierOrDefault()
	guard := NewClassifierWithRetry(cfg, client, onRetry)
	// The Decisions call goes straight to OpenRouter. A firewall-routed
	// classifier's APIKey is the firewall's credential, which never leaves
	// its instance, so that classifier keeps the chat guard, which the
	// firewall carries.
	if cc.Decisions.On() {
		// A local or self-hosted decision backend answers the security
		// checks; it is never firewall-routed, and the chat guard (the main
		// model) answers whatever it hands off.
		return jev.NewSecurityWith(cc.Decisions.NewDecider(client), guard)
	}
	if jev.IsDecisionsModel(cc.Provider, cc.Model) && cc.Firewall == nil {
		models := append([]string{cc.Model}, decisionFallbacks(cc.Fallbacks)...)
		guard = jev.NewSecurity(func() (string, error) { return strings.TrimSpace(cc.APIKey), nil }, guard).WithModels(models...)
	}
	return guard
}

// failingClassifier returns a fixed error on every call, so a security stack
// that failed to build fails closed rather than silently downgrading.
type failingClassifier struct{ err error }

func (f failingClassifier) Classify(context.Context, rolemanager.ClassifierPayload) (string, error) {
	return "", f.err
}

// buildSecurityClassifier builds the mlclassify classifier stack for a
// resolved security config. phase3 is the narrowed LLM sentinel, or nil. A
// models-kind config with no resolvable phase model fails with an actionable
// error so the fail-closed pipeline tells the user which of the three ways
// out to take instead of repeating "no phase configured" on every prompt.
func buildSecurityClassifier(sc SecurityClassifierConfig, phase3 rolemanager.Classifier, phase3Label string) (*mlclassify.Classifier, error) {
	if sc.Phase1 == nil && sc.Phase2 == nil {
		return nil, errors.New(`classifier kind "models" is set but no phase model is available in this build: build belai with embedded models (just build-bert or just build-jailbreak), switch classifier.kind to "llm", or set an explicit classifier.phase1/phase2 model`)
	}
	opts := mlclassify.Options{
		Phase1:         sc.Phase1,
		Phase2:         sc.Phase2,
		Phase3:         phase3,
		Phase2Deferred: sc.Phase2Deferred,
		Phase3Label:    phase3Label,
		HFToken:        envHFToken,
	}
	return mlclassify.New(opts)
}

// PreloadClassifier eagerly builds the local ML classifier stack so a variant
// binary whose embedded model fails to load is a hard startup error rather
// than a silent downgrade. It is idempotent and cheap on repeat calls (models
// are cached); a non-models config is a no-op.
func PreloadClassifier(sc SecurityClassifierConfig) error {
	if sc.Kind != "models" {
		return nil
	}
	// Eagerly load and verify only embedded models. A variant binary whose
	// embedded model fails to load or verify is a hard startup error. Remote
	// phase models fetch their tokenizer at pipeline construction, never here,
	// so a no-classifier binary with a HuggingFace token does not block startup
	// on a network fetch.
	if sc.Phase1 != nil && sc.Phase1.Source != mlclassify.SourceEmbedded {
		sc.Phase1 = nil
	}
	if sc.Phase2 != nil && sc.Phase2.Source != mlclassify.SourceEmbedded {
		sc.Phase2 = nil
	}
	if sc.Phase1 == nil && sc.Phase2 == nil {
		return nil
	}
	_, err := buildSecurityClassifier(sc, nil, "")
	return err
}

// envHFToken resolves the HuggingFace token for remote phase models. Public
// models need no token, so a missing token is not an error here; the remote
// inference call surfaces a 401 if the model actually requires one.
func envHFToken() (string, error) {
	token, _, ok := EnvSource(os.Getenv).Lookup("huggingface", "api_key")
	if !ok {
		return "", nil
	}
	return token, nil
}

// SealSystem builds and seals the system prompt from trusted harness blocks.
//
// The provider and model come from cfg rather than the caller so that the
// three identities named in the prompt — harness, provider, model — always
// match the request actually being sent.
func SealSystem(cfg Config, pool *nonce.Pool, opts prompt.Options) (string, error) {
	if opts.Provider == "" {
		opts.Provider = cfg.Provider
	}
	if opts.Model == "" {
		opts.Model = cfg.Model
	}
	// The Pix Sandbox build adds the machine's own facts to an agent turn's
	// prompt; a tool-less turn (the classifier) never carries them, and no
	// other build sets the hook.
	toolsText := prompt.ToolsBlock(opts.Tools)
	if opts.Environment == "" && toolsText != "" && environmentFacts != nil {
		opts.Environment = environmentFacts()
	}
	stable, session, err := prompt.SystemParts(opts)
	if err != nil {
		return "", fmt.Errorf("build system prompt: %w", err)
	}
	// Two system blocks, stable first, so a change to the session part
	// leaves the stable block's bytes, and its cache entry, intact
	// (applyCacheBreakpoints marks the end of each).
	blocks := []rolemanager.SystemBlock{
		{Source: rolemanager.SourceHarness, Content: stable},
		{Source: rolemanager.SourceHarness, Content: session},
	}
	// The tool briefing is sealed as its own <tools> block. It is harness
	// text like the system block, but it describes a surface the harness
	// enforces elsewhere (the registry and the plan-mode gate), so keeping it
	// separately sealed means a forged tool list cannot ride in on the
	// system block's integrity hash.
	if toolsText != "" {
		blocks = append(blocks, rolemanager.SystemBlock{
			Source:  rolemanager.SourceHarness,
			Content: toolsText,
			Kind:    "tools",
		})
	}
	sealed, err := rolemanager.BuildSystemPrompt(blocks, pool)
	if err != nil {
		return "", fmt.Errorf("seal system prompt: %w", err)
	}
	// BuildSystemPrompt already verified and egressed the block; re-running
	// Egress here would re-scan the whole prompt for no effect.
	return sealed, nil
}

// requestProvider exchanges or refreshes the credential a request needs (a
// Copilot token, a Kiro access token and its profile) and builds the provider
// that sends it. It runs once per attempt, so each retry gets a fresh token.
func requestProvider(ctx context.Context, cfg Config) (p *provider.Provider, key, kiroProfile string, err error) {
	key = cfg.APIKey
	if cfg.Auth == provider.AuthCopilot {
		token, err := copilotExchanger.Token(ctx, cfg.APIKey)
		if err != nil {
			return nil, "", "", err
		}
		key = token.Value
	}
	if cfg.Auth == provider.AuthKiro && !cfg.Firewall.MintsKiroToken() {
		// The access token goes only to a pinned Kiro host (or a
		// loopback mock), whatever BELAI_BASE_URL says.
		if !kiroauth.AllowedAPIURL(cfg.BaseURL) {
			return nil, "", "", fmt.Errorf("refusing to send a kiro token to %q", cfg.BaseURL)
		}
		token, err := kiroRefresher.Token(ctx, cfg.APIKey)
		if err != nil {
			return nil, "", "", err
		}
		key, kiroProfile = token.Value, token.ProfileARN
	}
	if cfg.API != "" && !provider.Builtin(cfg.Provider) {
		p, err = provider.NewFromProfile(cfg.Provider, provider.Profile{BaseURL: cfg.BaseURL, API: cfg.API, Auth: cfg.Auth, Kind: cfg.Kind}, key)
	} else {
		p, err = provider.New(cfg.Provider, cfg.BaseURL, key)
	}
	if err != nil {
		return nil, "", "", err
	}
	return p, key, kiroProfile, nil
}

// buildRequest creates the sealed HTTP request for a provider.
// It is the single place where a chat/completions request is built,
// guarding against the streaming path drifting from the sealed path.
// The returned dialect is the structural guarantee: SendTurnsWithTools and
// decodeDelta consume the same dialect that built the request, so they cannot
// drift.
// newRequestFactory returns a factory that builds an HTTP request for the
// provider, plus the dialect resolved once for the turn. The factory can be
// called repeatedly during retry; the dialect stays identical across attempts.
func newRequestFactory(cfg Config, system string, turns []Turn, stream bool, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef) (func(context.Context) (*http.Request, error), dialect, error) {
	d, err := resolveDialect(cfg)
	if err != nil {
		return nil, dialect{}, err
	}
	// A session-stored tool method (from detection or provider correction)
	// wins over the dialect's default.
	if cfg.ToolMethod != ToolMethodNone {
		d.method = cfg.ToolMethod
	}
	if d.kind == kindKiro {
		d.kiroBase, d.kiroModel = cfg.BaseURL, cfg.Model
	}

	// Copilot token exchange and provider construction live inside the factory
	// so each retry attempt gets a fresh token and a fresh request.
	factory := func(ctx context.Context) (*http.Request, error) {
		p, key, kiroProfile, err := requestProvider(ctx, cfg)
		if err != nil {
			return nil, err
		}

		var reasoningEffort string
		if d.effort && reasoningEnabled(cfg.Effort) {
			reasoningEffort = strings.ToLower(strings.TrimSpace(cfg.Effort))
		}
		var streamOpts *wire.OpenAIStreamOptions
		if stream && d.usage {
			streamOpts = &wire.OpenAIStreamOptions{IncludeUsage: true}
		}

		// Repair any assistant turns whose tool_calls never received a matching
		// tool result in the stored transcript. Synthetic results are added to
		// the outbound payload only and are never written to session storage.
		// Tool results are otherwise sent exactly as they were recorded: the
		// history is only ever shortened by the agent's clearing step and by
		// compaction, never per request, so the prefix stays cacheable.
		turns = synthesizeDanglingToolResults(turns)
		// Kiro decides from its live catalogue below; every other surface
		// decides from the model id.
		if d.kind != kindKiro {
			turns = prepareImages(turns, cfg.AcceptsImages())
		}

		switch d.kind {
		case kindKiro:
			// The live catalogue decides what may ride in
			// additionalModelRequestFields and whether images go out.
			info := kiroModelInfo(ctx, cfg.BaseURL, cfg.Model, key, kiroProfile, cfg.Firewall)
			req := buildKiroRequest(cfg.Model, system, turns, openAITools, kiroProfile, info.Images)
			req.AdditionalModelRequestFields = info.RequestFields(reasoningEffort, cfg.MaxTokens)
			return p.NewKiroRequest(req)
		case kindWorkersAI:
			return p.NewWorkersAIRequest(cfg.Model, wire.WorkersAIRequest{
				Messages:  buildOpenAIMessages(system, turns, d.method),
				Stream:    stream,
				MaxTokens: cfg.MaxTokens,
				Tools:     openAITools,
			})
		case kindAnthropicMessages:
			maxTokens := maxTokensOr(cfg.MaxTokens, anthropicDefaultMaxTokens(cfg, stream))
			thinking, outputConfig := anthropicThinking(cfg, d, maxTokens)
			// Signed thinking is replayed only to the model that produced it,
			// and only while thinking is on for this request.
			replayFor := ""
			if thinking != nil || (d.thinking && models.Thinking(cfg.Provider, cfg.Model) == models.StyleAlways) {
				replayFor = ThinkingSource(cfg)
			}
			req := wire.AnthropicMessagesRequest{
				Model:        cfg.Model,
				MaxTokens:    maxTokens,
				System:       system,
				Messages:     buildAnthropicMessages(turns, replayFor),
				Stream:       stream,
				Tools:        anthropicTools,
				ToolChoice:   anthropicToolChoice(len(anthropicTools)),
				Thinking:     thinking,
				OutputConfig: outputConfig,
			}
			if d.cache {
				applyCacheBreakpoints(&req, cfg.CacheTTL)
			}
			if isPing(ctx) {
				pingRequest(&req)
			}
			return d.messagesRequest(p, req)
		default:
			req := wire.OpenAIChatRequest{
				Model:           WireModel(cfg.Provider, cfg.Model),
				Messages:        buildOpenAIMessages(system, turns, d.method),
				Stream:          stream,
				MaxTokens:       cfg.MaxTokens,
				Tools:           openAITools,
				ToolChoice:      toolChoice(len(openAITools)),
				ReasoningEffort: reasoningEffort,
				StreamOptions:   streamOpts,
			}
			if req.MaxTokens <= 0 && stream {
				// Only a catalogue entry is trusted here: an OpenAI-compatible
				// relay may cap a model lower than its vendor does.
				req.MaxTokens = min(models.CatalogMaxOutput(cfg.Provider, cfg.Model), streamMaxTokens)
			}
			if d.maxCompletion {
				req.MaxCompletionTokens, req.MaxTokens = req.MaxTokens, 0
			}
			if cfg.Provider == "openai" {
				req.PromptCacheKey = promptCacheKey(system)
			}
			httpReq, err := d.chatRequest(p, req)
			if err == nil && p.Auth() == provider.AuthCopilot && requestHasImages(req.Messages) {
				// Copilot's chat endpoint refuses image parts unless the
				// request says it is a vision request.
				httpReq.Header.Set("Copilot-Vision-Request", "true")
			}
			return httpReq, err
		}
	}
	if cfg.Firewall != nil {
		inner := factory
		factory = func(ctx context.Context) (*http.Request, error) {
			req, err := inner(ctx)
			if err == nil {
				applyFirewall(ctx, cfg, req.Header)
			}
			return req, err
		}
	}
	if cfg.Firewall == nil && cfg.Kind == provider.KindKeleustesBroker {
		inner := factory
		factory = func(ctx context.Context) (*http.Request, error) {
			req, err := inner(ctx)
			if err == nil {
				applyBrokerNonceMode(ctx, cfg, req.Header)
			}
			return req, err
		}
	}
	return factory, d, nil
}

// buildRequest is the one-shot shim over newRequestFactory. It is kept for
// callers that already resolve the request once, and so the test suite keeps
// passing without edits.
func buildRequest(ctx context.Context, cfg Config, system string, turns []Turn, stream bool, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef) (*http.Request, dialect, error) {
	factory, d, err := newRequestFactory(cfg, system, turns, stream, openAITools, anthropicTools)
	if err != nil {
		return nil, d, err
	}
	req, err := factory(ctx)
	return req, d, err
}

// Assistant is the structured result from a model turn.
type Assistant struct {
	Text       string
	Reasoning  string
	ToolCalls  []rolemanager.ToolCall
	Stop       bool
	Usage      *transcript.Usage // provider-reported usage, when available
	StopReason string
	// Thinking is the turn's signed thinking, in order, for replay on the
	// next request of a tool loop (see Turn.Thinking).
	Thinking []ThinkingBlock
}

// SendTurns sends a conversation and returns the assistant reply, including
// any tool calls the model emitted.
func SendTurns(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client) (Assistant, error) {
	return SendTurnsWithTools(ctx, cfg, system, turns, client, nil, nil, nil)
}

// SendTurnsWithTools is SendTurns with tool definitions advertised to the model.
// The turns are sanitised and egress-verified before being serialised.
func SendTurnsWithTools(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, pool *nonce.Pool, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef) (Assistant, error) {
	if pool == nil {
		pool = nonce.New()
	}
	turns = egressTurns(turns, pool)
	return sendTurnsWithTools(ctx, cfg, system, turns, client, openAITools, anthropicTools, nil)
}

// httpResult is the minimal per-attempt output for the retry loop.
type httpResult struct {
	body   []byte
	status int
	// limits are the plan limits the response headers reported: numbers only.
	limits []budget.PlanLimit
}

// defaultRetryPolicy is the L1 policy for model provider calls.
var defaultRetryPolicy = resilience.Policy{
	MaxAttempts: 3,
	Base:        500 * time.Millisecond,
	Cap:         8 * time.Second,
	Ceiling:     60 * time.Second,
	Jitter:      0.25,
}

// sendTurnsWithTools is the core blocking request/response path. The caller
// must already have sanitised and egress-verified turns. L1 retry wraps the
// request factory plus roundTrip so pre-first-byte failures (status and
// transport) are retried without consuming the iteration budget.
func sendTurnsWithTools(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef, onRetry func(resilience.Attempt)) (Assistant, error) {
	return withFallbacks(ctx, cfg, func(ctx context.Context, c Config, failover bool) (Assistant, error) {
		return sendTurnsOnce(ctx, c, system, turns, client, openAITools, anthropicTools, onRetry, failover)
	})
}

// sendTurnsOnce is one model's blocking call. failover marks a model with a
// fallback after it: it gives up sooner, and within the latency threshold.
func sendTurnsOnce(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef, onRetry func(resilience.Attempt), failover bool) (Assistant, error) {
	if client == nil {
		client = httpclient.Default()
	}
	factory, d, err := newRequestFactory(cfg, system, turns, false, openAITools, anthropicTools)
	if err != nil {
		return Assistant{}, err
	}
	noteKeepAlive(ctx, cfg, d, system, turns, openAITools, anthropicTools, factory)
	redact := func(s string) string {
		return strings.ReplaceAll(s, cfg.APIKey, "<redacted>")
	}

	do := func(ctx context.Context) (httpResult, error) {
		req, err := factory(ctx)
		if err != nil {
			return httpResult{}, err
		}
		body, status, limits, err := roundTripLimits(ctx, client, req, cfg, redact)
		if err != nil {
			return httpResult{}, err
		}
		return httpResult{body: body, status: status, limits: limits}, nil
	}

	policy, classifier := retryFor(failover)
	attempt := do
	if failover {
		attempt = func(ctx context.Context) (httpResult, error) {
			return latencyGuard(ctx, cfg.FallbackLatency, false, do)
		}
	}
	res, err := resilience.Do(ctx, policy, classifier, attempt, onRetry)
	if err != nil {
		cfg.KeepAlive.finish()
		return Assistant{}, err
	}

	var a Assistant
	switch d.kind {
	case kindKiro:
		a, err = parseKiro(res.body, res.status, d.kiroMaxInput())
	case kindWorkersAI:
		a, err = parseWorkersAI(res.body, res.status, redact)
	case kindAnthropicMessages:
		a, err = parseAnthropic(res.body, res.status, redact)
	default:
		a, err = parseOpenAIChat(res.body, res.status, redact)
	}
	if err != nil {
		return Assistant{}, err
	}
	// Every non-streaming call — role-manager, classifier, evaluator and the
	// blocking main-turn sender — completes here.
	reportUsage(ctx, cfg, system, turns, a, toolDefTokens(openAITools, anthropicTools), res.limits)
	return a, nil
}

func parseWorkersAI(body []byte, status int, redact func(string) string) (Assistant, error) {
	var wr wire.WorkersAIResponse
	if err := json.Unmarshal(body, &wr); err != nil {
		return Assistant{}, fmt.Errorf("decode workers ai response (%d): %w", status, err)
	}
	if !wr.Success {
		return Assistant{}, fmt.Errorf("workers ai error: %+v", wr.Errors)
	}
	if len(wr.Result.Choices) > 0 {
		msg := wr.Result.Choices[0].Message
		var calls []rolemanager.ToolCall
		for _, tc := range msg.ToolCalls {
			args, err := parseToolCallArgs(tc.Function.Arguments)
			if err != nil {
				// Hand the raw text on: the agent salvages it or answers the
				// call with a "malformed arguments" result the model can fix.
				// Failing the whole response threw away a long turn over one
				// bad call.
				calls = append(calls, rolemanager.ToolCall{ID: tc.ID, Name: tc.Function.Name, RawArgs: rawToolArgs(tc.Function.Arguments)})
				continue
			}
			calls = append(calls, rolemanager.ToolCall{ID: tc.ID, Name: tc.Function.Name, Args: args})
		}
		return Assistant{Text: msg.Content, Reasoning: msg.ReasoningContent, ToolCalls: calls}, nil
	}
	return Assistant{Text: wr.Result.Response}, nil
}

func parseOpenAIChat(body []byte, status int, redact func(string) string) (Assistant, error) {
	_ = redact
	var cr wire.OpenAIChatResponse
	if err := json.Unmarshal(body, &cr); err != nil {
		return Assistant{}, fmt.Errorf("decode openai chat response (%d): %w", status, err)
	}
	if len(cr.Choices) == 0 {
		return Assistant{}, fmt.Errorf("openai chat response has no choices")
	}
	msg := cr.Choices[0].Message
	var calls []rolemanager.ToolCall
	for _, tc := range msg.ToolCalls {
		args, err := parseToolCallArgs(tc.Function.Arguments)
		if err != nil {
			// As above: the agent salvages or reports malformed arguments.
			calls = append(calls, rolemanager.ToolCall{ID: tc.ID, Name: tc.Function.Name, RawArgs: rawToolArgs(tc.Function.Arguments)})
			continue
		}
		calls = append(calls, rolemanager.ToolCall{ID: tc.ID, Name: tc.Function.Name, Args: args})
	}
	stop := cr.Choices[0].FinishReason == "stop" || cr.Choices[0].FinishReason == "end_turn"
	var usage *transcript.Usage
	if cr.Usage.TotalTokens > 0 {
		usage = &transcript.Usage{
			PromptTokens:     cr.Usage.PromptTokens,
			CompletionTokens: cr.Usage.CompletionTokens,
			TotalTokens:      cr.Usage.TotalTokens,
			CacheReadTokens:  wire.CachedPromptTokens(cr.Usage, cr.Timings),
		}
	}
	return Assistant{Text: msg.Content, Reasoning: msg.ReasoningContent, ToolCalls: calls, Stop: stop, Usage: usage, StopReason: cr.Choices[0].FinishReason}, nil
}

func parseAnthropic(body []byte, status int, redact func(string) string) (Assistant, error) {
	_ = redact
	var ar wire.AnthropicMessagesResponse
	if err := json.Unmarshal(body, &ar); err != nil {
		return Assistant{}, fmt.Errorf("decode anthropic response (%d): %w", status, err)
	}
	var b strings.Builder
	var reasoning strings.Builder
	var calls []rolemanager.ToolCall
	var thinking []ThinkingBlock
	for _, c := range ar.Content {
		switch c.Type {
		case "thinking":
			reasoning.WriteString(c.Thinking)
			thinking = append(thinking, ThinkingBlock{Thinking: c.Thinking, Signature: c.Signature})
		case "redacted_thinking":
			thinking = append(thinking, ThinkingBlock{Redacted: true, Data: c.Data})
		default:
			b.WriteString(c.Text)
		}
		if c.Type == "tool_use" {
			calls = append(calls, rolemanager.ToolCall{
				ID:   c.ID,
				Name: c.Name,
				Args: c.Input,
			})
		}
	}
	usage := &transcript.Usage{
		PromptTokens:     ar.Usage.InputTokens + ar.Usage.CacheReadInputTokens + ar.Usage.CacheCreationInputTokens,
		CompletionTokens: ar.Usage.OutputTokens,
		CacheReadTokens:  ar.Usage.CacheReadInputTokens,
		CacheWriteTokens: ar.Usage.CacheCreationInputTokens,
	}
	return Assistant{Text: b.String(), Reasoning: reasoning.String(), ToolCalls: calls, Usage: usage, StopReason: ar.StopReason, Thinking: thinking}, nil
}

// synthesizeDanglingToolResults inserts synthetic "No result provided"
// tool-role turns for every tool_call that has no matching tool turn in the
// transcript. It works on a copy: the original stored turns are never mutated.
func synthesizeDanglingToolResults(turns []Turn) []Turn {
	resolved := make(map[string]bool)
	for _, t := range turns {
		if t.Role == "tool" && t.ToolCallID != "" {
			resolved[t.ToolCallID] = true
		}
	}
	out := make([]Turn, 0, len(turns))
	for _, t := range turns {
		out = append(out, t)
		if t.Role != "assistant" || len(t.ToolCalls) == 0 {
			continue
		}
		for _, tc := range t.ToolCalls {
			if tc.ID != "" && !resolved[tc.ID] {
				out = append(out, Turn{
					Role:       "tool",
					Content:    "No result provided",
					ToolCallID: tc.ID,
					ToolName:   tc.Name,
				})
			}
		}
	}
	return out
}

// ClearedToolResult replaces a tool result the agent has cleared from the
// history to bound its context. The model is told the bytes are gone rather
// than handed a truncated head it might mistake for the whole file.
const ClearedToolResult = "[result cleared — re-Read if needed]"

// ClearToolResult replaces a tool turn's content with ClearedToolResult and
// drops the egress memo, so the next request seals the placeholder instead of
// the old bytes. It reports whether the turn changed. Only tool turns clear.
func (t *Turn) ClearToolResult() bool {
	if t.Role != "tool" || t.Content == ClearedToolResult {
		return false
	}
	t.Content = ClearedToolResult
	// A cleared result also lets go of the image it carried.
	t.Attachments = imageless(t.Attachments)
	t.egrossed = ""
	return true
}

func buildOpenAIMessages(system string, turns []Turn, method wire.ToolMethod) []wire.OpenAIChatMessage {
	msgs := make([]wire.OpenAIChatMessage, 0, len(turns)+1)
	if system != "" {
		msgs = append(msgs, wire.OpenAIChatMessage{Role: "system", Content: system})
	}
	// chat/completions has no image seat on a tool message, so a tool's image
	// follows as a user message. It is held until the run of tool results that
	// answers one assistant turn ends, because a user message in the middle
	// of that run breaks the tool-call pairing.
	var pendingImages []wire.OpenAIChatMessage
	for _, t := range turns {
		if t.Role != "tool" && len(pendingImages) > 0 {
			msgs = append(msgs, pendingImages...)
			pendingImages = nil
		}
		switch t.Role {
		case "assistant":
			msg := wire.OpenAIChatMessage{Role: t.Role, Content: t.Content}
			for _, tc := range t.ToolCalls {
				args := string(tc.RawArgs)
				if args == "" {
					b, _ := json.Marshal(tc.Args)
					args = string(b)
				}
				var argsJSON json.RawMessage
				if method == wire.ToolMethodObject {
					argsJSON = wire.NewObjectToolCallArgs(args)
				} else {
					argsJSON = wire.NewStringToolCallArgs(args)
				}
				msg.ToolCalls = append(msg.ToolCalls, wire.OpenAIToolCall{
					ID:   tc.ID,
					Type: "function",
					Function: wire.ToolCallFunction{
						Name:      tc.Name,
						Arguments: argsJSON,
					},
				})
			}
			if t.Content == "" && len(msg.ToolCalls) == 0 {
				continue
			}
			msgs = append(msgs, msg)
		case "tool":
			msgs = append(msgs, wire.OpenAIChatMessage{Role: "tool", Content: t.Content, ToolCallID: t.ToolCallID, Name: t.ToolName})
			if imgs := turnImages(t); len(imgs) > 0 {
				pendingImages = append(pendingImages, wire.OpenAIChatMessage{
					Role:    "user",
					Content: "[harness: the image below is the result of the " + t.ToolName + " call above]",
					Images:  imgs,
				})
			}
		default:
			// A user's attached image rides on the message itself, as
			// image_url parts after the text.
			msgs = append(msgs, wire.OpenAIChatMessage{Role: t.Role, Content: t.Content, Images: turnImages(t)})
		}
	}
	msgs = append(msgs, pendingImages...)
	return msgs
}

// buildAnthropicMessages renders turns as Anthropic messages. replayFor is the
// ThinkingSource whose signed thinking blocks are echoed back ahead of the
// turn's text and tool_use blocks; empty replays none. Thinking recorded
// under any other source is dropped: its signature would not verify.
func buildAnthropicMessages(turns []Turn, replayFor string) []wire.AnthropicMessage {
	msgs := make([]wire.AnthropicMessage, 0, len(turns))
	for _, t := range turns {
		switch t.Role {
		case "assistant":
			if t.Content == "" && len(t.ToolCalls) == 0 {
				continue
			}
			blocks := make([]wire.AnthropicRequestBlock, 0, 1+len(t.ToolCalls)+len(t.Thinking))
			if replayFor != "" && t.ThinkingModel == replayFor {
				for _, th := range t.Thinking {
					blocks = append(blocks, th.requestBlock())
				}
			}
			if t.Content != "" {
				blocks = append(blocks, wire.AnthropicRequestBlock{Type: "text", Text: t.Content})
			}
			for _, tc := range t.ToolCalls {
				input := tc.Args
				if tc.RawArgs != "" {
					var rawInput map[string]any
					_ = json.Unmarshal([]byte(tc.RawArgs), &rawInput)
					input = rawInput
				}
				blocks = append(blocks, wire.AnthropicRequestBlock{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: input})
			}
			msgs = append(msgs, wire.NewAnthropicBlockMessage(t.Role, blocks))
		case "tool":
			// Anthropic tool results re-enter as a user message carrying a
			// tool_result block keyed to the originating tool_use id.
			result := wire.AnthropicRequestBlock{Type: "tool_result", ToolUseID: t.ToolCallID, Content: t.Content}
			// An image the tool returned rides inside the tool_result, after
			// its text, as the API's block form.
			if imgs := imageAttachments(t.Attachments); len(imgs) > 0 {
				result.Parts = []wire.AnthropicRequestBlock{{Type: "text", Text: t.Content}}
				for _, a := range imgs {
					result.Parts = append(result.Parts, wire.NewAnthropicImageBlock(a.MediaType, a.Data))
				}
			}
			// The results of one assistant turn's parallel calls share one
			// user message, as the API asks. Separate messages teach the
			// model to stop calling tools in parallel, and each one is a
			// position the cache breakpoint's 20-position lookback must
			// cross to find the previous request's entry.
			if n := len(msgs); n > 0 && isToolResultMessage(msgs[n-1]) {
				prev := msgs[n-1].Content.([]wire.AnthropicRequestBlock)
				msgs[n-1].Content = append(prev[:len(prev):len(prev)], result)
				continue
			}
			msgs = append(msgs, wire.NewAnthropicBlockMessage("user", []wire.AnthropicRequestBlock{result}))
		default:
			if imgs := imageAttachments(t.Attachments); len(imgs) > 0 {
				// A user's attached image is a block beside the text: the
				// images first, as the API recommends, then the words.
				blocks := make([]wire.AnthropicRequestBlock, 0, 1+len(imgs))
				for _, a := range imgs {
					blocks = append(blocks, wire.NewAnthropicImageBlock(a.MediaType, a.Data))
				}
				if t.Content != "" {
					blocks = append(blocks, wire.AnthropicRequestBlock{Type: "text", Text: t.Content})
				}
				msgs = append(msgs, wire.NewAnthropicBlockMessage(t.Role, blocks))
				continue
			}
			msgs = append(msgs, wire.NewAnthropicTextMessage(t.Role, t.Content))
		}
	}
	return msgs
}

// isToolResultMessage reports whether m is a user message of tool_result
// blocks only, the shape a run of tool turns renders as.
func isToolResultMessage(m wire.AnthropicMessage) bool {
	blocks, ok := m.Content.([]wire.AnthropicRequestBlock)
	if m.Role != "user" || !ok || len(blocks) == 0 {
		return false
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			return false
		}
	}
	return true
}

// chatMessages builds an OpenAI-style message list with an optional system
// message followed by the user message.
func chatMessages(system, user string) []wire.OpenAIChatMessage {
	msgs := make([]wire.OpenAIChatMessage, 0, 2)
	if system != "" {
		msgs = append(msgs, wire.OpenAIChatMessage{Role: "system", Content: system})
	}
	return append(msgs, wire.OpenAIChatMessage{Role: "user", Content: user})
}

// Run sends one prompt — sanitized, sealed with a nonce/integrity delimiter,
// and egress-verified — and returns the completion text.
func Run(ctx context.Context, cfg Config, userPrompt string, client *http.Client) (string, error) {
	out, err := RunTurns(ctx, cfg, []Turn{{Role: "user", Content: userPrompt}}, client)
	if err != nil {
		return "", err
	}
	return out, nil
}

// RunTurns sends a conversation history and returns the latest assistant reply.
func RunTurns(ctx context.Context, cfg Config, turns []Turn, client *http.Client) (string, error) {
	return RunTurnsWithPool(ctx, cfg, turns, client, nonce.New(), prompt.Options{})
}

// RunTurnsWithPool is RunTurns with a caller-provided nonce pool so that
// multi-turn sessions reuse the same pool across requests.
func RunTurnsWithPool(ctx context.Context, cfg Config, turns []Turn, client *http.Client, pool *nonce.Pool, opts prompt.Options) (string, error) {
	if client == nil {
		client = httpclient.Default()
	}
	if pool == nil {
		pool = nonce.New()
	}
	verifiedSystem, err := SealSystem(cfg, pool, opts)
	if err != nil {
		return "", err
	}

	return doChatWithPool(ctx, cfg, verifiedSystem, turns, client, pool)
}

// StopReason is why a goal pass loop ended.
type StopReason string

// Goal-loop stop reasons.
const (
	StopComplete   StopReason = "complete"   // the evaluator accepted GOAL_COMPLETE
	StopStalled    StopReason = "stalled"    // repeated or unproductive passes
	StopWithheld   StopReason = "withheld"   // the classifier withheld what the goal needs
	StopMaxPasses  StopReason = "max_passes" // resilience.max_passes reached
	StopRunCap     StopReason = "run_cap"    // a run cap (docs/run-caps.md) was reached and the run was not extended
	StopEvaluator  StopReason = "evaluator"  // the goal evaluator failed or stopped the loop
	StopCancelled  StopReason = "cancelled"  // the context ended
	StopError      StopReason = "error"      // any other failure
	StopIncomplete StopReason = "incomplete" // ended with a verdict short of complete
	// StopCoordinated is a fleet worker's goal that ended because the forge
	// coordinator took over publishing its branch (internal/agent/coordfact.go).
	StopCoordinated StopReason = "coordinated"
	// StopDecided is a fleet worker's goal that ended because the worker recorded
	// how its item ends with KanbanOutcome (internal/agent/passloop.go).
	StopDecided StopReason = "decided"
)

// Result captures what the noninteractive pipeline decided and produced.
type Result struct {
	SanitizedPrompt  string
	SecuritySentinel rolemanager.Sentinel
	ModeDecision     rolemanager.ModeDecision
	Reply            string
	Usage            *transcript.Usage // provider-reported usage on the final turn
	// GoalSentinel is how a goal-mode pass loop ended (empty in agent/plan
	// mode). Passes is how many passes the loop ran.
	GoalSentinel rolemanager.GoalSentinel
	// PlanSentinel is how a plan-mode pass loop ended (empty in agent/goal
	// mode). It is kept separate from GoalSentinel so the two modes' verdicts
	// never share a field or a presentation.
	PlanSentinel rolemanager.PlanSentinel
	// PlanPath is the absolute filesystem path of the recorded plan file for
	// a plan-mode turn. Empty in agent/goal mode or when recording failed.
	PlanPath string
	// PlanName is the plan slug recorded from the prompt. Empty in agent/goal
	// mode or when recording failed.
	PlanName string
	// PlanText is the plan the model deliberately authored via the ExitPlanMode
	// plan argument. Empty when the turn exited plan mode through the
	// evaluator rather than an explicit ExitPlanMode call.
	PlanText string
	Passes   int
	// StopReason is why a goal-mode pass loop ended, as a harness fact
	// (StopComplete, StopStalled, …); empty outside goal mode. A caller that
	// must act on the outcome — a fleet worker releasing its item — reads it
	// instead of matching warning text.
	StopReason StopReason
	// AsksWithheld names the tools whose calls were withheld because they
	// needed a permission ask and nobody could be asked.
	AsksWithheld []string
	// Clarify is set when a plan-mode turn ended by asking the user
	// (AskUserQuestion). The agent asks and runs the answers as a new
	// agent-mode turn; a caller that sees it set was not able to ask.
	Clarify *clarify.Questionnaire
}

// Engage runs the full noninteractive Role Manager pipeline: sanitize, then
// security-classify (refusing any non-SAFE sentinel), then optionally
// mode-classify, then send the sanitized prompt and return the reply.
func Engage(ctx context.Context, cfg Config, prompt string, detectMode bool, client *http.Client) (Result, error) {
	return EngageWithPosture(ctx, cfg, prompt, detectMode, client, posture.Defaults())
}

// EngageWithPosture is Engage with an explicit posture policy.
func EngageWithPosture(ctx context.Context, cfg Config, prompt string, detectMode bool, client *http.Client, pol posture.Policy) (Result, error) {
	if client == nil {
		client = httpclient.Default()
	}
	clean := sanitize.Sanitize(prompt)
	res := Result{SanitizedPrompt: clean}

	pipe := NewPipeline(cfg, client, nil)

	dec, err := pipe.Admit(ctx, clean, "prompt", pol)
	if err != nil {
		return res, err
	}
	if dec.Action != rolemanager.ActionProceed {
		return res, &rolemanager.RefusalError{Sentinel: dec.Sentinel}
	}
	res.SecuritySentinel = dec.Sentinel

	// Mode detection: prefer Jev when enabled, fall back to the LLM classifier,
	// and resolve headlessly in the non-interactive CLI. Keep the old length
	// limit and named-agent behaviours that DecideMode used to enforce.
	det, err := rolemanager.Detect(ctx, NewModeDetector(cfg), pipe.Classifier, rolemanager.DetectInput{Prompt: clean})
	if err != nil {
		return res, err
	}
	intent, _ := rolemanager.Resolve(det, rolemanager.ModeHint{}, false)
	limit := rolemanager.DefaultGoalPromptLengthLimit
	if intent == rolemanager.IntentGoal && utf8.RuneCountInString(clean) > limit {
		intent = rolemanager.IntentAgent
		res.ModeDecision = intent.Decision(det.Handoff)
		res.ModeDecision.Warning = fmt.Sprintf("prompt exceeds the goal mode length limit (%d); engaging default agent mode", limit)
	} else {
		res.ModeDecision = intent.Decision(det.Handoff)
	}
	if res.ModeDecision.Mode == modes.ModeAgent {
		if agentName := rolemanager.ExtractAgentName(clean); agentName != "" {
			res.ModeDecision.AgentName = agentName
			res.ModeDecision.AppendCarrier = true
		}
	}

	reply, err := Run(ctx, cfg, clean, client)
	if err != nil {
		return res, err
	}
	res.Reply = reply
	return res, nil
}

// dropIdleConns closes the client's idle pooled connections after a transport
// failure, so the retry dials fresh instead of reusing an HTTP/2 connection
// the peer just reset or sent GOAWAY on. In-flight streams are untouched. A
// cancelled turn is not a connection fault and leaves the pool alone.
func dropIdleConns(ctx context.Context, client *http.Client) {
	if client == nil || ctx.Err() != nil {
		return
	}
	client.CloseIdleConnections()
}

func roundTrip(ctx context.Context, client *http.Client, req *http.Request, cfg Config, redact func(string) string) ([]byte, int, error) {
	body, status, _, err := roundTripLimits(ctx, client, req, cfg, redact)
	return body, status, err
}

// roundTripLimits is roundTrip that also returns the plan limits a successful
// response's headers reported. The headers never leave this function: only the
// parsed numbers do.
func roundTripLimits(ctx context.Context, client *http.Client, req *http.Request, cfg Config, redact func(string) string) ([]byte, int, []budget.PlanLimit, error) {
	// A blocking reply's headers arrive only when the completion is done, so
	// it must not run under the streaming path's 30s header bound.
	client = httpclient.ForBlocking(client)
	req = req.WithContext(ctx)
	calltrace.Apply(ctx, req.Header)
	applySessionAffinity(ctx, cfg, req.Header)
	resp, err := firewallClient(client, cfg).Do(req)
	if err != nil {
		dropIdleConns(ctx, client)
		return nil, 0, nil, fmt.Errorf("request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, nil, fmt.Errorf("read response: %w", err)
	}
	inspectFirewall(cfg, resp, body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, nil, newProviderError("roundTrip", cfg, resp, body, redact)
	}
	return body, resp.StatusCode, parsePlanLimits(cfg.Provider, resp.Header, time.Now()), nil
}

// parseToolCallArgs decodes a raw tool-call arguments value that may be either
// a JSON-encoded string (classic OpenAI) or a raw JSON object.
func parseToolCallArgs(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	// Try the classic string form first.
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		var args map[string]any
		if err := json.Unmarshal([]byte(s), &args); err != nil {
			return nil, err
		}
		return args, nil
	}
	// Otherwise it is an object form.
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	return args, nil
}

// rawToolArgs returns a tool call's arguments as text: the inner string of
// the classic string form, or the raw JSON of the object form.
func rawToolArgs(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

// envHintsFor names the environment variables that would supply what a
// provider is missing, for a NotConfiguredError.
func envHintsFor(provider string, missing []string) []string {
	var envHints []string
	for _, m := range missing {
		switch provider + ":" + m {
		case "openai:api_key":
			envHints = append(envHints, "OPENAI_API_KEY")
		case "anthropic:api_key":
			envHints = append(envHints, "ANTHROPIC_API_KEY")
		case "cloudflare-workers-ai:api_key":
			envHints = append(envHints, "CLOUDFLARE_API_KEY")
		case "cloudflare-ai-gateway:token":
			envHints = append(envHints, "CF_AIG_TOKEN")
		case "cloudflare-workers-ai:account_id":
			envHints = append(envHints, "CLOUDFLARE_ACCOUNT_ID")
		case "cloudflare-ai-gateway:account_id":
			envHints = append(envHints, "CF_ACCOUNT_ID", "CLOUDFLARE_ACCOUNT_ID")
		case "cloudflare-ai-gateway:base_url":
			envHints = append(envHints, "CF_AIG_URL")
		case "openrouter:api_key":
			envHints = append(envHints, "OPENROUTER_API_KEY")
		case "google-gemini:api_key":
			envHints = append(envHints, "GEMINI_API_KEY", "GOOGLE_API_KEY")
		case "github-copilot:oauth_token":
			envHints = append(envHints, "GITHUB_COPILOT_TOKEN", "GH_TOKEN")
		case "huggingface:api_key":
			envHints = append(envHints, "HF_TOKEN", "HUGGINGFACE_TOKEN")
		case "kiro:login":
			// The value is a sign-in, not a key: `belai login kiro`
			// writes it.
			envHints = append(envHints, "KIRO_LOGIN")
		default:
			if m == "api_key" {
				envHints = append(envHints, envVarForProvider(provider))
			}
		}
	}
	return envHints
}

// ClassifyStream sends a fast use case to the fast tier and everything else to
// the main model, streaming when the chosen classifier can.
func (t tieredClassifier) ClassifyStream(ctx context.Context, p rolemanager.ClassifierPayload, onText func(string)) (string, error) {
	if IsFastUseCase(p.UseCase) {
		return rolemanager.ClassifyStreaming(ctx, t.fast, p, onText)
	}
	return rolemanager.ClassifyStreaming(ctx, t.main, p, onText)
}

// ClassifyStream resolves the use case's classifier the way Classify does, and
// streams through it when it can.
func (r *routedClassifier) ClassifyStream(ctx context.Context, p rolemanager.ClassifierPayload, onText func(string)) (string, error) {
	if r.fast != nil && IsFastUseCase(p.UseCase) {
		return rolemanager.ClassifyStreaming(ctx, r.fast, p, onText)
	}
	return rolemanager.ClassifyStreaming(ctx, r.forUseCase(ctx, p.UseCase), p, onText)
}
