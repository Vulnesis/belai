// Package components holds the Bubble Tea building blocks for the Belai TUI.
package components

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/vulnesis/belai/internal/filediff"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/transcript"
)

// AgentToolCall records a tool call that belongs to an assistant turn. The
// raw JSON arguments are kept as text so this package stays UI-only; the
// caller parses JSON when rebuilding provider turns.
type AgentToolCall struct {
	ID   string
	Name string
	Args string // raw JSON text
}

// Message is one message in the transcript.
type Message struct {
	Role     string // user, assistant, tool, system, rolemanager
	Content  string
	Usage    *transcript.Usage // non-nil on metered assistant turns
	ToolName string            // set on tool turns
	// SwappedFrom is the tool the model called when the harness ran ToolName
	// in its place (today only "Bash"). The row shows both so the swap is
	// visible.
	SwappedFrom string
	// Persisted marks a role-manager row whose record was already written to
	// the session when the decision was made, so it is not written again when
	// the row settles.
	Persisted bool
	ToolArgs  string // set on tool turns
	Status    string // set on tool turns (✓, withheld, …)

	// Level is the role-manager activity level for "rolemanager" rows. The
	// grouping loop drops a rolemanager row when its level exceeds the
	// MessageList's InternalWork setting.
	Level rolemanager.Level
	// RM is the rendered role-manager description for "rolemanager" rows.
	RM rolemanager.Description
	// RMMeta says who decided, the category, the icon and the cause of a
	// "rolemanager" row; it drives the icon, its colour and the decider tag.
	RMMeta RMMeta

	// Expanded overrides global truncation for this message.
	Expanded bool

	// Partial is set on assistant bubbles that belong to a turn that failed
	// and is being retried. They are dimmed and skipped when rebuilding the
	// provider-facing transcript.
	Partial bool

	// ToolCallID is set on tool turns. It groups a result turn back to the
	// assistant call that requested it.
	ToolCallID string

	// StartedAt marks when a tool call began executing (set on tool turns when
	// the start event lands, before any result). A non-zero value with empty
	// Content means the tool is still running, so the row shows a live elapsed
	// time instead of a ✓ status. Zero means unknown/not running.
	StartedAt time.Time

	// ToolCalls records the calls requested by an assistant turn. It is only
	// meaningful when Role == "assistant"; it lets buildTurns preserve the
	// tool-call metadata across rounds.
	ToolCalls []AgentToolCall

	// Steering marks a user turn injected mid-loop while the agent is running.
	Steering bool

	// Voice marks a user turn that was dictated; VoiceRaw is the recognised
	// text before the fast model tidied it, shown with ctrl+o.
	Voice    bool
	VoiceRaw string

	// RemoteID is the website prompt id on a user turn that arrived through
	// session sync (docs/session-sync.md). It is persisted as the entry's
	// meta.remote_prompt_id so the website can match its request to the line.
	RemoteID string

	// buf accumulates streamed deltas for an in-flight message. Content stays
	// empty while buf is live; Text() materialises on read without a copy, so
	// appending one delta is O(1) amortised instead of the O(n²) of
	// Content += delta over a long reply. It is written and read only on the
	// Bubble Tea goroutine.
	buf *strings.Builder

	// diff is what a mutating tool changed on disk, observed around the tool
	// rather than returned by it. Render-only: it never reaches buildTurns and
	// so never reaches a model. diffSeq keys the render cache, since the diff
	// arrives after the row already exists.
	diff    *filediff.Change
	diffSeq int

	// progress is a bounded tail of a still-running tool's output, and
	// progressN counts every line ever seen so the row can say how much
	// scrolled past. Only the tail is kept: a running command's earlier output
	// is superseded by the authoritative result that lands when it finishes,
	// so retaining all of it would double the memory for no gain.
	//
	// Written and read only on the Bubble Tea goroutine. Cleared by SetContent
	// when the real result arrives.
	progress  []string
	progressN int

	// Meta carries render-only metadata emitted by the tool (e.g. Read's
	// start_line). It never enters the conversation and keys the render cache.
	Meta map[string]any

	// Provider and Model record which provider/model produced an assistant
	// turn, a reasoning block, or a role-manager activity that invoked a
	// model. They are persisted and used when ctrl+o expands a panel so the
	// title can read as provider/model instead of the generic "model".
	Provider string
	Model    string

	// IsAttachment marks a tool row that came from a composer @file or
	// @directory attachment. These rows render as metadata cards rather than
	// raw tool output; the full body still rides in Content for copying and
	// for reconstructing the model transcript.
	IsAttachment bool
	// AttachMeta carries the metadata the card displays. It is only populated
	// when IsAttachment is true.
	AttachMeta *FileMeta

	// CreatedAt is when the row came into being: the emitting event's own
	// timestamp when there was one. It is what the session file records, so
	// a transcript written at turn end still says when each row happened.
	CreatedAt time.Time
	// DurationMS is the wall-clock time of the work the row reports: a tool
	// execution, or a role-manager model call. Zero when not measured.
	DurationMS int64
	// ModelCallsMS lists the provider calls behind an assistant bubble, in
	// milliseconds, one per call. One bubble spans a whole tool loop.
	ModelCallsMS []int64

	// Activity records the role-manager event key for a "rolemanager" row
	// (e.g. "security_phase"). It is persisted and shown when the belai
	// panel is expanded so the user can see which internal activity produced
	// the line.
	Activity string

	// Facts carries a "rolemanager" row's bounded decision metadata (the
	// verdict sentinel and its label, subject tool, pass). It is persisted in
	// the entry's meta for the website and never rendered from here.
	Facts map[string]any

	// Player is the read-aloud card's state, set on a PlayerRole row. It is
	// render-only and never persisted.
	Player *PlayerCard

	// Vuln is the vulnerability row's content, set on a VulnRole row. It is
	// render-only and never persisted.
	Vuln *VulnCard

	// Perm is the AI Firewall permission card's state, set on a PermRole row.
	// The offer and each apply are their own session entries.
	Perm *PermCard

	// Ephemeral marks a row whose durable record is written separately (an
	// ask or its answer, see the TUI's web_asks.go): it shows in the
	// transcript but never produces a session entry of its own.
	Ephemeral bool

	// Side marks a /btw answer row. It is Ephemeral too: it shows in the
	// thread, never reaches the session record or a model turn, and /btw clear
	// hides it.
	Side bool
	// Dismissed hides a Side row from the thread; the row stays in memory and
	// is still never recorded or sent to a model.
	Dismissed bool

	// SubagentID keys a subagent activity row to its subagent ("" for the main
	// thread). Subagent rows are render-only: they carry tool activity forwarded
	// from a subagent, never enter buildTurns, and render with a dim gutter
	// naming the subagent.
	SubagentID string

	// rc memoises the last rendered text and line map for this message. The
	// key covers every field that affects the render, so any change (a
	// streaming tail, an appended tool call, a new status, a width change)
	// misses and re-renders. AppendText/SetContent/Materialise clear it.
	rc renderCache
}

