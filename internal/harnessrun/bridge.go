package harnessrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/a2a"
	"github.com/vulnesis/belai/internal/a2alink"
	"github.com/vulnesis/belai/internal/agent"
	"github.com/vulnesis/belai/internal/sanitize"
)

// MaxA2AText caps a message the harness sends (as tools.MaxA2AText).
const MaxA2AText = 4 << 10

// MaxHook caps a hook payload.
const MaxHook = 64 << 10

// Peer is one agent the harness may message.
type Peer struct {
	ID      string `json:"id"`
	Display string `json:"display"`
	Profile string `json:"profile,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Seen    int64  `json:"seenAtMs,omitempty"`
}

// A2A is the session's A2A endpoint (an a2alink.Link through LinkA2A).
type A2A interface {
	Peers() []Peer
	Send(ctx context.Context, to, text string) (id, display string, err error)
	Reply(ctx context.Context, messageID, text string) (string, error)
	// Ack acknowledges a message, broadcast or announce. For an announce the
	// decision is noop (reason: one short line) or plan (reason: the plan).
	Ack(ctx context.Context, messageID, decision, reason string) (bool, error)
	// Announce sends text to every other agent; each must ack it.
	Announce(ctx context.Context, text string) (string, error)
	// PendingAcks lists the announces this session has not acked yet.
	PendingAcks() []PendingAck
	Blackout() bool
}

// PendingAck is an announce waiting for this session's ack. It holds ids
// only: the announce's text is in the inbox.
type PendingAck struct {
	MessageID string `json:"messageId"`
	From      string `json:"from"`
	At        int64  `json:"atMs,omitempty"`
}

// Message is one A2A item for the harness's inbox: a received message,
// reply, announce or ack (already classified KindPeer by a2alink before it
// reaches the bridge), or a broadcast or reminder (harness text naming ids
// only).
type Message struct {
	Seq int64 `json:"seq"`
	// Kind is message, reply, announce, ack, broadcast or reminder.
	Kind      string `json:"kind"`
	MessageID string `json:"messageId,omitempty"`
	ContextID string `json:"contextId,omitempty"`
	// ReplyTo is the item a reply or ack answers; Decision an ack's.
	ReplyTo  string `json:"replyTo,omitempty"`
	Decision string `json:"decision,omitempty"`
	From     string `json:"from"`
	Text     string `json:"text"`
	At       int64  `json:"atMs"`
}

type bridge struct {
	s   *Session
	a2a A2A

	mu    sync.Mutex
	inbox []Message
	seq   int64
}

func newBridge(s *Session, a A2A) *bridge { return &bridge{s: s, a2a: a} }

// deliver queues a classified message and types the notice line.
func (b *bridge) deliver(m Message) {
	b.mu.Lock()
	b.seq++
	m.Seq, m.At = b.seq, time.Now().UnixMilli()
	b.inbox = append(b.inbox, m)
	if len(b.inbox) > 256 {
		b.inbox = b.inbox[len(b.inbox)-256:]
	}
	b.mu.Unlock()
	if b.a2a != nil && b.a2a.Blackout() {
		return
	}
	b.s.notify()
}

// listen serves the per-session socket: hook events from belai harness-hook
// and the A2A tools from belai a2a-mcp and belai a2a. One JSON request line,
// one JSON response line, per connection. The socket's directory is 0700
// and the socket 0600; on Linux every caller must also be this account and
// part of the session (peerAllowed).
func (b *bridge) listen(path string) (net.Listener, error) {
	_ = os.Remove(path)
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go b.serve(c)
		}
	}()
	return ln, nil
}

// Request is one socket request.
type Request struct {
	Op        string          `json:"op"`
	Event     string          `json:"event,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	To        string          `json:"to,omitempty"`
	Text      string          `json:"text,omitempty"`
	MessageID string          `json:"messageId,omitempty"`
	Decision  string          `json:"decision,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	After     int64           `json:"after,omitempty"`
}

func (b *bridge) serve(c net.Conn) {
	defer c.Close()
	if !b.s.peerAllowed(c) {
		b.s.audit("a2a_refused", "socket caller outside the session", nil)
		resp, _ := json.Marshal(errOut("refused: the caller is not part of this session"))
		_, _ = c.Write(append(resp, '\n'))
		return
	}
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(c, MaxHook+4096)).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var req Request
	var out any
	if json.Unmarshal(line, &req) != nil {
		out = map[string]string{"error": "bad request"}
	} else {
		out = b.handle(context.Background(), req)
	}
	resp, _ := json.Marshal(out)
	_, _ = c.Write(append(resp, '\n'))
}

func errOut(msg string) map[string]string { return map[string]string{"error": msg} }

func (b *bridge) handle(ctx context.Context, req Request) any {
	s := b.s
	if req.Op == "hook" {
		s.hook(req.Event, req.Payload)
		return map[string]bool{"ok": true}
	}
	if b.a2a == nil {
		return errOut("A2A is not available in this session")
	}
	stopped, _ := s.c.Stopped()
	switch req.Op {
	case "peers":
		return map[string]any{"peers": b.a2a.Peers()}
	case "inbox":
		if b.a2a.Blackout() {
			return map[string]any{"messages": []any{}, "pendingAcks": []any{}, "state": "a2a blackout"}
		}
		b.mu.Lock()
		var items []any
		for _, m := range b.inbox {
			if m.Seq > req.After {
				items = append(items, map[string]any{"untrusted_peer_message": m})
			}
		}
		b.mu.Unlock()
		if items == nil {
			items = []any{}
		}
		pending := b.a2a.PendingAcks()
		if pending == nil {
			pending = []PendingAck{}
		}
		return map[string]any{"messages": items, "pendingAcks": pending}
	case "announce":
		switch {
		case stopped:
			s.audit("a2a_refused", "factory stopped", nil)
			return errOut("refused: the factory is stopped")
		case b.a2a.Blackout():
			s.audit("a2a_refused", "a2a blackout", nil)
			return errOut("refused: a2a blackout")
		case len(req.Text) > MaxA2AText:
			return errOut("an announce carries at most 4096 bytes")
		case strings.TrimSpace(req.Text) == "":
			return errOut("the announce has no text")
		}
		id, err := b.a2a.Announce(ctx, req.Text)
		if err != nil {
			return errOut(err.Error())
		}
		return map[string]string{"messageId": id}
	case "send", "reply":
		switch {
		case stopped:
			s.audit("a2a_refused", "factory stopped", nil)
			return errOut("refused: the factory is stopped")
		case b.a2a.Blackout():
			s.audit("a2a_refused", "a2a blackout", nil)
			return errOut("refused: a2a blackout")
		case len(req.Text) > MaxA2AText:
			return errOut("a message carries at most 4096 bytes")
		case strings.TrimSpace(req.Text) == "":
			return errOut("the message has no text")
		}
		if req.Op == "reply" {
			id, err := b.a2a.Reply(ctx, sanitize.Ident(req.MessageID, 64), req.Text)
			if err != nil {
				return errOut(err.Error())
			}
			return map[string]string{"messageId": id}
		}
		id, to, err := b.a2a.Send(ctx, strings.TrimSpace(req.To), req.Text)
		if err != nil {
			return errOut(err.Error())
		}
		return map[string]string{"messageId": id, "to": to}
	case "ack":
		if stopped || b.a2a.Blackout() {
			s.audit("a2a_refused", "a2a held", nil)
			return errOut("refused: A2A is held")
		}
		// A plan ack carries the plan (text, or reason when no text); every
		// other decision one short line.
		reason := sanitize.Line(req.Reason, a2a.MaxReasonRunes)
		if req.Decision == a2a.DecisionPlan {
			if reason = req.Text; strings.TrimSpace(reason) == "" {
				reason = req.Reason
			}
			if len(reason) > MaxA2AText {
				return errOut("a plan carries at most 4096 bytes")
			}
		}
		sent, err := b.a2a.Ack(ctx, sanitize.Ident(req.MessageID, 64), req.Decision, reason)
		if err != nil {
			return errOut(err.Error())
		}
		return map[string]bool{"sent": sent}
	}
	return errOut("unknown op")
}

// hook takes one harness hook event. The payload is harness text; only the
// event name and, for a submitted prompt, its text (for confirmation) are
// used.
func (s *Session) hook(event string, payload json.RawMessage) {
	switch event {
	case "Stop":
		s.idle()
	case "UserPromptSubmit":
		var p struct {
			Prompt    string `json:"prompt"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(payload, &p) == nil && p.SessionID != "" {
			s.checkContinuity(p.SessionID)
		}
		if json.Unmarshal(payload, &p) == nil && p.Prompt != "" {
			select {
			case s.userSeen <- "\x00" + p.Prompt:
			default:
			}
		}
	case "Notification":
		var p struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(payload, &p) == nil && p.Message != "" {
			s.own("system", "harness_waiting", "waiting: "+sanitize.Line(p.Message, 300), nil)
		}
	}
}

