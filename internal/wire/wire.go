// Package wire defines the HTTP request/response shapes for the three
// provider surfaces the ai-firewall gateway relays: OpenAI chat/completions,
// OpenAI responses, and Anthropic messages. It keeps the "shape" layer free of
// any network I/O so it can be unit-tested in isolation.
package wire

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// Surface identifies one of the three relayed provider surfaces.
type Surface string

const (
	SurfaceOpenAIChat        Surface = "openai-chat"
	SurfaceOpenAIResponses   Surface = "openai-responses"
	SurfaceAnthropicMessages Surface = "anthropic-messages"
	// SurfaceWorkersAI describes the Workers AI /ai/run/{model} SSE shape.
	// It is an internal decode surface only: custom provider profiles cannot
	// select it, so Path has no case for it and validSurface rejects it.
	SurfaceWorkersAI Surface = "workers-ai"
	// SurfaceKiro describes Kiro's generateAssistantResponse call with an
	// AWS event-stream response. Like SurfaceWorkersAI it is internal: only
	// the built-in kiro provider selects it.
	SurfaceKiro Surface = "kiro"
)

// Path returns the URL path appended to a base URL for this surface.
// OpenAI base URLs already carry the /v1 prefix; Anthropic base URLs do not.
func (s Surface) Path() string {
	switch s {
	case SurfaceOpenAIChat:
		return "/chat/completions"
	case SurfaceOpenAIResponses:
		return "/responses"
	case SurfaceAnthropicMessages:
		return "/v1/messages"
	default:
		return ""
	}
}

// BuildURL joins a base URL with a surface path, tolerating a trailing slash
// on the base URL.
func BuildURL(baseURL string, s Surface) string {
	return strings.TrimRight(baseURL, "/") + s.Path()
}

// ---------------------------------------------------------------------------
// OpenAI chat/completions
// ---------------------------------------------------------------------------

// OpenAIChatMessage is a single message in a chat/completions request.
//
// Content is written by MarshalJSON rather than by the struct tag: the field
// is required on every role except an assistant turn that carries tool calls.
type OpenAIChatMessage struct {
	Role             string           `json:"role"`
	Content          string           `json:"content"`
	ToolCalls        []OpenAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string           `json:"tool_call_id,omitempty"`
	Name             string           `json:"name,omitempty"`
	ReasoningContent string           `json:"reasoning_content,omitempty"`
	// Images ride on a user message as image_url parts after the text. They
	// are never set on a tool message: chat/completions has no image seat
	// there, so the request builder puts them on a user turn that follows.
	Images []ImageInput `json:"-"`
}

// ImageInput is one image for a multimodal message.
type ImageInput struct {
	MediaType string
	Data      []byte
}

type chatPartWire struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	ImageURL *chatImageURLWire `json:"image_url,omitempty"`
}

type chatImageURLWire struct {
	URL string `json:"url"`
}

// chatMessageWire is the marshalling shape of OpenAIChatMessage. A nil Content
// pointer omits the field; a pointer to "" emits an empty content field.
type chatMessageWire struct {
	Role             string           `json:"role"`
	Content          any              `json:"content,omitempty"`
	ToolCalls        []OpenAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string           `json:"tool_call_id,omitempty"`
	Name             string           `json:"name,omitempty"`
	ReasoningContent string           `json:"reasoning_content,omitempty"`
}

// MarshalJSON emits a content field even when the content is empty.
// OpenAI-compatible servers validate a user, system, or tool message against a
// schema that requires content; a message serialised as a bare {"role":"user"}
// fails that schema, falls through to one that forbids the role, and the whole
// request is rejected with a 400 naming both failures. An empty tool result —
// a shell command that printed nothing — produced exactly that body.
//
// The one exception is an assistant turn carrying tool calls, where the
// content field is legitimately absent and providers reject an empty string in
// its place.
func (m OpenAIChatMessage) MarshalJSON() ([]byte, error) {
	w := chatMessageWire{
		Role:             m.Role,
		ToolCalls:        m.ToolCalls,
		ToolCallID:       m.ToolCallID,
		Name:             m.Name,
		ReasoningContent: m.ReasoningContent,
	}
	switch {
	case len(m.Images) > 0:
		parts := make([]chatPartWire, 0, 1+len(m.Images))
		if m.Content != "" {
			parts = append(parts, chatPartWire{Type: "text", Text: m.Content})
		}
		for _, img := range m.Images {
			parts = append(parts, chatPartWire{Type: "image_url", ImageURL: &chatImageURLWire{
				URL: "data:" + img.MediaType + ";base64," + base64.StdEncoding.EncodeToString(img.Data),
			}})
		}
		w.Content = parts
	case m.Content != "" || len(m.ToolCalls) == 0:
		content := m.Content
		w.Content = &content
	}
	return json.Marshal(w)
}