// renderKey identifies everything that affects one message's rendered output.
// Content is keyed by length, not value: the only content mutators
// (AppendText/SetContent) clear the cache, so on an otherwise-unchanged
// message a length match means unchanged content. Comparing a length is O(1)
// where comparing a 200 KiB tool result is O(n) — the point of the memo.
type renderKey struct {
	role       string
	contentLen int
	toolName   string
	toolArgs   string
	status     string
	width      int
	expand     bool
	expanded   bool
	partial    bool
	steering   bool
	remote     bool
	usageTotal int
	toolCallsN int
	// started marks a running tool row: its live elapsed label changes every
	// frame, so it is never cached.
	started bool
	// diffSeq changes when a diff is attached, which happens after the row has
	// already been rendered once.
	diffSeq int
	// metaLen changes when Meta is attached, so a late-arriving start_line
	// causes a re-render.
	metaLen int
	// rmSummaryLen / rmOutcomeLen / rmTone key a rolemanager row's rendered
	// description. The text is measured while still plain, so the cache key
	// must include every field that changes the rendered line.
	rmSummaryLen int
	rmOutcomeLen int
	rmTone       int
	// provider/model/activity key expanded panel titles and role-manager
	// detail lines, so a change is reflected on the next render.
	provider string
	model    string
	activity string
	// subagentID distinguishes subagent activity rows (render-only gutter).
	subagentID string
	// groupN and groupLen key the cached render of a coalesced system group,
	// stored on its first member. groupLen is the summed content lengths, so a
	// notice changing length misses the cache just as a single message would.
	groupN   int
	groupLen int
	// markdown distinguishes assistant markdown bodies from plain bodies so a
	// role or format flip cannot hit a stale entry.
	markdown bool
	// isAttachment / attachMeta key attachment card renders.
	isAttachment bool
	attachMeta   *FileMeta
	player       string
	vuln         string
	perm         string
	// theme is ThemeGeneration: a rendered row is ANSI text with the persona's
	// colours baked in, so a switch of agent must miss the cache.
	theme uint64
}

// renderCache is the memoised render of one message (or of a system group, on
// its first member).
type renderCache struct {
	key    renderKey
	text   string
	lm     LineMap
	owners []int
}

// renderKeyFor computes the cache key for one message at a given width.
func renderKeyFor(m *Message, width int, expandAll bool) renderKey {
	running := (m.Role == "tool" || m.Role == ShellRole) && !m.StartedAt.IsZero() && m.Text() == ""
	usage := 0
	if m.Usage != nil {
		usage = m.Usage.Total()
	}
	return renderKey{
		role:         m.Role,
		contentLen:   len(m.Text()),
		toolName:     m.ToolName,
		toolArgs:     m.ToolArgs,
		status:       m.Status,
		width:        width,
		expand:       expandAll,
		expanded:     m.Expanded,
		partial:      m.Partial,
		steering:     m.Steering,
		remote:       m.RemoteID != "",
		usageTotal:   usage,
		toolCallsN:   len(m.ToolCalls),
		started:      running,
		diffSeq:      m.diffSeq,
		metaLen:      len(m.Meta),
		subagentID:   m.SubagentID,
		markdown:     assistantMarkdown(*m),
		rmSummaryLen: len(m.RM.Summary),
		rmOutcomeLen: len(m.RM.Outcome),
		rmTone:       int(m.RM.Tone),
		provider:     m.Provider,
		model:        m.Model,
		activity:     m.Activity,
		// Attachment metadata changes the card shape and contents.
		isAttachment: m.IsAttachment,
		attachMeta:   m.AttachMeta,
		player:       m.Player.Key(),
		vuln:         m.Vuln.Key(),
		perm:         m.Perm.Key(),
		theme:        ThemeGeneration(),
	}
}

// AppendText appends a streamed delta to an in-flight message. Any existing
// Content is moved into the buffer first so a message can start with a
// non-streamed prefix and then receive deltas.
func (m *Message) AppendText(s string) {
	if s == "" {
		return
	}
	m.rc = renderCache{}
	if m.buf == nil {
		m.buf = &strings.Builder{}
		if m.Content != "" {
			m.buf.WriteString(m.Content)
			m.Content = ""
		}
	}
	m.buf.WriteString(s)
}

// Text returns the message content, materialising from the streaming buffer
// when one is live. The returned string is not copied when it comes from a
// builder, so callers must not mutate it.
func (m Message) Text() string {
	if m.buf != nil {
		return m.buf.String()
	}
	return m.Content
}

// SetContent replaces the whole content and drops any streaming buffer.
//
// The live progress tail goes with it: once the authoritative result is here,
// the partial view of it is noise.
func (m *Message) SetContent(s string) {
	m.Content = s
	m.buf = nil
	m.progress = nil
	m.progressN = 0
	m.rc = renderCache{}
}

// progressRingLines is how much of a running tool's output is kept. It only
// has to cover the largest preview an expanded row will show before the real
// result lands, so a small ring is enough and bounds the memory a runaway
// command can cost.
const progressRingLines = 32

// AppendProgress adds whole lines of live output from a still-running tool,
// keeping only the most recent progressRingLines of them.
//
// s holds one or more newline-separated lines, matching what the agent's
// progress event carries.
func (m *Message) AppendProgress(s string) {
	if s == "" {
		return
	}
	m.rc = renderCache{}
	for _, line := range strings.Split(s, "\n") {
		m.progress = append(m.progress, line)
		m.progressN++
	}
	if n := len(m.progress) - progressRingLines; n > 0 {
		m.progress = append(m.progress[:0], m.progress[n:]...)
	}
}

// ProgressTail returns the last n lines of live output and how many lines came
// before them. The count is what the row's hint reports, and it counts every
// line seen rather than every line kept.
func (m Message) ProgressTail(n int) (lines []string, earlier int) {
	if len(m.progress) == 0 || n <= 0 {
		return nil, 0
	}
	if n >= len(m.progress) {
		return m.progress, m.progressN - len(m.progress)
	}
	return m.progress[len(m.progress)-n:], m.progressN - n
}

// HasProgress reports whether a running tool row has live output to show.
func (m Message) HasProgress() bool { return len(m.progress) > 0 }

// SetDiff attaches what a tool changed on disk.
func (m *Message) SetDiff(c *filediff.Change) {
	m.diff = c
	m.diffSeq++
	m.rc = renderCache{}
}

// Diff returns the attached change, or nil.
func (m Message) Diff() *filediff.Change { return m.diff }

// hasDiff reports whether the row has a change worth drawing.
func (m Message) hasDiff() bool {
	return m.diff != nil && (len(m.diff.Files) > 0 || m.diff.Unavailable != "")
}

