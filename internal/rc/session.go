package rc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/agent"
	"github.com/vulnesis/belai/internal/clarify"
	"github.com/vulnesis/belai/internal/commandlib"
	"github.com/vulnesis/belai/internal/fleet"
	"github.com/vulnesis/belai/internal/libitem"
	"github.com/vulnesis/belai/internal/modes"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/turnlog"
	"github.com/vulnesis/belai/internal/webask"
)

// Runner is the part of agent.Session a remote session drives.
type Runner interface {
	RunInputObserved(ctx context.Context, history []run.Turn, in agent.TurnInput, emit func(agent.Event)) (run.Result, error)
}

// Mirror is the part of sessionsync.Syncer a remote session drives.
type Mirror interface {
	Nudge()
	Prompts() <-chan sessionsync.RemotePrompt
	Ack(id, status, reason, entryID string)
	RemotePromptsEnabled() bool
}

// SessionOptions configure one remote session (`belai rc-session`).
type SessionOptions struct { // nosec VNX-1043 -- options bag: every input of a remote session, set by name by the rc child and tests
	Agent    Runner
	Log      *turnlog.Log
	Mirror   Mirror
	Dispatch string
	Prompt   string
	Mode     modes.Mode
	// Profile is the agent profile engaged for agent-mode turns (a start
	// request's choice, validated by the daemon and again by the child).
	Profile string
	// Idle ends the session when no prompt has arrived for this long after
	// its last turn.
	Idle time.Duration
	// Facts are the footer facts written on every turn_state line.
	Facts map[string]any
	Out   io.Writer
	// Provenance is the trigger's sentence (sessionsync.Trigger.Sentence).
	// The dispatched prompt's turn carries it as agent.TurnInput.Provenance;
	// later turns do not. "" adds nothing.
	Provenance string

	// Controls, when set, is the session's web controls (belai rc
	// --web-controls): the agent, the mode and the facts come from it, and
	// Commands are applied to it. Nil runs Agent with Mode, as before.
	Controls *Controller
	// Commands are session controls claimed from the inbox; AckCommand reports
	// each one's outcome with the new state.
	Commands   <-chan sessionsync.RemoteCommand
	AckCommand func(id, status, reason string, state json.RawMessage)
	// Shell, when set, runs the shell lines the website sends (belai rc
	// --web-shell). The lines arrive on Commands, so Commands must be set too.
	Shell ShellRunner
	// Checkout, when set, switches the session's checkout to the branch a web
	// command names (RemoteCommand.Checkout, belai rc --web-controls), and
	// CheckoutCheck says beforehand whether it would, so a switch that would be
	// refused never interrupts a turn. They arrive on Commands too.
	Checkout      CheckoutRunner
	CheckoutCheck func(ctx context.Context, branch string) error
	// Changed is called after the controls changed, with the new state (the
	// syncer re-registers the session with it).
	Changed func(json.RawMessage, bool)
	// Answers, when set, answers asks from the web while the controls have ask
	// on. Without it every ask is denied, as nobody can answer it.
	Answers AnswerMirror
	// AskWait bounds the wait for one web answer (DefaultAskWait).
	AskWait time.Duration
	// Workdir is the session's directory, where its project commands directory is
	// read, and SlashCommands says sync.commands is on: a web session may invoke a
	// custom slash command by name only then (RemoteCommand.Command).
	Workdir       string
	SlashCommands bool
	// Executor, when set, builds the agent session that carries out an approved
	// plan in a session without web controls. Such a session has asks off and no
	// terminal, so its own agent would refuse every edit the plan needs; the
	// executor's session resolves asks to allow because the person approved the
	// plan. Deny rules, the posture and the sandbox still apply to it. With web
	// controls the controlled session runs the plan and asks the web as usual.
	Executor func() (Runner, error)
	// AfterTurn runs after each turn that ended cleanly, with the prompt, the
	// turn's result and the paths its tools changed: the post-end test pass
	// and auto-commit, each when its control is on.
	AfterTurn func(ctx context.Context, prompt string, res run.Result, paths []string)
	// Models is what this host can run a session on (LocalModels). With web
	// controls a plan review offers these models to execute the plan on; nil
	// offers none. ContextWindows are the user's context-window overrides
	// (config.Settings.ContextWindows), for the share each model would use.
	Models         func() *sessionsync.RCModels
	ContextWindows map[string]int
	// History is the conversation a resumed or forked session continues
	// (belai-counterparts #46): turns already admitted when they were first
	// run, replayed as they were. nil starts fresh.
	History []run.Turn
	// Actions, with Controls, runs the console session actions (actions.go).
	Actions *Actions
	// Scripted, when set, answers the questions nobody on the web takes (a
	// Keleustes dispatch's answers_json, admitted by the daemon): an
	// unattended session asks nothing of a person.
	Scripted func(clarify.Questionnaire) clarify.Answers
	// PlanFile, when set, returns a plan file the session wrote (Keleustes
	// plan_upload): called with its name and path when a plan turn ends.
	PlanFile func(name, path string)
	// Attachments are the dispatched prompt's files and images (a Keleustes
	// dispatch, row 53), admitted by the daemon; they ride its first turn only.
	Attachments []run.Attachment
	// AdmitAttachments admits the attachments a later remote prompt carries
	// (AdmitAttachments with the session's classifier). nil refuses every
	// prompt that carries any.
	AdmitAttachments func(ctx context.Context, raw []sessionsync.RemoteAttachment) ([]run.Attachment, error)
	// FetchAttachments reads the files a website prompt names by hash
	// (FetchAttachmentRefs with the session's client). nil refuses every
	// prompt that names any.
	FetchAttachments func(ctx context.Context, refs []sessionsync.AttachmentRef) ([]sessionsync.RemoteAttachment, error)
}