// OpenAIChatRequest is the body of a chat/completions call.
type OpenAIChatRequest struct {
	Model       string              `json:"model"`
	Messages    []OpenAIChatMessage `json:"messages"`
	Stream      bool                `json:"stream,omitempty"`
	Temperature *float64            `json:"temperature,omitempty"`
	MaxTokens   int                 `json:"max_tokens,omitempty"`
	// MaxCompletionTokens is OpenAI's name for the completion cap on reasoning
	// models, which reject max_tokens. Set one or the other, never both.
	MaxCompletionTokens int                  `json:"max_completion_tokens,omitempty"`
	Tools               []OpenAITool         `json:"tools,omitempty"`
	ToolChoice          string               `json:"tool_choice,omitempty"`
	ReasoningEffort     string               `json:"reasoning_effort,omitempty"`
	StreamOptions       *OpenAIStreamOptions `json:"stream_options,omitempty"`
	// PromptCacheKey groups requests that share a prompt prefix so OpenAI
	// routes them to the same prompt cache. Sent to OpenAI only.
	PromptCacheKey string `json:"prompt_cache_key,omitempty"`
}

// OpenAIStreamOptions requests usage accounting on a streamed response.
type OpenAIStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// OpenAIChatResponse is the non-streaming chat/completions response.
type OpenAIChatResponse struct {
	ID      string             `json:"id"`
	Object  string             `json:"object"`
	Choices []OpenAIChatChoice `json:"choices"`
	Usage   OpenAIChatUsage    `json:"usage"`
	// Timings is llama-server's per-request report; nil from other servers.
	Timings *LlamaTimings `json:"timings,omitempty"`
}

// LlamaTimings is the timings object llama-server adds to a chat completion.
// CacheN is the prompt tokens it reused from the slot's KV cache rather than
// evaluating again.
type LlamaTimings struct {
	CacheN  int `json:"cache_n"`
	PromptN int `json:"prompt_n"`
}

// CachedPromptTokens returns the prompt tokens served from cache: the
// provider's prompt_tokens_details when it reports them, else llama-server's
// timings.cache_n, else zero.
func CachedPromptTokens(u OpenAIChatUsage, t *LlamaTimings) int {
	if n := u.CachedTokens(); n > 0 || t == nil {
		return n
	}
	return t.CacheN
}

// OpenAIChatChoice is one completion choice.
type OpenAIChatChoice struct {
	Index        int               `json:"index"`
	Message      OpenAIChatMessage `json:"message"`
	FinishReason string            `json:"finish_reason"`
}

// OpenAIChatUsage reports token usage.
type OpenAIChatUsage struct {
	PromptTokens        int                        `json:"prompt_tokens"`
	CompletionTokens    int                        `json:"completion_tokens"`
	TotalTokens         int                        `json:"total_tokens"`
	PromptTokensDetails *OpenAIPromptTokensDetails `json:"prompt_tokens_details,omitempty"`
}

// OpenAIPromptTokensDetails breaks down prompt tokens; CachedTokens is the part
// served from the provider's prompt cache.
type OpenAIPromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

// CachedTokens returns the prompt tokens served from the provider's cache, or
// zero when the provider did not report them.
func (u OpenAIChatUsage) CachedTokens() int {
	if u.PromptTokensDetails == nil {
		return 0
	}
	return u.PromptTokensDetails.CachedTokens
}