// Materialise flushes the streaming buffer into Content and drops it, so the
// message is a plain value again (used when a turn ends).
func (m *Message) Materialise() {
	if m.buf != nil {
		m.Content = m.buf.String()
		m.buf = nil
		m.rc = renderCache{}
	}
}

// IsStreaming reports whether the message is an assistant turn that is still
// receiving streamed text deltas. Once Materialise or SetContent runs, the
// buffer is gone and the turn is no longer streaming.
func (m Message) IsStreaming() bool {
	return m.Role == "assistant" && m.buf != nil
}

// MessageList renders the transcript.
type MessageList struct {
	Messages  []Message
	Width     int
	ExpandAll bool // when true, render every message in full

	// ShowReasoning and ShowTools gate the dim reasoning panel and tool rows,
	// mirroring the ctrl+r / ctrl+t toggles resolved by the caller. ShowEdits
	// gates the Write/Edit rows independently of ShowTools, so a transcript
	// can keep the file diffs while hiding the rest of the tool chatter.
	// InternalWork gates the role-manager activity feed: a row renders when
	// its level is <= this one.
	ShowReasoning bool
	ShowTools     bool
	ShowEdits     bool
	// ShowA2A gates the A2A rows (broadcasts, messages, replies, acks).
	ShowA2A      bool
	InternalWork rolemanager.Level
	// Chronological lays the transcript out strictly in message order, which
	// is time order: a belai notice is not hoisted below a streaming reply, and
	// the blank line before each panel carries the time of the panel.
	Chronological bool
}

// editToolNames are the file-mutation tools whose rows ShowEdits governs —
// the KindWrite/KindEdit tools of internal/tools. A mutating Bash is not one
// of them: its row stays under ShowTools.
var editToolNames = map[string]bool{"Write": true, "Edit": true, "apply_patch": true}

// IsEditTool reports whether a tool row is a file mutation.
func IsEditTool(name string) bool { return editToolNames[name] }

// renderEntry is one visual unit in the transcript layout. Most entries
// correspond to a single message; system entries carry every adjacent system
// notice or tool result index so they can be rendered as one belai panel.
type renderEntry struct {
	idxs []int  // message indices in this entry
	kind string // "turn", "system", "reasoning", "shell"
}

const (
	messageMinWidth       = 32
	assistantPreviewLines = 4
	belaiPreviewLines     = 6
)

// assistantMarkdown reports whether an assistant turn renders its body as
// markdown rather than plain text. It is shared by the cache key and the
// renderer so the two can never disagree about a body's format.
func assistantMarkdown(m Message) bool {
	return m.Role == "assistant" && !m.Partial && strings.TrimSpace(m.Text()) != ""
}

// View renders the transcript: conversational turns, reasoning and belai
// activity as flat titled panels. Tool results and system notices are nested
// inside the belai panel. Empty assistant/user frames with no tool calls are
// skipped so a tool-calls-only turn never renders a bare box. Framed panels
// are separated by a blank line.
func (m MessageList) View() string {
	s, _ := m.Render()
	return s
}

// Render renders the transcript and returns the per-line provenance of every
// row it emits. The text is byte-identical to what View returns today; the
// map is the side channel drag-selection uses for hit-testing and copying.
//
// Per-message output is memoised: a message whose cache key is unchanged
// reuses its rendered text and line map instead of re-splitting and
// re-joining its (possibly large) content. The streaming tail and running tool
// rows miss on every frame and re-render; everything else renders once per
// change.
func (m MessageList) Render() (string, LineMap) {
	width := max(m.Width, messageMinWidth)

	var entries []renderEntry
	for i := range m.Messages {
		msg := &m.Messages[i]
		switch msg.Role {
		case "reasoning":
			if !m.ShowReasoning {
				continue
			}
			entries = append(entries, renderEntry{idxs: []int{i}, kind: "reasoning"})
		case "tool":
			if IsEditTool(msg.ToolName) {
				if !m.ShowEdits {
					continue
				}
			} else if !m.ShowTools {
				continue
			}
			if n := len(entries); n > 0 && entries[n-1].kind == "system" {
				entries[n-1].idxs = append(entries[n-1].idxs, i)
			} else {
				entries = append(entries, renderEntry{idxs: []int{i}, kind: "system"})
			}
		case "system":
			if n := len(entries); n > 0 && entries[n-1].kind == "system" {
				entries[n-1].idxs = append(entries[n-1].idxs, i)
			} else {
				entries = append(entries, renderEntry{idxs: []int{i}, kind: "system"})
			}
		case ShellRole:
			// A `!cmd` is something the user ran, not tool chatter: its panel
			// stands alone and ignores the ShowTools gate.
			entries = append(entries, renderEntry{idxs: []int{i}, kind: "shell"})
		case "rolemanager":
			// The activity feed is render-only and gated by the resolved level,
			// exactly like the ShowTools / ShowEdits gates above.
			if msg.Level > m.InternalWork {
				continue
			}
			if n := len(entries); n > 0 && entries[n-1].kind == "system" {
				entries[n-1].idxs = append(entries[n-1].idxs, i)
			} else {
				entries = append(entries, renderEntry{idxs: []int{i}, kind: "system"})
			}
		case A2ARole:
			if !m.ShowA2A {
				continue
			}
			entries = append(entries, renderEntry{idxs: []int{i}, kind: "turn"})
		case PlayerRole, VulnRole, PermRole:
			// The card has no text: it is drawn from Message.Player,
			// Message.Vuln or Message.Perm.
			entries = append(entries, renderEntry{idxs: []int{i}, kind: "turn"})
		default:
			if strings.TrimSpace(msg.Text()) == "" && len(msg.ToolCalls) == 0 {
				continue
			}
			entries = append(entries, renderEntry{idxs: []int{i}, kind: "turn"})
		}
	}

	// If a model panel is actively streaming, do not let belai panels
	// interrupt it. Hoist any belai messages from the same streaming phase
	// (between the previous non-system entry and the streaming turn) into a
	// single trailing belai panel rendered after the model panel, so the
	// model panel can keep streaming characters without visual interruption.
	if !m.Chronological {
		entries = hoistStreamingPhaseSystems(entries, m.Messages)
	}

	var b strings.Builder
	var lm LineMap
	for i, e := range entries {
		var s string
		var sub LineMap
		if e.kind == "system" {
			s, sub, _ = m.renderSystemGroup(e.idxs, width)
		} else {
			msg := &m.Messages[e.idxs[0]]
			key := renderKeyFor(msg, width, m.ExpandAll)
			if !key.started && msg.rc.key == key {
				s, sub = msg.rc.text, msg.rc.lm
			} else {
				switch msg.Role {
				case "reasoning":
					s, sub = reasoningPanel(*msg, width, m.ExpandAll)
				case "completion":
					s, sub = completionPanel(*msg, width)
				case ShellRole:
					s, sub = shellPanel(*msg, width, m.ExpandAll)
				case ReportRole:
					s, sub = reportPanel(*msg, width, m.ExpandAll)
				case A2ARole:
					s, sub = a2aPanel(*msg, width, m.ExpandAll)
				case PlayerRole:
					s, sub = playerPanel(*msg, width)
				case VulnRole:
					s, sub = vulnPanel(*msg, width)
				case PermRole:
					s, sub = permPanel(*msg, width)
				default:
					s, sub = turnPanel(*msg, width, m.ExpandAll)
				}
				if !key.started {
					msg.rc = renderCache{key: key, text: s, lm: sub}
				}
			}
			tagProvenance(sub, e.idxs[0], *msg)
		}
		b.WriteString(s)
		lm = append(lm, sub...)
		if i == len(entries)-1 {
			break
		}
		// Framed panels are separated by a blank line, which in the
		// chronological layout holds the next panel's time.
		b.WriteString("\n" + m.clockLabel(entries[i+1], width) + "\n")
		lm = append(lm, SourceLine{Chrome: true, Owner: -1})
	}
	return b.String(), lm
}

