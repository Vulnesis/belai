package factorylink

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/a2a"
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// Fanned-out announce rows, to-less announces and non-ULID threads all reach
// the local bus as clean envelopes; outbound envelopes carry the proto kind,
// reply_to, decision and broadcast_id.
func TestA2AAnnounceThroughKeleustes(t *testing.T) {
	f := newFakeKeleustes(t)
	c, _ := NewClient(f.p)
	r := NewA2ARelay(c)
	defer r.Close()
	hostID, _ := sessionsync.HostID(f.home)
	nodeID := c.Profile().NodeID
	other := "0190bbbb-cccc-7ddd-8eee-ffff00000001"
	otherSess := "99999999-8888-4777-8666-555555555555"
	s1, s2 := "11111111-2222-4333-8444-555555555551", "11111111-2222-4333-8444-555555555552"
	ann := a2a.Envelope{MessageID: a2a.NewMessageID(time.Now()), Kind: a2a.KindAnnounce, TS: time.Now().UnixMilli(),
		Agent: a2a.AgentCard{HostID: "aaaaaaaa-0000-4000-8000-000000000000", SessionID: otherSess},
		Parts: []a2a.Part{{Text: "rewriting go.mod"}}}
	raw, _ := json.Marshal(ann)
	row := func(id, to string) *nodev1.A2AEnvelope {
		return &nodev1.A2AEnvelope{Id: id, From: other + ":" + otherSess, To: to, Text: "rewriting go.mod", MetaJson: string(raw),
			AtMs: ann.TS, Kind: "announce", BroadcastId: ann.MessageID}
	}
	decode := func(e *nodev1.A2AEnvelope) a2a.Envelope {
		t.Helper()
		item, ok := r.inbound(e)
		if !ok {
			t.Fatalf("dropped %v", e)
		}
		var env a2a.Envelope
		if err := json.Unmarshal(item.Envelope, &env); err != nil {
			t.Fatal(err)
		}
		clean, err := env.Clean()
		if err != nil {
			t.Fatalf("does not clean: %v (%+v)", err, env)
		}
		return clean
	}
	// Two rows for two sessions of this host: distinct ids, one announce id.
	e1 := decode(row(a2a.NewMessageID(time.Now()), nodeID+":"+s1))
	e2 := decode(row(ann.MessageID, nodeID+":"+s2)) // a row that reuses the announce id
	if e1.To != hostID+":"+s1 || e2.To != hostID+":"+s2 {
		t.Fatalf("to %q %q", e1.To, e2.To)
	}
	if e1.BroadcastID != ann.MessageID || e2.BroadcastID != ann.MessageID || e1.MessageID == e2.MessageID || e2.MessageID == ann.MessageID {
		t.Fatalf("ids %s/%s %s/%s", e1.MessageID, e1.BroadcastID, e2.MessageID, e2.BroadcastID)
	}
	if e1.Agent.HostID != other || e1.Text() != "rewriting go.mod" {
		t.Fatalf("sender %+v", e1)
	}
	// A to-less announce with no belai envelope (the owner's): accepted.
	owner := decode(&nodev1.A2AEnvelope{Id: "owner-1", From: OwnerAgent, Text: "freeze merges", Kind: "announce", ThreadId: "crew:alpha"})
	if owner.Kind != a2a.KindAnnounce || owner.To != "" || owner.Agent.ID != OwnerBelaiID || !a2a.ValidMessageID(owner.MessageID) {
		t.Fatalf("owner announce %+v", owner)
	}
	// A non-ULID thread maps to one stable id.
	if owner.ContextID == "" || owner.ContextID != threadID("crew:alpha", "") {
		t.Fatalf("thread %q", owner.ContextID)
	}
	msg := decode(&nodev1.A2AEnvelope{Id: "m-2", From: OwnerAgent, To: nodeID + ":" + s1, Text: "hi", ThreadId: "crew:alpha"})
	if msg.ContextID != owner.ContextID {
		t.Fatalf("thread not stable: %q vs %q", msg.ContextID, owner.ContextID)
	}
	// A to-less row that is not an announce is still dropped.
	if _, ok := r.inbound(&nodev1.A2AEnvelope{Id: "m-3", From: OwnerAgent, Text: "hi"}); ok {
		t.Fatal("a to-less message was accepted")
	}

	// Outbound: kind, reply_to, decision and broadcast_id.
	ack := a2a.Envelope{MessageID: a2a.NewMessageID(time.Now()), Kind: a2a.KindAck, TS: time.Now().UnixMilli(),
		Agent: a2a.AgentCard{HostID: hostID, SessionID: s1}, To: other + ":" + otherSess, ReferenceMessageID: ann.MessageID,
		Decision: a2a.DecisionPlan, Parts: []a2a.Part{{Text: "1. pause"}}}
	out := a2a.Envelope{MessageID: a2a.NewMessageID(time.Now()), Kind: a2a.KindAnnounce, TS: time.Now().UnixMilli(),
		Agent: a2a.AgentCard{HostID: hostID, SessionID: s1}, Parts: []a2a.Part{{Text: "heads up"}}}
	bc := a2a.Envelope{MessageID: a2a.NewMessageID(time.Now()), Kind: a2a.KindBroadcast, TS: time.Now().UnixMilli(),
		Agent: a2a.AgentCard{HostID: hostID, SessionID: s1}}
	var raws []json.RawMessage
	for _, e := range []a2a.Envelope{ack, out, bc} {
		b, _ := json.Marshal(e)
		raws = append(raws, b)
	}
	if _, err := r.PostA2A(context.Background(), "", raws); err != nil {
		t.Fatal(err)
	}
	sent := f.sentA2A()
	if len(sent) != 3 {
		t.Fatalf("sent %d", len(sent))
	}
	if s := sent[0]; s.GetKind() != "ack" || s.GetReplyTo() != ann.MessageID || s.GetDecision() != "plan" || s.GetBroadcastId() != ann.MessageID || s.GetTo() != other+":"+otherSess {
		t.Errorf("ack = %v", s)
	}
	if s := sent[1]; s.GetKind() != "announce" || s.GetTo() != "" || !strings.Contains(s.GetMetaJson(), out.MessageID) {
		t.Errorf("announce = %v", s)
	}
	if s := sent[2]; s.GetKind() != "" {
		t.Errorf("broadcast kind = %q", s.GetKind())
	}
}

