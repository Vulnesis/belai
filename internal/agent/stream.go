package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/clarify"
	"github.com/vulnesis/belai/internal/filediff"
	"github.com/vulnesis/belai/internal/goals"
	"github.com/vulnesis/belai/internal/permissions"
	"github.com/vulnesis/belai/internal/resilience"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/todos"
	"github.com/vulnesis/belai/internal/transcript"
)

// EventKind identifies one streaming agent event.
type EventKind int

const (
	EventTextKind EventKind = iota
	EventToolCallDeltaKind
	EventToolStartKind
	EventToolResultKind
	EventPermissionAskKind
	EventClarifyAskKind
	EventDoneKind
	EventErrorKind
	// EventReasoningKind carries a streamed reasoning delta (chain-of-thought
	// or thinking blocks) for rendering in a dim, toggleable panel.
	EventReasoningKind
	// EventRetryKind is emitted before each L2 turn retry. It carries the
	// retry attempt number and delay, but no execution authority.
	EventRetryKind
	// EventRoleManagerKind signals that the Role Manager is actively
	// classifying content. It carries no execution authority; it exists so a
	// UI can show a dedicated "Role Manager" indicator instead of the generic
	// working label.
	EventRoleManagerKind
	// EventWarningKind carries a non-fatal problem (e.g. a classifier error
	// that caused a tool result to be withheld). It renders as a system line
	// but does not abort the turn, so it is safe to emit mid-pass.
	EventWarningKind
	// EventGoalEvalKind reports a goal-evaluator verdict at a pass boundary.
	// It carries the sentinel and the pass number, no execution authority.
	EventGoalEvalKind
	// EventPlanEvalKind reports a plan-evaluator verdict at a plan-mode pass
	// boundary. It carries the plan sentinel and the pass number, no execution
	// authority, and is never rendered with goal-mode wording.
	EventPlanEvalKind
	// EventPassKind reports that a new goal-mode pass started. It carries the
	// pass number and whether a forced explore ran for it.
	EventPassKind
	// EventContinuationKind reports that a bounded agent/plan pass exhausted
	// its tool budget and a continuation pass is about to run. It carries the
	// continuation number and the cap; the TUI renders it as a normal system
	// line, never an error.
	EventContinuationKind
	// EventTodosKind reports a change to the shared todo list (created or
	// advanced). It carries the list; the TUI renders and persists it, the
	// agent never touches the session store.
	EventTodosKind
	// EventGoalStateKind reports an update to the run-time goal state; the TUI
	// persists it as a goal_state session entry.
	EventGoalStateKind
	// EventPlanFileKind reports that the harness has written a plan file for
	// a plan-mode turn. It carries the plan name and absolute path.
	EventPlanFileKind
	// EventToolDiffKind carries what a mutating tool changed on disk, keyed by
	// ToolCallID. Render-only, like EventToolProgressKind: it is observed
	// around the tool rather than returned by it, never enters the
	// conversation and never reaches a model.
	EventToolDiffKind
	// EventToolProgressKind carries partial output from a tool that is still
	// running, keyed by ToolCallID. It is render-only and carries no execution
	// authority: it never enters the conversation, never reaches a model, and
	// is superseded by the EventToolResult that follows. A tool that produces
	// no progress emits none, and a consumer may ignore the kind entirely.
	EventToolProgressKind
	// EventCwdKind reports that the session's working directory moved. It is
	// emitted after the tool call that moved it and carries the new location
	// both root-relative and absolute. Informational: it changes nothing the
	// model can see, it tells the UI where later relative paths now point.
	// A turn that moved the directory ends with a second one (CwdReset) that
	// puts it back where the turn started.
	EventCwdKind
	// EventToolMetaKind carries metadata from a tool result, keyed by
	// ToolCallID. Render-only: it never enters the conversation and never
	// reaches a model. Currently used by Read to communicate start_line so
	// partial reads can be numbered correctly.
	EventToolMetaKind
	// EventSubagentKind carries a subagent lifecycle delta (queued → running
	// → done/cancelled/failed). Render-only: it never enters the conversation,
	// never reaches a model, and carries no execution authority.
	EventSubagentKind
	// EventSubagentActivityKind carries one forwarded tool start or result
	// from a subagent, keyed to that subagent by SubagentID. Render-only: the
	// strings on this path are sanitized before they leave the child, and the
	// finding itself still takes the existing classify route.
	EventSubagentActivityKind
	// EventReportKind reports that a goal pass loop (goal mode or an approved
	// plan) has ended and its final report turn is about to stream. It carries
	// the sentinel the loop ended on in GoalSentinel. The TUI renders it as a
	// system line, so the report streams into its own bubble.
	EventReportKind
	// EventModelCallKind reports that one main-model provider call finished.
	// It carries the call's wall-clock time in Duration and its usage in
	// Usage, so a transcript can say where a turn's time went.
	EventModelCallKind
	// EventModeDecidedKind reports the mode the agent resolved for this turn
	// when the caller sent none, so a UI that started the turn without
	// waiting for mode selection can apply the decision. It carries Mode.
	EventModeDecidedKind
	// EventPrefetchKind reports the files the harness read, classified and
	// attached to a plan or goal turn up front (see prefetch.go). It carries
	// their root-relative paths in Paths. Render-only.
	EventPrefetchKind
	// EventKanbanKind reports the kanban wrap-up after a work turn's report:
	// Phase KanbanPhaseStart as it begins, KanbanPhaseDone with Kanban (what
	// it added, moved and updated) when it ends. Render-only.
	EventKanbanKind
	// EventAskDecidedKind reports an ask the decision model answered in the
	// user's place because it was confident enough (AskDecider). It carries
	// Decided: harness facts only. The TUI records it as an ask answered by
	// the decision model and shows a line saying so.
	EventAskDecidedKind
	// EventCompactionStateKind reports the compaction circuit breaker's state
	// after it changed. It carries Compaction: counts only. The TUI persists it
	// as a compaction_state session entry so a resumed or forked session keeps
	// a paused summary step paused.
	EventCompactionStateKind
)

