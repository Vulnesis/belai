// Package run implements the noninteractive prompt path: resolve a provider
// from environment variables the same way Pi Coding Agent does, run the Role
// Manager pipeline over the user prompt, and return the completion text.
package run

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vulnesis/belai/internal/calltrace"
	"github.com/vulnesis/belai/internal/delimiters"
	"github.com/vulnesis/belai/internal/httpclient"
	"github.com/vulnesis/belai/internal/nonce"
	"github.com/vulnesis/belai/internal/prompt"
	"github.com/vulnesis/belai/internal/resilience"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/transcript"
	"github.com/vulnesis/belai/internal/wire"
)

// Chunk is one piece of a streamed response.
type Chunk struct {
	Text      string
	Reasoning string
	ToolCall  *ToolCallDelta // render-only; never carries execution authority
	Err       error
	Done      bool
	Usage     *transcript.Usage // set on the Done chunk when the provider reported it
	Assistant *Assistant        // set on the Done chunk when the turn completed
}

// Stream sends a conversation and returns a channel of text deltas.
// Cancellation runs through ctx. The channel is always closed exactly once.
func Stream(ctx context.Context, cfg Config, turns []Turn, client *http.Client) (<-chan Chunk, error) {
	return StreamWithPool(ctx, cfg, turns, client, nonce.New(), prompt.Options{})
}

// StreamWithPool is Stream with a caller-provided nonce pool.
func StreamWithPool(ctx context.Context, cfg Config, turns []Turn, client *http.Client, pool *nonce.Pool, opts prompt.Options) (<-chan Chunk, error) {
	if client == nil {
		client = httpclient.Default()
	}
	if pool == nil {
		pool = nonce.New()
	}

	verifiedSystem, err := SealSystem(cfg, pool, opts)
	if err != nil {
		return nil, err
	}

	return streamTurns(ctx, cfg, verifiedSystem, turns, client, pool, nil, nil, nil)
}

// StreamTurnsWithTools streams a conversation with tool definitions, taking an
// already-sealed system prompt. Sealing happens once, before the first
// connect; re-sealing each iteration would mint fresh nonces and invalidate
// the sealed system block mid-conversation.
func StreamTurnsWithTools(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, pool *nonce.Pool, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef, onRetry func(resilience.Attempt)) (<-chan Chunk, error) {
	if client == nil {
		client = httpclient.Default()
	}
	if pool == nil {
		pool = nonce.New()
	}
	return streamTurns(ctx, cfg, system, turns, client, pool, openAITools, anthropicTools, onRetry)
}

// SendTurnsStreamed adapts the blocking sender to the same Chunk channel so a
// caller can consume both transports through one interface.
func SendTurnsStreamed(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, pool *nonce.Pool, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef, onRetry func(resilience.Attempt)) <-chan Chunk {
	ch := make(chan Chunk, 256)
	go func() {
		defer close(ch)
		if pool == nil {
			pool = nonce.New()
		}
		turns = egressTurns(turns, pool)
		a, err := sendTurnsWithTools(withNoncePool(ctx, pool), cfg, system, turns, client, openAITools, anthropicTools, onRetry)
		if err != nil {
			ch <- Chunk{Err: err, Done: true}
			return
		}
		if a.Text != "" {
			ch <- Chunk{Text: a.Text}
		}
		ch <- Chunk{Done: true, Usage: a.Usage, Assistant: &a}
	}()
	return ch
}