// clockLabel is the dim time that heads an entry in the chronological layout:
// the time of its first row, or nothing when the row has none.
func (m MessageList) clockLabel(e renderEntry, width int) string {
	if !m.Chronological || len(e.idxs) == 0 || width < 12 {
		return ""
	}
	at := m.Messages[e.idxs[0]].CreatedAt
	if at.IsZero() {
		return ""
	}
	return lipgloss.NewStyle().Foreground(ColorLow).Render(at.Format("15:04:05"))
}

// findStreamingAssistant returns the index of the last turn entry whose
// assistant message is still receiving streamed text deltas, or -1 when no
// model panel is actively streaming.
func findStreamingAssistant(entries []renderEntry, msgs []Message) int {
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.kind != "turn" || len(e.idxs) == 0 {
			continue
		}
		msg := &msgs[e.idxs[0]]
		if msg.IsStreaming() {
			return i
		}
	}
	return -1
}

// hoistStreamingPhaseSystems moves belai messages from the current streaming
// phase so they render after the streaming model panel. The streaming phase
// is the run of entries from the previous non-system entry up to the end of
// the transcript; every system entry inside that run is gathered into one
// trailing belai panel placed immediately after the streaming turn. This
// keeps the streaming model panel visually contiguous while still surfacing
// notices below it.
func hoistStreamingPhaseSystems(entries []renderEntry, msgs []Message) []renderEntry {
	si := findStreamingAssistant(entries, msgs)
	if si < 0 {
		return entries
	}

	phaseStart := 0
	for j := si - 1; j >= 0; j-- {
		if entries[j].kind != "system" {
			phaseStart = j + 1
			break
		}
	}

	var hoisted []int
	for j := phaseStart; j < si; j++ {
		hoisted = append(hoisted, entries[j].idxs...)
	}
	var after []renderEntry
	for j := si + 1; j < len(entries); j++ {
		if entries[j].kind == "system" {
			hoisted = append(hoisted, entries[j].idxs...)
		} else {
			after = append(after, entries[j])
		}
	}

	out := make([]renderEntry, 0, len(entries))
	out = append(out, entries[:phaseStart]...)
	out = append(out, entries[si])
	if len(hoisted) > 0 {
		out = append(out, renderEntry{kind: "system", idxs: hoisted})
	}
	out = append(out, after...)
	return out
}

// renderSystemGroup renders a coalesced run of adjacent system notices as one
// belai panel, memoised on the first member.
func (m MessageList) renderSystemGroup(idxs []int, width int) (string, LineMap, []int) {
	first := &m.Messages[idxs[0]]
	key := renderKeyFor(first, width, m.ExpandAll)
	key.groupN = len(idxs)
	for _, idx := range idxs {
		key.groupLen += len(m.Messages[idx].Text())
	}
	if !key.started && first.rc.key == key {
		return first.rc.text, first.rc.lm, first.rc.owners
	}
	s, lm, owners := belaiPanel(m.Messages, idxs, width, m.ExpandAll)
	if !key.started {
		first.rc = renderCache{key: key, text: s, lm: lm, owners: owners}
	}
	return s, lm, owners
}

// FilePath returns the path of a successful Read result, from the render-only
// Meta first (the resolved, confined path the tool actually opened) and then
// from the tool arguments. It is empty for anything that is not a Read with a
// known path, which is what makes a row a file panel: its content is a file
// the thread has output.
func (m Message) FilePath() string {
	if m.Role != "tool" || m.ToolName != "Read" {
		return ""
	}
	if m.Meta != nil {
		if p, ok := m.Meta["path"].(string); ok && p != "" {
			return p
		}
	}
	path, _ := readArgs(m.ToolArgs)
	return path
}

// hasTruncation reports whether a rendered message carries a truncation hint,
// i.e. it is collapsed with hidden content that ctrl+o would reveal.
func hasTruncation(lm LineMap) bool {
	for _, l := range lm {
		if l.MarkerWidth > 0 && l.Hidden != "" {
			return true
		}
	}
	return false
}

// tagProvenance stamps every line of one message's render with the message
// index that produced it and the hover-relevant facts about that message:
// whether it is a file panel, whether it has text to hand out, and whether it
// is currently collapsed. It runs after every render — including cache hits —
// so the cache never needs to know about provenance, and a late-arriving path
// or expansion cannot leave stale tags behind.
func tagProvenance(lm LineMap, owner int, msg Message) {
	file := msg.FilePath() != ""
	copyable := strings.TrimSpace(msg.Text()) != ""
	collapsed := hasTruncation(lm)
	for i := range lm {
		lm[i].Owner = owner
		lm[i].File = file
		lm[i].Copyable = copyable
		lm[i].Collapsed = collapsed
	}
}

// reasoningPanel renders streamed chain-of-thought. Collapsed, it is one low
// line (`∴ reasoning · 12 lines · ctrl+o to read`) whose selection copies the
// whole thought; expanded, it is a muted open panel.
func reasoningPanel(msg Message, width int, expandAll bool) (string, LineMap) {
	body := strings.TrimRight(msg.Text(), "\n")
	if !expandAll && !msg.Expanded {
		return reasoningLine(body, width)
	}
	detail := msg.Model
	if msg.Provider != "" && msg.Model != "" {
		detail = msg.Provider + "/" + msg.Model
	}
	return Panel{
		Title:  "reasoning",
		Detail: detail,
		Body:   MutedStyle.Render(body),
		Width:  width,
		Accent: lipgloss.TerminalColor(ColorLow),
		Open:   true,
	}.Render()
}

// reasoningLine is the collapsed reasoning row. The whole line is the
// truncation marker, so a selection over it copies the full thought.
func reasoningLine(body string, width int) (string, LineMap) {
	n := strings.Count(body, "\n") + 1
	noun := "lines"
	if n == 1 {
		noun = "line"
	}
	plain := "∴ reasoning · " + strconv.Itoa(n) + " " + noun + " · ctrl+o to read"
	plain = truncateRunes(plain, max(width-2, 8))
	w := visibleLen(plain)
	sl := SourceLine{Text: plain, Col: 2, Width: w, MarkerCol: 2, MarkerWidth: w, Hidden: body}
	return "  " + LowStyle.Render(plain), LineMap{sl}
}