// Role Manager sub-phases carried by EventRoleManagerKind.
const (
	RoleManagerPhasePrePrompt  = "pre-prompt"  // admission plus mode selection before the first model turn
	RoleManagerPhaseToolResult = "tool-result" // classification of a tool result before promotion
	RoleManagerPhaseSteer      = "steer"       // admission of a mid-loop steering message
	RoleManagerPhaseClarify    = "clarify"     // interactive questionnaire between explore and planning
)

// Event is one streaming agent event. Only the fields for the event's Kind are
// meaningful.
type Event struct { // nosec VNX-1043 -- stream event: one flat event type whose kind selects the populated field, consumed across packages
	Kind EventKind

	// At is when the event was emitted, stamped once on the agent's emit
	// path. A consumer that batches events (the TUI writes its transcript at
	// turn end) keeps each event's real time instead of its flush time.
	At time.Time
	// Duration is the wall-clock time of the work the event reports: a tool
	// execution on EventToolResultKind, a provider call on
	// EventModelCallKind. Zero when not measured.
	Duration time.Duration
	// Usage carries EventModelCallKind's provider-reported usage.
	Usage *transcript.Usage
	// Mode carries EventModeDecidedKind's resolved decision.
	Mode *rolemanager.ModeDecision

	// Text carries EventText deltas.
	Text string

	// Reasoning carries EventReasoning deltas.
	Reasoning string

	// ToolDelta carries render-only tool-call fragments (EventToolCallDelta).
	ToolDelta *run.ToolCallDelta

	// Tool carries the tool call for EventToolStart.
	Tool *rolemanager.ToolCall

	// ToolName / ToolResult carry EventToolResult.
	ToolName   string
	ToolResult string
	// ToolArgs carries the serialized arguments of an EventSubagentActivityKind
	// tool start (render-only). The parent EventToolStartKind carries the same
	// data in Tool.Args; subagent activity flattens it here because the child
	// session is not exposed to the parent emitter.
	ToolArgs string
	// ToolCallID keys a tool result back to the assistant call that requested
	// it. Tool results may now arrive out of order (concurrent read-only
	// tools), so the TUI must match on this rather than the last tool row.
	ToolCallID string

	// ToolProgress carries whole lines of output from a still-running tool on
	// EventToolProgressKind, keyed by ToolCallID. Render-only.
	ToolProgress string
	// SwappedFrom names the tool the model called when the harness ran another
	// one in its place (today only "Bash"). Set on the tool start and result
	// events, where ToolName is the tool that actually ran.
	SwappedFrom string

	// Diff carries what a mutating tool changed, on EventToolDiffKind.
	// Render-only.
	Diff *filediff.Change

	// Meta carries tool metadata on EventToolMetaKind. Render-only.
	Meta map[string]any

	// Paths carries EventPrefetchKind's root-relative file paths.
	Paths []string

	// Cwd carries the new working directory on EventCwdKind, relative to the
	// session root and slash-separated; "" means the root itself. CwdDir is
	// the same location as an absolute path, for the footer.
	Cwd    string
	CwdDir string
	// CwdReset marks an EventCwdKind that is the end-of-turn reset to the
	// directory the turn started in, not a move the model made.
	CwdReset bool

	// AskName / AskSubject carry EventPermissionAsk.
	AskName    string
	AskSubject string
	// Ask carries the full tool-permission request on EventPermissionAskKind;
	// AskReply is the channel the UI must answer on.
	Ask      *AskRequest
	AskReply chan PermissionAskReply

	// Decided carries EventAskDecidedKind.
	Decided *AskDecided

	// Clarify carries the questionnaire on EventClarifyAskKind; Reply is the
	// channel the UI must send the user's Answers on.
	Clarify *clarify.Questionnaire
	Reply   chan clarify.Answers
	// ModeChoice is true when Clarify carries the deterministic mode-choice
	// questionnaire instead of a clarification questionnaire.
	ModeChoice bool

	// RetryAttempt and RetryDelay carry EventRetryKind metadata. RetryMax is
	// the inclusive attempt budget of the layer that is retrying; zero means
	// it is unknown.
	RetryAttempt int
	RetryMax     int
	RetryDelay   time.Duration
	RetryReason  string

	// Phase carries the Role Manager sub-phase for EventRoleManagerKind.
	Phase string

	// GoalSentinel carries EventGoalEvalKind verdicts.
	GoalSentinel rolemanager.GoalSentinel

	// PlanSentinel carries EventPlanEvalKind verdicts.
	PlanSentinel rolemanager.PlanSentinel
	// EvalReason is the plan evaluator's sanitised one-line account of what
	// the plan still lacks; empty when it gave none.
	EvalReason string

	// Malformed reports that the evaluator reply did not parse; the carried
	// sentinel is the fail-closed substitute, not a verdict the model gave.
	Malformed bool

	// Pass carries the pass number for EventPassKind / EventGoalEvalKind.
	Pass int

	// MaxPasses carries the continuation cap for EventContinuationKind.
	MaxPasses int

	// Explored reports whether a forced explore ran for EventPassKind.
	Explored bool

	// Todos carries the goal-mode todo list when it changes, so the TUI can
	// render and persist it without the agent touching the session store.
	Todos *todos.List

	// GoalState carries an updated run-time goal state on EventGoalStateKind.
	GoalState *goals.GoalState

	// Compaction carries the breaker's state on EventCompactionStateKind.
	Compaction *session.CompactionState

	// PlanPath and PlanName carry the recorded plan file for
	// EventPlanFileKind.
	PlanPath string
	PlanName string

	// Err carries EventError.
	Err error

	// Warning carries EventWarning.
	Warning string

	// Kanban carries EventKanbanKind's summary.
	Kanban *KanbanSummary

	// Result carries EventDone.
	Result run.Result

	// Subagent carries the roster delta on EventSubagentKind. Render-only.
	Subagent *SubagentUpdate
	// SubagentID keys an EventSubagentActivityKind event (and the render-only
	// ToolName/ToolArgs/ToolResult/ToolCallID it reuses) to its subagent.
	SubagentID string
}

