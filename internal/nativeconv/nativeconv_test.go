package nativeconv

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vulnesis/belai/internal/nativeport"
)

var now = time.Date(2026, 12, 7, 1, 2, 3, 0, time.UTC)

func file(format, data string) nativeport.Payload {
	return nativeport.Payload{Format: format, Harness: format, NativeID: "s1", Title: "T", Files: []nativeport.File{{Name: "x.jsonl", Data: []byte(data)}}}
}

// row is a SQLite row as sqlite3 -json gives it.
func row(kv ...any) map[string]raw {
	r := map[string]raw{}
	for i := 0; i < len(kv); i += 2 {
		b, _ := json.Marshal(kv[i+1])
		r[kv[i].(string)] = b
	}
	return r
}

func tables(format string, ts ...nativeport.Table) nativeport.Payload {
	return nativeport.Payload{Format: format, Harness: format, NativeID: "s1", Title: "T", Tables: ts}
}

// The same small conversation in every source format: a request, two parallel
// calls with their results, hidden reasoning, and the answer.
var sources = map[string]nativeport.Payload{
	"claude": file("jsonl-claude", `{"type":"user","uuid":"u1","parentUuid":null,"timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"list it<system-reminder>hidden</system-reminder>"}}
{"type":"user","uuid":"m1","parentUuid":"u1","isMeta":true,"message":{"role":"user","content":"hidden"}}
{"type":"assistant","uuid":"a0","parentUuid":"m1","message":{"id":"r1","role":"assistant","content":[{"type":"thinking","thinking":"hidden"}]}}
{"type":"assistant","uuid":"a1","parentUuid":"a0","message":{"id":"r1","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"ls","input":{"p":"a"}}]}}
{"type":"assistant","uuid":"a2","parentUuid":"a1","message":{"id":"r1","role":"assistant","content":[{"type":"tool_use","id":"t2","name":"cat","input":{"p":"b"}}]}}
{"type":"user","uuid":"r1","parentUuid":"a1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"OUT-A"}]}}
{"type":"user","uuid":"r2","parentUuid":"a2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":[{"type":"text","text":"OUT-B"}]}]}}
{"type":"assistant","uuid":"s1","parentUuid":"r2","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"hidden"}]}}
{"type":"assistant","uuid":"a3","parentUuid":"r2","message":{"id":"r2","role":"assistant","content":[{"type":"text","text":"done"}]}}
{"type":"user","uuid":"torn`),
	"codex": file("jsonl-codex", `{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"s1","cwd":"/w"}}
{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"hidden"}]}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>hidden</environment_context>"}]}}
{"timestamp":"2026-12-01T10:00:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"list it"}]}}
{"type":"event_msg","payload":{"type":"user_message","message":"list it"}}
{"type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"hidden"}],"encrypted_content":"hidden"}}
{"type":"response_item","payload":{"type":"function_call","name":"ls","arguments":"{\"p\":\"a\"}","call_id":"t1"}}
{"type":"response_item","payload":{"type":"custom_tool_call","name":"cat","input":"{\"p\":\"b\"}","call_id":"t2"}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"t1","output":"{\"output\":\"OUT-A\",\"metadata\":{}}"}}
{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"t2","output":[{"type":"input_text","text":"OUT-B"}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`),
	"pi": file("jsonl-pi", `{"type":"session","version":3,"id":"s1","cwd":"/w"}
{"type":"message","id":"0","parentId":null,"message":{"role":"system","content":"hidden"}}
{"type":"message","id":"1","parentId":"0","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"list it"}}
{"type":"message","id":"2","parentId":"1","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hidden"},{"type":"toolCall","id":"t1","name":"ls","arguments":{"p":"a"}},{"type":"toolCall","id":"t2","name":"cat","arguments":{"p":"b"}}]}}
{"type":"message","id":"3","parentId":"2","message":{"role":"toolResult","toolCallId":"t1","toolName":"ls","content":[{"type":"text","text":"OUT-A"}]}}
{"type":"message","id":"4","parentId":"3","message":{"role":"toolResult","toolCallId":"t2","toolName":"cat","content":[{"type":"text","text":"OUT-B"}]}}
{"type":"message","id":"5","parentId":"4","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`),
	"goose": tables("sqlite-goose", nativeport.Table{Name: "messages", Rows: []map[string]raw{
		row("id", 3, "role", "user", "content_json", `[{"type":"toolResponse","id":"t1","toolResult":{"status":"success","value":{"content":[{"type":"text","text":"OUT-A"}]}}},{"type":"toolResponse","id":"t2","toolResult":{"status":"success","value":[{"type":"text","text":"OUT-B"}]}}]`),
		row("id", 1, "role", "user", "content_json", `[{"type":"text","text":"list it"}]`, "created_timestamp", 1796119200),
		row("id", 2, "role", "assistant", "content_json", `[{"type":"thinking","thinking":"hidden"},{"type":"toolRequest","id":"t1","toolCall":{"status":"success","value":{"name":"ls","arguments":{"p":"a"}}}},{"type":"toolRequest","id":"t2","toolCall":{"status":"success","value":{"name":"cat","arguments":{"p":"b"}}}}]`),
		row("id", 4, "role", "assistant", "content_json", `[{"type":"text","text":"done"}]`, "metadata_json", `{"userVisible":true,"agentVisible":true}`),
	}}),
	"opencode": tables("sqlite-opencode",
		nativeport.Table{Name: "session", Rows: []map[string]raw{row("id", "s1", "revert", nil)}},
		nativeport.Table{Name: "message", Rows: []map[string]raw{
			row("id", "m2", "time_created", 1796119201000, "data", `{"role":"assistant"}`),
			row("id", "m1", "time_created", 1796119200000, "data", `{"role":"user","summary":{"title":"x"}}`)}},
		nativeport.Table{Name: "part", Rows: []map[string]raw{
			row("id", "p1", "message_id", "m1", "data", `{"type":"text","text":"list it"}`),
			row("id", "p2", "message_id", "m2", "data", `{"type":"reasoning","text":"hidden"}`),
			row("id", "p3", "message_id", "m2", "data", `{"type":"tool","tool":"ls","callID":"t1","state":{"status":"completed","input":{"p":"a"},"output":"OUT-A"}}`),
			row("id", "p4", "message_id", "m2", "data", `{"type":"tool","tool":"cat","callID":"t2","state":{"status":"completed","input":{"p":"b"},"output":"OUT-B"}}`),
			row("id", "p5", "message_id", "m2", "data", `{"type":"text","text":"done"}`)}}),
	"opencode2": tables("sqlite-opencode",
		nativeport.Table{Name: "session_v2", Rows: []map[string]raw{row("id", "s1")}},
		nativeport.Table{Name: "session_message", Rows: []map[string]raw{
			row("id", "m1", "seq", 4, "type", "user", "time_created", 1796119200000, "data", `{"text":"list it","files":[]}`),
			row("id", "m0", "seq", 2, "type", "system", "data", `{"text":"hidden"}`),
			row("id", "m2", "seq", 7, "type", "assistant", "data", `{"content":[]}`)}},
		nativeport.Table{Name: "session_part", Rows: []map[string]raw{
			row("message_id", "m2", "ordinal", 3, "data", `{"type":"text","text":"done"}`),
			row("message_id", "m2", "ordinal", 0, "data", `{"type":"reasoning","text":"hidden"}`),
			row("message_id", "m2", "ordinal", 1, "data", `{"type":"tool","id":"t1","name":"ls","state":{"status":"completed","input":{"p":"a"},"content":[{"type":"text","text":"OUT-A"}]}}`),
			row("message_id", "m2", "ordinal", 2, "data", `{"type":"tool","id":"t2","name":"cat","state":{"status":"completed","input":{"p":"b"},"content":[{"type":"text","text":"OUT-B"}]}}`)}}),
}