// turnPanel renders a user or assistant turn. Assistant bodies are markdown,
// rendered into pre-built rows so headings, lists, fences and tables keep
// their layout and the LineMap stays intact; user and other roles stay plain
// text. When the turn is longer than assistantPreviewLines and the transcript
// is not expanded, only the first few lines are shown with a trailing count of
// hidden lines.
func turnPanel(msg Message, width int, expandAll bool) (string, LineMap) {
	title, accent := "model", lipgloss.TerminalColor(ColorTeal)
	detail := ""
	if msg.Role == "user" {
		title, accent = "you", lipgloss.TerminalColor(ColorYou)
		if msg.Voice {
			accent = lipgloss.TerminalColor(ColorVoice)
		}
		if msg.Steering {
			title, accent = "you · steering", lipgloss.TerminalColor(ColorAmber)
		} else if msg.RemoteID != "" {
			title = "you · web"
		}
	} else if msg.Role != "assistant" {
		title, accent = msg.Role, lipgloss.TerminalColor(ColorMuted)
	} else if (expandAll || msg.Expanded) && msg.Provider != "" && msg.Model != "" {
		detail = msg.Provider + "/" + msg.Model
	} else {
		detail = msg.Model
	}

	meta := ""
	if msg.Usage != nil {
		if n := msg.Usage.Total(); n > 0 {
			meta = FormatTokens(n) + " tok"
		}
	}
	if msg.Partial {
		meta = "retrying…"
	}
	// Approximate token counts for user prompts and reasoning panels. Only
	// assistant turns carry provider-metered Usage, but showing an estimate on
	// the other copyable panels keeps the title bar useful and consistent.
	if (msg.Role == "user" || msg.Role == "reasoning") && strings.TrimSpace(msg.Text()) != "" {
		n := transcript.EstimateTokens(transcript.Message{Role: msg.Role, Content: msg.Text()})
		if n > 0 {
			if meta != "" {
				meta += " · "
			}
			meta += FormatTokens(n) + " tok"
		}
	}
	// User and assistant panels advertise the copy shortcut in their title
	// bar, mirroring the helper text the ask/composer frame carries and the
	// ctrl+o hint shown on collapsed belai panels.
	if (msg.Role == "assistant" || msg.Role == "user") && !msg.Partial && strings.TrimSpace(msg.Text()) != "" {
		if meta != "" {
			meta += " · "
		}
		meta += "ctrl+c copy"
	}

	body := strings.TrimRight(msg.Text(), "\n")
	// A dictated turn keeps what was recognised: ctrl+o shows it under the
	// tidied text, and the title says it is there while it is folded.
	if raw := strings.TrimSpace(msg.VoiceRaw); msg.Voice && msg.Role == "user" && raw != "" && raw != strings.TrimSpace(body) {
		if expandAll || msg.Expanded {
			body += "\n" + MutedStyle.Render("raw · "+raw)
		} else {
			meta += voiceRawHint(meta)
		}
	}
	if strings.TrimSpace(body) == "" && len(msg.ToolCalls) > 0 {
		body = toolCallSummary(msg.ToolCalls, width)
	}
	if msg.Partial {
		title = MutedStyle.Render(title)
	}

	p := Panel{Title: title, Detail: detail, Meta: meta, Width: width, Accent: accent, Open: true}

	if assistantMarkdown(msg) {
		inner := max(width-4, 8)
		md := RenderMarkdown(body, inner)
		rows := md.Rows
		if !expandAll && !msg.Expanded {
			rows, _, _ = truncateMarkdown(body, md, assistantPreviewLines)
		}
		p.BodyRows = rows
	} else {
		var marker, hidden string
		if !expandAll && !msg.Expanded {
			body, marker, hidden = truncateBody(body, assistantPreviewLines)
		}
		if msg.Partial {
			body = MutedStyle.Render(body)
		} else if msg.Role == "user" {
			// What you typed is emphasis; reply body copy is softer.
			body = lipgloss.NewStyle().Foreground(ColorCream).Render(body)
		}
		p.Body = body
		p.Marker = marker
		p.Hidden = hidden
	}
	return p.Render()
}

// toolCallSummary renders a muted one-line substitute for an assistant turn
// whose only output was tool calls. Each call is shown as "ToolName invocation"
// (e.g. "Read foo.txt" or "JQ .foo bar.json"), duplicate labels are removed
// in order, and the line is truncated to the panel's inner width.
func toolCallSummary(calls []AgentToolCall, width int) string {
	seen := map[string]bool{}
	var labels []string
	for _, c := range calls {
		if c.Name == "" {
			continue
		}
		label := c.Name
		if inv := formatToolInvocation(c.Name, c.Args); inv != "" {
			label += " " + inv
		}
		if seen[label] {
			continue
		}
		seen[label] = true
		labels = append(labels, label)
	}
	countLabel := "requested " + strconv.Itoa(len(labels)) + " tools"
	if len(labels) == 0 {
		countLabel = "requested tools"
	}
	line := countLabel + " · " + strings.Join(labels, ", ")
	inner := max(width-4, 8)
	return MutedStyle.Render(truncateRunes(line, inner))
}

// truncateBody keeps up to maxLines of body and appends a muted hint when
// content was hidden. It returns the hint's plain text and the hidden
// remainder alongside the rendered body so the caller can hand both to the
// panel: a selection over the hint then copies the full remainder instead of
// the "… N more lines" marker.
func truncateBody(body string, maxLines int) (out, marker, hidden string) {
	if maxLines < 1 {
		return body, "", ""
	}
	lines := strings.Split(body, "\n")
	if len(lines) <= maxLines {
		return body, "", ""
	}
	kept := strings.Join(lines[:maxLines], "\n")
	hidden = strings.Join(lines[maxLines:], "\n")
	marker = "… " + strconv.Itoa(len(lines)-maxLines) + " more lines"
	return kept + "\n" + MutedStyle.Render(marker), marker, hidden
}

// truncateMarkdown keeps the first maxLines rendered rows of a markdown body
// and appends a muted hint whose selection copies the raw markdown remainder.
// The remainder is recovered from the source line the first dropped row came
// from, so a fence or table that spans many source lines but few screen lines
// truncates cleanly instead of cutting its raw lines mid-block.
func truncateMarkdown(src string, md MD, maxLines int) (rows []Row, marker, hidden string) {
	if maxLines < 1 || len(md.Rows) <= maxLines {
		return md.Rows, "", ""
	}
	rows = md.Rows[:maxLines]
	srcLines := strings.Split(src, "\n")
	first := md.Src[maxLines]
	if first > len(srcLines) {
		first = len(srcLines)
	}
	hidden = strings.Join(srcLines[first:], "\n")
	marker = "… " + strconv.Itoa(len(md.Rows)-maxLines) + " more lines"
	rows = append(rows, Row{
		Segs:        []Seg{NewSeg(marker, ColorMuted)},
		MarkerCol:   0,
		MarkerWidth: visibleLen(marker),
		Hidden:      hidden,
	})
	return rows, marker, hidden
}

