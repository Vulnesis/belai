package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/vulnesis/belai/internal/agent"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/tui/components"
)

// permissionAskViewState tracks the interactive mutating-tool approval UI.
type permissionAskViewState struct {
	ask      *agent.AskRequest
	reply    chan agent.PermissionAskReply
	selected int
	askID    string // the ask entry id, for web answers (web_asks.go)
}

// Answer choices, in render order.
const (
	permAskAllow = iota
	permAskAllowAlways
	permAskDeny
)

// hazard reports an ask raised by a hazard rail. Such an ask offers no allow
// always: the floor asks every time, so a remembered answer would be a lie.
func (s permissionAskViewState) hazard() bool { return s.ask != nil && len(s.ask.Hazard) > 0 }

// runCap reports an ask that is a reached run cap, not a tool call.
func (s permissionAskViewState) runCap() bool { return s.ask != nil && s.ask.RunCap != nil }

func newPermissionAskState(ask *agent.AskRequest, reply chan agent.PermissionAskReply) permissionAskViewState {
	st := permissionAskViewState{ask: ask, reply: reply, selected: permAskAllow}
	if st.runCap() {
		// The highlighted row is the one that stops the run: an enter pressed
		// without looking never extends it.
		st.selected = 1
	}
	return st
}

func (s permissionAskViewState) options() []string {
	if s.runCap() {
		return []string{"extend", "stop now", "stop and keep state"}
	}
	if s.hazard() {
		return []string{"allow once", "deny"}
	}
	return []string{"allow once", "allow always", "deny"}
}

// decisionAt maps the highlighted row to the decision it answers.
func (s permissionAskViewState) decisionAt(i int) string {
	opts := s.options()
	if i < 0 || i >= len(opts) {
		return askDeny
	}
	switch opts[i] {
	case "allow once":
		return askAllowOnce
	case "allow always":
		return askAllowAlways
	case "extend":
		return askRunCapExtend
	case "stop and keep state":
		return askRunCapKeep
	}
	return askDeny
}

// permissionAskView renders the tool name, normalised subject, and the diff
// the call would make, so the user approves a concrete change rather than a
// bare path.
func (a *App) permissionAskView() string {
	w := a.contentWidth()
	st := a.permAskState
	var b strings.Builder
	title, esc := "Approve change", "esc deny"
	if st.runCap() {
		title, esc = "Run cap reached", "esc stop"
	}
	b.WriteString(components.SectionHeader(title, esc, w))

	if st.ask == nil {
		b.WriteString("\n(no pending request)\n")
		return lipgloss.NewStyle().Padding(1).Render(b.String())
	}
	if st.runCap() {
		b.WriteString("\n" + components.EmphStyle.Render(st.ask.RunCap.Text()) + "\n")
		for i, opt := range st.options() {
			selected := i == st.selected
			box := "○"
			if selected {
				box = "●"
			}
			line := components.Cursor(selected) + box + " " + opt
			if selected {
				line = components.EmphStyle.Render(line)
			}
			b.WriteString("\n" + line)
		}
		b.WriteString("\n" + components.HelpBar("↑↓", "move", "enter", "confirm", "esc", "stop") + "\n")
		return lipgloss.NewStyle().Padding(1).Render(b.String())
	}

	b.WriteString("\n" + components.EmphStyle.Render("⌁ "+st.ask.Name))
	if st.ask.Subject != "" {
		b.WriteString("  " + components.MutedStyle.Render(sanitize.Line(st.ask.Subject, 200)))
	}
	b.WriteString("\n")
	if st.hazard() {
		b.WriteString(components.EmphStyle.Render("△ hazard rail: "+strings.Join(st.ask.Hazard, ", ")) +
			components.MutedStyle.Render("  asks every time; no rule or setting skips it") + "\n")
	}

	if st.ask.Preview != nil {
		if diff := components.DiffView(st.ask.Preview, w); diff != "" {
			b.WriteString("\n" + diff)
		}
	}

	for i, opt := range st.options() {
		selected := i == st.selected
		box := "○"
		if selected {
			box = "●"
		}
		line := components.Cursor(selected) + box + " " + opt
		if selected {
			line = components.EmphStyle.Render(line)
		}
		b.WriteString("\n" + line)
	}

	b.WriteString("\n" + components.HelpBar("↑↓", "move", "enter", "confirm", "esc", "deny") + "\n")
	return lipgloss.NewStyle().Padding(1).Render(b.String())
}

func (a *App) handlePermissionAskKey(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch m.String() {
	case "esc":
		a.settlePermissionAsk(askDeny, answerFromHost, "")
		return a, nil
	case "up", "k":
		if a.permAskState.selected > permAskAllow {
			a.permAskState.selected--
		}
		return a, nil
	case "down", "j":
		if a.permAskState.selected < len(a.permAskState.options())-1 {
			a.permAskState.selected++
		}
		return a, nil
	case "enter":
		a.settlePermissionAsk(a.permAskState.decisionAt(a.permAskState.selected), answerFromHost, "")
		return a, a.nextAgent()
	}
	return a, nil
}

// answerPermissionAsk sends the decision on the agent's reply channel in a
// goroutine, exactly as clarify_view does: the agent is blocked on the channel
// and must not wait for the TUI to finish updating.
func (a *App) answerPermissionAsk(allow bool) {
	if a.permAskState.reply != nil {
		reply := a.permAskState.reply
		go func() { reply <- agent.PermissionAskReply{Allow: allow} }()
	}
}

// resolvePendingAsk answers and dismisses a live permission-ask prompt, if one
// is on screen. It is the shared answer-and-dismiss half of the approval view,
// factored out so the ask-off toggle can resolve the pending prompt exactly as
// the view's own keys do: send once on the reply channel the agent loop is
// blocked on, then pop back to the parent view.
func (a *App) resolvePendingAsk(allow bool) {
	// Turning ask off allows an ordinary ask. A hazard ask stays open for the
	// user: the floor is not part of the gate that was switched off.
	if allow && (a.permAskState.hazard() || a.permAskState.runCap()) {
		return
	}
	decision := askDeny
	if allow {
		decision = askAllowOnce
	}
	a.settlePermissionAsk(decision, answerFromHost, "")
}

// allowAlwaysRule writes a scoped Allow rule before answering, so the next
// matching call short-circuits the prompt.
func (a *App) allowAlwaysRule(name, subject string) {
	_ = a.mutateSetting(func(s *config.Settings) {
		rule := name
		if subject != "" {
			rule = name + "(" + subject + ")"
		}
		s.Permissions.Allow = appendIfMissing(s.Permissions.Allow, rule)
	})
}

func appendIfMissing(list []string, v string) []string {
	for _, s := range list {
		if s == v {
			return list
		}
	}
	return append(list, v)
}
