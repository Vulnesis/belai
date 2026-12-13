// nosec GOSEC-G304,GOSEC-G204 GOSEC-G702 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built; tests run fixed programs (go, git, the built binaries) with argv

//go:build !windows

package harnessrun

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/a2a"
	"github.com/vulnesis/belai/internal/harness"
)

// The ack tool's enum is every decision a2a takes, noop and plan included.
func TestAckSchemaEnumIsA2ADecisions(t *testing.T) {
	var ack *tool
	for i := range bridgeTools {
		if bridgeTools[i].Name == "ack" {
			ack = &bridgeTools[i]
		}
	}
	if ack == nil {
		t.Fatal("no ack tool")
	}
	d := ack.InputSchema["properties"].(map[string]any)["decision"].(map[string]any)
	if got := d["enum"].([]string); !slices.Equal(got, a2a.Decisions()) || !slices.Contains(got, "noop") || !slices.Contains(got, "plan") {
		t.Fatalf("enum %v, want %v", got, a2a.Decisions())
	}
	names := map[string]bool{}
	for _, tl := range bridgeTools {
		names[tl.Name] = true
	}
	for _, n := range []string{"peers", "send", "announce", "inbox", "reply", "ack"} {
		if !names[n] {
			t.Errorf("no %s tool", n)
		}
	}
	// The plan argument becomes the request's text.
	req, err := toolRequest("ack", json.RawMessage(`{"messageId":"a2a-x","decision":"plan","plan":"1. pause"}`))
	if err != nil || req.Text != "1. pause" || req.Decision != "plan" {
		t.Fatalf("%+v %v", req, err)
	}
	if req, err := toolRequest("announce", json.RawMessage(`{"text":"hi"}`)); err != nil || req.Op != "announce" || req.Text != "hi" {
		t.Fatalf("%+v %v", req, err)
	}
}