func history(t *testing.T, p nativeport.Payload) []Message {
	t.Helper()
	c, err := Read(p)
	if err != nil {
		t.Fatal(err)
	}
	ms, _, err := c.History("X")
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// all is a history as one string.
func all(ms []Message) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Role+": "+m.Text)
	}
	return strings.Join(out, "\n")
}

// Every source reads to the same two messages, and every target, read back,
// gives them again.
func TestEverySourceToEveryTarget(t *testing.T) {
	for name, p := range sources {
		t.Run(name, func(t *testing.T) {
			ms := history(t, p)
			if len(ms) != 2 || ms[0].Role != "user" || ms[1].Role != "assistant" {
				t.Fatalf("messages = %+v", ms)
			}
			if !strings.HasPrefix(ms[0].Text, "list it\n\n[This conversation was moved here from X.") {
				t.Errorf("first = %q", ms[0].Text)
			}
			if got := ms[0].At.UTC().Format(time.RFC3339); got != "2026-12-01T10:00:00Z" {
				t.Errorf("at = %s", got)
			}
			for _, s := range []string{"[Tool call: ls]\n{\"p\":\"a\"}", "[Tool call: cat]\n{\"p\":\"b\"}", "[Tool result: ls]\nOUT-A", "[Tool result: cat]\nOUT-B"} {
				if strings.Count(ms[1].Text, s) != 1 {
					t.Errorf("%q not once in %q", s, ms[1].Text)
				}
			}
			if !strings.HasSuffix(ms[1].Text, "\n\ndone") || strings.Contains(all(ms), "hidden") {
				t.Errorf("reply = %q", all(ms))
			}

			n := New{Title: "T", Cwd: "/w", Messages: ms, Now: now}
			same := func(target string, p nativeport.Payload) {
				t.Helper()
				c, err := Read(p)
				if err != nil || len(c.turns) != 2 || c.turns[0].render() != ms[0].Text || c.turns[1].render() != ms[1].Text {
					t.Errorf("%s: %v %+v", target, err, c.turns)
				}
			}
			for _, f := range []string{"jsonl-claude", "jsonl-codex", "jsonl-pi"} {
				p, err := n.Write(f)
				if err != nil {
					t.Fatal(err)
				}
				if err := p.Check(); err != nil {
					t.Errorf("%s: %v", f, err)
				}
				if p.NativeID == "s1" {
					t.Errorf("%s kept the source's id", f)
				}
				same(f, p)
			}
			id, data, err := n.OpenCode()
			var doc struct {
				Info     struct{ ID string }
				Messages []struct {
					ID, Type, Text string
					Content        []struct{ Text string }
				}
			}
			if err != nil || json.Unmarshal(data, &doc) != nil || doc.Info.ID != id || len(doc.Messages) != 2 {
				t.Fatalf("opencode: %v %s", err, data)
			}
			if doc.Messages[0].Text != ms[0].Text || doc.Messages[1].Content[0].Text != ms[1].Text || doc.Messages[0].ID >= doc.Messages[1].ID {
				t.Errorf("opencode: %s", data)
			}
			es, err := n.Belai()
			if err != nil || len(es) != 4 || es[1].Content != ms[0].Text || es[2].Content != ms[1].Text || es[2].ParentID != es[1].ID {
				t.Errorf("belai: %v %+v", err, es)
			}
		})
	}
}

