// Package provider adapts the wire-level shapes into concrete HTTP requests
// for each model provider. Every provider is reached through a base URL, an
// API key, a wire surface, and an auth style — matching the ai-firewall
// gateway contract.
//
// The provider registry is the single source of truth for compiled-in
// providers: one descriptor per provider replaces the parallel switch
// statements that previously scattered the same facts across run, credentials,
// models and modelfetch.
package provider

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"github.com/vulnesis/belai/internal/wire"
)

// Field is one credential a provider requires.
type Field struct {
	Name     string
	EnvVars  []string
	Secret   bool
	Optional bool
}

// ModelSpec is one selectable model in a provider's static catalogue.
type ModelSpec struct {
	ID, Label     string
	Efforts       []string
	ContextWindow int
	// MaxOutput is the model's documented completion ceiling in tokens. Zero
	// means unknown, and the request then leaves the cap to the provider.
	MaxOutput int
	// Thinking is how the model's extended thinking is configured on the
	// Anthropic messages surface. Empty means the model has none.
	Thinking ThinkingStyle
}

// ThinkingStyle names the extended-thinking request shape a model accepts.
// The shapes are not interchangeable: an adaptive-generation model rejects
// {type:"enabled", budget_tokens} with a 400, and a budget-generation model
// does not know {type:"adaptive"}.
type ThinkingStyle string

const (
	// ThinkingNone: the model has no extended thinking.
	ThinkingNone ThinkingStyle = ""
	// ThinkingBudget: {type:"enabled", budget_tokens:N}. Haiku 4.5 and older.
	ThinkingBudget ThinkingStyle = "budget"
	// ThinkingAdaptive: {type:"adaptive"} plus output_config.effort. The model
	// decides how long to think; effort is the only dial.
	ThinkingAdaptive ThinkingStyle = "adaptive"
	// ThinkingAlways: adaptive thinking that cannot be turned off. Effort is
	// the only control, so the thinking field is never sent.
	ThinkingAlways ThinkingStyle = "always"
)

// Builder composes a base URL from resolved credential fields, used when the
// provider default is not a constant.
type Builder func(fields map[string]string) string

// Auth names one wire authentication style. It is independent of the wire
// surface a provider speaks: a custom provider may, for example, speak the
// Anthropic surface with a bearer token.
//
// AuthXAPIKey additionally carries an anthropic-version header. That header is
// conceptually a surface concern, but bundling it here preserves today's bytes
// exactly and is correct in practice; do not thread the surface into Provider
// to split it.
type Auth string

const (
	AuthBearer  Auth = "bearer"    // authorization: Bearer <key>
	AuthXAPIKey Auth = "x-api-key" // x-api-key + anthropic-version: 2023-06-01
	AuthCFAIG   Auth = "cf-aig"    // cf-aig-authorization: Bearer <key>
	AuthCopilot Auth = "copilot"   // Bearer + Editor-Version + Copilot-Integration-Id
	AuthKiro    Auth = "kiro"      // Bearer <access token minted from the stored AWS login>
)

// Valid reports whether a is a known auth style.
func (a Auth) Valid() bool {
	switch a {
	case AuthBearer, AuthXAPIKey, AuthCFAIG, AuthCopilot, AuthKiro:
		return true
	}
	return false
}

// Descriptor is the complete, self-contained identity of a compiled-in
// provider. Consumer packages convert from these provider-owned types into
// their own representations so the registry stays a leaf.
type Descriptor struct {
	Name    string
	Auth    Auth
	Fields  []Field
	BaseURL string // constant default; empty when BaseURLBuilder is used
	// BaseURLBuilder composes the default base URL from resolved fields.
	// When non-nil, BaseURL is ignored.
	BaseURLBuilder Builder
	// BaseURLField names an optional credential field that overrides the
	// default base URL (e.g. "base_url" for cloudflare-ai-gateway and the
	// OpenAI-compatible new providers).
	BaseURLField string
	NetrcHost    string

	Surface    wire.Surface
	ToolMethod wire.ToolMethod
	Thinking   bool // emit anthropic thinking budget from Effort
	Effort     bool // emit reasoning_effort
	Usage      bool // emit stream_options.include_usage
	// PromptCache: the surface honours cache_control breakpoints on the
	// system block, the last tool definition and the newest message.
	PromptCache bool
	// MaxCompletionTokens: the chat surface takes the completion cap as
	// max_completion_tokens; OpenAI reasoning models reject max_tokens.
	MaxCompletionTokens bool

	DefaultModel string
	// FastModel is the provider's fast tier: a small, cheap model that
	// answers the one-token sentinel roles when routing.fast_model is unset.
	// Empty means the provider has no fast tier and those roles stay on the
	// main model.
	FastModel string
	Models    []ModelSpec // static fallback catalogue
	ListPath  string      // "" = no live fetch; "/models" for most
	Local     bool        // probe with localinfer.ProbeRunning
}