// ---- a2alink adapter -------------------------------------------------------

// LinkSession is the a2alink.Session a harness session attaches: every A2A
// item is queued for the harness's inbox tool by id (PeerEnvelope); a direct
// message is queued too and answered with a fixed harness reply, since the
// third-party model answers in its own time with the send tool. Peer text
// arrives here only after a2alink classified it (KindPeer); a withheld one
// never does.
type LinkSession struct{ b *bridge }

var _ a2alink.EnvelopeSession = LinkSession{}

// DeliveredReply is the fixed reply to a message handed to a harness.
const DeliveredReply = "Delivered to a third-party harness session. Its agent reads it with its belai inbox tool and answers with a separate message."

// PeerEnvelope queues one A2A item with its ids: a reply, announce or ack
// (text classified), a broadcast or a reminder (harness text).
func (l LinkSession) PeerEnvelope(env a2a.Envelope, kind, text string) bool {
	if l.b == nil {
		return false
	}
	m := Message{Kind: kind, MessageID: env.MessageID, ContextID: env.ContextID, ReplyTo: env.ReferenceMessageID,
		Decision: env.Decision, From: env.Agent.Display() + " (" + env.Agent.ID + ")", Text: text}
	if kind == a2alink.DeliverReminder {
		m.ReplyTo, m.From = "", "belai"
	}
	l.b.deliver(m)
	return true
}

