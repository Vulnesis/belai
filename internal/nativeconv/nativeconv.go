// Package nativeconv turns one harness's session into another's
// (docs/harness-sessions.md, "Migrating to another harness"). Read takes a
// nativeport export and returns the conversation as the harness itself would
// replay it: the active branch, from its latest compaction. The writers make a
// new session of it, under a new id; the source is never changed.
//
// What another harness cannot replay is said in text: a tool call and its
// result become labelled text, an image a placeholder. Hidden reasoning,
// account records and subagent transcripts are left out.
//
// Session text is other models' and people's text. It is cleaned here and only
// ever written as message text.
package nativeconv

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/sanitize"
)

// Bounds on a converted history, in bytes of text.
const (
	// MaxResult and MaxCall cap one tool result and one call's arguments.
	MaxResult = 8 << 10
	MaxCall   = 4 << 10
	// MaxHistory is what the whole history may take, about 120k tokens: it
	// leaves room to go on in a 200k context.
	MaxHistory = 480 << 10
)

// Refusals.
var (
	ErrEmpty    = errors.New("that session holds no messages to carry over")
	ErrTooLarge = errors.New("that session's messages are too long to carry over in full; use a summary handoff instead")
)

type blockKind int

const (
	blockText blockKind = iota
	blockCall
	blockResult
	blockSummary
)

type block struct {
	kind blockKind
	// name is the tool of a call or a result.
	name, text string
}

type turn struct {
	role   string // user or assistant
	at     time.Time
	blocks []block
}

// Conversation is a session in no harness's format.
type Conversation struct {
	// Harness is the source harness's id, NativeID its session there.
	Harness, NativeID string
	Title             string
	turns             []turn
}

// Message is one converted message.
type Message struct {
	Role, Text string
	At         time.Time
}

// Read reads an exported session.
func Read(p nativeport.Payload) (Conversation, error) {
	c := Conversation{Harness: p.Harness, NativeID: p.NativeID, Title: sanitize.Line(p.Title, 120)}
	var b builder
	switch p.Format {
	case "jsonl-claude", "jsonl-codex", "jsonl-pi":
		if len(p.Files) != 1 {
			return c, errors.New("the session has no transcript file")
		}
		switch data := p.Files[0].Data; p.Format {
		case "jsonl-claude":
			readClaude(data, &b)
		case "jsonl-codex":
			readCodex(data, &b)
		default:
			readPi(data, &b)
		}
	case "sqlite-goose":
		readGoose(p, &b)
	case "sqlite-opencode":
		readOpenCode(p, &b)
	default:
		return c, errors.New("belai does not convert this harness's sessions")
	}
	if c.turns = b.turns; len(c.turns) == 0 {
		return c, ErrEmpty
	}
	return c, nil
}

// builder collects blocks into turns: what one side said in a row is one turn.
type builder struct {
	turns []turn
	// names are the tools of the calls seen, by call id.
	names map[string]string
}

func (b *builder) add(role string, at time.Time, bl block) {
	if bl.text = strings.TrimSpace(sanitize.Text(bl.text)); bl.text == "" && bl.kind != blockCall && bl.kind != blockResult {
		return
	}
	if n := len(b.turns); n > 0 && b.turns[n-1].role == role {
		b.turns[n-1].blocks = append(b.turns[n-1].blocks, bl)
		return
	}
	b.turns = append(b.turns, turn{role: role, at: at, blocks: []block{bl}})
}

func (b *builder) text(role string, at time.Time, s string) {
	b.add(role, at, block{kind: blockText, text: s})
}

func (b *builder) summary(at time.Time, s string) {
	b.add("user", at, block{kind: blockSummary, text: s})
}

func (b *builder) call(at time.Time, id, name string, args string) {
	name = sanitize.Line(name, 80)
	if b.names == nil {
		b.names = map[string]string{}
	}
	if id != "" {
		b.names[id] = name
	}
	b.add("assistant", at, block{kind: blockCall, name: name, text: clip(args, MaxCall)})
}

func (b *builder) result(at time.Time, id, name, out string) {
	if n := b.names[id]; n != "" {
		name = n
	}
	b.add("assistant", at, block{kind: blockResult, name: sanitize.Line(name, 80), text: clip(out, MaxResult)})
}