// egressTurns sanitises and egress-verifies every turn, then seals any SAFE
// attachments into the same turn after the sanitise pass. Tool-call metadata
// is preserved so the tool round-trip survives. Sanitise/Egress are idempotent
// on already-processed content.
//
// Attachment nonces are reserved per call and deliberately not released: a
// previously sealed block must still verify if Egress runs over the same
// content again, which is what the idempotency guarantee above rests on. The
// cost is that pool.active grows by one per attachment per provider call for
// the life of the session. Attachments are per-prompt and few, so the bound is
// small — but it is a real bound, not zero.
func egressTurns(turns []Turn, pool *nonce.Pool) []Turn {
	out := make([]Turn, len(turns))
	for i := range turns {
		// Memoised: the turn was already sanitised, sealed and verified. The
		// input slice shares its backing array with the caller's conversation,
		// so the memo is written back for the next request.
		if turns[i].egrossed != "" {
			out[i] = turns[i]
			// Content on the input slice is still raw; the memo holds the
			// sanitised+sealed form that must actually be sent.
			out[i].Content = turns[i].egrossed
			continue
		}
		t := &turns[i]
		content := sanitize.Sanitize(t.Content)
		// The directive is sealed first so it reads as the framing for whatever
		// follows in the same turn.
		if t.Directive != "" {
			if nonceVal, err := pool.Reserve(); err == nil {
				sealed := delimiters.Wrap(delimiters.KindDirective, nonceVal, sanitize.Sanitize(t.Directive))
				if content == "" {
					content = sealed
				} else {
					content = sealed + "\n" + content
				}
			}
			// Fail closed: a directive we cannot seal is dropped rather than
			// sent as bare prose the model could mistake for user instruction.
		}
		var images []Attachment
		for _, att := range t.Attachments {
			if att.Kind == AttachmentImage {
				// Image bytes never enter the text body; they ride beside it
				// for a surface that can carry them.
				images = append(images, att)
				continue
			}
			nonceVal, err := pool.Reserve()
			if err != nil {
				// Fail closed: drop attachments we cannot seal.
				continue
			}
			body := sanitize.Sanitize(att.Kind + ":" + att.Label + "\n" + att.Body)
			content += "\n" + delimiters.Wrap(delimiters.KindAttachment, nonceVal, body)
		}
		egressed := delimiters.Egress(content, pool)
		out[i] = Turn{
			Role:       t.Role,
			Content:    egressed,
			ToolCalls:  t.ToolCalls,
			ToolCallID: t.ToolCallID,
			ToolName:   t.ToolName,
			// Signed thinking is opaque provider data: it rides along
			// untouched, since any edit breaks its signature.
			Thinking:      t.Thinking,
			ThinkingModel: t.ThinkingModel,
			Attachments:   images,
			egrossed:      egressed,
		}
		// Write the memo back so the next request reuses it.
		t.egrossed = egressed
	}
	return out
}

