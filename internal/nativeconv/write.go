package nativeconv

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/version"
)

// New is a session to write: the messages, its title and the directory it
// continues in.
type New struct {
	Title, Cwd string
	Messages   []Message
	// Now dates the session and messages that had no time.
	Now time.Time
}

func (n New) at(m Message) time.Time {
	if m.At.IsZero() {
		return n.Now.UTC()
	}
	return m.At.UTC()
}

const isoMillis = "2006-01-02T15:04:05.000Z"

// jsonl is a payload of one transcript file, for nativeport's Import.
func (n New) jsonl(format, harness, id, name string, lines []any) nativeport.Payload {
	var b bytes.Buffer
	for _, l := range lines {
		b.Write(encode(l))
		b.WriteByte('\n')
	}
	sum := sha256.Sum256(b.Bytes())
	return nativeport.Payload{Format: format, Harness: harness, NativeID: id, SrcCwd: n.Cwd, Title: n.Title,
		Files: []nativeport.File{{Name: name, Data: b.Bytes(), SHA256: hex.EncodeToString(sum[:])}}}
}

type object = map[string]any

// Write makes the session in a JSONL harness's format.
func (n New) Write(format string) (nativeport.Payload, error) {
	if len(n.Messages) == 0 {
		return nativeport.Payload{}, ErrEmpty
	}
	switch format {
	case "jsonl-claude":
		return n.claude()
	case "jsonl-codex":
		return n.codex()
	case "jsonl-pi":
		return n.pi()
	}
	return nativeport.Payload{}, errors.New("belai does not write this harness's sessions")
}

func (n New) claude() (nativeport.Payload, error) {
	id, err := session.NewID()
	if err != nil {
		return nativeport.Payload{}, err
	}
	var out []any
	var parent any
	for i, m := range n.Messages {
		uid, err := session.NewID()
		if err != nil {
			return nativeport.Payload{}, err
		}
		msg := object{"role": "user", "content": m.Text}
		if m.Role == "assistant" {
			msg = object{"id": fmt.Sprintf("msg_belai_%d", i), "type": "message", "role": "assistant", "model": "<synthetic>",
				"content": []any{object{"type": "text", "text": m.Text}}, "stop_reason": "end_turn", "stop_sequence": nil,
				"usage": object{"input_tokens": 0, "output_tokens": 0}}
		}
		out = append(out, object{"parentUuid": parent, "isSidechain": false, "userType": "external", "cwd": n.Cwd, "sessionId": id,
			"version": "2.1.0", "type": m.Role, "message": msg, "uuid": uid, "timestamp": n.at(m).Format(isoMillis)})
		parent = uid
	}
	if n.Title != "" {
		out = append(out, object{"type": "custom-title", "customTitle": n.Title, "sessionId": id})
	}
	return n.jsonl("jsonl-claude", "claude-code", id, id+".jsonl", out), nil
}

func (n New) codex() (nativeport.Payload, error) {
	id, err := uuid7(n.Now)
	if err != nil {
		return nativeport.Payload{}, err
	}
	start := n.Now.UTC()
	out := []any{object{"timestamp": start.Format(isoMillis), "type": "session_meta", "payload": object{
		"id": id, "timestamp": start.Format(isoMillis), "cwd": n.Cwd, "originator": "belai", "cli_version": "0.174.0", "source": "cli"}}}
	for _, m := range n.Messages {
		kind := "input_text"
		if m.Role == "assistant" {
			kind = "output_text"
		}
		out = append(out, object{"timestamp": n.at(m).Format(isoMillis), "type": "response_item", "payload": object{
			"type": "message", "role": m.Role, "content": []any{object{"type": kind, "text": m.Text}}}})
	}
	return n.jsonl("jsonl-codex", "codex", id, "rollout-"+start.Format("2006-01-02T15-04-05")+"-"+id+".jsonl", out), nil
}