// announce, inbox with pendingAcks, ack noop and plan, and the refusals in
// the blackout and while the factory is stopped.
func TestBridgeAnnounceAndAcks(t *testing.T) {
	fa := &fakeA2A{}
	e := setup(t, func(c *Config) { c.A2A = fa })
	e.waitFor("answer", func() bool { return e.mirror.has("assistant", "done list") })
	sock := e.sess.Load().sock
	ctx := context.Background()
	call := func(r Request) map[string]any {
		var out map[string]any
		if err := Call(ctx, sock, r, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := call(Request{Op: "announce", Text: "rewriting go.mod"}); out["messageId"] != "a2a-3" {
		t.Fatal(out)
	}
	for _, bad := range []Request{{Op: "announce", Text: " "}, {Op: "announce", Text: strings.Repeat("a", MaxA2AText+1)}} {
		if out := call(bad); out["error"] == nil {
			t.Fatalf("accepted %q", bad.Text)
		}
	}
	out := call(Request{Op: "inbox"})
	if p, ok := out["pendingAcks"].([]any); !ok || len(p) != 1 || p[0].(map[string]any)["messageId"] != "a2a-ann" {
		t.Fatal(out)
	}
	call(Request{Op: "ack", MessageID: "a2a-ann", Decision: "noop", Reason: strings.Repeat("r", 300)})
	call(Request{Op: "ack", MessageID: "a2a-ann", Decision: "plan", Reason: "short", Text: "1. pause\n2. rebase"})
	if out := call(Request{Op: "ack", MessageID: "a2a-ann", Decision: "plan", Text: strings.Repeat("p", MaxA2AText+1)}); out["error"] == nil {
		t.Fatal("an oversized plan was accepted")
	}
	fa.mu.Lock()
	acks := slices.Clone(fa.acks)
	fa.mu.Unlock()
	if len(acks) != 2 || !strings.HasPrefix(acks[0], "a2a-ann|noop|") || len([]rune(strings.SplitN(acks[0], "|", 3)[2])) > a2a.MaxReasonRunes ||
		acks[1] != "a2a-ann|plan|1. pause\n2. rebase" {
		t.Fatalf("acks %q", acks)
	}
	fa.blackout.Store(true)
	if out := call(Request{Op: "announce", Text: "x"}); !strings.Contains(out["error"].(string), "blackout") {
		t.Fatal(out)
	}
	if out := call(Request{Op: "ack", MessageID: "a2a-ann", Decision: "noop"}); out["error"] == nil {
		t.Fatal("ack in the blackout", out)
	}
	fa.blackout.Store(false)
	e.stop.Store(true)
	if out := call(Request{Op: "announce", Text: "x"}); !strings.Contains(out["error"].(string), "stopped") {
		t.Fatal(out)
	}
	if fa.announced.Load() != 1 {
		t.Fatalf("%d announces reached the node", fa.announced.Load())
	}
}

// An inbox item carries its ids; the notice is typed once per idle period
// and holds no peer bytes.
func TestBridgeQueuesEnvelopesAndNoticesOnce(t *testing.T) {
	fa := &fakeA2A{}
	e := setup(t, func(c *Config) { c.A2A = fa })
	e.waitFor("answer", func() bool { return e.mirror.has("assistant", "done list") })
	s := e.sess.Load()
	ls := LinkSession{b: s.bridge}
	env := a2a.Envelope{Kind: a2a.KindAnnounce, MessageID: "a2a-01ann000000000000000000000",
		Agent: a2a.AgentCard{ID: "h:s", Profile: "peer", SessionID: "dddddd"}}
	ls.PeerEnvelope(env, a2a.KindAnnounce, "PEER ANNOUNCE BYTES")
	ls.PeerEnvelope(a2a.Envelope{Kind: a2a.KindAck, MessageID: "a2a-01ack000000000000000000000", ReferenceMessageID: "a2a-mine",
		Decision: "plan", Agent: env.Agent}, a2a.KindAck, "PEER PLAN BYTES")
	var out map[string]any
	if err := Call(context.Background(), s.sock, Request{Op: "inbox"}, &out); err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatal(out)
	}
	ack := msgs[1].(map[string]any)["untrusted_peer_message"].(map[string]any)
	if ack["kind"] != "ack" || ack["replyTo"] != "a2a-mine" || ack["decision"] != "plan" || ack["messageId"] == "" {
		t.Fatalf("ack item %v", ack)
	}
	e.waitFor("notice typed", func() bool { return e.mirror.has("user", "peer message waiting") })
	n := 0
	for _, en := range e.mirror.all() {
		if en.Type == "user" && strings.Contains(en.Content, "peer message waiting") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d notices for two items", n)
	}
	raw, _ := os.ReadFile(e.raw)
	if strings.Contains(string(raw), "PEER ANNOUNCE") || strings.Contains(string(raw), "PEER PLAN") {
		t.Fatal("peer text typed into the harness")
	}
}

// No notice line ever carries peer bytes: each is a fixed string naming the
// route only.
func TestNoticeLinesAreFixed(t *testing.T) {
	for _, l := range noticeLines {
		if !strings.HasPrefix(l, "[belai] ") || strings.ContainsAny(l, "\n\r\x1b") || len(l) > 120 {
			t.Errorf("notice %q", l)
		}
	}
	if !strings.Contains(NoticeLineCLI, "belai a2a inbox") {
		t.Fatal(NoticeLineCLI)
	}
}

// The socket's peer rule: this account, and this process or one of the
// harness's.
func TestAllowedPeer(t *testing.T) {
	// pid -> ppid, pgrp, sid
	table := map[int][3]int{
		100: {1, 100, 100},   // the harness (session leader)
		200: {100, 100, 100}, // its MCP server
		300: {200, 300, 300}, // a detached grandchild (own group and session)
		400: {1, 400, 400},   // an unrelated process
		500: {1, 100, 100},   // reparented, still in the harness's group
		600: {50, 600, 600},  // a child of this process, not the harness's
	}
	stat := func(pid int) (int, int, int, bool) {
		r, ok := table[pid]
		return r[0], r[1], r[2], ok
	}
	cases := []struct {
		pid, uid, harness int
		want              bool
	}{
		{50, 1000, 100, true}, // this process
		{200, 1000, 100, true},
		{300, 1000, 100, true},
		{500, 1000, 100, true},
		{400, 1000, 100, false},
		{600, 1000, 100, false},
		{200, 0, 100, false},    // another account
		{200, 1000, 0, false},   // no harness yet
		{-1, -1, 100, false},    // unreadable credentials
		{999, 1000, 100, false}, // gone
	}
	for _, c := range cases {
		if got := allowedPeer(c.pid, c.uid, 50, c.harness, 1000, stat); got != c.want {
			t.Errorf("pid %d uid %d harness %d: %v, want %v", c.pid, c.uid, c.harness, got, c.want)
		}
	}
}

// TestHelperSocketCall is run as a child process by
// TestSocketRefusesOutsiders: it calls the socket named in its environment.
func TestHelperSocketCall(t *testing.T) {
	sock := os.Getenv("BELAI_TEST_SOCK_CALL")
	if sock == "" {
		t.Skip("helper")
	}
	var out map[string]any
	if err := Call(context.Background(), sock, Request{Op: "peers"}, &out); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	os.Stdout.Write(append([]byte("RESULT "), b...))
}

// A process of this account that is neither this process nor the harness's
// is refused on Linux.
func TestSocketRefusesOutsiders(t *testing.T) {
	if _, _, ok := peerCred(nil); !ok && !linuxPeerCred() {
		t.Skip("no SO_PEERCRED here")
	}
	fa := &fakeA2A{}
	e := setup(t, func(c *Config) { c.A2A = fa })
	e.waitFor("answer", func() bool { return e.mirror.has("assistant", "done list") })
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperSocketCall$", "-test.v")
	cmd.Env = append(os.Environ(), "BELAI_TEST_SOCK_CALL="+e.sess.Load().sock)
	out, _ := cmd.CombinedOutput()
	// Refused: the helper reads the refusal, or, when the server closes
	// first, fails its write (broken pipe, reset). Served would print a
	// RESULT without the refusal.
	if strings.Contains(string(out), "RESULT ") && !strings.Contains(string(out), "not part of this session") {
		t.Fatalf("an outside caller was served: %s", out)
	}
	if !strings.Contains(string(out), "not part of this session") &&
		!strings.Contains(string(out), "broken pipe") &&
		!strings.Contains(string(out), "connection reset") {
		t.Fatalf("the outside call failed for another reason: %s", out)
	}
	if strings.Contains(string(out), "@belai·abc") {
		t.Fatal("peers leaked to an outside caller")
	}
}

// Every MCP dialect writes its golden config, in belai's own directory.
func TestWireDialectGoldens(t *testing.T) {
	const exe, sock = "/x/belai", "/s/sock"
	cases := map[string]struct {
		wire harness.Wire
		file string
		json string
		cmd  string
		env  string
	}{
		"claude file":   {harness.Wire{How: "flag-file", Flag: "--mcp-config", Dialect: "claude"}, "mcp.json", `{"mcpServers":{"belai":{"args":["a2a-mcp","--sock","/s/sock"],"command":"/x/belai"}}}`, "", ""},
		"claude env":    {harness.Wire{How: "env-file", Env: "GEMINI_CLI_SYSTEM_SETTINGS_PATH", Dialect: "claude", Conf: harness.ConfUnverified}, "mcp.json", `{"mcpServers":{"belai":{"args":["a2a-mcp","--sock","/s/sock"],"command":"/x/belai"}}}`, "", "GEMINI_CLI_SYSTEM_SETTINGS_PATH"},
		"copilot json":  {harness.Wire{How: "flag-json", Flag: "--additional-mcp-config", Dialect: "copilot"}, "", `{"mcpServers":{"belai":{"args":["a2a-mcp","--sock","/s/sock"],"command":"/x/belai","tools":["*"],"type":"local"}}}`, "", ""},
		"codex":         {harness.Wire{How: "flag-cmd", Flag: "-c", Dialect: "codex"}, "", "", `mcp_servers.belai={command="/x/belai",args=["a2a-mcp","--sock","/s/sock"]}`, ""},
		"goose":         {harness.Wire{How: "flag-cmd", Flag: "--with-extension", Dialect: "goose"}, "", "", "/x/belai a2a-mcp --sock /s/sock", ""},
		"opencode":      {harness.Wire{How: "env-file", Env: "OPENCODE_CONFIG", Dialect: "opencode"}, "opencode.json", `{"mcp":{"belai":{"command":["/x/belai","a2a-mcp","--sock","/s/sock"],"enabled":true,"type":"local"}}}`, "", "OPENCODE_CONFIG"},
		"opencode kilo": {harness.Wire{How: "env-file", Env: "KILO_CONFIG", Dialect: "opencode", Conf: harness.ConfUnverified}, "opencode.json", `{"mcp":{"belai":{"command":["/x/belai","a2a-mcp","--sock","/s/sock"],"enabled":true,"type":"local"}}}`, "", "KILO_CONFIG"},
	}
	for name, c := range cases {
		dir := filepath.Join(t.TempDir(), "s")
		w := c.wire
		l := &harness.Launch{Tier: harness.TierPTY, Conf: harness.ConfHost, Bins: []string{"x"}, Argv: []string{"{bin}"}, MCP: &w}
		got, err := Wire(l, dir, exe, sock, true)
		if err != nil || !got.A2A {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
		if c.file != "" {
			if got.MCPFile != filepath.Join(dir, c.file) {
				t.Fatalf("%s: file %q", name, got.MCPFile)
			}
			b, _ := os.ReadFile(got.MCPFile)
			var a, want any
			_ = json.Unmarshal(b, &a)
			_ = json.Unmarshal([]byte(c.json), &want)
			ab, _ := json.Marshal(a)
			wb, _ := json.Marshal(want)
			if string(ab) != string(wb) {
				t.Errorf("%s: %s, want %s", name, ab, wb)
			}
		} else if c.json != "" {
			var a, want any
			_ = json.Unmarshal([]byte(got.MCPJSON), &a)
			_ = json.Unmarshal([]byte(c.json), &want)
			ab, _ := json.Marshal(a)
			wb, _ := json.Marshal(want)
			if string(ab) != string(wb) {
				t.Errorf("%s: %s, want %s", name, ab, wb)
			}
		}
		if got.MCPCmd != c.cmd {
			t.Errorf("%s: cmd %q, want %q", name, got.MCPCmd, c.cmd)
		}
		if c.env != "" && !slices.Contains(got.Env, c.env+"="+got.MCPFile) {
			t.Errorf("%s: env %v", name, got.Env)
		}
	}
}