// Peer queues a classified reply note (a surface that has no envelope). A
// directive-only note is not queued.
func (l LinkSession) Peer(n agent.PeerNote) bool {
	if l.b == nil || len(n.Attachments) == 0 {
		return true
	}
	for _, a := range n.Attachments {
		l.b.deliver(Message{Kind: "reply", From: sanitize.Line(a.Label, 120), Text: a.Body})
	}
	return true
}

// SideReply queues a classified direct message.
func (l LinkSession) SideReply(_ context.Context, in agent.SideReplyInput) (agent.SideReplyResult, error) {
	if l.b == nil {
		return agent.SideReplyResult{}, errors.New("no harness session")
	}
	l.b.deliver(Message{Kind: "message", MessageID: in.MessageID, ContextID: in.ContextID, From: in.From, Text: in.Question})
	return agent.SideReplyResult{Reply: DeliveredReply}, nil
}

// SetFilesHook does nothing: belai cannot see a harness's file changes.
func (LinkSession) SetFilesHook(func([]string)) {}

// AttachLink binds an open a2alink.Link to the session's bridge. Call after
// Run has started (Session is passed through OnStart).
func (s *Session) AttachLink(l *a2alink.Link) {
	if l == nil || s.bridge == nil {
		return
	}
	l.SetRecorder(func(typ, content string, meta map[string]any) {
		s.own(typ, typ, content, meta)
	})
	l.Attach(LinkSession{b: s.bridge})
}