// clip cuts s to at most max bytes on a rune boundary, and says so.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return fmt.Sprintf("%s\n[truncated: %d more bytes]", s[:cut], len(s)-cut)
}

func (bl block) render() string {
	label := func(what string) string {
		if bl.name != "" {
			what += ": " + bl.name
		}
		return strings.TrimRight("["+what+"]\n"+bl.text, "\n")
	}
	switch bl.kind {
	case blockCall:
		return label("Tool call")
	case blockResult:
		return label("Tool result")
	case blockSummary:
		return "[Summary of the conversation before this point]\n" + bl.text
	}
	return bl.text
}

func (t turn) render() string {
	parts := make([]string, len(t.blocks))
	for i, b := range t.blocks {
		parts[i] = b.render()
	}
	return strings.Join(parts, "\n\n")
}

// resultDropped stands for a tool result left out to fit.
const resultDropped = "[left out to fit]"

// History is the conversation as messages another harness can replay: the
// first is the user's and says where the rest came from. A history over
// MaxHistory loses its oldest tool results first (dropped counts them); one
// that is still over is ErrTooLarge.
func (c Conversation) History(from string) (msgs []Message, dropped int, err error) {
	return c.history(from, MaxHistory)
}

func (c Conversation) history(from string, max int) (msgs []Message, dropped int, err error) {
	total := 0
	for _, t := range c.turns {
		total += len(t.render())
	}
	for _, t := range c.turns {
		bs := append([]block(nil), t.blocks...)
		for i := range bs {
			if save := len(bs[i].text) - len(resultDropped); total > max && bs[i].kind == blockResult && save > 0 {
				bs[i].text = resultDropped
				total -= save
				dropped++
			}
		}
		msgs = append(msgs, Message{Role: t.role, Text: turn{blocks: bs}.render(), At: t.at})
	}
	if total > max {
		return nil, dropped, ErrTooLarge
	}
	note := "[This conversation was moved here from " + from + ". Its earlier tool calls and results are shown as text; call your own tools as usual.]"
	if msgs[0].Role == "user" {
		msgs[0].Text += "\n\n" + note
	} else {
		msgs = append([]Message{{Role: "user", Text: note, At: msgs[0].At}}, msgs...)
	}
	return msgs, dropped, nil
}

// ---- JSON helpers -----------------------------------------------------------

type raw = json.RawMessage

func str(r raw) string {
	var s string
	_ = json.Unmarshal(r, &s)
	return s
}

const imageGone = "[image not carried over]"

// flatten is the text of a message's or a tool result's content: a string, or
// a list of blocks of which the text is kept and an image or a file named.
func flatten(r raw) string {
	var s string
	if json.Unmarshal(r, &s) == nil {
		return s
	}
	var blocks []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Content raw    `json:"content"`
	}
	if json.Unmarshal(r, &blocks) != nil {
		return ""
	}
	var out []string
	for _, b := range blocks {
		switch b.Type {
		case "text", "input_text", "output_text":
			if b.Text != "" {
				out = append(out, b.Text)
			}
		case "image", "input_image", "image_url":
			out = append(out, imageGone)
		case "file", "document", "input_file":
			out = append(out, "[file not carried over]")
		}
	}
	return strings.Join(out, "\n")
}

// compact is a JSON value on one line ("" for none).
func compact(r raw) string {
	if len(r) == 0 || string(r) == "null" {
		return ""
	}
	if s := str(r); s != "" {
		return s
	}
	var v any
	if json.Unmarshal(r, &v) != nil {
		return ""
	}
	return string(encode(v))
}

// encode is v as JSON without HTML escapes.
func encode(v any) []byte {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	return []byte(strings.TrimRight(b.String(), "\n"))
}

// lines calls fn with each JSON line of a transcript; a line that is not JSON
// (a torn last one) is passed over.
func lines[T any](data []byte, fn func(T)) {
	for _, l := range strings.Split(string(data), "\n") {
		var v T
		if strings.TrimSpace(l) != "" && json.Unmarshal([]byte(l), &v) == nil {
			fn(v)
		}
	}
}

func stamp(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func millis(n int64) time.Time {
	switch {
	case n <= 0:
		return time.Time{}
	case n < 1e11: // seconds
		return time.Unix(n, 0)
	}
	return time.UnixMilli(n)
}