// SubagentUpdate carries the roster delta on EventSubagentKind. Render-only:
// it never enters the conversation, never reaches a model, and carries no
// execution authority.
type SubagentUpdate struct {
	ID      string
	Label   string
	Kind    string
	State   string
	Index   int
	Total   int
	Outcome string
}

// PermissionAskReply is the UI's answer to a tool-permission ask.
type PermissionAskReply struct {
	// Allow is the decision: true executes the call once, false withholds it.
	Allow bool
	// Choice answers a run-cap ask (AskRequest.RunCap) and is ignored for every
	// other ask. Anything but RunCapExtend or RunCapStopKeep, an empty Choice
	// and an Allow of true included, stops the run: a surface that does not know
	// about run caps cannot extend one by accident.
	Choice RunCapChoice
}

// AskRequest is an interactive tool-permission request emitted on
// EventPermissionAskKind. The UI renders it and answers on AskReply.
type AskRequest struct {
	Name    string
	Subject string
	Args    map[string]any
	// Preview is the diff the call would make, for render only. It is nil
	// when no preview could be produced.
	Preview *filediff.Change
	// Hazard holds the hazard identifiers (docs/hazard-rails.md) that made this
	// ask unskippable, or nil for an ordinary ask. A surface that shows them
	// must also refuse to remember the answer: an "always allow" for a hazard
	// call writes no rule and sets no session grant.
	Hazard []string
	// RunCap is set when this ask is a run cap reached (docs/run-caps.md) and
	// not a tool call: Name is "RunCap" and the surface offers the three
	// RunCapChoice answers instead of allow and deny. It holds an enum and
	// integers only.
	RunCap *RunCapAsk
}

