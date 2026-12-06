package a2a

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// The decision matrix: an announce takes noop or plan only; every other kind
// takes the legacy four only.
func TestValidAckFor(t *testing.T) {
	for _, kind := range Kinds() {
		for _, d := range append(Decisions(), "", "accept", "done") {
			want := false
			if kind == KindAnnounce {
				want = d == DecisionNoop || d == DecisionPlan
			} else {
				want = d == DecisionAdjust || d == DecisionTodo || d == DecisionWait || d == DecisionIgnore
			}
			if got := ValidAckFor(kind, d); got != want {
				t.Errorf("ValidAckFor(%q, %q) = %v, want %v", kind, d, got, want)
			}
		}
	}
	for _, d := range Decisions() {
		if !ValidDecision(d) {
			t.Errorf("%q is in Decisions but not valid", d)
		}
	}
}

func TestCleanAnnounce(t *testing.T) {
	now := time.Now()
	base := Envelope{MessageID: NewMessageID(now), Kind: KindAnnounce, Agent: card(hostA, sessA), Parts: []Part{{Text: " hello\x00 "}}}
	clean, err := base.Clean()
	if err != nil {
		t.Fatal(err)
	}
	if clean.Text() != "hello" || clean.To != "" || clean.Directed() {
		t.Fatalf("clean %+v", clean)
	}
	// Idempotent.
	if again, err := clean.Clean(); err != nil || again.Text() != clean.Text() {
		t.Fatalf("not idempotent: %+v %v", again, err)
	}
	// A fanned-out delivery keeps to and broadcastId.
	fan := base
	fan.To, fan.BroadcastID = AgentID(hostB, sessB), NewMessageID(now)
	if c, err := fan.Clean(); err != nil || c.To != fan.To || c.BroadcastID != fan.BroadcastID || c.AnnounceID() != fan.BroadcastID {
		t.Fatalf("fan-out %+v %v", c, err)
	}
	for name, bad := range map[string]Envelope{
		"no text":      {MessageID: base.MessageID, Kind: KindAnnounce, Agent: base.Agent},
		"bad to":       {MessageID: base.MessageID, Kind: KindAnnounce, Agent: base.Agent, To: "x", Parts: base.Parts},
		"bad bcast id": {MessageID: base.MessageID, Kind: KindAnnounce, Agent: base.Agent, BroadcastID: "crew:x", Parts: base.Parts},
	} {
		if _, err := bad.Clean(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The text is capped at MaxTextBytes.
	big := base
	big.Parts = []Part{{Text: strings.Repeat("é", MaxTextBytes)}}
	if c, err := big.Clean(); err != nil || len(c.Text()) > MaxTextBytes || !utf8.ValidString(c.Text()) {
		t.Fatalf("cap: %d %v", len(c.Text()), err)
	}
	// broadcastId is an announce's only.
	msg := Envelope{MessageID: base.MessageID, Kind: KindMessage, Agent: base.Agent, To: AgentID(hostB, sessB), Parts: base.Parts, BroadcastID: NewMessageID(now)}
	if c, err := msg.Clean(); err != nil || c.BroadcastID != "" {
		t.Fatalf("message kept broadcastId: %+v %v", c, err)
	}
}

func TestCleanAnnounceAcks(t *testing.T) {
	now := time.Now()
	ack := func(decision, text string) Envelope {
		e := Envelope{MessageID: NewMessageID(now), Kind: KindAck, Agent: card(hostB, sessB), To: AgentID(hostA, sessA),
			ReferenceMessageID: NewMessageID(now), Decision: decision}
		if text != "" {
			e.Parts = []Part{{Text: text}}
		}
		return e
	}
	if _, err := ack(DecisionPlan, "").Clean(); err == nil {
		t.Fatal("a plan ack with no plan was kept")
	}
	plan := strings.Repeat("p", MaxTextBytes+100)
	if c, err := ack(DecisionPlan, plan).Clean(); err != nil || len(c.Text()) != MaxTextBytes {
		t.Fatalf("plan cap: %d %v", len(c.Text()), err)
	}
	if c, err := ack(DecisionNoop, strings.Repeat("r", 500)).Clean(); err != nil || utf8.RuneCountInString(c.Text()) > MaxReasonRunes {
		t.Fatalf("noop cap: %d %v", utf8.RuneCountInString(c.Text()), err)
	}
	if c, err := ack(DecisionNoop, "").Clean(); err != nil || c.Text() != "" {
		t.Fatalf("empty noop: %+v %v", c, err)
	}
	if _, err := ack("accept", "x").Clean(); err == nil {
		t.Fatal("an unknown decision was kept")
	}
}

// Announces reach every peer whatever the repo filter, but not under off.
func TestFilterAnnounce(t *testing.T) {
	self := Self{ID: AgentID(hostB, sessB), Repo: "o/mine"}
	env := Envelope{Kind: KindAnnounce, Agent: card(hostA, sessA), Work: Work{Repo: "o/other"}}
	for mode, want := range map[string]bool{FilterRepo: true, FilterAll: true, FilterOff: false} {
		if got := Match(env, self, mode); got != want {
			t.Errorf("%s: %v", mode, got)
		}
	}
	env.To = AgentID(hostB, "cccccccc-cccc-4ccc-8ccc-cccccccccccc")
	if Match(env, self, FilterAll) {
		t.Fatal("a fanned-out announce for another agent matched")
	}
	env.To = self.ID
	if !Match(env, self, FilterRepo) {
		t.Fatal("a fanned-out announce for this agent did not match")
	}
}

// Node: an announce is held until acked, the ack is always sent and refers
// to the announce id, and each pending announce is reminded of once.
func TestNodeAnnounceAck(t *testing.T) {
	dir := t.TempDir()
	open := func(sess string) *Node {
		n, err := Open(Options{Dir: dir, HostID: hostA, SessionID: sess, Filter: FilterRepo, PollEvery: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Steps run in goroutines; wait for them after the nodes close, so none
	// writes into dir while TempDir removes it ("directory not empty" in CI).
	var steps sync.WaitGroup
	defer steps.Wait()
	a, b := open(sessA), open(sessB)
	defer a.Close()
	defer b.Close()
	ctx := context.Background()
	step := func(n *Node) {
		steps.Add(1)
		go func() { defer steps.Done(); n.Step(ctx, false, false) }()
	}
	if _, err := a.Announce("  "); err == nil {
		t.Fatal("an empty announce was sent")
	}
	ann, err := a.Announce("Rewriting go.mod.")
	if err != nil {
		t.Fatal(err)
	}
	step(b)
	var got Envelope
	for deadline := time.Now().Add(5 * time.Second); got.MessageID == "" && time.Now().Before(deadline); {
		select {
		case ev := <-b.Events():
			if ev.Env.Kind == KindAnnounce && !ev.Out {
				got = ev.Env
			}
		case <-time.After(20 * time.Millisecond):
			step(b)
		}
	}
	if got.MessageID != ann.MessageID {
		t.Fatalf("b got %+v", got)
	}
	if p := b.PendingAnnounces(); len(p) != 1 || p[0].MessageID != ann.MessageID {
		t.Fatalf("pending %+v", p)
	}
	if r := b.DueReminders(0); len(r) != 1 {
		t.Fatalf("reminders %+v", r)
	}
	if r := b.DueReminders(0); len(r) != 0 {
		t.Fatalf("reminded twice: %+v", r)
	}
	if _, _, err := b.Ack(ann.MessageID, DecisionWait, "x"); err == nil {
		t.Fatal("wait accepted on an announce")
	}
	if _, _, err := b.Ack(ann.MessageID, DecisionPlan, "  "); err == nil {
		t.Fatal("an empty plan was sent")
	}
	if _, _, err := b.Ack(ann.MessageID, DecisionPlan, strings.Repeat("p", MaxTextBytes+1)); err == nil {
		t.Fatal("an oversized plan was sent")
	}
	ack, sent, err := b.Ack(ann.MessageID, DecisionNoop, strings.Repeat("r", 300))
	if err != nil || !sent {
		t.Fatalf("noop ack %v %v", sent, err)
	}
	if ack.ReferenceMessageID != ann.MessageID || ack.To != a.Self().ID || utf8.RuneCountInString(ack.Text()) > MaxReasonRunes {
		t.Fatalf("ack %+v", ack)
	}
	if len(b.PendingAnnounces()) != 0 {
		t.Fatal("still pending after the ack")
	}
	// The announcer gets the ack tied to its announce.
	var in Event
	for deadline := time.Now().Add(5 * time.Second); in.Env.MessageID == "" && time.Now().Before(deadline); {
		step(a)
		select {
		case ev := <-a.Events():
			if ev.Env.Kind == KindAck && !ev.Out {
				in = ev
			}
		case <-time.After(20 * time.Millisecond):
		}
	}
	if in.Question == nil || in.Question.MessageID != ann.MessageID {
		t.Fatalf("ack event %+v", in)
	}
	// noop and plan never answer a broadcast or message.
	msg, err := a.SendMessage(b.Self().ID, "q")
	if err != nil {
		t.Fatal(err)
	}
	b.Mailbox().Observe(msg, time.Now(), true)
	if _, _, err := b.Ack(msg.MessageID, DecisionPlan, "x"); err == nil {
		t.Fatal("plan accepted on a message")
	}
}
