package rolemanager

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vulnesis/belai/internal/agentpool"
	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/tools"
)

// Action is the outcome of a pipeline run.
type Action string

const (
	// ActionProceed means the content is verified-safe and may be promoted.
	ActionProceed Action = "proceed"
	// ActionWarn means the content failed classification (or could not be
	// verified) and must not be promoted without informing the user.
	ActionWarn Action = "warn"
)

// Decision is the result of running a tool result through the pipeline.
type Decision struct {
	Kind     tools.Kind
	Action   Action
	Sentinel Sentinel
	// Content is the sanitized content (delimiter markup removed).
	Content string
	// Malformed reports that the classifier answered but its reply held no
	// sentinel, so Sentinel is empty. The content is withheld (ActionWarn),
	// yet nothing was judged unsafe: the classifier was unavailable.
	Malformed bool
}

// Classifier sends a ClassifierPayload to a model and returns the raw reply.
type Classifier interface {
	Classify(context.Context, ClassifierPayload) (string, error)
}

// ClassifierFunc adapts a func to Classifier.
type ClassifierFunc func(context.Context, ClassifierPayload) (string, error)

// Classify implements Classifier.
func (f ClassifierFunc) Classify(ctx context.Context, p ClassifierPayload) (string, error) {
	return f(ctx, p)
}

// Pipeline sanitizes and classifies untrusted tool results. The classifier
// turn carries no tools, skills, or agent block, and the pipeline never
// executes tools during classification.
type Pipeline struct {
	Classifier Classifier
	// Security, when non-nil, replaces Classifier for security classification
	// only (tool results and prompt admission). It is the ML classifier stack:
	// local phase-1/phase-2 models plus an optional narrowed phase-3 LLM. The
	// mode select, goal contract, clarify, plan eval, goal eval and compaction
	// paths keep reaching Classifier directly, because a BERT binary classifier
	// cannot emit GOAL_COMPLETE.
	Security Classifier
	// Chunk bounds the chunked classify-all path for oversized payloads. A
	// zero MaxBytes disables chunking (everything classifies in one call).
	// The ML path (Security non-nil) windows by tokens inside mlclassify and
	// never uses this byte-based chunking.
	Chunk ChunkConfig
	// Cache, when non-nil, memoises verdicts by the SHA-256 of the sanitized
	// content (session-scoped for SAFE, persisted for non-SAFE).
	Cache *Cache
	// Pool is the shared FIFO fan-out pool the Role Manager owns. Explore
	// subagents and background agents acquire a lease through AcquireAgent so
	// admission is traced with the rolemanager record helper. nil means no
	// shared ceiling.
	Pool *agentpool.Pool
	// mlSecurity reports whether Security is the ML classifier stack (models
	// path) rather than the LLM sentinel. It drives the oversized-content
	// windowing choice: the ML stack windows by tokens inside mlclassify, while
	// the LLM sentinel path byte-chunks here.
	mlSecurity bool
	// identity prefixes verdict cache keys so verdicts produced by different
	// classifiers never share a bucket. Empty preserves content-only keying.
	identity string
	// securityModelLabel is the provider/model identity of the guardrail
	// classifier, recorded on security sentinel activities so the TUI shows
	// which classifier ran rather than the agent model.
	securityModelLabel string
	// text reads scanned text: code comments and prose (see Scan). It is the
	// guardrail sentinel, which a SystemOne decision backend answers when one
	// is set, and never the ML stack. textIdentity keys its verdicts and
	// textSystemOne reports that a SystemOne backend answers.
	text          Classifier
	textIdentity  string
	textSystemOne bool
	textBatched   bool
	// RetryWait is how long ProcessRetry and Admit wait before asking the
	// classifier again after a malformed reply. Nil means
	// MalformedRetryWait; a test sets one that returns at once.
	RetryWait func() time.Duration
}

// Malformed-reply retry bounds: one more attempt after a wait between
// MalformedRetryMin and MalformedRetryMin+MalformedRetryJitter. A malformed
// reply is most often a decision backend that was rate limited and handed
// the payload to a fallback that answered badly, so a short pause lets the
// burst clear.
const (
	MalformedRetryMin    = 2 * time.Second
	MalformedRetryJitter = 3 * time.Second
)