// toolRow renders one tool call as a flat row — tool activity is subordinate
// to the turn that caused it, so it never gets a frame of its own. The first
// line shows the tool name, its human-readable invocation, and the status.
// When the result is available, a preview of the first line of stdout/stderr
// is shown beneath; bash errors are rendered in red.
func toolRow(msg Message, width int, expandAll bool) (string, LineMap) {
	// Composer @file / @directory attachments render as metadata cards rather
	// than raw tool output. The full body is still preserved in Content for
	// copying and transcript reconstruction.
	if (msg.ToolName == "Read" || msg.ToolName == "Ls" || msg.ToolName == "Image") && msg.IsAttachment && msg.AttachMeta != nil {
		return FileCard(*msg.AttachMeta, width)
	}

	isErr := toolResultIsError(msg.ToolName, msg.Text())

	status := strings.TrimSpace(msg.Status)
	if status == "" {
		switch {
		case isErr:
			status = "✗"
		case strings.HasPrefix(msg.Text(), "tool result withheld:"):
			status = "withheld"
		case !msg.StartedAt.IsZero() && msg.Text() == "":
			// Running: show live elapsed time rather than a premature ✓.
			status = "· " + time.Since(msg.StartedAt).Round(100*time.Millisecond).String()
		default:
			status = "✓"
		}
	}

	head := toolHead(msg.ToolName, strings.HasPrefix(status, "✗"))
	plain := "⌁ " + msg.ToolName
	if msg.SwappedFrom != "" {
		head += LowStyle.Render(" ← " + msg.SwappedFrom)
		plain += " ← " + msg.SwappedFrom
	}

	// Subagent activity rows carry a dim gutter naming their subagent, so a
	// reader can tell a forwarded subagent tool call from the parent's own.
	gutterPlain := ""
	if msg.SubagentID != "" {
		gutterPlain = subagentLabel(msg.SubagentID) + "  "
		head = MutedStyle.Render(gutterPlain) + head
		plain = gutterPlain + plain
	}

	if invocation := formatToolInvocation(msg.ToolName, msg.ToolArgs); invocation != "" {
		head += "  " + MutedStyle.Render(invocation)
		plain += "  " + invocation
	}

	statusLine := alignStatus(head, plain, status, width)

	// The header's map is built from the rendered line, not the logical
	// strings: alignStatus may have truncated the head, and the copyable
	// region is what survives — everything after the "⌁ " prefix, up to the
	// right-aligned status and its padding. The prefix glyph, the padding and
	// the ✓/✗/withheld glyph all stay out of copies.
	prefixCol := visibleLen("⌁ ")
	if gutterPlain != "" {
		// The gutter is chrome: the copyable region still starts at the "⌁ ".
		prefixCol = visibleLen(gutterPlain) + visibleLen("⌁ ")
	}
	statusPlain := ansi.Strip(statusLine)
	headEnd := visibleLen(statusPlain)
	if status != "" {
		headEnd -= visibleLen(status)
	}
	if headEnd < prefixCol {
		headEnd = prefixCol
	}
	lm := LineMap{{
		Col:   prefixCol,
		Width: headEnd - prefixCol,
		Text:  ansi.Cut(statusPlain, prefixCol, headEnd),
	}}

	expand := expandAll || msg.Expanded

	out := statusLine

	// The body: the result if it has arrived, the live tail if the tool is
	// still running, and nothing at all if neither.
	switch content := strings.TrimRight(msg.Text(), "\n"); {
	case content == "" && msg.HasProgress():
		// Still running. Showing the tail keeps a long command legible while
		// it works, rather than a bare header with a ticking clock.
		preview, trunc := progressPreview(msg, expand)
		rendered, contentLm := renderToolContent(preview, width, false, trunc)
		out += "\n" + rendered
		lm = append(lm, contentLm...)

	case content == "":
		// Nothing to show yet.

	case msg.ToolName == "Read" && !isErr:
		// Read results are source, not prose: they get line numbers, and
		// syntax colours once expanded.
		rendered, contentLm := readToolRow(msg, width, expand)
		out += "\n" + rendered
		lm = append(lm, contentLm...)

	default:
		preview, trunc := previewOf(content, msg.ToolName, expand)
		rendered, contentLm := renderToolContent(preview, width, isErr, trunc)
		out += "\n" + rendered
		lm = append(lm, contentLm...)
	}

	// What the command changed goes beneath its output, where it reads as the
	// consequence of the command rather than a separate event. It is rendered
	// whether or not the command printed anything: a silent `sed -i` is
	// precisely the case where the diff is the only evidence of what happened.
	if msg.hasDiff() {
		if diffText, diffLm := diffToolRow(msg, width, expand); diffText != "" {
			out += "\n" + diffText
			lm = append(lm, diffLm...)
		}
	}
	return out, lm
}

// progressPreview renders the tail of a running tool's output. Only a bounded
// tail is retained, so an expanded row shows everything still held rather than
// everything ever produced — the full output arrives with the result.
func progressPreview(msg Message, expand bool) (string, truncation) {
	n := previewLines(msg.ToolName)
	if expand {
		n = progressRingLines
	}
	lines, earlier := msg.ProgressTail(n)
	preview := strings.Join(lines, "\n")
	if earlier <= 0 {
		return preview, truncation{}
	}
	// The hidden text is not recoverable — it was dropped to bound memory — so
	// the hint stands for a count only and copying it yields what is left.
	return preview, truncation{
		hidden: preview,
		label:  "… " + strconv.Itoa(earlier) + " earlier lines",
		atTop:  true,
	}
}

// previewLines is how many lines of a tool result to show while the transcript
// is collapsed. Bash gets three because a command's verdict is usually in its
// last few lines, and one line of a running command says nothing at all. Read
// gets three for the same reason in reverse: one line of a file is not enough
// to recognise it. Everything else stays at one — a Grep or Glob row is
// already a summary, and a WebFetch row's first line is its title.
func previewLines(toolName string) int {
	switch toolName {
	case "Bash", "Read":
		return 3
	default:
		return 1
	}
}

// tailAnchored reports whether a collapsed preview shows the end of a result
// rather than its start. A command's tail is where its verdict is; a file's
// head is where its identity is.
func tailAnchored(toolName string) bool { return toolName == "Bash" }

