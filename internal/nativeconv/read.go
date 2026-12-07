package nativeconv

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/nativeport"
)

// ---- Claude Code ------------------------------------------------------------

type claudeLine struct {
	Type             string `json:"type"`
	UUID             string `json:"uuid"`
	ParentUUID       string `json:"parentUuid"`
	IsSidechain      bool   `json:"isSidechain"`
	IsMeta           bool   `json:"isMeta"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	IsAPIError       bool   `json:"isApiErrorMessage"`
	Timestamp        string `json:"timestamp"`
	Message          struct {
		ID      string `json:"id"`
		Content raw    `json:"content"`
	} `json:"message"`
	CompactMetadata struct {
		PreservedSegment struct {
			HeadUUID string `json:"headUuid"`
			TailUUID string `json:"tailUuid"`
		} `json:"preservedSegment"`
	} `json:"compactMetadata"`
}

type claudeBlock struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Input     raw    `json:"input"`
	ToolUseID string `json:"tool_use_id"`
	Content   raw    `json:"content"`
}

func (l claudeLine) blocks() []claudeBlock {
	var s string
	if json.Unmarshal(l.Message.Content, &s) == nil {
		return []claudeBlock{{Type: "text", Text: s}}
	}
	var bs []claudeBlock
	_ = json.Unmarshal(l.Message.Content, &bs)
	return bs
}

var reminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// readClaude follows parentUuid from the last message. A compaction starts a
// new root, so the walk ends there by itself.
func readClaude(data []byte, b *builder) {
	var all []claudeLine
	at := map[string]int{}
	leaf := -1
	lines(data, func(l claudeLine) {
		if l.IsSidechain {
			return
		}
		if l.UUID != "" {
			at[l.UUID] = len(all)
			if l.Type == "user" || l.Type == "assistant" {
				leaf = len(all)
			}
		}
		all = append(all, l)
	})
	on := make([]bool, len(all))
	if leaf < 0 { // no ids: the file is the conversation
		for i := range on {
			on[i] = true
		}
	}
	// walk marks i and its parents, up to head when one is given.
	walk := func(i int, head string) {
		for ok := true; ok && i >= 0 && !on[i]; {
			on[i] = true
			if all[i].UUID == head {
				return
			}
			i, ok = at[all[i].ParentUUID]
		}
	}
	walk(leaf, "")
	// Messages a compaction kept stay where they were written, before it.
	for i, l := range all {
		if s := l.CompactMetadata.PreservedSegment; on[i] && s.HeadUUID != "" {
			if tail, ok := at[s.TailUUID]; ok {
				walk(tail, s.HeadUUID)
			}
		}
	}
	// One reply is a line per block, and each parallel call's result hangs off
	// its own line: take the whole reply, then every result of its calls.
	replies, calls := map[string]bool{}, map[string]bool{}
	for i, l := range all {
		if on[i] && l.Type == "assistant" && l.Message.ID != "" {
			replies[l.Message.ID] = true
		}
	}
	for i, l := range all {
		if l.Type != "assistant" {
			continue
		}
		if replies[l.Message.ID] {
			on[i] = true
		}
		if on[i] {
			for _, bl := range l.blocks() {
				if bl.Type == "tool_use" {
					calls[bl.ID] = true
				}
			}
		}
	}
	var path []claudeLine
	for i, l := range all {
		if !on[i] && l.Type == "user" {
			on[i] = slices.ContainsFunc(l.blocks(), func(bl claudeBlock) bool { return bl.Type == "tool_result" && calls[bl.ToolUseID] })
		}
		if on[i] && (l.Type == "user" || l.Type == "assistant") && !l.IsMeta && !l.IsAPIError {
			path = append(path, l)
		}
	}
	sort.SliceStable(path, func(i, j int) bool { return path[i].IsCompactSummary && !path[j].IsCompactSummary })
	for _, l := range path {
		when := stamp(l.Timestamp)
		for _, bl := range l.blocks() {
			switch bl.Type {
			case "text":
				if l.IsCompactSummary {
					b.summary(when, bl.Text)
				} else {
					b.text(l.Type, when, reminder.ReplaceAllString(bl.Text, ""))
				}
			case "image":
				b.text(l.Type, when, imageGone)
			case "document":
				b.text(l.Type, when, "[file not carried over]")
			case "tool_use", "server_tool_use":
				b.call(when, bl.ID, bl.Name, compact(bl.Input))
			case "tool_result":
				b.result(when, bl.ToolUseID, "", reminder.ReplaceAllString(flatten(bl.Content), ""))
			}
		}
	}
}

// ---- Codex ------------------------------------------------------------------

type codexItem struct {
	Type      string `json:"type"`
	Role      string `json:"role"`
	Content   raw    `json:"content"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Input     raw    `json:"input"`
	Action    raw    `json:"action"`
	CallID    string `json:"call_id"`
	Output    raw    `json:"output"`
	// A compacted line.
	Message            string      `json:"message"`
	ReplacementHistory []codexItem `json:"replacement_history"`
	// A thread_rolled_back event.
	NumTurns int `json:"num_turns"`

	at time.Time
}