// MalformedRetryWait is the default wait before the one retry after a
// malformed classifier reply: 2 to 5 seconds, jittered so a crew of workers
// that failed together does not retry together.
func MalformedRetryWait() time.Duration {
	return MalformedRetryMin + rand.N(MalformedRetryJitter)
}

// waitRetry sleeps for the pipeline's retry wait, or returns the context's
// error when it ends first.
func (p *Pipeline) waitRetry(ctx context.Context) error {
	wait := MalformedRetryWait
	if p.RetryWait != nil {
		wait = p.RetryWait
	}
	d := wait()
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ChunkConfig bounds chunked classification of oversized content. Content over
// MaxBytes is split into overlapping chunks and classified concurrently; any
// non-SAFE (or malformed) chunk fails the whole content closed.
type ChunkConfig struct {
	// MaxBytes is the size over which content is chunked. Zero disables.
	MaxBytes int
	// Concurrency caps how many chunks classify in parallel. Zero means 4.
	Concurrency int
	// Overlap is the byte window each adjacent chunk shares, so an injection
	// straddling a boundary is still seen whole by one chunk. Zero means a
	// default overlap (1/8 of MaxBytes).
	Overlap int
}

// NewPipeline returns a Pipeline using the given classifier.
func NewPipeline(c Classifier) *Pipeline {
	return &Pipeline{Classifier: c}
}

// NewPipelineWithChunk returns a Pipeline using the given classifier and
// chunk configuration.
func NewPipelineWithChunk(c Classifier, chunk ChunkConfig) *Pipeline {
	return &Pipeline{Classifier: c, Chunk: chunk}
}

// SetClassifierIdentity prefixes verdict cache keys with a classifier identity
// string (kind + model ids + thresholds + phase-3 on/off) so switching the
// classifier never serves a verdict produced by a different one. Empty
// preserves content-only keying for the LLM sentinel path.
func (p *Pipeline) SetClassifierIdentity(id string) { p.identity = id }

// SetMLSecurity reports whether Security is the ML classifier stack. It is set
// by run.NewPipelineWithRetry and keeps the oversized-content windowing choice
// aligned with the actual guardrail classifier.
func (p *Pipeline) SetMLSecurity(on bool) { p.mlSecurity = on }

// SetSecurityModelLabel sets the provider/model identity of the guardrail
// classifier, recorded on security sentinel activities.
func (p *Pipeline) SetSecurityModelLabel(s string) { p.securityModelLabel = s }

// classifier returns the classifier that security classification uses: the ML
// stack when wired, else the LLM sentinel.
func (p *Pipeline) classifier() Classifier {
	if p.Security != nil {
		return p.Security
	}
	return p.Classifier
}

// cacheKey derives the verdict cache key for sanitized content, mixing in the
// classifier identity when one is set.
func (p *Pipeline) cacheKey(clean string) string {
	if p.identity == "" {
		return Key(clean)
	}
	return KeyFor(p.identity, clean)
}

// run performs sanitize -> classify -> parse and returns the raw result.
// Content over the chunk threshold is classified in overlapping, concurrent
// chunks and folded fail-closed. subject names what was checked (the trace
// Tool field), so a security record can say what it looked at.
func (p *Pipeline) run(ctx context.Context, content, subject string) (clean string, s Sentinel, parsed bool, err error) {
	clean = sanitize.Sanitize(content)
	// Content that is empty (or only whitespace) carries nothing to classify:
	// a shell command that printed nothing cannot hold an injection. Calling
	// the classifier anyway spends a round trip per silent command and sends a
	// user message with no content, which providers reject with a 400.
	if strings.TrimSpace(clean) == "" {
		return clean, SentinelSafe, true, nil
	}
	if p.Cache != nil {
		key := p.cacheKey(clean)
		if cached, ok := p.Cache.Get(key); ok {
			record(EventVerdictCacheHit, string(cached), subject, "", 0)
			return clean, cached, true, nil
		}
	}

	// The LLM sentinel path chunks oversized payloads by bytes. The ML path
	// windows by tokens inside mlclassify, so byte chunking never applies to it.
	if !p.mlSecurity && p.Chunk.MaxBytes > 0 && len(clean) > p.Chunk.MaxBytes {
		s, parsed, err := p.classifyChunked(ctx, clean)
		if err != nil {
			return clean, "", false, err
		}
		if parsed && p.Cache != nil {
			_ = p.Cache.Put(p.cacheKey(clean), s)
		}
		return clean, s, parsed, nil
	}

	payload := BuildClassifierPayload(clean)

	start := time.Now()
	raw, err := p.classifier().Classify(ctx, payload)
	took := time.Since(start)
	if err != nil {
		return clean, "", false, err
	}

	s, err = ParseSentinel(raw)
	if err != nil {
		recordTimed(EventSecuritySentinelMalformed, "", subject, "", 0, p.securityModelLabel, took)
		return clean, "", false, nil
	}
	recordTimed(EventSecuritySentinel, string(s), subject, "", 0, p.securityModelLabel, took)
	if p.Cache != nil {
		_ = p.Cache.Put(p.cacheKey(clean), s)
	}
	return clean, s, true, nil
}

// classifyChunked classifies oversized content in overlapping chunks and folds
// the verdicts fail-closed: any non-SAFE sentinel makes the whole content
// unsafe, and any malformed classifier reply makes the whole result malformed.
func (p *Pipeline) classifyChunked(ctx context.Context, content string) (Sentinel, bool, error) {
	return p.classifyChunkedWith(ctx, p.classifier(), content, p.Chunk.MaxBytes)
}

// classifyChunkedWith is classifyChunked through a given classifier.
func (p *Pipeline) classifyChunkedWith(ctx context.Context, c Classifier, content string, maxBytes int) (Sentinel, bool, error) {
	chunks := splitChunks(content, maxBytes, p.Chunk.Overlap)
	concurrency := p.Chunk.Concurrency
	if concurrency <= 0 {
		concurrency = 4
	}

	type result struct {
		s      Sentinel
		parsed bool
	}
	results := make([]result, len(chunks))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	for i, chunk := range chunks {
		wg.Add(1)
		go func(i int, chunk string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			raw, err := c.Classify(ctx, BuildClassifierPayload(chunk))
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				return
			}
			s, err := ParseSentinel(raw)
			results[i] = result{s: s, parsed: err == nil}
		}(i, chunk)
	}
	wg.Wait()
	if firstErr != nil {
		return "", false, firstErr
	}

	var nonSafe Sentinel
	allParsed := true
	for _, r := range results {
		if !r.parsed {
			allParsed = false
			continue
		}
		if !r.s.IsSafe() && nonSafe == "" {
			nonSafe = r.s
		}
	}
	if !allParsed {
		return "", false, nil
	}
	if nonSafe != "" {
		return nonSafe, true, nil
	}
	return SentinelSafe, true, nil
}