// previewOf reduces a tool result to what the collapsed transcript shows, plus
// the truncation that stands for the rest.
func previewOf(content, toolName string, expand bool) (string, truncation) {
	if expand {
		return content, truncation{}
	}
	n := previewLines(toolName)
	if tailAnchored(toolName) {
		return tailPreview(content, n)
	}
	lines := strings.Split(content, "\n")
	if len(lines) <= n {
		return content, truncation{}
	}
	return strings.Join(lines[:n], "\n"), truncation{
		hidden: strings.Join(lines[n:], "\n"),
		label:  "… " + strconv.Itoa(len(lines)-n) + " more lines",
	}
}

// tailPreview keeps the last n lines of content, with a hint above them whose
// hidden text is everything before.
func tailPreview(content string, n int) (string, truncation) {
	lines := strings.Split(content, "\n")
	if len(lines) <= n {
		return content, truncation{}
	}
	cut := len(lines) - n
	return strings.Join(lines[cut:], "\n"), truncation{
		hidden: strings.Join(lines[:cut], "\n"),
		label:  "… " + strconv.Itoa(cut) + " earlier lines",
		atTop:  true,
	}
}

// alignStatus right-aligns the status on the same line as the tool header,
// truncating the header if necessary.
func alignStatus(head, plain, status string, width int) string {
	if status == "" {
		return truncateLine(head, plain, width)
	}

	pad := width - visibleLen(plain) - visibleLen(status)
	if pad < 1 {
		trimTo := width - visibleLen(status) - 2
		head = truncateLine(head, plain, trimTo)
		plain = truncateRunes(plain, max(trimTo, 1))
		pad = max(width-visibleLen(plain)-visibleLen(status), 1)
	}
	return head + spaces(pad) + statusStyle(status).Render(status)
}

// truncation describes the part of a tool result a collapsed row is not
// showing, and the on-screen hint that stands for it. atTop puts the hint
// above the content, which is what a tail-anchored preview needs: the hint
// summarises what came before, so it reads wrongly underneath.
type truncation struct {
	hidden string
	label  string
	atTop  bool
}

// renderToolContent indents and wraps a tool result. When trunc is non-empty a
// hint is placed after wrapping — above the body, or on the last body line
// when it fits there, or on a line of its own. Placing it post-wrap is what
// makes its cell range exactly known: a hint folded into the wrap could be
// split across two lines, leaving the marker unlocatable and the remainder
// uncopyable.
//
// The body is wrapped and measured unstyled and only then styled, so every
// SourceLine.Text stays free of ANSI as linemap.go:16-23 requires.
func renderToolContent(content string, width int, isErr bool, trunc truncation) (string, LineMap) {
	return renderRows(contentRows(content, "  ", width, isErr, trunc), width)
}

// contentRows is renderToolContent's layout without the final render: the
// wrapped, hinted body as rows, each led by prefix. The shell panel hands
// these to a Panel as BodyRows, so its output reaches the terminal through
// the same NewSeg sanitising as a tool row.
func contentRows(content, prefix string, width int, isErr bool, trunc truncation) []Row {
	pcol := visibleLen(prefix)
	inner := max(width-pcol, 8)

	wrapped := lipgloss.NewStyle().Width(inner).Render(content)
	plainLines := make([]string, 0)
	for _, line := range strings.Split(wrapped, "\n") {
		plainLines = append(plainLines, strings.TrimRight(line, " "))
	}

	// Place the hint. markerCol is a cell offset within the body; the prefix
	// is accounted for when the row is built.
	markerLine, markerCol := -1, 0
	hint := trunc.label
	switch {
	case trunc.hidden == "":
	case trunc.atTop:
		markerLine, markerCol = 0, 0
		plainLines = append([]string{""}, plainLines...)
	default:
		last := len(plainLines) - 1
		if w := visibleLen(plainLines[last]); w > 0 && w+2+visibleLen(hint) <= inner {
			markerLine, markerCol = last, w+2
		} else {
			markerLine, markerCol = len(plainLines), 0
			plainLines = append(plainLines, "")
		}
	}

	var fg lipgloss.TerminalColor
	if isErr {
		fg = ColorDanger
	}

	rows := make([]Row, 0, len(plainLines))
	for i, line := range plainLines {
		r := Row{Gutter: pcol, Segs: []Seg{NewSeg(prefix, nil)}}
		if line != "" {
			r.Segs = append(r.Segs, NewSeg(line, fg))
		}
		// The hint stays muted even on an error row: it is chrome, not output.
		if i == markerLine {
			if gap := markerCol - visibleLen(line); gap > 0 {
				r.Segs = append(r.Segs, NewSeg(spaces(gap), nil))
			}
			r.Segs = append(r.Segs, NewSeg(hint, ColorMuted))
			r.MarkerCol = pcol + markerCol
			r.MarkerWidth = visibleLen(hint)
			r.Hidden = trunc.hidden
		}
		rows = append(rows, r)
	}
	return rows
}

// formatToolInvocation extracts the most descriptive argument(s) from a tool's
// JSON args for display next to the tool name. It returns a concise string
// that orients the user without leaking large payloads (e.g. Write content).
func formatToolInvocation(name, argsJSON string) string {
	argsJSON = strings.TrimSpace(argsJSON)
	if argsJSON == "" {
		return ""
	}

	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		s := strings.ReplaceAll(argsJSON, "\n", " ")
		return truncateRunes(s, 60)
	}

	// Tools whose meaning depends on more than one argument: surface the
	// script/expression and, when a path is present, the file it targets.
	// Bash gets Exec(...) wrapping so the command line is unambiguous.
	switch name {
	case "Bash":
		if s := firstStrArg(args, "command", "cmd"); s != "" {
			return truncateRunes("Exec("+s+")", 160)
		}
	case "JQ":
		filter := strArg(args, "filter")
		path := strArg(args, "path")
		if filter != "" && path != "" {
			return truncateRunes(filter+"  "+path, 160)
		}
		if filter != "" {
			return truncateRunes(filter, 120)
		}
	case "YQ":
		filter := strArg(args, "filter")
		path := strArg(args, "path")
		if filter != "" && path != "" {
			return truncateRunes(filter+"  "+path, 160)
		}
		if filter != "" {
			return truncateRunes(filter, 120)
		}
	case "Sed":
		expr := strArg(args, "expression")
		path := strArg(args, "path")
		if expr != "" && path != "" {
			return truncateRunes(expr+"  "+path, 160)
		}
		if expr != "" {
			return truncateRunes(expr, 120)
		}
	case "Awk":
		prog := strArg(args, "program")
		path := strArg(args, "path")
		if prog != "" && path != "" {
			return truncateRunes(prog+"  "+path, 160)
		}
		if prog != "" {
			return truncateRunes(prog, 120)
		}
	case "Cut":
		fields := strArg(args, "fields")
		delim := strArg(args, "delimiter")
		path := strArg(args, "path")
		if fields != "" {
			s := fields
			if delim != "" {
				s += " -d " + delim
			}
			if path != "" {
				s += "  " + path
			}
			return truncateRunes(s, 160)
		}
	}

	keyOrder := map[string][]string{
		"Bash":      {"command", "cmd"},
		"Read":      {"file_path", "path", "file"},
		"Write":     {"file_path", "path"},
		"Edit":      {"file_path", "path"},
		"Grep":      {"pattern", "query"},
		"Glob":      {"pattern", "query"},
		"Outline":   {"file_path", "path"},
		"Symbol":    {"name"},
		"WebSearch": {"query", "q"},
		"WebFetch":  {"url"},
		"Git":       {"command"},
		"Tr":        {"set1"},
		"Sort":      {"path", "input"},
		"Uniq":      {"path", "input"},
		"WC":        {"path", "input"},
		"Paste":     {"path", "input"},
		"Join":      {"a"},
		"Find":      {"name", "path"},
		"Cat":       {"path"},
		"Head":      {"path"},
		"Tail":      {"path"},
		"LS":        {"path"},
		"File":      {"path"},
		"Strings":   {"path"},
		"Diff":      {"a"},
		"Cmp":       {"a"},
		"Echo":      {"text"},
	}

	keys := keyOrder[name]
	if len(keys) == 0 {
		keys = []string{"command", "path", "file_path", "pattern", "filter", "query", "url"}
	}
	for _, k := range keys {
		if s := strArg(args, k); s != "" {
			return truncateRunes(s, 120)
		}
	}
	for _, v := range args {
		if s, ok := v.(string); ok && s != "" {
			return truncateRunes(s, 120)
		}
	}
	return ""
}