// RunStream runs the full pipeline on the supplied input (continuing history)
// and streams events on the returned channel. The channel is closed exactly
// once, always ending in EventDone or EventError.
func (s *Session) RunStream(ctx context.Context, history []run.Turn, in TurnInput) <-chan Event {
	if ctx == nil {
		ctx = context.Background()
	}
	ch := make(chan Event, 256)
	go func() {
		defer close(ch)
		res, err := s.run(ctx, history, in, true, func(e Event) {
			select {
			case ch <- e:
			case <-ctx.Done():
			}
		})
		if err != nil {
			ch <- Event{Kind: EventErrorKind, Err: err}
			return
		}
		ch <- Event{Kind: EventDoneKind, Result: res}
	}()
	return ch
}

// streamTurnRetry attempts a single provider turn up to MaxAttempts times,
// emitting EventRetryKind between attempts. It delegates to streamTurn for
// one attempt.
func (s *Session) streamTurnRetry(ctx context.Context, system string, turns []run.Turn, streaming bool, emit func(Event)) (run.Assistant, error) {
	maxAttempts := s.settings.Resilience.MaxAttemptsOr(3)
	// A bare Policy leaves Rand and Sleep nil; this loop reads both as plain
	// fields, so calling them unnormalised would panic on the first retry.
	// Jitter has no non-zero default, so L2 opts into the same 0.25 as the L1
	// transport policy — without it every session retrying one provider wakes
	// together.
	policy := resilience.Policy{MaxAttempts: maxAttempts, Jitter: 0.25}.WithDefaults()
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		assistant, err := s.streamTurn(ctx, system, turns, streaming, emit)
		if err == nil {
			s.noteSent(turns, assistant)
			return assistant, nil
		}
		lastErr = err
		if attempt == maxAttempts {
			break
		}
		verdict := resilience.DefaultClassifier{}.Classify(err)
		if verdict.Class != resilience.ClassRetryable {
			return run.Assistant{}, maybeCompact(err)
		}
		retryAfter := verdict.RetryAfter
		var rerr *run.ProviderError
		if errors.As(err, &rerr) && rerr.RetryAfter() > 0 {
			retryAfter = rerr.RetryAfter()
		}
		delay := policy.Delay(attempt-1, retryAfter, policy.Rand())
		emit(Event{
			Kind:         EventRetryKind,
			RetryAttempt: attempt + 1,
			RetryMax:     maxAttempts,
			RetryDelay:   delay,
			RetryReason:  err.Error(),
		})
		if sleepErr := policy.Sleep(ctx, delay); sleepErr != nil {
			return run.Assistant{}, sleepErr
		}
	}
	return run.Assistant{}, maybeCompact(lastErr)
}