// codexContext is text Codex itself puts in a user message.
func codexContext(s string) bool {
	s = strings.TrimSpace(s)
	for _, p := range []string{"<environment_context>", "<user_instructions>", "# AGENTS.md instructions", "<INSTRUCTIONS>", "<skill>", "<permissions instructions>", "<turn_aborted>"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// prompt is a message a person sent.
func (i codexItem) prompt() bool {
	return i.Type == "message" && i.Role == "user" && !codexContext(flatten(i.Content))
}

// readCodex replays the rollout: a compaction replaces what came before it, a
// rollback drops the last turns. A compaction only its provider can read is
// passed over, and the messages before it are kept.
func readCodex(data []byte, b *builder) {
	var items []codexItem
	lines(data, func(l struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   raw    `json:"payload"`
	}) {
		var it codexItem
		if json.Unmarshal(l.Payload, &it) != nil {
			return
		}
		it.at = stamp(l.Timestamp)
		switch {
		case l.Type == "response_item":
			items = append(items, it)
		case l.Type == "compacted":
			next := it.ReplacementHistory
			if slices.ContainsFunc(next, func(i codexItem) bool {
				return strings.HasPrefix(i.Type, "compaction") || i.Type == "context_compaction"
			}) {
				return
			}
			if len(next) == 0 {
				if strings.TrimSpace(it.Message) == "" {
					return
				}
				next = []codexItem{{Type: "belai_summary", Message: it.Message}}
			}
			items = nil
			for _, n := range next {
				n.at = it.at
				items = append(items, n)
			}
		case l.Type == "event_msg" && it.Type == "thread_rolled_back":
			for n := it.NumTurns; n > 0; n-- {
				i := len(items) - 1
				for i >= 0 && !items[i].prompt() {
					i--
				}
				if i < 0 {
					break
				}
				items = items[:i]
			}
		}
	})
	for _, it := range items {
		switch it.Type {
		case "belai_summary":
			b.summary(it.at, it.Message)
		case "message":
			if it.Role == "assistant" || it.prompt() {
				b.text(it.Role, it.at, flatten(it.Content))
			}
		case "function_call":
			b.call(it.at, it.CallID, it.Name, it.Arguments)
		case "custom_tool_call":
			b.call(it.at, it.CallID, it.Name, compact(it.Input))
		case "local_shell_call":
			b.call(it.at, it.CallID, "shell", compact(it.Action))
		case "web_search_call":
			b.call(it.at, "", "web_search", compact(it.Action))
		case "function_call_output", "custom_tool_call_output":
			b.result(it.at, it.CallID, "", codexOutput(it.Output))
		}
	}
}

// codexOutput is a tool's output: text, blocks, or either in an envelope.
func codexOutput(r raw) string {
	s := flatten(r)
	inner := []byte(r)
	if s != "" {
		inner = []byte(s)
	}
	var env struct {
		Output  *string `json:"output"`
		Content raw     `json:"content"`
	}
	if json.Unmarshal(inner, &env) == nil {
		if env.Output != nil {
			return *env.Output
		}
		if t := flatten(env.Content); t != "" {
			return t
		}
	}
	return s
}

// ---- pi ---------------------------------------------------------------------

type piEntry struct {
	Type      string  `json:"type"`
	ID        string  `json:"id"`
	ParentID  *string `json:"parentId"`
	Timestamp string  `json:"timestamp"`
	Message   struct {
		Role       string `json:"role"`
		Content    raw    `json:"content"`
		ToolCallID string `json:"toolCallId"`
		ToolName   string `json:"toolName"`
		// A command the person ran themselves.
		Command string `json:"command"`
		Output  string `json:"output"`
		Exclude bool   `json:"excludeFromContext"`
	} `json:"message"`
	Content     raw    `json:"content"` // custom_message
	Summary     string `json:"summary"`
	FirstKept   string `json:"firstKeptEntryId"`
	TargetID    string `json:"targetId"`
	Replacement raw    `json:"replacement"`
}

// readPi rebuilds the context as pi's session format says: the path from the
// last entry to its root, the latest compaction's summary, then the entries it
// kept and those after it.
func readPi(data []byte, b *builder) {
	var all []piEntry
	at := map[string]int{}
	tree := false
	lines(data, func(e piEntry) {
		if e.Type == "session" {
			return
		}
		tree = tree || e.ParentID != nil
		at[e.ID] = len(all)
		all = append(all, e)
	})
	path := all
	if tree {
		path = nil
		seen := map[int]bool{}
		for i := len(all) - 1; i >= 0 && !seen[i]; {
			seen[i] = true
			path = append(path, all[i])
			if all[i].ParentID == nil {
				break
			}
			next, ok := at[*all[i].ParentID]
			if !ok {
				break
			}
			i = next
		}
		slices.Reverse(path)
	}
	edits := map[string]raw{}
	last := -1
	for i, e := range path {
		switch e.Type {
		case "context_edit":
			edits[e.TargetID] = e.Replacement
		case "compaction":
			last = i
		}
	}
	if last >= 0 {
		c := path[last]
		b.summary(stamp(c.Timestamp), c.Summary)
		kept := slices.IndexFunc(path[:last], func(e piEntry) bool { return e.ID == c.FirstKept })
		next := slices.Clone(path[last+1:])
		if kept >= 0 {
			next = append(slices.Clone(path[kept:last]), next...)
		}
		path = next
	}
	for _, e := range path {
		when := stamp(e.Timestamp)
		if r, ok := edits[e.ID]; ok {
			if len(r) == 0 || string(r) == "null" {
				continue
			}
			e.Message.Content, e.Content = r, r
		}
		switch e.Type {
		case "branch_summary":
			b.summary(when, e.Summary)
		case "custom_message":
			b.text("user", when, flatten(e.Content))
		case "message":
			piMessage(e, when, b)
		}
	}
}

func piMessage(e piEntry, when time.Time, b *builder) {
	m := e.Message
	switch m.Role {
	case "user":
		b.text("user", when, flatten(m.Content))
	case "toolResult":
		b.result(when, m.ToolCallID, m.ToolName, flatten(m.Content))
	case "bashExecution":
		if !m.Exclude {
			b.text("user", when, "[I ran: "+clip(m.Command, MaxCall)+"]\n"+clip(m.Output, MaxResult))
		}
	case "assistant":
		var blocks []struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			ID        string `json:"id"`
			Name      string `json:"name"`
			Arguments raw    `json:"arguments"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			b.text("assistant", when, flatten(m.Content))
			return
		}
		for _, bl := range blocks {
			switch bl.Type {
			case "text":
				b.text("assistant", when, bl.Text)
			case "toolCall":
				b.call(when, bl.ID, bl.Name, compact(bl.Arguments))
			}
		}
	}
}

// ---- goose ------------------------------------------------------------------

func rows(p nativeport.Payload, table string) []map[string]raw {
	for _, t := range p.Tables {
		if t.Name == table {
			return slices.Clone(t.Rows)
		}
	}
	return nil
}

func num(r raw) int64 {
	var n float64
	_ = json.Unmarshal(r, &n)
	return int64(n)
}

// readGoose reads the messages goose still shows its model: a compaction marks
// the ones it replaced as not visible to it.
func readGoose(p nativeport.Payload, b *builder) {
	ms := rows(p, "messages")
	sort.SliceStable(ms, func(i, j int) bool { return num(ms[i]["id"]) < num(ms[j]["id"]) })
	for _, m := range ms {
		var meta struct {
			AgentVisible *bool `json:"agentVisible"`
		}
		_ = json.Unmarshal([]byte(str(m["metadata_json"])), &meta)
		role := str(m["role"])
		if meta.AgentVisible != nil && !*meta.AgentVisible || role != "user" && role != "assistant" {
			continue
		}
		when := millis(num(m["created_timestamp"]))
		var blocks []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			ID       string `json:"id"`
			ToolCall struct {
				Value struct {
					Name      string `json:"name"`
					Arguments raw    `json:"arguments"`
				} `json:"value"`
			} `json:"toolCall"`
			ToolResult struct {
				Value   raw    `json:"value"`
				Error   string `json:"error"`
				Content raw    `json:"content"`
			} `json:"toolResult"`
		}
		if json.Unmarshal([]byte(str(m["content_json"])), &blocks) != nil {
			continue
		}
		for _, bl := range blocks {
			switch bl.Type {
			case "text":
				b.text(role, when, bl.Text)
			case "image":
				b.text(role, when, imageGone)
			case "toolRequest":
				b.call(when, bl.ID, bl.ToolCall.Value.Name, compact(bl.ToolCall.Value.Arguments))
			case "toolResponse":
				out := flatten(bl.ToolResult.Value)
				if out == "" {
					var v struct {
						Content raw `json:"content"`
					}
					_ = json.Unmarshal(bl.ToolResult.Value, &v)
					out = flatten(v.Content)
				}
				if out == "" {
					out = flatten(bl.ToolResult.Content)
				}
				if bl.ToolResult.Error != "" {
					out = "error: " + bl.ToolResult.Error
				}
				b.result(when, bl.ID, "", out)
			}
		}
	}
}

// ---- opencode ---------------------------------------------------------------

type openPart struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	Ignored   bool   `json:"ignored"`
	Synthetic bool   `json:"synthetic"`
	// A tool call: opencode 1 says tool and callID, opencode 2 name and id.
	Tool   string `json:"tool"`
	Name   string `json:"name"`
	CallID string `json:"callID"`
	ID     string `json:"id"`
	State  struct {
		Status  string `json:"status"`
		Input   raw    `json:"input"`
		Output  string `json:"output"`
		Content raw    `json:"content"`
		Error   raw    `json:"error"`
	} `json:"state"`
}

func (o openPart) add(role string, when time.Time, b *builder) {
	switch o.Type {
	case "text":
		if !o.Ignored {
			b.text(role, when, o.Text)
		}
	case "file":
		b.text(role, when, "[file not carried over]")
	case "tool":
		name, id := o.Tool+o.Name, o.CallID
		if id == "" {
			id = o.ID
		}
		b.call(when, id, name, compact(o.State.Input))
		out := o.State.Output
		if out == "" {
			out = flatten(o.State.Content)
		}
		switch o.State.Status {
		case "completed":
			b.result(when, id, name, out)
		case "error":
			why := str(o.State.Error)
			if why == "" {
				var e struct {
					Message string `json:"message"`
				}
				_ = json.Unmarshal(o.State.Error, &e)
				why = e.Message
			}
			b.result(when, id, name, strings.TrimSpace("error: "+why+"\n"+out))
		}
	}
}

func readOpenCode(p nativeport.Payload, b *builder) {
	if len(rows(p, "session_v2")) > 0 {
		readOpenCode2(p, b)
		return
	}
	var revert struct {
		MessageID string `json:"messageID"`
	}
	if s := rows(p, "session"); len(s) == 1 {
		_ = json.Unmarshal([]byte(str(s[0]["revert"])), &revert)
	}
	type message struct {
		Role    string `json:"role"`
		Summary raw    `json:"summary"`

		id    string
		at    int64
		parts []openPart
	}
	var ms []*message
	byID := map[string]*message{}
	for _, r := range rows(p, "message") {
		m := &message{id: str(r["id"]), at: num(r["time_created"])}
		_ = json.Unmarshal([]byte(str(r["data"])), m)
		ms = append(ms, m)
		byID[m.id] = m
	}
	sort.SliceStable(ms, func(i, j int) bool {
		if ms[i].at != ms[j].at {
			return ms[i].at < ms[j].at
		}
		return ms[i].id < ms[j].id
	})
	ps := rows(p, "part")
	sort.SliceStable(ps, func(i, j int) bool { return str(ps[i]["id"]) < str(ps[j]["id"]) })
	for _, r := range ps {
		var o openPart
		if m := byID[str(r["message_id"])]; m != nil && json.Unmarshal([]byte(str(r["data"])), &o) == nil {
			m.parts = append(m.parts, o)
		}
	}
	// An undone message and what followed it are out until they are redone.
	if i := slices.IndexFunc(ms, func(m *message) bool { return m.id == revert.MessageID }); i >= 0 {
		ms = ms[:i]
	}
	// A compaction is a reply marked as a summary: start at the last.
	for i := len(ms) - 1; i >= 0; i-- {
		if ms[i].Role == "assistant" && string(ms[i].Summary) == "true" {
			var text []string
			for _, o := range ms[i].parts {
				if o.Type == "text" {
					text = append(text, o.Text)
				}
			}
			if len(text) > 0 {
				b.summary(millis(ms[i].at), strings.Join(text, "\n"))
				ms = ms[i+1:]
				break
			}
		}
	}
	for _, m := range ms {
		if m.Role == "user" || m.Role == "assistant" {
			for _, o := range m.parts {
				o.add(m.Role, millis(m.at), b)
			}
		}
	}
}

func readOpenCode2(p nativeport.Payload, b *builder) {
	ms := rows(p, "session_message")
	sort.SliceStable(ms, func(i, j int) bool { return num(ms[i]["seq"]) < num(ms[j]["seq"]) })
	ps := rows(p, "session_part")
	sort.SliceStable(ps, func(i, j int) bool { return num(ps[i]["ordinal"]) < num(ps[j]["ordinal"]) })
	parts := map[string][]openPart{}
	for _, r := range ps {
		var o openPart
		if id := str(r["message_id"]); json.Unmarshal([]byte(str(r["data"])), &o) == nil {
			parts[id] = append(parts[id], o)
		}
	}
	type message struct {
		Text    string `json:"text"`
		Files   []raw  `json:"files"`
		Status  string `json:"status"`
		Summary string `json:"summary"`
		Command string `json:"command"`
		Output  raw    `json:"output"`
	}
	read := func(r map[string]raw) (m message) {
		_ = json.Unmarshal([]byte(str(r["data"])), &m)
		return m
	}
	for i := len(ms) - 1; i >= 0; i-- {
		if m := read(ms[i]); str(ms[i]["type"]) == "compaction" && m.Status == "completed" {
			b.summary(millis(num(ms[i]["time_created"])), m.Summary)
			ms = ms[i+1:]
			break
		}
	}
	for _, r := range ms {
		m, when := read(r), millis(num(r["time_created"]))
		switch str(r["type"]) {
		case "user":
			b.text("user", when, m.Text)
			for range m.Files {
				b.text("user", when, "[file not carried over]")
			}
		case "synthetic", "skill":
			b.text("user", when, m.Text)
		case "shell":
			out := flatten(m.Output)
			if out == "" {
				var o struct {
					Output string `json:"output"`
				}
				_ = json.Unmarshal(m.Output, &o)
				out = o.Output
			}
			b.text("user", when, "[I ran: "+clip(m.Command, MaxCall)+"]\n"+clip(out, MaxResult))
		case "assistant":
			for _, o := range parts[str(r["id"])] {
				o.add("assistant", when, b)
			}
		}
	}
}