// strArg returns the string value for the given key.
func strArg(args map[string]any, key string) string {
	if v, ok := args[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// firstStrArg returns the first present string value among the given keys.
func firstStrArg(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strArg(args, k); s != "" {
			return s
		}
	}
	return ""
}

// vendorToolColors maps cloud/SaaS tools to their vendor colour for the tool
// row header. Purely cosmetic: it orients the user, nothing downstream reads
// it. Local native tools fall through to the standard tool colour.
var vendorToolColors = map[string]lipgloss.TerminalColor{
	"AWS":         lipgloss.Color("#FF9900"),
	"GH":          lipgloss.Color("#8957E5"),
	"Glab":        lipgloss.Color("#FC6D26"),
	"Tea":         lipgloss.Color("#609926"),
	"AZ":          lipgloss.Color("#0078D4"),
	"GCloud":      lipgloss.Color("#4285F4"),
	"Kubectl":     lipgloss.Color("#326CE5"),
	"Terraform":   lipgloss.Color("#7B42BC"),
	"Pulumi":      lipgloss.Color("#8A3391"),
	"Heroku":      lipgloss.Color("#79589F"),
	"Fly":         lipgloss.Color("#8B5CF6"),
	"Netlify":     lipgloss.Color("#00C7B7"),
	"Doctl":       lipgloss.Color("#0080FF"),
	"Stripe":      lipgloss.Color("#635BFF"),
	"OnePassword": lipgloss.Color("#0085FF"),
	"Bitwarden":   lipgloss.Color("#175DDC"),
	"CF":          lipgloss.Color("#F38020"),
}

// toolNameStyle returns the style for a tool row's name: the vendor colour for
// a known cloud/SaaS tool, and body text for everything else. Routine tool
// activity is quiet (docs/tui-design.md): amber is for what needs the user.
func toolNameStyle(name string) lipgloss.Style {
	if c, ok := vendorToolColors[name]; ok {
		return lipgloss.NewStyle().Foreground(c)
	}
	return TextStyle
}

// toolHead renders a tool row's `⌁ Name` lead: the glyph in ColorLow and the
// name in its tool style, or both in the danger colour on a failed row so a
// failure is the one row that stands out.
func toolHead(name string, failed bool) string {
	if failed {
		return DangerStyle.Render("⌁ ") + lipgloss.NewStyle().Foreground(ColorCream).Render(name)
	}
	return LowStyle.Render("⌁ ") + toolNameStyle(name).Render(name)
}

// nativeToolNames is the set of first-class native tools (local + cloud). A
// native tool gets the standard tool colour even when it has no vendor colour.
var nativeToolNames = map[string]bool{
	"Cat": true, "Head": true, "Tail": true, "LS": true, "Find": true,
	"Git": true, "JQ": true, "YQ": true, "Sed": true, "Awk": true,
	"Cut": true, "Sort": true, "Uniq": true, "WC": true, "Tr": true,
	"Paste": true, "Join": true, "Echo": true, "Date": true, "Pwd": true,
	"Env": true, "Diff": true, "Cmp": true, "File": true, "Strings": true,
	"AWS": true, "GH": true, "Glab": true, "Tea": true, "AZ": true, "GCloud": true,
	"Kubectl": true, "Terraform": true, "Pulumi": true, "Heroku": true,
	"Fly": true, "Vercel": true, "Netlify": true, "Doctl": true,
	"Stripe": true, "OnePassword": true, "Bitwarden": true, "CF": true,
}

func isNativeTool(name string) bool { return nativeToolNames[name] }

// subagentLabel renders a human-facing gutter label from a subagent ID. The
// ID prefix encodes the kind: e→explore, g→survey, c→clarify, bg:→background.
func subagentLabel(id string) string {
	switch {
	case strings.HasPrefix(id, "bg:"):
		return strings.TrimPrefix(id, "bg:")
	case strings.HasPrefix(id, "e"):
		return "explore " + strings.TrimPrefix(id, "e")
	case strings.HasPrefix(id, "g"):
		return "survey " + strings.TrimPrefix(id, "g")
	case strings.HasPrefix(id, "c"):
		return "clarify " + strings.TrimPrefix(id, "c")
	default:
		return id
	}
}

// toolResultIsError reports whether a tool result represents a failure that
// should be highlighted in red. Bash non-zero exits are detected by the
// "exit status" marker in their output; all "tool result withheld" strings
// indicate the tool did not return useful data.
func toolResultIsError(name, content string) bool {
	if strings.HasPrefix(content, "tool result withheld:") {
		return true
	}
	if name == "Bash" && strings.Contains(content, "exit status") {
		return true
	}
	return false
}

func statusStyle(status string) lipgloss.Style {
	switch {
	case strings.Contains(status, "✓"), strings.Contains(status, "ok"):
		return AccentStyle
	case strings.Contains(status, "✗"), strings.Contains(status, "denied"),
		strings.Contains(status, "error"), strings.Contains(status, "withheld"):
		return DangerStyle
	default:
		return MutedStyle
	}
}

// truncateLine clips a styled line whose plain-text twin is `plain`.
func truncateLine(styled, plain string, width int) string {
	if width < 1 || visibleLen(plain) <= width {
		return styled
	}
	return lipgloss.NewStyle().MaxWidth(width).Render(styled)
}

// voiceRawHint is the title-bar hint that a dictated turn has a raw
// transcript behind it.
func voiceRawHint(meta string) string {
	if meta == "" {
		return "ctrl+o raw"
	}
	return " · ctrl+o raw"
}