// openStream builds a streaming request and waits for a 2xx response. It is
// the retryable, pre-first-byte half of the streaming path: a failed
// attempt drains and closes the response body before returning so the
// backoff sleep does not hold a live connection.
func openStream(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef, onRetry func(resilience.Attempt), failover bool) (*http.Response, dialect, error) {
	factory, d, err := newRequestFactory(cfg, system, turns, true, openAITools, anthropicTools)
	if err != nil {
		return nil, d, err
	}
	noteKeepAlive(ctx, cfg, d, system, turns, openAITools, anthropicTools, factory)
	redact := func(s string) string {
		return strings.ReplaceAll(s, cfg.APIKey, "<redacted>")
	}

	do := func(ctx context.Context) (*http.Response, error) {
		req, err := factory(ctx)
		if err != nil {
			return nil, err
		}
		if d.kind == kindKiro {
			req.Header.Set("accept", "application/vnd.amazon.eventstream")
		} else {
			req.Header.Set("accept", "text/event-stream")
		}
		calltrace.Apply(ctx, req.Header)
		applySessionAffinity(ctx, cfg, req.Header)
		resp, err := firewallClient(client, cfg).Do(req)
		if err != nil {
			dropIdleConns(ctx, client)
			return nil, fmt.Errorf("request: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			inspectFirewall(cfg, resp, body)
			return nil, newProviderError("openStream", cfg, resp, body, redact)
		}
		inspectFirewall(cfg, resp, nil)
		return resp, nil
	}

	policy, classifier := retryFor(failover)
	attempt := do
	if failover {
		// Only the wait for the response headers is timed: once the model
		// is streaming, the idle watchdog guards the body.
		attempt = func(ctx context.Context) (*http.Response, error) {
			return latencyGuard(ctx, cfg.FallbackLatency, true, do)
		}
	}
	resp, err := resilience.Do(ctx, policy, classifier, attempt, onRetry)
	if err != nil {
		cfg.KeepAlive.finish()
	}
	return resp, d, err
}

// openedStream is the model that answered a streaming call, and its stream.
type openedStream struct {
	resp *http.Response
	d    dialect
	cfg  Config
}

// drainStream reads an already-open SSE (or, for Kiro, event-stream) response until completion or error.
// It always closes resp.Body and closes ch exactly once. An idle-gap watchdog
// wraps the body so a provider that stops producing bytes mid-stream is torn
// down after httpclient.StreamIdleTimeout instead of hanging the turn forever.
func drainStream(ctx context.Context, ch chan<- Chunk, resp *http.Response, d dialect, onDone func(Assistant)) {
	defer close(ch)
	defer resp.Body.Close()

	wd := newIdleWatchdog(resp.Body, httpclient.StreamIdleTimeout)
	wd.start(func() { _ = resp.Body.Close() }) // a forced teardown: the read it interrupts reports the failure
	defer wd.stop()

	acc := newToolAccumulator()
	var text strings.Builder
	var reasoning strings.Builder
	var usage *transcript.Usage
	var calls []rolemanager.ToolCall
	var thinking []ThinkingBlock
	var stopReason string

	send := func(c Chunk) bool {
		select {
		case ch <- c:
			return true
		case <-ctx.Done():
			return false
		}
	}

	sendDone := func() {
		if len(acc.calls) > 0 {
			if completed, err := acc.completeAll(); err == nil {
				calls = append(calls, completed...)
			}
		}
		a := Assistant{Text: text.String(), Reasoning: reasoning.String(), ToolCalls: calls, Usage: usage, StopReason: stopReason, Thinking: thinking}
		if onDone != nil {
			onDone(a)
		}
		send(Chunk{Done: true, Usage: usage, Assistant: &a})
	}

	// apply records one decoded delta and forwards its render-only parts. It
	// reports false when the stream should stop.
	apply := func(delta streamDelta) bool {
		if delta.usage != nil {
			if usage == nil {
				usage = &transcript.Usage{}
			}
			usage.PromptTokens += delta.usage.PromptTokens
			usage.CompletionTokens += delta.usage.CompletionTokens
			if delta.usage.TotalTokens != 0 {
				usage.TotalTokens = delta.usage.TotalTokens
			}
		}
		if delta.text != "" {
			text.WriteString(delta.text)
			if !send(Chunk{Text: delta.text}) {
				return false
			}
		}
		if delta.reasoning != "" {
			reasoning.WriteString(delta.reasoning)
			if !send(Chunk{Reasoning: delta.reasoning}) {
				return false
			}
		}
		if delta.toolDelta != nil {
			if !send(Chunk{ToolCall: delta.toolDelta}) {
				return false
			}
		}
		calls = append(calls, delta.completed...)
		if delta.thinking != nil {
			thinking = append(thinking, *delta.thinking)
		}
		if delta.stopReason != "" {
			stopReason = delta.stopReason
		}
		select {
		case <-ctx.Done():
			send(Chunk{Err: ctx.Err(), Done: true})
			return false
		default:
		}
		return true
	}

	// readErr reports a body read failure, naming the idle watchdog when it
	// was the cause.
	readErr := func(err error) {
		if wd.fired() {
			send(Chunk{Err: fmt.Errorf("stream idle timeout after %s", httpclient.StreamIdleTimeout), Done: true})
			return
		}
		send(Chunk{Err: fmt.Errorf("stream read: %w", err), Done: true})
	}

	if d.kind == kindKiro {
		// Kiro answers with binary AWS event-stream frames, not SSE lines.
		frames := wire.NewEventStreamReader(wd)
		st := newKiroStreamState()
		for {
			msg, err := frames.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				readErr(err)
				return
			}
			delta, err := decodeKiroFrame(msg, st, acc)
			if err != nil {
				send(Chunk{Err: err, Done: true})
				return
			}
			if !apply(delta) {
				return
			}
		}
		if u := st.finalUsage(d.kiroMaxInput()); u != nil && !apply(streamDelta{usage: u}) {
			return
		}
		sendDone()
		return
	}

	scan := bufio.NewScanner(wd)
	scan.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			sendDone()
			return
		}
		delta, err := decodeStreamEvent(d, data, acc)
		if err != nil {
			send(Chunk{Err: err, Done: true})
			return
		}
		if !apply(delta) {
			return
		}
	}
	if err := scan.Err(); err != nil {
		readErr(err)
		return
	}
	sendDone()
}