// CheckoutRunner switches a session's checkout to branch (gitsync
// Hygiene.Checkout): the transcript line on success, the refusal otherwise,
// both harness text.
type CheckoutRunner func(ctx context.Context, branch string) (string, error)

// checkoutTimeout bounds one branch switch, the fetch of a missing branch
// included.
const checkoutTimeout = 2 * time.Minute

// lastTurn is what a turn ran with, so a branch switch that interrupts it can
// run it again on the new branch.
type lastTurn struct {
	text        string
	meta        map[string]any
	tp          turnPlan
	attachments []run.Attachment
	turnID      string
}

// RunSession runs the dispatched prompt, then every web prompt addressed to
// this session, one at a time, until ctx ends (a stop from the website, or
// the daemon shutting down) or it has been idle for Idle. Without Controls
// asks never happen: the session was built with asks off.
func RunSession(ctx context.Context, o SessionOptions) error { // nosec VNX-1048 -- session event loop: one select over prompts, answers, commands and timers that share the session's state
	if o.Idle <= 0 {
		o.Idle = DefaultIdle
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	history := slices.Clone(o.History)
	var prompts <-chan sessionsync.RemotePrompt
	if o.Mirror.RemotePromptsEnabled() {
		prompts = o.Mirror.Prompts()
	}
	// The dispatched prompt goes first; its request id is the dispatch, not
	// a web prompt, so it is never acked.
	queue := []sessionsync.RemotePrompt{{Content: o.Prompt}}
	idle := time.NewTimer(o.Idle)
	defer idle.Stop()
	var bridge *askBridge
	if o.Answers != nil {
		bridge = newAskBridge(o.Log, o.Answers, o.AskWait)
	}
	// Commands carry web controls, branch switches and, with a Shell runner,
	// shell lines.
	commands := o.Commands
	if o.Controls == nil && o.Shell == nil && o.Checkout == nil {
		commands = nil
	}
	shells := &shellQueue{}
	// A failed composer line raises a turn of its own, so the model reads the
	// error and offers a fix. Buffered: a burst of failures never blocks the
	// shell goroutine, and one past the buffer is dropped (its output is still
	// attached to the next turn).
	analysis := make(chan sessionsync.RemotePrompt, 8)
	analyse := func(p sessionsync.RemotePrompt) {
		select {
		case analysis <- p:
		default:
		}
	}
	// enqueue puts a prompt the host expanded itself (a custom slash command) in
	// line behind the running turn; false when the line is full.
	enqueue := func(p sessionsync.RemotePrompt) bool {
		select {
		case analysis <- p:
			return true
		default:
			return false
		}
	}
	resetIdle := func() {
		if !idle.Stop() {
			select {
			case <-idle.C:
			default:
			}
		}
		idle.Reset(o.Idle)
	}
	if o.Controls != nil && o.Changed != nil {
		st := o.Controls.State()
		o.Changed(o.Controls.StateJSON(), st.Ask && bridge != nil)
	}

	// open is the plan review the web has not answered yet. It outlives the
	// turn that wrote it and is answered while the session is idle.
	var open *planReview
	// relay is the relay_review ask open now (actions.go), and changed the
	// paths the session changed since its last console commit.
	var relay *relayReview
	var changed []string
	action := func(c sessionsync.RemoteCommand) {
		st := runAction(ctx, o, c, actionState{history: history, relay: relay, changed: changed}, bridge)
		history, relay, changed = st.history, st.relay, st.changed
	}
	closeOpen := func(why string) {
		bridge.closePlanReview(open, why)
		closeRelay(bridge, relay, why)
	}
	// retry is the turn a branch switch interrupted, run again before anything
	// else waiting.
	var retry *lastTurn
	// provenance rides on the first turn that runs, which is the dispatched
	// prompt's; a retry of that turn keeps it through its turnPlan.
	provenance := o.Provenance
	// firstAtts ride the dispatched prompt's turn, like its provenance.
	firstAtts := o.Attachments
	for {
		if ctx.Err() != nil {
			closeOpen("the session stopped")
			return nil
		}
		var p sessionsync.RemotePrompt
		var tp turnPlan
		var planAnswers <-chan sessionsync.RemoteAnswer
		if bridge != nil && (open != nil || relay != nil) {
			planAnswers = o.Answers.Answers()
		}
		switch {
		case retry != nil:
		case len(queue) > 0:
			p, queue = queue[0], queue[1:]
		default:
			select {
			case <-ctx.Done():
				closeOpen("the session stopped")
				return nil
			case <-idle.C:
				closeOpen("the session ended without an answer")
				o.Log.System(fmt.Sprintf("remote session ended after %s without a prompt", o.Idle))
				o.Mirror.Nudge()
				return nil
			case ans, ok := <-planAnswers:
				if !ok {
					planAnswers = nil
					continue
				}
				if relay != nil && ans.AskID == relay.askID {
					var settled bool
					if history, settled = answerRelay(ctx, o, bridge, relay, ans, history); settled {
						relay = nil
					}
					resetIdle()
					continue
				}
				pa, accepted := bridge.answerPlanReview(open, ans)
				if !accepted {
					continue
				}
				review := open
				open = nil
				resetIdle()
				switch pa.Choice {
				case webask.PlanApproveHere:
					applyPlanModel(o, pa)
					// Approval leaves plan mode, as it does in the TUI: the
					// session's mode follows, so later prompts are not planned.
					if o.Controls != nil {
						if summary, err := o.Controls.Apply(sessionsync.RemoteCommand{Line: "/mode agent"}, true); err != nil {
							o.Log.System("web: the mode could not be set to agent: " + err.Error())
						} else {
							o.Log.System("web: " + summary)
						}
					}
					o.Log.System("plan approved: " + review.path + " — executing")
					tp = turnPlan{execute: review.name}
					p = sessionsync.RemotePrompt{Content: executePlanPrompt, Origin: "plan_review"}
				case webask.PlanRefine:
					tp = turnPlan{refine: true}
					p = sessionsync.RemotePrompt{Content: pa.Notes, Origin: "plan_review"}
				default:
					// Leave it: the plan file stays and the session stays in plan mode.
					o.Mirror.Nudge()
					continue
				}
			case q, ok := <-prompts:
				if !ok {
					prompts = nil
					continue
				}
				p = q
			case q := <-analysis:
				p = q
			case c, ok := <-commands:
				if !ok {
					commands = nil
					continue
				}
				if c.Action != "" {
					action(c)
					resetIdle()
					continue
				}
				if c.Signal != "" {
					if !applySignal(o, c, false) {
						continue
					}
					closeOpen("the session was stopped from the web")
					return nil
				}
				if c.Checkout != "" {
					runCheckout(ctx, o, c, "")
					resetIdle()
					continue
				}
				applyCommand(ctx, o, c, true, bridge, shells, analyse, enqueue)
				// A shell line is activity: a console left open on a sandbox
				// keeps its session alive while it is in use.
				if c.Shell != "" {
					resetIdle()
				}
				continue
			}
		}
		var text string
		var meta map[string]any
		var attachments []run.Attachment
		if retry != nil {
			// The interrupted turn again, on the branch just checked out: the
			// same prompt, origin and attachments, recorded as a retry of it.
			text, tp = retry.text, retry.tp
			attachments = append(slices.Clone(retry.attachments), shells.drain()...)
			meta = maps.Clone(retry.meta)
			meta["retry_of"] = retry.turnID
			retry = nil
			o.Log.User(text, meta)
			o.Mirror.Nudge()
		} else {
			text = sessionsync.CleanPrompt(p.Content)
			if text == "" {
				if p.ID != "" {
					o.Mirror.Ack(p.ID, sessionsync.AckRefused, "the prompt was empty after cleaning", "")
				}
				continue
			}
			// A Keleustes prompt's attachments (row 53) are admitted before the
			// prompt is recorded; one refusal refuses the prompt.
			var admitted []run.Attachment
			if len(p.Refs) > 0 && len(p.Attachments) == 0 {
				// A website prompt names its attachments by hash: fetch and
				// check the bytes, then admit them as below.
				var err error
				if o.FetchAttachments == nil {
					err = fmt.Errorf("this session takes no attachments")
				} else {
					p.Attachments, err = o.FetchAttachments(ctx, p.Refs)
				}
				if err != nil {
					auditPromptAttachments(o.Dispatch, p, err)
					if p.ID != "" {
						o.Mirror.Ack(p.ID, sessionsync.AckRefused, "an attachment was refused: "+clip(err.Error()), "")
					}
					continue
				}
			}
			if len(p.Attachments) > 0 {
				var err error
				if o.AdmitAttachments == nil {
					err = fmt.Errorf("this session takes no attachments")
				} else {
					admitted, err = o.AdmitAttachments(ctx, p.Attachments)
				}
				auditPromptAttachments(o.Dispatch, p, err)
				if err != nil {
					if p.ID != "" {
						o.Mirror.Ack(p.ID, sessionsync.AckRefused, "an attachment was refused: "+clip(err.Error()), "")
					}
					continue
				}
			}
			// A leading "/" or "!" is plain prompt text: a prompt is never a slash
			// command or a shell command. Session controls and shell lines arrive on
			// their own channel (Commands): controls typed and parsed by
			// sessionctl, shell lines checked and run by the ShellRunner.
			meta = map[string]any{"source": "web", "dispatch_id": o.Dispatch}
			if p.ID != "" {
				meta = map[string]any{"source": "web", "remote_prompt_id": p.ID}
			}
			if p.Origin != "" {
				meta = map[string]any{"source": p.Origin}
			}
			if p.Command != "" {
				meta["command"] = p.Command
			}
			if p.ID == "" && p.Origin == "" && firstAtts != nil {
				admitted, firstAtts = append(firstAtts, admitted...), nil
			}
			if len(admitted) > 0 {
				meta["attachments"] = attachmentMarkers(admitted)
			}
			id := o.Log.User(text, meta)
			if o.Actions != nil && o.Actions.Checkpoints != nil {
				o.Actions.Checkpoints.BeginTurn(id, text)
			}
			// A handoff drafted before this prompt no longer describes the
			// conversation.
			if relay != nil {
				closeRelay(bridge, relay, "the session moved on")
				relay = nil
			}
			if p.ID != "" {
				o.Mirror.Ack(p.ID, sessionsync.AckAccepted, "", id)
			}
			o.Mirror.Nudge()
			// Output of the composer's shell lines since the last turn rides on this
			// one, exactly once. The console's lines never get here.
			attachments = append(admitted, shells.drain()...)
			tp.provenance, provenance = provenance, ""
		}
		last := lastTurn{text: text, meta: maps.Clone(meta), tp: tp, attachments: attachments}
		delete(last.meta, "retry_of")

		// The turn runs on its own context, so a branch switch can stop it
		// without ending the session.
		turnCtx, cancelTurn := context.WithCancel(ctx)
		done := make(chan turnResult, 1)
		go func() {
			done <- runTurn(turnCtx, o, history, text, bridge, attachments, tp)
		}()
		// While the turn runs, later prompts wait their turn (FIFO) and the
		// website shows them queued; so does a branch switch that does not
		// interrupt (the latest one wins).
		var reply run.Turn
		var pending *sessionsync.RemoteCommand
		interrupted := false
		stopping := false
		finished := func(res turnResult) {
			reply = res.turn
			for _, p := range res.paths {
				if !slices.Contains(changed, p) && len(changed) < maxTurnPaths {
					changed = append(changed, p)
				}
			}
			if res.plan != nil {
				// The turn wrote a plan and offered it for review. An
				// older review that is still open is superseded by it.
				if open != nil && open.askID != res.plan.askID {
					bridge.closePlanReview(open, "a newer plan replaced it")
				}
				open = res.plan
			}
		}
		supersede := func() {
			if pending != nil {
				ackCheckout(o, pending.ID, sessionsync.AckRefused, "a later branch switch replaced this one")
				pending = nil
			}
		}
	wait:
		for {
			select {
			case res := <-done:
				finished(res)
				break wait
			case q, ok := <-prompts:
				if !ok {
					prompts = nil
					continue
				}
				queue = append(queue, q)
				o.Mirror.Ack(q.ID, sessionsync.AckQueued, "", "")
			case q := <-analysis:
				queue = append(queue, q)
			case c, ok := <-commands:
				if !ok {
					commands = nil
					continue
				}
				if c.Signal != "" {
					if signalRefusal(o, c) != "" {
						applySignal(o, c, true)
						continue
					}
					cancelTurn()
					finished(<-done)
					interrupted = true
					supersede()
					stopping = applySignal(o, c, true)
					break wait
				}
				if c.Action != "" {
					actionWhileRunning(o, c)
					continue
				}
				if c.Checkout == "" {
					applyCommand(ctx, o, c, false, bridge, shells, analyse, enqueue)
					continue
				}
				if !c.Interrupt {
					supersede()
					if why := checkoutRefusal(ctx, o, c, false); why != "" {
						ackCheckout(o, c.ID, sessionsync.AckRefused, why)
						continue
					}
					pending = &c
					ackCheckout(o, c.ID, sessionsync.AckQueued, "")
					continue
				}
				// A turn that has just ended is not run again: the switch
				// happens as it would between turns.
				select {
				case res := <-done:
					finished(res)
					supersede()
					runCheckout(ctx, o, c, "")
					break wait
				default:
				}
				// A switch that would be refused leaves the turn running.
				if why := checkoutRefusal(ctx, o, c, true); why != "" {
					o.Log.System("web: branch switch to " + c.Checkout + " refused: " + why)
					o.Mirror.Nudge()
					ackCheckout(o, c.ID, sessionsync.AckRefused, why)
					continue
				}
				cancelTurn()
				res := <-done
				finished(res)
				interrupted = true
				supersede()
				if runCheckout(ctx, o, c, "; retrying the turn") {
					r := last
					r.turnID = res.turnID
					retry = &r
				}
				break wait
			}
		}
		cancelTurn()
		if o.Actions != nil && o.Actions.Checkpoints != nil {
			o.Actions.Checkpoints.Seal()
			publishCheckpoints(o)
		}
		if o.Controls != nil {
			if err := o.Controls.Settle(); err != nil {
				o.Log.System("web: the change could not be applied, the session keeps its previous setup: " + err.Error())
				o.Mirror.Nudge()
			}
			if o.Changed != nil {
				o.Changed(o.Controls.StateJSON(), o.Controls.Asks() && bridge != nil)
			}
		}
		// An interrupted turn is not history: its retry (or the next prompt)
		// starts from where it began.
		if reply.Role != "" && !interrupted {
			history = append(history, run.Turn{Role: "user", Content: text}, reply)
		}
		if pending != nil {
			runCheckout(ctx, o, *pending, "")
		}
		if stopping {
			closeOpen("the session was stopped from the web")
			return nil
		}
		if !idle.Stop() {
			select {
			case <-idle.C:
			default:
			}
		}
		idle.Reset(o.Idle)
	}
}

// checkoutRefusal is why the branch switch c cannot run, or "": it must be a
// branch name alone, the session must take switches and, with check, the
// repository must be ready for it now (CheckoutCheck).
func checkoutRefusal(ctx context.Context, o SessionOptions, c sessionsync.RemoteCommand, check bool) string {
	switch {
	case c.Line != "" || c.Key != "" || c.Command != "" || c.Shell != "" || c.Action != "":
		return "a branch switch is one branch name"
	case o.Checkout == nil:
		return "this session does not switch branches from the web"
	}
	if check && o.CheckoutCheck != nil {
		cctx, cancel := context.WithTimeout(ctx, checkoutTimeout)
		defer cancel()
		if err := o.CheckoutCheck(cctx, c.Checkout); err != nil {
			return err.Error()
		}
	}
	return ""
}

// runCheckout switches the session's branch for c now and reports it: a
// harness line in the transcript and the ack, whose reason on success is the
// summary with suffix. It reports whether the branch was checked out.
func runCheckout(ctx context.Context, o SessionOptions, c sessionsync.RemoteCommand, suffix string) bool {
	if why := checkoutRefusal(ctx, o, c, false); why != "" {
		ackCheckout(o, c.ID, sessionsync.AckRefused, why)
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, checkoutTimeout)
	defer cancel()
	summary, err := o.Checkout(cctx, c.Checkout)
	if err != nil {
		o.Log.System("web: branch switch to " + c.Checkout + " refused: " + err.Error())
		o.Mirror.Nudge()
		ackCheckout(o, c.ID, sessionsync.AckRefused, err.Error())
		return false
	}
	o.Log.System("web: " + summary)
	o.Mirror.Nudge()
	ackCheckout(o, c.ID, sessionsync.AckAccepted, summary+suffix)
	return true
}

// ackCheckout acknowledges a branch switch with the controls' state, when the
// session has controls.
func ackCheckout(o SessionOptions, id, status, reason string) {
	if o.AckCommand == nil {
		return
	}
	var state json.RawMessage
	if o.Controls != nil {
		state = o.Controls.StateJSON()
	}
	o.AckCommand(id, status, reason, state)
}

// maxTurnPaths caps the changed paths one turn collects for auto-commit.
const maxTurnPaths = 1000

// applyCommand applies one web control and reports it: a harness line in the
// transcript, the ack with the new state, and the re-registration.
func applyCommand(ctx context.Context, o SessionOptions, c sessionsync.RemoteCommand, idle bool, bridge *askBridge, shells *shellQueue, analyse func(sessionsync.RemotePrompt), enqueue func(sessionsync.RemotePrompt) bool) {
	if c.ShellStop != "" {
		stopShell(o, c, shells)
		return
	}
	if c.Command != "" {
		runSlashCommand(o, c, enqueue)
		return
	}
	if c.Shell != "" {
		if o.Shell == nil {
			if o.AckCommand != nil {
				o.AckCommand(c.ID, sessionsync.AckRefused, "this session does not run shell lines from the web", nil)
			}
			return
		}
		startShell(ctx, o, c, shells, planMode(o), analyse)
		return
	}
	if o.Controls == nil {
		if o.AckCommand != nil {
			o.AckCommand(c.ID, sessionsync.AckRefused, "this session takes no controls from the web", nil)
		}
		return
	}
	summary, err := o.Controls.Apply(c, idle)
	if err != nil {
		if o.AckCommand != nil {
			o.AckCommand(c.ID, sessionsync.AckRefused, err.Error(), o.Controls.StateJSON())
		}
		return
	}
	o.Log.System("web: " + summary)
	o.Mirror.Nudge()
	state := o.Controls.StateJSON()
	if o.AckCommand != nil {
		o.AckCommand(c.ID, sessionsync.AckAccepted, "", state)
	}
	if o.Changed != nil {
		o.Changed(state, o.Controls.Asks() && bridge != nil)
	}
	// Ask turned off: an ask raised while it was on can no longer be answered
	// (web answers went off with it), so it resolves now rather than holding
	// the turn for the whole wait.
	if bridge != nil && !o.Controls.Asks() {
		bridge.releaseOpen()
	}
}

// runSlashCommand runs a custom slash command a web session named: the host
// expands its own installed file with the arguments and queues the result as an
// ordinary prompt, so the turn admits it exactly as it admits a typed one (the
// sanitiser and the classifier run in the turn). The page sends a name and
// argument text, never a template, and a name this host does not hold is
// refused. A leading "/" in an ordinary web prompt stays plain text.
func runSlashCommand(o SessionOptions, c sessionsync.RemoteCommand, enqueue func(sessionsync.RemotePrompt) bool) {
	refuse := func(reason string) {
		if o.AckCommand != nil {
			o.AckCommand(c.ID, sessionsync.AckRefused, reason, nil)
		}
	}
	switch {
	case c.Line != "" || c.Key != "" || c.Shell != "":
		refuse("a command is one name and its arguments")
		return
	case !o.SlashCommands:
		refuse("custom slash commands are off on this host (sync.commands is false)")
		return
	case o.Mirror == nil || !o.Mirror.RemotePromptsEnabled():
		refuse("this session takes no prompts from the web")
		return
	case !libitem.ValidName(libitem.Command, c.Command):
		refuse("that is not a command name")
		return
	}
	cmd, ok := commandlib.Load(o.Workdir).Find(c.Command)
	if !ok {
		refuse("this host has no command named " + c.Command)
		return
	}
	text, err := commandlib.Expand(cmd, sessionsync.CleanPrompt(c.Args))
	if err != nil {
		refuse(err.Error())
		return
	}
	if text = sessionsync.CleanPrompt(text); text == "" {
		refuse("the command expanded to nothing")
		return
	}
	if !enqueue(sessionsync.RemotePrompt{Content: text, Origin: "web", Command: cmd.Name}) {
		refuse("too many commands are waiting; try again in a moment")
		return
	}
	o.Log.System("web: /" + cmd.Name)
	o.Mirror.Nudge()
	var state json.RawMessage
	if o.Controls != nil {
		state = o.Controls.StateJSON()
	}
	if o.AckCommand != nil {
		o.AckCommand(c.ID, sessionsync.AckAccepted, "", state)
	}
}

// planMode reports whether the session is in plan mode right now: the web
// controls' mode when it has them, the mode it started in otherwise.
func planMode(o SessionOptions) bool {
	if o.Controls != nil {
		return o.Controls.Mode() == modes.ModePlan
	}
	return o.Mode == modes.ModePlan
}

// turnFacts are the footer facts for a turn: the session's own, overlaid by
// the controls when the web can change them.
func turnFacts(o SessionOptions) map[string]any {
	if o.Controls == nil {
		return o.Facts
	}
	f := maps.Clone(o.Facts)
	if f == nil {
		f = map[string]any{}
	}
	maps.Copy(f, o.Controls.Facts())
	return f
}

// planRefineDirective rides a refinement turn so the planner revises the plan
// it just wrote instead of starting over, as the TUI's review pane does.
const planRefineDirective = "Revise the approved plan above, incorporating the user's notes."

// executePlanPrompt is the prompt of the turn that carries out an approved plan.
const executePlanPrompt = "Execute the approved plan."

// turnPlan says a turn follows a plan review: execute the approved plan, or
// refine it with the web's notes. The zero value is an ordinary turn.
type turnPlan struct {
	execute string // the approved plan's name
	refine  bool
	// provenance is the trigger sentence the turn carries (the dispatched
	// prompt's turn only).
	provenance string
}

// turnResult is what a finished turn hands the session loop: the assistant turn
// for the history ("" Role when it failed) and the plan review it opened.
type turnResult struct {
	turn run.Turn
	plan *planReview
	// turnID is the id of the turn's turn_state lines.
	turnID string
	// paths are the files the turn's tools changed.
	paths []string
}

// runTurn runs one turn between its turn_state lines.
func runTurn(ctx context.Context, o SessionOptions, history []run.Turn, text string, bridge *askBridge, attachments []run.Attachment, tp turnPlan) turnResult {
	facts := turnFacts(o)
	agentRunner, mode := o.Agent, o.Mode
	asks := false
	if o.Controls != nil {
		agentRunner, mode, asks = o.Controls.Runner(), o.Controls.Mode(), o.Controls.Asks()
	}
	o.Log.TurnStarted(facts)
	turnID := o.Log.TurnID()
	o.Mirror.Nudge()
	var paths []string
	seen := map[string]bool{}
	var review *planReview
	var reviewMu sync.Mutex
	emit := func(e agent.Event) {
		switch e.Kind {
		case agent.EventPlanFileKind:
			// A plan turn ends with a plan file. When the web can answer, it
			// is offered for review (approve, refine or leave it); otherwise
			// the path is recorded so the transcript says where the plan is.
			reviewMu.Lock()
			// The review is a question about the plan, not a permission ask, so
			// it does not wait for the ask switch; it needs only a way to take
			// the answer. With web controls and ask off nothing takes one.
			if bridge != nil && (o.Controls == nil || o.Controls.Asks()) {
				if review != nil {
					bridge.closePlanReview(review, "a newer plan replaced it")
				}
				review = bridge.recordPlanReview(e.PlanName, e.PlanPath, planModels(o), historyTokens(history, text))
			}
			recorded := review != nil
			reviewMu.Unlock()
			if !recorded {
				o.Log.System("plan written: " + e.PlanPath)
			}
			if o.PlanFile != nil {
				o.PlanFile(e.PlanName, e.PlanPath)
			}
		case agent.EventToolDiffKind:
			// The changed paths, for auto-commit. Render-only facts: the diff
			// itself never reaches a model.
			if e.Diff != nil {
				for _, f := range e.Diff.Files {
					p := filepath.ToSlash(f.Path)
					if p != "" && !seen[p] && len(paths) < maxTurnPaths {
						seen[p] = true
						paths = append(paths, p)
					}
				}
			}
		case agent.EventPermissionAskKind:
			// Only an explicit web allow lets the call run; with nobody to
			// ask, it is denied.
			if e.AskReply != nil && e.Ask != nil && e.Ask.RunCap != nil {
				// A reached run cap is extended by the person at the keyboard of the
				// session's own surface; the website's answer is to stop.
				select {
				case e.AskReply <- agent.PermissionAskReply{Choice: agent.RunCapStop}:
				case <-ctx.Done():
				}
				return
			}
			if e.AskReply != nil {
				allow := false
				switch {
				case e.Ask != nil && len(e.Ask.Hazard) > 0 && o.Controls != nil && !o.Controls.Asks():
					// A hazard rail asks even with ask off, and with web answers
					// off nobody can answer it: denied, never allowed.
					allow = false
				case o.Controls != nil && !o.Controls.Asks():
					// Ask was turned off while this turn ran, after the agent
					// session was built with asks on. Ask off resolves every ask
					// to allow (the posture's AskDisabled), so this one does too.
					allow = true
				case asks && bridge != nil:
					allow = bridge.permission(ctx, e.Ask)
				}
				select {
				case e.AskReply <- agent.PermissionAskReply{Allow: allow}:
				case <-ctx.Done():
				}
			}
			return
		case agent.EventClarifyAskKind:
			if e.Reply != nil {
				var answers clarify.Answers
				if asks && bridge != nil && (o.Controls == nil || o.Controls.Asks()) {
					answers = bridge.clarify(ctx, e.Clarify, e.ModeChoice)
				} else if o.Scripted != nil && e.Clarify != nil {
					answers = o.Scripted(*e.Clarify)
				}
				select {
				case e.Reply <- answers:
				case <-ctx.Done():
				}
			}
			return
		}
		o.Log.Observe(e)
		o.Mirror.Nudge()
	}
	in := agent.TurnInput{Prompt: text, Attachments: attachments, ForceMode: mode, Provenance: tp.provenance}
	if o.Profile != "" && mode == modes.ModeAgent {
		in.ForceAgent = o.Profile
	}
	if tp.execute != "" && o.Controls == nil && o.Executor != nil {
		if r, err := o.Executor(); err != nil {
			o.Log.System("web: the plan could not be executed: " + err.Error())
		} else {
			agentRunner = r
		}
	}
	switch {
	case tp.execute != "":
		// An approved plan runs autonomously on the full tool surface
		// whatever mode the session was planning in.
		in.ExecutePlan, in.PlanName, in.ForceMode = true, tp.execute, modes.ModeAgent
	case tp.refine:
		in.ForceMode, in.Directive = modes.ModePlan, planRefineDirective
	}
	res, err := agentRunner.RunInputObserved(ctx, history, in, emit)
	state := "ended"
	end := sessionsync.EndInfo{Reason: sessionsync.EndCompleted}
	switch {
	case ctx.Err() != nil:
		state = "interrupted"
		end = sessionsync.EndInfo{Reason: sessionsync.EndInterrupted}
	case err != nil:
		state = "error"
		end = sessionsync.EndInfo{Reason: fleet.EndReason(err), Error: err.Error()}
		o.Log.System("turn failed: " + err.Error())
		fmt.Fprintf(o.Out, "rc-session: turn failed: %v\n", err)
	}
	// Why the session would end if this were its last turn (the end call
	// carries it; vdb-site names the notification after it).
	if m, ok := o.Mirror.(interface{ SetEndReason(sessionsync.EndInfo) }); ok {
		m.SetEndReason(end)
	}
	o.Log.TurnEnded(state, facts)
	o.Mirror.Nudge()
	reviewMu.Lock()
	opened := review
	reviewMu.Unlock()
	if err != nil {
		return turnResult{plan: opened, turnID: turnID, paths: paths}
	}
	if o.AfterTurn != nil && ctx.Err() == nil {
		o.AfterTurn(ctx, text, res, paths)
	}
	return turnResult{turn: run.Turn{Role: "assistant", Content: res.Reply}, plan: opened, turnID: turnID, paths: paths}
}

// signalRefusal is why the session signal c cannot be taken, or "": the
// session must take controls from the web (belai rc --web-controls), like
// any other control, and the signal must be one the session knows.
func signalRefusal(o SessionOptions, c sessionsync.RemoteCommand) string {
	switch {
	case c.Line != "" || c.Key != "" || c.Command != "" || c.Shell != "" || c.Checkout != "" || c.Action != "":
		return "a session signal carries nothing else"
	case o.Controls == nil:
		return "this session takes no controls from the web"
	case c.Signal != sessionsync.SignalStop && c.Signal != sessionsync.SignalInterrupt:
		return "this session does not take that signal"
	}
	return ""
}

// applySignal acknowledges the session signal c, with a harness line in the
// transcript. running says a turn was running and has been stopped. It
// reports whether the session must now end (an accepted stop).
func applySignal(o SessionOptions, c sessionsync.RemoteCommand, running bool) bool {
	if why := signalRefusal(o, c); why != "" {
		ackCheckout(o, c.ID, sessionsync.AckRefused, why)
		return false
	}
	switch {
	case c.Signal == sessionsync.SignalStop:
		o.Log.System("web: the session was stopped")
	case running:
		o.Log.System("web: the running turn was interrupted")
	default:
		o.Log.System("web: interrupt: no turn was running")
	}
	o.Mirror.Nudge()
	ackCheckout(o, c.ID, sessionsync.AckAccepted, "")
	return c.Signal == sessionsync.SignalStop
}