// streamTurn drains one transport turn into an Assistant, emitting render
// events as chunks arrive.
func (s *Session) streamTurn(ctx context.Context, system string, turns []run.Turn, streaming bool, emit func(Event)) (run.Assistant, error) {
	// Each provider turn gets its own cancel scope so a retry or a UI abort
	// can tear down the producer goroutine without touching the session ctx.
	if ctx == nil {
		ctx = context.Background()
	}
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		ch  <-chan run.Chunk
		err error
	)
	onRetry := func(a resilience.Attempt) {
		emit(Event{
			Kind:         EventRetryKind,
			RetryAttempt: a.Attempt,
			RetryMax:     a.Max,
			RetryDelay:   a.Delay,
			RetryReason:  a.Reason,
		})
	}
	// The advertised surface follows the mode this turn is running in, so a
	// plan-mode turn never offers a tool executeCall would refuse.
	_, openAITools, anthropicTools := s.toolSurface()
	if part := s.prefix.Observe(system, anthropicTools, openAITools); part != "" {
		rolemanager.RecordCachePrefixChanged(part)
	}
	callStart := time.Now()
	// The call's time and usage are reported once it is done, so a
	// transcript can attribute a turn's time to model calls.
	done := func(a run.Assistant) run.Assistant {
		emit(Event{Kind: EventModelCallKind, Duration: time.Since(callStart), Usage: a.Usage})
		s.noteSpend(a.Usage, emit)
		return a
	}
	if streaming {
		ch, err = run.StreamTurnsWithTools(turnCtx, s.cfg, system, turns, s.client, s.pool, openAITools, anthropicTools, onRetry)
	} else {
		ch = run.SendTurnsStreamed(turnCtx, s.cfg, system, turns, s.client, s.pool, openAITools, anthropicTools, onRetry)
	}
	if err != nil {
		return run.Assistant{}, err
	}

	var text strings.Builder
	for c := range ch {
		if c.Err != nil {
			return run.Assistant{}, c.Err
		}
		if c.Text != "" {
			text.WriteString(c.Text)
			emit(Event{Kind: EventTextKind, Text: c.Text})
		}
		if c.Reasoning != "" {
			emit(Event{Kind: EventReasoningKind, Reasoning: c.Reasoning})
		}
		if c.ToolCall != nil {
			emit(Event{Kind: EventToolCallDeltaKind, ToolDelta: c.ToolCall})
		}
		if c.Done {
			if c.Assistant != nil {
				return done(*c.Assistant), nil
			}
			return done(run.Assistant{Text: text.String(), Usage: c.Usage}), nil
		}
	}
	return run.Assistant{}, fmt.Errorf("stream closed without a done chunk")
}

// permissionDecision evaluates the permission for a tool call before execution
// so the loop can surface EventPermissionAsk. The permission_no_match posture
// gate applies exactly as in executeCall.
func (s *Session) permissionDecision(call rolemanager.ToolCall) permissions.Decision {
	tool, ok := s.registry.Find(call.Name)
	if !ok {
		return permissions.DecisionBlock
	}
	dec, _, _ := s.decideCall(call.Name, tool, call.Args)
	return dec
}