// LinkA2A is A2A over an a2alink.Link's node. Directory, when set, lists the
// live sessions Keleustes knows (Board.A2APeers), so the harness may message
// a peer whose broadcast it has not seen.
type LinkA2A struct {
	L         *a2alink.Link
	Directory func(ctx context.Context) ([]Peer, error)
}

// Peers lists the node's mailbox.
func (x LinkA2A) Peers() []Peer {
	var out []Peer
	seen := map[string]bool{}
	for _, p := range x.L.Node().Mailbox().Peers() {
		out = append(out, Peer{ID: p.Card.ID, Display: p.Card.Display(), Profile: p.Card.Profile, Repo: p.Work.Repo,
			Branch: p.Work.Branch, Seen: p.Seen.UnixMilli()})
		seen[p.Card.ID] = true
	}
	self := ":" + x.L.Node().Self().SessionID
	for _, p := range x.directory(context.Background()) {
		if !seen[p.ID] && !strings.HasSuffix(p.ID, self) {
			out = append(out, p)
		}
	}
	return out
}

// Send sends a direct message.
func (x LinkA2A) Send(ctx context.Context, to, text string) (string, string, error) {
	if _, ok := x.L.Node().Mailbox().Peer(to); !ok {
		for _, p := range x.directory(ctx) {
			if p.ID == to {
				x.admitPeer(p)
			}
		}
	}
	return x.L.Hub().A2AMessage(ctx, to, text)
}

// Reply answers a received message.
func (x LinkA2A) Reply(_ context.Context, id, text string) (string, error) {
	q, ok := x.L.Node().Mailbox().Message(id)
	if !ok {
		return "", errors.New("no such message")
	}
	env, err := x.L.Node().Reply(q, text)
	return env.MessageID, err
}

// Ack acknowledges a message, broadcast or announce.
func (x LinkA2A) Ack(ctx context.Context, id, decision, reason string) (bool, error) {
	return x.L.Hub().A2AAck(ctx, id, decision, reason)
}

// Announce sends text to every other agent.
func (x LinkA2A) Announce(_ context.Context, text string) (string, error) {
	env, err := x.L.Node().Announce(text)
	return env.MessageID, err
}

// PendingAcks lists the announces the session has not acked.
func (x LinkA2A) PendingAcks() []PendingAck {
	var out []PendingAck
	for _, e := range x.L.Node().PendingAnnounces() {
		out = append(out, PendingAck{MessageID: e.MessageID, From: e.Agent.Display() + " (" + e.Agent.ID + ")", At: e.TS})
	}
	return out
}

// Blackout reports the A2A blackout.
func (x LinkA2A) Blackout() bool { return x.L.Node().State() == a2a.StateBlackout }

func (x LinkA2A) directory(ctx context.Context) []Peer {
	if x.Directory == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ps, err := x.Directory(ctx)
	if err != nil {
		return nil
	}
	return ps
}

// admitPeer records a directory peer in the mailbox as a card that takes
// messages, so A2AMessage can address it. Only identifier-shaped ids pass;
// every field is cleaned by the mailbox's envelope rules on send.
func (x LinkA2A) admitPeer(p Peer) {
	host, sid, ok := strings.Cut(p.ID, ":")
	if !ok || !a2a.ValidAgentID(p.ID) {
		return
	}
	card := a2a.AgentCard{ID: p.ID, HostID: host, SessionID: sid, Capabilities: []string{a2a.CapMessage}}
	x.L.Node().Mailbox().Observe(a2a.Envelope{Kind: a2a.KindBroadcast, Agent: card,
		Work: a2a.Work{Repo: p.Repo, Branch: p.Branch}}, time.Now(), false)
}