// Only the active branch is carried, from its latest compaction.
func TestBranchesAndCompaction(t *testing.T) {
	claude := func(uuid, parent, typ, text, more string) string {
		p := "null"
		if parent != "" {
			p = `"` + parent + `"`
		}
		return `{"type":"` + typ + `","uuid":"` + uuid + `","parentUuid":` + p + more + `,"message":{"content":"` + text + `"}}` + "\n"
	}
	pi := func(id, parent, role, text string) string {
		p := "null"
		if parent != "" {
			p = `"` + parent + `"`
		}
		return `{"type":"message","id":"` + id + `","parentId":` + p + `,"message":{"role":"` + role + `","content":"` + text + `"}}` + "\n"
	}
	codex := func(role, text string) string {
		return `{"type":"response_item","payload":{"type":"message","role":"` + role + `","content":[{"type":"input_text","text":"` + text + `"}]}}` + "\n"
	}
	v2 := func(seq int, typ, data string) map[string]raw {
		return row("id", typ+string(rune('0'+seq)), "seq", seq, "type", typ, "data", data)
	}
	for name, c := range map[string]struct {
		p          nativeport.Payload
		want, gone string // space-separated words
	}{
		"claude branch": {file("jsonl-claude", claude("1", "", "user", "one", "")+claude("2", "1", "assistant", "GONE", "")+claude("3", "1", "assistant", "two", "")), "one two", "GONE"},
		"claude compaction": {file("jsonl-claude", claude("1", "", "user", "GONE", "")+claude("2", "1", "assistant", "kept", "")+
			`{"type":"system","subtype":"compact_boundary","uuid":"b","parentUuid":null,"compactMetadata":{"preservedSegment":{"headUuid":"2","anchorUuid":"3","tailUuid":"2"}}}`+"\n"+
			claude("3", "b", "user", "SUM", `,"isCompactSummary":true`)+claude("4", "3", "assistant", "after", "")), "SUM kept after", "GONE"},
		"pi branch": {file("jsonl-pi", pi("1", "", "user", "one")+pi("2", "1", "user", "GONE")+
			`{"type":"branch_summary","id":"3","parentId":"1","summary":"SUM"}`+"\n"+pi("4", "3", "user", "two")), "one SUM two", "GONE"},
		"pi compaction and edit": {file("jsonl-pi", pi("1", "", "user", "GONE")+pi("2", "1", "user", "kept")+
			`{"type":"compaction","id":"3","parentId":"2","summary":"SUM","firstKeptEntryId":"2"}`+"\n"+pi("4", "3", "user", "OMIT")+
			`{"type":"context_edit","id":"5","parentId":"4","targetId":"4","replacement":null}`+"\n"+pi("6", "5", "user", "after")), "SUM kept after", "GONE OMIT"},
		"codex compaction": {file("jsonl-codex", codex("user", "GONE")+`{"type":"compacted","payload":{"message":"SUM"}}`+"\n"+codex("user", "after")), "SUM after", "GONE"},
		"codex replacement": {file("jsonl-codex", codex("user", "GONE")+
			`{"type":"compacted","payload":{"message":"","replacement_history":[{"type":"message","role":"user","content":[{"type":"input_text","text":"SUM"}]}]}}`+"\n"+codex("user", "after")), "SUM after", "GONE"},
		"codex unreadable compaction": {file("jsonl-codex", codex("user", "one")+
			`{"type":"compacted","payload":{"message":"","replacement_history":[{"type":"compaction","encrypted_content":"GONE"}]}}`+"\n"+codex("user", "two")), "one two", "GONE"},
		"codex rollback": {file("jsonl-codex", codex("user", "one")+codex("user", "GONE")+codex("assistant", "GONE")+
			`{"type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`+"\n"+codex("user", "two")), "one two", "GONE"},
		"goose compaction": {tables("sqlite-goose", nativeport.Table{Name: "messages", Rows: []map[string]raw{
			row("id", 1, "role", "user", "content_json", `[{"type":"text","text":"GONE"}]`, "metadata_json", `{"agentVisible":false}`),
			row("id", 2, "role", "user", "content_json", `[{"type":"text","text":"SUM"}]`)}}), "SUM", "GONE"},
		"opencode compaction and undo": {tables("sqlite-opencode",
			nativeport.Table{Name: "session", Rows: []map[string]raw{row("id", "s1", "revert", `{"messageID":"4"}`)}},
			nativeport.Table{Name: "message", Rows: []map[string]raw{row("id", "1", "data", `{"role":"user"}`), row("id", "2", "data", `{"role":"assistant","summary":true}`),
				row("id", "3", "data", `{"role":"user"}`), row("id", "4", "data", `{"role":"user"}`)}},
			nativeport.Table{Name: "part", Rows: []map[string]raw{row("id", "1", "message_id", "1", "data", `{"type":"text","text":"GONE"}`), row("id", "2", "message_id", "2", "data", `{"type":"text","text":"SUM"}`),
				row("id", "3", "message_id", "3", "data", `{"type":"text","text":"after"}`), row("id", "4", "message_id", "4", "data", `{"type":"text","text":"UNDONE"}`)}}), "SUM after", "GONE UNDONE"},
		"opencode 2 compaction": {tables("sqlite-opencode",
			nativeport.Table{Name: "session_v2", Rows: []map[string]raw{row("id", "s1")}},
			nativeport.Table{Name: "session_message", Rows: []map[string]raw{v2(1, "user", `{"text":"GONE"}`), v2(2, "compaction", `{"status":"completed","summary":"SUM"}`),
				v2(3, "user", `{"text":"after"}`), v2(4, "compaction", `{"status":"failed"}`)}}), "SUM after", "GONE"},
	} {
		t.Run(name, func(t *testing.T) {
			got, last := all(history(t, c.p)), -1
			for _, w := range strings.Fields(c.want) {
				i := strings.Index(got, w)
				if i <= last {
					t.Errorf("%q missing or out of order in %q", w, got)
				}
				last = i
			}
			for _, w := range strings.Fields(c.gone) {
				if strings.Contains(got, w) {
					t.Errorf("%q carried over in %q", w, got)
				}
			}
		})
	}
}