// refusedReplyTo is a reply_to the fake Keleustes refuses an ack for.
const refusedReplyTo = "a2a-0000000000000000000000000z"

// An envelope Keleustes refuses for good is dropped rather than returned as
// an error: the relay would retry it at the head of its queue for ever and
// hold back every envelope behind it (a valid ack after a refused one).
func TestA2ARelayDropsAnEnvelopeKeleustesRefuses(t *testing.T) {
	f := newFakeKeleustes(t)
	c, _ := NewClient(f.p)
	r := NewA2ARelay(c)
	defer r.Close()
	hostID, _ := sessionsync.HostID(f.home)
	s1 := "11111111-2222-4333-8444-555555555551"
	ack := func(ref string) json.RawMessage {
		b, _ := json.Marshal(a2a.Envelope{MessageID: a2a.NewMessageID(time.Now()), Kind: a2a.KindAck, TS: time.Now().UnixMilli(),
			Agent: a2a.AgentCard{HostID: hostID, SessionID: s1}, To: OwnerBelaiID, ReferenceMessageID: ref,
			Decision: a2a.DecisionNoop})
		return b
	}
	good := a2a.NewMessageID(time.Now())
	res, err := r.PostA2A(context.Background(), "", []json.RawMessage{ack(refusedReplyTo), ack(good)})
	if err != nil {
		t.Fatalf("a refused envelope failed the batch: %v", err)
	}
	if res.Refused != 1 || res.Accepted != 1 {
		t.Fatalf("result %+v", res)
	}
	sent := f.sentA2A()
	if len(sent) != 1 || sent[0].GetReplyTo() != good || sent[0].GetTo() != OwnerAgent {
		t.Fatalf("sent %v", sent)
	}
}
