package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/calltrace"
	"github.com/vulnesis/belai/internal/otel"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sanitize"
)

// run is one turn, wrapped in the belai.turn span and the turn-duration
// histogram. Only the mode, pass count and an outcome word are recorded:
// nothing from the prompt or the reply.
func (s *Session) run(ctx context.Context, history []run.Turn, in TurnInput, streaming bool, emit func(Event)) (run.Result, error) {
	if !s.exploreSubagent {
		defer s.resetCwdAfterTurn(emit)()
	}
	defer s.beginRunCapTurn()()
	s.clearSent()
	if !otel.Enabled() || s.exploreSubagent {
		return s.runWithClarify(ctx, history, in, streaming, emit)
	}
	start := time.Now()
	span := otel.StartSpan(ctxWithSession(ctx, s.sessionID), "belai.turn")
	mode := "unknown"
	inner := emit
	emit = func(e Event) {
		if e.Kind == EventModeDecidedKind && e.Mode != nil && e.Mode.Mode != "" {
			mode = string(e.Mode.Mode)
		}
		inner(e)
	}
	res, err := s.runWithClarify(ctx, history, in, streaming, emit)
	outcome := turnOutcome(ctx, err)
	span.Set(otel.S(otel.AttrMode, mode), otel.S(otel.AttrOutcome, outcome), otel.I(otel.AttrPasses, int64(res.Passes)))
	if err != nil {
		span.Fail()
	}
	span.End()
	otel.Observe("belai.turn.duration", time.Since(start), otel.S(otel.AttrMode, mode), otel.S(otel.AttrOutcome, outcome))
	return res, err
}

// resetCwdAfterTurn records the working directory a turn starts in and returns
// the function that puts it back when the turn ends, however it ends, and says
// so with an EventCwdKind marked CwdReset. Every transport goes through run,
// so the TUI, headless, remote-control and ACP sessions all start each turn
// where the last one started, not where the model last moved. A move made
// between turns (the TUI's worktree switch) is the next turn's starting point.
func (s *Session) resetCwdAfterTurn(emit func(Event)) func() {
	cwd := s.registry.Cwd()
	if cwd == nil {
		return func() {}
	}
	start := cwd.Rel()
	return func() {
		if cwd.Restore(start) {
			emit(Event{Kind: EventCwdKind, Cwd: cwd.Rel(), CwdDir: cwd.Dir(), CwdReset: true})
		}
	}
}

func turnOutcome(ctx context.Context, err error) string {
	var refusal *rolemanager.RefusalError
	var blocked *HookBlockedError
	switch {
	case err == nil:
		return "ok"
	case ctx.Err() != nil:
		return "cancelled"
	case errors.As(err, &refusal):
		return "refused"
	case errors.As(err, &blocked):
		return "hook_blocked"
	}
	return "error"
}

// executeCall is one tool call, wrapped in the belai.tool_call span and the
// tool-call counter. The tool's name and kind and an outcome word are
// recorded; its arguments and result never are.
func (s *Session) executeCall(ctx context.Context, call rolemanager.ToolCall, emit func(Event), eff *callEffect) string {
	if !otel.Enabled() {
		return s.executeCallRecovered(ctx, call, emit, eff)
	}
	kind := "unknown"
	if t, ok := s.registry.Find(call.Name); ok {
		kind = string(t.Kind())
	}
	span := otel.StartSpan(ctxWithSession(ctx, s.sessionID), "belai.tool_call", otel.S(otel.AttrToolName, call.Name), otel.S(otel.AttrToolKind, kind))
	out := s.executeCallRecovered(ctx, call, emit, eff)
	outcome := toolOutcome(out)
	span.Set(otel.S(otel.AttrOutcome, outcome))
	if outcome != "ok" {
		span.Fail()
	}
	span.End()
	otel.Add("belai.tool_calls", 1, otel.S(otel.AttrToolKind, kind), otel.S(otel.AttrOutcome, outcome))
	return out
}

// executeCallRecovered runs a call and turns a panic in a tool into an
// execution error the model can read: one broken tool must not take the
// process down, least of all from the goroutines of a concurrent read group.
func (s *Session) executeCallRecovered(ctx context.Context, call rolemanager.ToolCall, emit func(Event), eff *callEffect) (out string) {
	defer func() {
		if r := recover(); r != nil {
			out = executionError(call.Name, fmt.Errorf("the tool failed unexpectedly (%s)", sanitize.Line(fmt.Sprint(r), 120)))
		}
	}()
	return s.executeCallInner(ctx, call, emit, eff)
}

func toolOutcome(out string) string {
	switch {
	case strings.HasPrefix(out, "tool result withheld: denied by hook"):
		return "hook_denied"
	case strings.HasPrefix(out, "tool result withheld: permission denied"):
		return "denied"
	case strings.HasPrefix(out, "tool result withheld: classified"):
		return "classified_unsafe"
	case strings.HasPrefix(out, "tool result withheld"):
		return "withheld"
	case strings.HasPrefix(out, "tool call rejected"):
		return "rejected"
	}
	return "ok"
}

// ctxWithSession makes sure the span joins the session's trace.
func ctxWithSession(ctx context.Context, sessionID string) context.Context {
	if sessionID == "" {
		return ctx
	}
	if calltrace.SessionID(ctx) != "" {
		return ctx
	}
	return calltrace.WithSession(ctx, sessionID)
}