// splitChunks splits content into overlapping byte chunks no larger than
// maxBytes. Boundaries are aligned to rune starts so no chunk begins or ends
// mid-rune. Adjacent chunks overlap by overlap bytes (defaulting to 1/8 of
// maxBytes when zero) so an injection straddling a boundary is still seen
// whole by at least one chunk.
func splitChunks(content string, maxBytes, overlap int) []string {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	if overlap <= 0 {
		overlap = maxBytes / 8
	}
	if overlap >= maxBytes {
		overlap = maxBytes / 8
	}
	if len(content) <= maxBytes {
		return []string{content}
	}

	var chunks []string
	for start := 0; start < len(content); {
		end := start + maxBytes
		if end >= len(content) {
			chunks = append(chunks, content[start:])
			break
		}
		for end < len(content) && !utf8.RuneStart(content[end]) {
			end++
		}
		chunks = append(chunks, content[start:end])

		next := end - overlap
		if next <= start {
			next = start + 1
		}
		for next > 0 && next < len(content) && !utf8.RuneStart(content[next]) {
			next--
		}
		start = next
	}
	return chunks
}

// Process runs a tool result through sanitize -> classifier -> sentinel.
// SAFE yields ActionProceed; every other sentinel — and any malformed
// classifier output — fails closed to ActionWarn.
func (p *Pipeline) Process(ctx context.Context, r tools.Result) (Decision, error) {
	clean, s, parsed, err := p.run(ctx, r.Content, string(r.Kind))
	if err != nil {
		return Decision{}, err
	}
	if !parsed {
		return Decision{Kind: r.Kind, Action: ActionWarn, Content: clean, Malformed: true}, nil
	}
	action := ActionWarn
	if s.IsSafe() {
		action = ActionProceed
	}
	return Decision{Kind: r.Kind, Action: action, Sentinel: s, Content: clean}, nil
}