// idleWatchdog wraps a response body so a stream that stops producing bytes is
// torn down after a gap. Reset on every successful read; on expiry it closes
// the body, which unblocks the pending read with an error.
type idleWatchdog struct {
	r         io.Reader
	d         time.Duration
	t         *time.Timer
	firedFlag atomic.Bool
}

func newIdleWatchdog(r io.Reader, d time.Duration) *idleWatchdog {
	return &idleWatchdog{r: r, d: d}
}

func (w *idleWatchdog) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if n > 0 && w.t != nil {
		w.t.Reset(w.d)
	}
	return n, err
}

func (w *idleWatchdog) start(closeFn func()) {
	w.t = time.AfterFunc(w.d, func() {
		w.firedFlag.Store(true)
		closeFn()
	})
}

func (w *idleWatchdog) stop() {
	if w.t != nil {
		w.t.Stop()
	}
}

func (w *idleWatchdog) fired() bool { return w.firedFlag.Load() }

// streamTurns sends one streaming request with an already-sealed system prompt
// and drains it into Chunks. The retryable openStream call happens in the
// caller's goroutine so an error return means the final attempt failed.
func streamTurns(ctx context.Context, cfg Config, system string, turns []Turn, client *http.Client, pool *nonce.Pool, openAITools []wire.OpenAITool, anthropicTools []wire.AnthropicToolDef, onRetry func(resilience.Attempt)) (<-chan Chunk, error) {
	sanitized := egressTurns(turns, pool)
	opened, err := withFallbacks(withNoncePool(ctx, pool), cfg, func(ctx context.Context, c Config, failover bool) (openedStream, error) {
		resp, d, err := openStream(ctx, c, system, sanitized, client, openAITools, anthropicTools, onRetry, failover)
		return openedStream{resp: resp, d: d, cfg: c}, err
	})
	if err != nil {
		return nil, err
	}
	resp, d, cfg := opened.resp, opened.d, opened.cfg
	ch := make(chan Chunk, 256)
	// Every streaming call completes in drainStream; report what it spent.
	toolDefs := toolDefTokens(openAITools, anthropicTools)
	// The headers are read now, before the body drains, and only the parsed
	// numbers ride along to the usage report.
	limits := parsePlanLimits(cfg.Provider, resp.Header, time.Now())
	go drainStream(ctx, ch, resp, d, func(a Assistant) { reportUsage(ctx, cfg, system, sanitized, a, toolDefs, limits) })
	return ch, nil
}
func anthropicEventUsage(ev *wire.AnthropicStreamEvent) *transcript.Usage {
	var u wire.AnthropicUsage
	if ev.Message != nil && ev.Message.Usage != nil {
		u = *ev.Message.Usage
	}
	if ev.Usage != nil {
		if ev.Usage.InputTokens != 0 {
			u.InputTokens = ev.Usage.InputTokens
		}
		if ev.Usage.OutputTokens != 0 {
			u.OutputTokens = ev.Usage.OutputTokens
		}
		if ev.Usage.CacheCreationInputTokens != 0 {
			u.CacheCreationInputTokens = ev.Usage.CacheCreationInputTokens
		}
		if ev.Usage.CacheReadInputTokens != 0 {
			u.CacheReadInputTokens = ev.Usage.CacheReadInputTokens
		}
	}
	if u.InputTokens == 0 && u.OutputTokens == 0 {
		return nil
	}
	return &transcript.Usage{
		PromptTokens:     u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens,
		CompletionTokens: u.OutputTokens,
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
	}
}