// OpenAIChatStreamChunk is one SSE `data:` payload in a streaming
// chat/completions response. The final usage chunk has an empty choices array
// and carries usage in the Usage field.
type OpenAIChatStreamChunk struct {
	Choices []struct {
		Delta struct {
			Role             string                `json:"role,omitempty"`
			Content          string                `json:"content,omitempty"`
			ReasoningContent string                `json:"reasoning_content,omitempty"`
			Reasoning        string                `json:"reasoning,omitempty"`
			ToolCalls        []OpenAIToolCallDelta `json:"tool_calls,omitempty"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason,omitempty"`
	} `json:"choices"`
	Usage *OpenAIChatUsage `json:"usage,omitempty"`
	// Timings is llama-server's per-request report, on the final chunk.
	Timings *LlamaTimings `json:"timings,omitempty"`
}

// OpenAIToolCallDelta is one tool-call fragment in an OpenAI stream delta.
// Arguments arrive as string fragments and are assembled by index.
type OpenAIToolCallDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

// ---------------------------------------------------------------------------
// OpenAI responses
// ---------------------------------------------------------------------------

// OpenAIResponsesRequest is the body of a responses call.
type OpenAIResponsesRequest struct {
	Model  string `json:"model"`
	Input  any    `json:"input"`
	Stream bool   `json:"stream,omitempty"`
}

// OpenAIResponseItem is an element of the response `output` array.
type OpenAIResponseItem struct {
	Type    string                  `json:"type"`
	Text    string                  `json:"text,omitempty"`
	Content []OpenAIResponseContent `json:"content,omitempty"`
	Role    string                  `json:"role,omitempty"`
}

// OpenAIResponseContent is a content block inside an output item.
type OpenAIResponseContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// OpenAIResponsesResponse is the non-streaming responses response.
type OpenAIResponsesResponse struct {
	ID     string               `json:"id"`
	Object string               `json:"object"`
	Output []OpenAIResponseItem `json:"output"`
}

// OpenAIResponsesStreamEvent is one SSE `data:` payload in a streaming
// responses response.
type OpenAIResponsesStreamEvent struct {
	Type  string              `json:"type"`
	Delta string              `json:"delta,omitempty"`
	Text  string              `json:"text,omitempty"`
	Item  *OpenAIResponseItem `json:"item,omitempty"`
}

// ---------------------------------------------------------------------------
// Anthropic messages
// ---------------------------------------------------------------------------

// AnthropicMessage is a single message in a messages request.
type AnthropicMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// NewAnthropicTextMessage builds an AnthropicMessage whose Content is a plain
// string, preserving wire compatibility with pre-tool callers.
func NewAnthropicTextMessage(role, text string) AnthropicMessage {
	return AnthropicMessage{Role: role, Content: text}
}

// NewAnthropicBlockMessage builds an AnthropicMessage whose Content is an
// array of blocks (text, tool_use, or tool_result).
func NewAnthropicBlockMessage(role string, blocks []AnthropicRequestBlock) AnthropicMessage {
	return AnthropicMessage{Role: role, Content: blocks}
}

// AnthropicMessagesRequest is the body of a messages call.
//
// System is either a plain string or a []AnthropicSystemBlock; the block form
// is what carries a cache_control breakpoint.
type AnthropicMessagesRequest struct {
	Model        string                 `json:"model"`
	MaxTokens    int                    `json:"max_tokens"`
	System       any                    `json:"system,omitempty"`
	Messages     []AnthropicMessage     `json:"messages"`
	Stream       bool                   `json:"stream,omitempty"`
	Tools        []AnthropicToolDef     `json:"tools,omitempty"`
	ToolChoice   *AnthropicToolChoice   `json:"tool_choice,omitempty"`
	Thinking     *AnthropicThinking     `json:"thinking,omitempty"`
	OutputConfig *AnthropicOutputConfig `json:"output_config,omitempty"`
}

// AnthropicToolChoice is an object here, where the OpenAI APIs take a string:
// Anthropic answers 400 to a bare "auto".
type AnthropicToolChoice struct {
	Type string `json:"type"`
}

// AnthropicThinking configures extended thinking: {type:"enabled",
// budget_tokens:N} on budget-generation models, {type:"adaptive"} on
// adaptive ones (which reject budget_tokens).
type AnthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

// AnthropicOutputConfig carries the effort dial for adaptive-thinking models.
type AnthropicOutputConfig struct {
	Effort string `json:"effort,omitempty"`
}

// AnthropicCacheControl marks a prompt-cache breakpoint: everything up to and
// including the marked block is cached as one prefix.
type AnthropicCacheControl struct {
	Type string `json:"type"`
	// TTL is the entry's lifetime when it is not the provider's default of
	// five minutes: "1h". Empty is omitted, so a default marker is unchanged.
	TTL string `json:"ttl,omitempty"`
}

// EphemeralCache is the one breakpoint type the harness uses.
func EphemeralCache() *AnthropicCacheControl {
	return &AnthropicCacheControl{Type: "ephemeral"}
}

// EphemeralCacheTTL is EphemeralCache with a lifetime. "1h" is the only value
// sent; anything else, "5m" included, is the plain marker, so a default
// request is byte-identical to one built before the ttl existed.
func EphemeralCacheTTL(ttl string) *AnthropicCacheControl {
	c := EphemeralCache()
	if ttl == "1h" {
		c.TTL = ttl
	}
	return c
}

// AnthropicSystemBlock is one text block of the block-form system prompt.
type AnthropicSystemBlock struct {
	Type         string                 `json:"type"`
	Text         string                 `json:"text"`
	CacheControl *AnthropicCacheControl `json:"cache_control,omitempty"`
}

// AnthropicContentBlock is a content block in a messages response.
// Signature and Data belong to thinking and redacted_thinking blocks, which
// must be echoed back unchanged within a tool loop.
type AnthropicContentBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text,omitempty"`
	Thinking  string         `json:"thinking,omitempty"`
	Signature string         `json:"signature,omitempty"`
	Data      string         `json:"data,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
}

// AnthropicMessagesResponse is the non-streaming messages response.
type AnthropicMessagesResponse struct {
	ID         string                  `json:"id"`
	Type       string                  `json:"type"`
	Role       string                  `json:"role"`
	Content    []AnthropicContentBlock `json:"content"`
	StopReason string                  `json:"stop_reason"`
	Usage      AnthropicUsage          `json:"usage"`
}

// AnthropicUsage reports token usage on a messages response. Cache tokens
// occupy the window, so the cache read/creation inputs are part of the prompt
// total when mapped onto transcript.Usage.
type AnthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
}

// AnthropicStreamEvent is one SSE `data:` payload in a streaming messages
// response. message_start carries input tokens and message_delta carries
// output tokens; both describe one response. content_block_start carries a
// tool_use block's id/name, and content_block_delta carries text_delta or
// input_json_delta fragments.
type AnthropicStreamEvent struct {
	Type  string `json:"type"`
	Index *int   `json:"index,omitempty"`
	Delta struct {
		Type        string `json:"type,omitempty"`
		Text        string `json:"text,omitempty"`
		Thinking    string `json:"thinking,omitempty"`
		Signature   string `json:"signature,omitempty"`
		StopReason  string `json:"stop_reason,omitempty"`
		PartialJSON string `json:"partial_json,omitempty"`
	} `json:"delta"`
	ContentBlock *struct {
		Type string `json:"type,omitempty"`
		ID   string `json:"id,omitempty"`
		Name string `json:"name,omitempty"`
		// Data is a redacted_thinking block's opaque payload; it arrives
		// whole on content_block_start.
		Data string `json:"data,omitempty"`
	} `json:"content_block,omitempty"`
	Message *struct {
		Usage *AnthropicUsage `json:"usage,omitempty"`
	} `json:"message,omitempty"`
	Usage *AnthropicUsage `json:"usage,omitempty"`
}

// ---------------------------------------------------------------------------
// Cloudflare Workers AI
// ---------------------------------------------------------------------------

// WorkersAIRequest is the body of a Workers AI /ai/run/{model} call.
type WorkersAIRequest struct {
	Messages  []OpenAIChatMessage `json:"messages"`
	Stream    bool                `json:"stream,omitempty"`
	MaxTokens int                 `json:"max_tokens,omitempty"`
	Tools     []OpenAITool        `json:"tools,omitempty"`
}

// WorkersAIError is a single Workers AI error entry.
type WorkersAIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// WorkersAIStreamChunk is one SSE `data:` payload from /ai/run/{model}.
// Workers AI emits {"response":"…","p":"…"} for most models and an
// OpenAI-shaped {"choices":[…]} for gateway-compatible ones, so both are
// decoded from the same payload and the caller takes whichever is populated.
type WorkersAIStreamChunk struct {
	Response         string                `json:"response,omitempty"`
	ReasoningContent string                `json:"reasoning_content,omitempty"`
	ToolCalls        []OpenAIToolCallDelta `json:"tool_calls,omitempty"`
	Usage            *OpenAIChatUsage      `json:"usage,omitempty"`
}

// WorkersAIResponse is the non-streaming Workers AI response. Chat models
// return result.choices (OpenAI-compatible); text-generation models return
// result.response.
type WorkersAIResponse struct {
	Result struct {
		Response string             `json:"response"`
		Choices  []OpenAIChatChoice `json:"choices"`
		Usage    *OpenAIChatUsage   `json:"usage,omitempty"`
	} `json:"result"`
	Success bool             `json:"success"`
	Errors  []WorkersAIError `json:"errors"`
}