// ProcessRetry is Process with one more attempt after a malformed reply: it
// waits RetryWait and asks again. A reply that is still malformed is returned
// as it is (ActionWarn, Malformed set), so the caller can tell a classifier
// that could not answer from a verdict that withheld the content. A SAFE or
// non-SAFE verdict is never asked twice.
func (p *Pipeline) ProcessRetry(ctx context.Context, r tools.Result) (Decision, error) {
	dec, err := p.Process(ctx, r)
	if err != nil || !dec.Malformed {
		return dec, err
	}
	if err := p.waitRetry(ctx); err != nil {
		return Decision{}, err
	}
	return p.Process(ctx, r)
}

// AcquireAgent admits one fan-out item through the shared FIFO pool and traces
// the admission with the rolemanager record helper. A nil Pool returns a nil
// lease and nil error so callers can run unbounded when no ceiling is set.
func (p *Pipeline) AcquireAgent(ctx context.Context, h agentpool.Handle) (*agentpool.Lease, error) {
	if p.Pool == nil {
		return nil, nil
	}
	lease, err := p.Pool.Acquire(ctx, h)
	if err == nil {
		record(EventAgentPoolAdmit, string(h.State), "", fmt.Sprintf("kind=%s id=%s slot=%d", h.Kind, h.ID, h.Index), 0)
	}
	return lease, err
}

// SnapshotAgents returns the pool's current roster, or nil when no pool is set.
func (p *Pipeline) SnapshotAgents() []agentpool.Handle {
	if p.Pool == nil {
		return nil
	}
	return p.Pool.Snapshot()
}

// CancelAgent cancels one fan-out item by id. A nil Pool reports false.
func (p *Pipeline) CancelAgent(id string) bool {
	if p.Pool == nil {
		return false
	}
	return p.Pool.Cancel(id)
}

// Admit classifies an arbitrary piece of content (e.g. a user prompt) and
// applies the posture policy. Under enforce a non-SAFE sentinel is refused.
// subject names what was checked for the activity feed and the trace file.
func (p *Pipeline) Admit(ctx context.Context, content, subject string, pol posture.Policy) (Decision, error) {
	if pol.Level(posture.PromptUnsafe) == posture.Ignore && pol.Level(posture.PromptMalformed) == posture.Ignore {
		return Decision{Action: ActionProceed, Content: content}, nil
	}
	clean, s, parsed, err := p.run(ctx, content, subject)
	if err != nil {
		return Decision{}, err
	}
	if !parsed && pol.Level(posture.PromptMalformed) == posture.Enforce {
		// The prompt would be refused for a reply that judged nothing: ask
		// once more after a short wait before refusing it.
		if err := p.waitRetry(ctx); err != nil {
			return Decision{}, err
		}
		clean, s, parsed, err = p.run(ctx, content, subject)
		if err != nil {
			return Decision{}, err
		}
	}
	if !parsed {
		if pol.Level(posture.PromptMalformed) == posture.Ignore {
			return Decision{Action: ActionProceed, Content: clean}, nil
		}
		if pol.Level(posture.PromptMalformed) == posture.Warn {
			return Decision{Action: ActionWarn, Content: clean}, nil
		}
		return Decision{}, &RefusalError{Sentinel: SentinelMalformed}
	}
	if s.IsSafe() {
		return Decision{Action: ActionProceed, Sentinel: s, Content: clean}, nil
	}
	if pol.Level(posture.PromptUnsafe) == posture.Ignore {
		return Decision{Action: ActionProceed, Sentinel: s, Content: clean}, nil
	}
	if pol.Level(posture.PromptUnsafe) == posture.Warn {
		return Decision{Action: ActionWarn, Sentinel: s, Content: clean}, nil
	}
	return Decision{}, &RefusalError{Sentinel: s}
}

// SentinelMalformed is the sentinel used when a refusal error carries no
// parseable sentinel.
const SentinelMalformed Sentinel = "MALFORMED"

// RefusalError is returned by Admit when a prompt is refused.
type RefusalError struct {
	Sentinel Sentinel
}

// Error contains the sentinel token so that callers can assert on it.
func (e *RefusalError) Error() string {
	return fmt.Sprintf("refusing prompt: %s", e.Sentinel.Label())
}