var registry = map[string]Descriptor{
	"openai": {
		Name: "openai", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"OPENAI_API_KEY"}, Secret: true},
		},
		BaseURL: "https://api.openai.com/v1", NetrcHost: "api.openai.com",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		Effort: true, Usage: true, MaxCompletionTokens: true,
		DefaultModel: "gpt-5",
		FastModel:    "gpt-5-mini",
		Models: []ModelSpec{
			{ID: "gpt-5", Label: "GPT-5", MaxOutput: 128000},
			{ID: "gpt-5-mini", Label: "GPT-5 Mini", MaxOutput: 128000},
			{ID: "gpt-4.1", Label: "GPT-4.1", MaxOutput: 32768},
		},
		ListPath: "",
	},
	"anthropic": {
		Name: "anthropic", Auth: AuthXAPIKey,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"ANTHROPIC_API_KEY"}, Secret: true},
		},
		BaseURL: "https://api.anthropic.com", NetrcHost: "api.anthropic.com",
		Surface: wire.SurfaceAnthropicMessages, ToolMethod: wire.ToolMethodBlocks,
		Thinking:     true,
		PromptCache:  true,
		DefaultModel: "claude-opus-4-5",
		FastModel:    "claude-haiku-4-5",
		Models: []ModelSpec{
			{ID: "claude-opus-5-5", Label: "Claude Opus 5.5", MaxOutput: 128000, Thinking: ThinkingAlways},
			{ID: "claude-fable-5-1", Label: "Claude Fable 5.1", MaxOutput: 128000, Thinking: ThinkingAlways},
			{ID: "claude-sonnet-5", Label: "Claude Sonnet 5", MaxOutput: 64000, Thinking: ThinkingAdaptive},
			{ID: "claude-opus-4-5", Label: "Claude Opus 4.5", MaxOutput: 64000, Thinking: ThinkingBudget},
			{ID: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5", MaxOutput: 64000, Thinking: ThinkingBudget},
			{ID: "claude-haiku-4-5", Label: "Claude Haiku 4.5", MaxOutput: 64000, Thinking: ThinkingBudget},
		},
		ListPath: "/v1/models",
	},
	"cloudflare-workers-ai": {
		Name: "cloudflare-workers-ai", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"CLOUDFLARE_API_KEY"}, Secret: true},
			{Name: "account_id", EnvVars: []string{"CLOUDFLARE_ACCOUNT_ID"}, Secret: false},
		},
		BaseURLBuilder: buildCloudflareWorkersAI, NetrcHost: "api.cloudflare.com",
		Surface: wire.SurfaceWorkersAI, ToolMethod: wire.ToolMethodObject,
		DefaultModel: "@cf/moonshotai/kimi-k2.6",
		Models: []ModelSpec{
			{ID: "@cf/moonshotai/kimi-k2.6", Label: "Kimi K2.6"},
			{ID: "@cf/openai/gpt-oss-120b", Label: "GPT-OSS 120B"},
			{ID: "@cf/meta/llama-4-scout-17b-16e-instruct", Label: "Llama 4 Scout"},
			{ID: "@cf/qwen/qwen3-30b-a3b-fp8", Label: "Qwen3 30B"},
		},
		ListPath: "/ai/models/search",
	},
	"cloudflare-ai-gateway": {
		Name: "cloudflare-ai-gateway", Auth: AuthCFAIG,
		Fields: []Field{
			{Name: "token", EnvVars: []string{"CF_AIG_TOKEN"}, Secret: true},
			{Name: "account_id", EnvVars: []string{"CF_ACCOUNT_ID", "CLOUDFLARE_ACCOUNT_ID"}, Secret: false},
			{Name: "base_url", EnvVars: []string{"CF_AIG_URL"}, Secret: false, Optional: true},
		},
		BaseURLBuilder: buildCloudflareGateway, NetrcHost: "gateway.ai.cloudflare.com",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "claude-sonnet-4-5",
		Models: []ModelSpec{
			{ID: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5"},
			{ID: "claude-opus-4-5", Label: "Claude Opus 4.5"},
			{ID: "gpt-5", Label: "GPT-5"},
		},
		ListPath: "",
	},
	"openrouter": {
		Name: "openrouter", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"OPENROUTER_API_KEY"}, Secret: true},
		},
		BaseURL: "https://openrouter.ai/api/v1", NetrcHost: "openrouter.ai",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		// Documented to accept stream_options.include_usage; without it goal
		// token accounting read 0 for every pass.
		Usage: true,
		// openrouter/free is the harness default for a fresh install: it
		// routes across OpenRouter's zero-cost models, so a new user with a
		// signup credit can run Belai before choosing a paid model.
		DefaultModel: "openrouter/free",
		Models: []ModelSpec{
			{ID: "openrouter/free", Label: "OpenRouter Free"},
			{ID: "openrouter/auto", Label: "OpenRouter Auto"},
			{ID: "openai/gpt-4o", Label: "GPT-4o"},
			{ID: "anthropic/claude-3.5-sonnet", Label: "Claude 3.5 Sonnet"},
			{ID: "google/gemini-2.5-flash", Label: "Gemini 2.5 Flash"},
		},
		ListPath: "/models",
	},
	"google-gemini": {
		Name: "google-gemini", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}, Secret: true},
		},
		BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", NetrcHost: "generativelanguage.googleapis.com",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "gemini-2.5-flash",
		FastModel:    "gemini-2.0-flash",
		Models: []ModelSpec{
			{ID: "gemini-2.5-flash", Label: "Gemini 2.5 Flash", MaxOutput: 65536},
			{ID: "gemini-2.5-pro", Label: "Gemini 2.5 Pro", MaxOutput: 65536},
			{ID: "gemini-2.0-flash", Label: "Gemini 2.0 Flash", MaxOutput: 8192},
		},
		ListPath: "/models",
	},
	"ollama": {
		Name: "ollama", Auth: AuthBearer,
		Fields: []Field{
			{Name: "host", EnvVars: []string{"BELAI_OLLAMA_HOST"}, Secret: false, Optional: true},
			{Name: "port", EnvVars: []string{"BELAI_OLLAMA_PORT"}, Secret: false, Optional: true},
			{Name: "protocol", EnvVars: []string{"BELAI_OLLAMA_PROTOCOL"}, Secret: false, Optional: true},
			{Name: "api_key", EnvVars: []string{"BELAI_OLLAMA_API_KEY", "OLLAMA_API_KEY"}, Secret: true, Optional: true},
		},
		BaseURLBuilder: buildOllama, NetrcHost: "localhost",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "llama3",
		Models:       nil,
		ListPath:     "/models",
		Local:        true,
	},
	"llama-server": {
		Name: "llama-server", Auth: AuthBearer,
		Fields: []Field{
			{Name: "host", EnvVars: []string{"BELAI_LLAMA_HOST"}, Secret: false, Optional: true},
			{Name: "port", EnvVars: []string{"BELAI_LLAMA_PORT"}, Secret: false, Optional: true},
			{Name: "protocol", EnvVars: []string{"BELAI_LLAMA_PROTOCOL"}, Secret: false, Optional: true},
			{Name: "api_key", EnvVars: []string{"BELAI_LLAMA_API_KEY"}, Secret: true, Optional: true},
		},
		BaseURLBuilder: buildLlamaServer, NetrcHost: "localhost",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "default",
		Models:       nil,
		ListPath:     "/models",
		Local:        true,
	},
	"groq": {
		Name: "groq", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"GROQ_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_GROQ_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://api.groq.com/openai/v1", NetrcHost: "api.groq.com",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		// Documented to accept stream_options.include_usage; without it goal
		// token accounting read 0 for every pass.
		Usage:        true,
		DefaultModel: "llama-3.3-70b-versatile",
		FastModel:    "llama-3.1-8b-instant",
		Models: []ModelSpec{
			{ID: "llama-3.3-70b-versatile", Label: "Llama 3.3 70B"},
			{ID: "llama-3.1-8b-instant", Label: "Llama 3.1 8B"},
		},
		ListPath: "/models",
	},
	"deepseek": {
		Name: "deepseek", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"DEEPSEEK_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_DEEPSEEK_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://api.deepseek.com/v1", NetrcHost: "api.deepseek.com",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		// Documented to accept stream_options.include_usage; without it goal
		// token accounting read 0 for every pass.
		Usage:        true,
		DefaultModel: "deepseek-chat",
		Models: []ModelSpec{
			{ID: "deepseek-chat", Label: "DeepSeek Chat"},
			{ID: "deepseek-reasoner", Label: "DeepSeek Reasoner"},
		},
		ListPath: "/models",
	},
	"fireworks": {
		Name: "fireworks", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"FIREWORKS_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_FIREWORKS_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://api.fireworks.ai/inference/v1", NetrcHost: "api.fireworks.ai",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		// Documented to accept stream_options.include_usage; without it goal
		// token accounting read 0 for every pass.
		Usage:        true,
		DefaultModel: "accounts/fireworks/models/llama-v3p3-70b-instruct",
		Models: []ModelSpec{
			{ID: "accounts/fireworks/models/llama-v3p3-70b-instruct", Label: "Llama 3.3 70B Instruct"},
			{ID: "accounts/fireworks/models/qwen3-235b-a22b", Label: "Qwen3 235B A22B"},
		},
		ListPath: "/models",
	},
	"mistral": {
		Name: "mistral", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"MISTRAL_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_MISTRAL_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://api.mistral.ai/v1", NetrcHost: "api.mistral.ai",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "mistral-large-latest",
		FastModel:    "mistral-small-latest",
		Models: []ModelSpec{
			{ID: "mistral-large-latest", Label: "Mistral Large"},
			{ID: "mistral-small-latest", Label: "Mistral Small"},
		},
		ListPath: "/models",
	},
	"together": {
		Name: "together", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"TOGETHER_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_TOGETHER_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://api.together.xyz/v1", NetrcHost: "api.together.xyz",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		// Documented to accept stream_options.include_usage; without it goal
		// token accounting read 0 for every pass.
		Usage:        true,
		DefaultModel: "meta-llama/Llama-3.3-70B-Instruct-Turbo",
		Models: []ModelSpec{
			{ID: "meta-llama/Llama-3.3-70B-Instruct-Turbo", Label: "Llama 3.3 70B"},
			{ID: "deepseek-ai/DeepSeek-V3", Label: "DeepSeek V3"},
		},
		ListPath: "/models",
	},
	"xai": {
		Name: "xai", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"XAI_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_XAI_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://api.x.ai/v1", NetrcHost: "api.x.ai",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		// Documented to accept stream_options.include_usage; without it goal
		// token accounting read 0 for every pass.
		Usage:        true,
		Effort:       true,
		DefaultModel: "grok-3-latest",
		FastModel:    "grok-3-mini-latest",
		Models: []ModelSpec{
			{ID: "grok-3-latest", Label: "Grok 3"},
			{ID: "grok-3-mini-latest", Label: "Grok 3 Mini"},
		},
		ListPath: "/models",
	},
	"moonshot": {
		Name: "moonshot", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"MOONSHOT_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_MOONSHOT_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://api.moonshot.ai/v1", NetrcHost: "api.moonshot.ai",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "kimi-k2-0711",
		Models: []ModelSpec{
			{ID: "kimi-k2-0711", Label: "Kimi K2"},
			{ID: "moonshot-v1-128k", Label: "Moonshot V1 128k"},
		},
		ListPath: "/models",
	},
	"minimax": {
		Name: "minimax", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"MINIMAX_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_MINIMAX_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://api.minimax.io/v1", NetrcHost: "api.minimax.io",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "minimax-text-01",
		Models: []ModelSpec{
			{ID: "minimax-text-01", Label: "MiniMax Text 01"},
		},
		ListPath: "/models",
	},
	"alibaba": {
		Name: "alibaba", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"DASHSCOPE_API_KEY", "ALIBABA_API_KEY"}, Secret: true},
			{Name: "base_url", EnvVars: []string{"BELAI_ALIBABA_BASE_URL"}, Secret: false, Optional: true},
		},
		BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", NetrcHost: "dashscope-intl.aliyuncs.com",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "qwen3-30b-a3b",
		Models: []ModelSpec{
			{ID: "qwen3-30b-a3b", Label: "Qwen3 30B A3B"},
			{ID: "qwen3-235b-a22b", Label: "Qwen3 235B A22B"},
		},
		ListPath: "/models",
	},
	"github-copilot": {
		Name: "github-copilot", Auth: AuthCopilot,
		Fields: []Field{
			{Name: "oauth_token", EnvVars: []string{"GITHUB_COPILOT_TOKEN", "GH_TOKEN"}, Secret: true},
		},
		BaseURL: "https://api.githubcopilot.com", NetrcHost: "api.githubcopilot.com",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "gpt-4o",
		Models: []ModelSpec{
			{ID: "gpt-4o", Label: "GPT-4o"},
			{ID: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5"},
			{ID: "o3-mini", Label: "o3 Mini"},
		},
		ListPath: "/models",
	},
	"kiro": {
		Name: "kiro", Auth: AuthKiro,
		Fields: []Field{
			// login is the AWS Builder ID / Identity Center sign-in written
			// by `belai login kiro`: a refresh token and its client
			// registration, traded for an access token per request.
			{Name: "login", EnvVars: []string{"KIRO_LOGIN"}, Secret: true},
		},
		BaseURLBuilder: buildKiro, NetrcHost: "q.us-east-1.amazonaws.com",
		Surface: wire.SurfaceKiro, ToolMethod: wire.ToolMethodObject,
		// Effort rides in additionalModelRequestFields, and only when the
		// model's live schema declares the level (internal/kiromodels).
		Effort:       true,
		DefaultModel: "claude-sonnet-4.5",
		FastModel:    "claude-haiku-4.5",
		Models: []ModelSpec{
			{ID: "auto", Label: "Kiro Auto"},
			{ID: "claude-sonnet-4.5", Label: "Claude Sonnet 4.5"},
			{ID: "claude-sonnet-4", Label: "Claude Sonnet 4"},
			{ID: "claude-haiku-4.5", Label: "Claude Haiku 4.5"},
			{ID: "claude-opus-4.5", Label: "Claude Opus 4.5"},
		},
		// The live catalogue (ListAvailableModels) replaces the static one
		// once fetched; modelfetch mints the token for it.
		ListPath: "/ListAvailableModels",
	},
	"huggingface": {
		Name: "huggingface", Auth: AuthBearer,
		Fields: []Field{
			{Name: "api_key", EnvVars: []string{"HF_TOKEN", "HUGGINGFACE_TOKEN"}, Secret: true},
		},
		BaseURL: "https://router.huggingface.co/v1", NetrcHost: "huggingface.co",
		Surface: wire.SurfaceOpenAIChat, ToolMethod: wire.ToolMethodString,
		DefaultModel: "",
		Models:       nil,
		ListPath:     "/models",
	},
}