func (n New) pi() (nativeport.Payload, error) {
	id, err := session.NewID()
	if err != nil {
		return nativeport.Payload{}, err
	}
	start := n.Now.UTC()
	out := []any{object{"type": "session", "version": 3, "id": id, "timestamp": start.Format(isoMillis), "cwd": n.Cwd}}
	var parent any
	add := func(i int, e object) {
		eid := fmt.Sprintf("%08x", i+1)
		e["id"], e["parentId"] = eid, parent
		out = append(out, e)
		parent = eid
	}
	for i, m := range n.Messages {
		at := n.at(m)
		msg := object{"role": m.Role, "content": []any{object{"type": "text", "text": m.Text}}, "timestamp": at.UnixMilli()}
		if m.Role == "assistant" {
			msg["api"], msg["provider"], msg["model"], msg["stopReason"] = "openai-completions", "belai", "migrated", "stop"
			msg["usage"] = object{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 0,
				"cost": object{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}}
		}
		add(i, object{"type": "message", "timestamp": at.Format(isoMillis), "message": msg})
	}
	if n.Title != "" {
		add(len(n.Messages), object{"type": "session_info", "timestamp": start.Format(isoMillis), "name": n.Title})
	}
	return n.jsonl("jsonl-pi", "pi", id, start.Format("2006-01-02T15-04-05-000Z")+"_"+id+".jsonl", out), nil
}

// OpenCode is the session as `opencode session import` takes it, and its id.
func (n New) OpenCode() (id string, data []byte, err error) {
	if len(n.Messages) == 0 {
		return "", nil, ErrEmpty
	}
	tick := uint64(n.Now.UnixMilli()) << 12
	tokens := object{"input": 0, "output": 0, "reasoning": 0, "cache": object{"read": 0, "write": 0}}
	// opencode's ids sort by time: sessions newest first, messages oldest first.
	tail, err := letters(14)
	if err != nil {
		return "", nil, err
	}
	id = fmt.Sprintf("ses_%012x%s", ^tick&(1<<48-1), tail)
	var msgs []any
	for i, m := range n.Messages {
		if tail, err = letters(14); err != nil {
			return "", nil, err
		}
		at := n.at(m).UnixMilli()
		msg := object{"id": fmt.Sprintf("msg_%012x%s", (tick+uint64(i)+1)&(1<<48-1), tail), "type": m.Role}
		if m.Role == "assistant" {
			msg["time"] = object{"created": at, "completed": at}
			msg["agent"], msg["model"] = "build", object{"id": "migrated", "providerID": "belai"}
			msg["content"] = []any{object{"type": "text", "text": m.Text}}
			msg["finish"], msg["cost"], msg["tokens"] = "stop", 0, tokens
		} else {
			msg["time"], msg["text"], msg["files"] = object{"created": at}, m.Text, []any{}
		}
		msgs = append(msgs, msg)
	}
	title := n.Title
	if title == "" {
		title = "Migrated session"
	}
	now := n.Now.UnixMilli()
	return id, encode(object{"info": object{"id": id, "projectID": "global", "cost": 0, "tokens": tokens,
		"time": object{"created": now, "updated": now}, "title": title, "location": object{"directory": n.Cwd}}, "messages": msgs}), nil
}

// Belai is the session as belai's own entries.
func (n New) Belai() ([]session.Entry, error) {
	if len(n.Messages) == 0 {
		return nil, ErrEmpty
	}
	root := session.Meta{Schema: session.SchemaVersion, Cwd: n.Cwd, Version: version.Version, CreatedAt: n.Now.UnixMilli()}.ToEntry("")
	out := []session.Entry{root}
	add := func(e session.Entry) error {
		id, err := session.NewID()
		if err != nil {
			return err
		}
		e.ID, e.ParentID = id, out[len(out)-1].ID
		out = append(out, e)
		return nil
	}
	for _, m := range n.Messages {
		if err := add(session.Entry{Type: m.Role, Role: m.Role, Content: m.Text, Timestamp: n.at(m).UnixMilli()}); err != nil {
			return nil, err
		}
	}
	if n.Title != "" {
		if err := add(session.Entry{Type: session.EntryTypeSessionName, Content: n.Title, Timestamp: n.Now.UnixMilli()}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// uuid7 is a time-ordered UUID, the kind Codex names its sessions with.
func uuid7(now time.Time) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[6:]); err != nil {
		return "", err
	}
	ms := uint64(now.UnixMilli())
	for i := range 6 {
		b[i] = byte(ms >> (40 - 8*i))
	}
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func letters(n int) (string, error) {
	const set = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = set[int(b[i])%len(set)]
	}
	return string(b), nil
}