func TestHistoryLimits(t *testing.T) {
	var b builder
	b.text("user", now, "go")
	for _, id := range []string{"old", "new"} {
		b.call(now, id, id, "{}")
		b.result(now, id, "", strings.Repeat("é", MaxResult))
	}
	c := Conversation{turns: b.turns}
	ms, dropped, err := c.History("X")
	if err != nil || dropped != 0 || !strings.Contains(ms[1].Text, "[truncated: 8192 more bytes]") || !utf8.ValidString(ms[1].Text) {
		t.Fatalf("dropped %d, %v", dropped, err)
	}
	// The oldest result goes first, and the conversation itself is unchanged.
	ms, dropped, err = c.history("X", MaxResult+1000)
	if err != nil || dropped != 1 || !strings.Contains(ms[1].Text, "[Tool result: old]\n"+resultDropped) || strings.Contains(ms[1].Text, "[Tool result: new]\n"+resultDropped) {
		t.Fatalf("dropped %d, %v", dropped, err)
	}
	if strings.Contains(c.turns[1].render(), resultDropped) {
		t.Error("the conversation was changed")
	}
	b = builder{}
	b.text("user", now, strings.Repeat("x", MaxHistory+1))
	if _, _, err := (Conversation{turns: b.turns}).History("X"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	if _, err := Read(file("jsonl-claude", "")); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty: %v", err)
	}
	if _, err := Read(file("json-gemini", "{}")); err == nil {
		t.Error("an unknown format was read")
	}
}

func TestHandoff(t *testing.T) {
	var b builder
	b.text("user", now, "FIRST "+strings.Repeat("é", 20000))
	for range 50 {
		b.text("assistant", now, "MIDDLE "+strings.Repeat("y", 900))
		b.text("user", now, "more")
	}
	b.text("assistant", now, "LAST")
	c := Conversation{turns: b.turns}
	got := c.Handoff("Codex", "", "go on")
	for _, w := range []string{"a session in Codex", "User: FIRST", excerptGap, "Assistant: LAST", "---\n\ngo on"} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q", w)
		}
	}
	if len(got) > MaxHandoff+600 || !utf8.ValidString(got) {
		t.Errorf("%d bytes", len(got))
	}
	got = c.Handoff("Codex", "SUMMARY", "")
	if !strings.Contains(got, "SUMMARY") || strings.Contains(got, "FIRST") || !strings.Contains(got, "wait for my next message") {
		t.Errorf("%q", got)
	}
}