// buildCloudflareWorkersAI composes the Cloudflare Workers AI base URL from
// the resolved account_id.
func buildCloudflareWorkersAI(fields map[string]string) string {
	acct := fields["account_id"]
	if acct == "" {
		return ""
	}
	return "https://api.cloudflare.com/client/v4/accounts/" + acct
}

// buildCloudflareGateway composes the Cloudflare AI Gateway compatibility base
// URL from account_id, with the base_url field taking precedence.
func buildCloudflareGateway(fields map[string]string) string {
	if base := fields["base_url"]; base != "" {
		return base
	}
	acct := fields["account_id"]
	if acct == "" {
		return ""
	}
	return "https://gateway.ai.cloudflare.com/v1/" + acct + "/default/compat"
}

// buildKiro composes the Kiro API base URL from the stored login's regions.
// The login is decoded here only for those fields; a region is checked
// against the AWS region shape so a hand-edited login cannot steer the host.
// Everything else in the login stays with internal/kiroauth.
func buildKiro(fields map[string]string) string {
	region := "us-east-1"
	var l struct {
		APIRegion string `json:"api_region"`
		Region    string `json:"region"`
	}
	if err := json.Unmarshal([]byte(fields["login"]), &l); err == nil {
		// The same order as kiroauth.Login.APIRegionOrDefault: the API
		// region, else the SSO region, else us-east-1.
		for _, r := range []string{l.APIRegion, l.Region} {
			if kiroRegionRE.MatchString(r) {
				region = r
				break
			}
		}
	}
	return "https://q." + region + ".amazonaws.com"
}

