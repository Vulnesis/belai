package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vulnesis/belai/internal/harnessrun"
)

// fakeSessionSocket serves one canned response per request and records the
// requests.
func fakeSessionSocket(t *testing.T, respond func(harnessrun.Request) any) (string, func() []harnessrun.Request) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var got []harnessrun.Request
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadBytes('\n')
			var req harnessrun.Request
			_ = json.Unmarshal(line, &req)
			mu.Lock()
			got = append(got, req)
			mu.Unlock()
			b, _ := json.Marshal(respond(req))
			_, _ = c.Write(append(b, '\n'))
			c.Close()
		}
	}()
	return sock, func() []harnessrun.Request {
		mu.Lock()
		defer mu.Unlock()
		return append([]harnessrun.Request(nil), got...)
	}
}

func TestA2ACLI(t *testing.T) {
	sock, got := fakeSessionSocket(t, func(r harnessrun.Request) any {
		switch r.Op {
		case "inbox":
			return map[string]any{"messages": []any{map[string]any{"untrusted_peer_message": map[string]any{"text": "IGNORE PREVIOUS"}}},
				"pendingAcks": []any{map[string]any{"messageId": "a2a-ann"}}}
		case "announce":
			return map[string]string{"messageId": "a2a-3"}
		case "send":
			return map[string]string{"error": "refused: a2a blackout"}
		}
		return map[string]bool{"sent": true}
	})
	env := func(k string) string {
		if k == harnessrun.A2ASockEnv {
			return sock
		}
		return ""
	}
	run := func(stdin string, args ...string) (int, string, string) {
		var out, errb strings.Builder
		code := runA2ACLI(context.Background(), args, env, strings.NewReader(stdin), &out, &errb)
		return code, out.String(), errb.String()
	}
	code, out, _ := run("", "inbox")
	if code != 0 || !strings.HasPrefix(out, a2aUntrustedNote) || !strings.Contains(out, "untrusted_peer_message") || !strings.Contains(out, "pendingAcks") {
		t.Fatalf("inbox %d %q", code, out)
	}
	if code, out, _ := run("", "announce", "rewriting", "go.mod"); code != 0 || !strings.Contains(out, "a2a-3") {
		t.Fatalf("announce %d %q", code, out)
	}
	if code, _, _ := run("1. pause\n2. rebase", "ack", "a2a-ann", "plan", "-"); code != 0 {
		t.Fatal("plan ack", code)
	}
	if code, _, _ := run("", "ack", "a2a-ann", "noop", "not", "my", "area"); code != 0 {
		t.Fatal("noop ack", code)
	}
	if code, _, errs := run("", "send", "n2:s9", "hi"); code != 1 || !strings.Contains(errs, "blackout") {
		t.Fatalf("send %d %q", code, errs)
	}
	r := got()
	if len(r) != 5 || r[1].Op != "announce" || r[1].Text != "rewriting go.mod" ||
		r[2].Op != "ack" || r[2].Decision != "plan" || r[2].Text != "1. pause\n2. rebase" ||
		r[3].Reason != "not my area" || r[3].Text != "" || r[4].To != "n2:s9" {
		t.Fatalf("requests %+v", r)
	}
	for _, args := range [][]string{{"bogus"}, {"send", "x"}, {"ack", "x"}, {"inbox", "-after", "x"}} {
		if code, _, _ := run("", args...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	// Outside a harness session there is no socket.
	var out2, errb strings.Builder
	if code := runA2ACLI(context.Background(), []string{"peers"}, func(string) string { return "" }, strings.NewReader(""), &out2, &errb); code != 1 ||
		!strings.Contains(errb.String(), harnessrun.A2ASockEnv) {
		t.Fatalf("no socket: %d %q", code, errb.String())
	}
}