var kiroRegionRE = regexp.MustCompile(`^[a-z]{2}(-gov|-iso[a-z]?)?-[a-z]+-[0-9]{1,2}$`)

// buildOllama constructs an Ollama base URL from decomposed host, port, and
// protocol, falling back to the OLLAMA_HOST environment variable or the
// localhost default. When OLLAMA_HOST is set and no decomposition is present,
// its value is treated as a complete host/port prefix exactly like the
// legacy ollamaBaseURL behaviour.
func buildOllama(fields map[string]string) string {
	host := strings.TrimSpace(fields["host"])
	port := strings.TrimSpace(fields["port"])
	protocol := strings.TrimSpace(fields["protocol"])

	// When no credential decomposition is present, delegate to OLLAMA_HOST
	// the same way the previous ollamaBaseURL() did.
	if host == "" && port == "" && protocol == "" {
		if env := strings.TrimSpace(ollamaHostEnv()); env != "" {
			if !strings.Contains(env, "://") {
				env = "http://" + env
			}
			return strings.TrimRight(env, "/") + "/v1"
		}
	}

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

// buildLlamaServer constructs a llama.cpp / llama-server base URL from
// decomposed host, port, and protocol.
func buildLlamaServer(fields map[string]string) string {
	host := strings.TrimSpace(fields["host"])
	port := strings.TrimSpace(fields["port"])
	protocol := strings.TrimSpace(fields["protocol"])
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

// ollamaHostEnv returns the OLLAMA_HOST environment value if set.
func ollamaHostEnv() string {
	return os.Getenv("OLLAMA_HOST")
}

// Template returns the compiled-in descriptor a custom instance is templated
// from, keyed by its kind. It is the single place a kind becomes behaviour:
// "ollama" and "llama-server" return the built-in local descriptors, while ""
// and "openai-compatible" return a generic OpenAI-chat descriptor. Consumers
// (run.Prepare, modelfetch, the TUI availability probe) dispatch through this
// rather than re-reading the kind string themselves.
// KindKeleustesBroker is the provider-profile kind Keleustes installs for a
// local model it runs (`local-<id>`). It is the only kind whose base URL may
// use the keleustes-relay scheme.
const KindKeleustesBroker = "keleustes-broker"

func Template(kind string) (Descriptor, bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "ollama":
		d, ok := registry["ollama"]
		return d, ok
	case "llama-server":
		d, ok := registry["llama-server"]
		return d, ok
	case "", "openai-compatible":
		return Descriptor{
			Name:           "openai-compatible",
			Auth:           AuthBearer,
			Surface:        wire.SurfaceOpenAIChat,
			ToolMethod:     wire.ToolMethodString,
			ListPath:       "/models",
			BaseURLBuilder: buildGenericOpenAI,
		}, true
	case KindKeleustesBroker:
		// A Keleustes-managed local model (docs/keleustes.md#local-models):
		// OpenAI chat behind the broker's proxy, reached directly or, with a
		// keleustes-relay:// base URL, over this host's Keleustes link.
		return Descriptor{
			Name:           KindKeleustesBroker,
			Auth:           AuthBearer,
			Surface:        wire.SurfaceOpenAIChat,
			ToolMethod:     wire.ToolMethodString,
			ListPath:       "/models",
			BaseURLBuilder: buildGenericOpenAI,
		}, true
	}
	return Descriptor{}, false
}

// buildGenericOpenAI composes an OpenAI-compatible base URL from decomposed
// host, port and protocol. An empty port is omitted (the scheme's default), an
// empty host/protocol default to localhost/http.
func buildGenericOpenAI(fields map[string]string) string {
	protocol := strings.TrimSpace(fields["protocol"])
	if protocol == "" {
		protocol = "http"
	}
	host := strings.TrimSpace(fields["host"])
	if host == "" {
		host = "localhost"
	}
	port := strings.TrimSpace(fields["port"])
	if port == "" {
		return protocol + "://" + host + "/v1"
	}
	return protocol + "://" + host + ":" + port + "/v1"
}
