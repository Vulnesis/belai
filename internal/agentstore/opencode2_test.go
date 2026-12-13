// nosec GOSEC-G204 -- tests run fixed programs (go, git, the built binaries) with argv

package agentstore

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestOpenCode2(t *testing.T) {
	home := t.TempDir()
	db := filepath.Join(home, ".local/share/opencode/opencode.db")
	sqlite := sqliteFixture(t, "opencode2.sql", db)
	r := newTestRegistry(home, home)
	r.sqlite = sqlite
	got, err := r.ListSessions(context.Background(), ListQuery{Agents: []string{"opencode"}})
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if s := got[0]; s.SessionID != "ses_1" || s.Turns != 2 || s.Size == 0 || s.Title != "Find the nonce rule" || s.Project != "/home/u/proj/belai" {
		t.Errorf("listed %+v", s)
	}
	srcs, err := SQLiteSessions(sqlite, FormatSQLiteOpenCode, db)
	if err != nil || len(srcs) != 2 {
		t.Fatalf("sources %+v, %v", srcs, err)
	}

	src := Source{Format: FormatSQLiteOpenCode, Path: db, SessionID: "ses_1"}
	read := func(want ...string) {
		t.Helper()
		turns, err := SQLiteTurns(sqlite, src)
		if err != nil || len(turns) != len(want) {
			t.Fatalf("turns %+v, %v; want %q", turns, err, want)
		}
		for i, w := range want {
			if turns[i].Role+": "+turns[i].Text != w || turns[i].Index != i || turns[i].At.IsZero() {
				t.Errorf("turn %d = %+v, want %q", i, turns[i], w)
			}
		}
	}
	run := func(q string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, q).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	first := []string{"user: where is the nonce", "assistant: in the\ndelimiters"}
	read(first...)

	// A reply being written, and a prompt queued behind it, wait for its end.
	run(`INSERT INTO session_message VALUES ('msg_4', 'ses_1', 'assistant', 20, 1788602500000, 1, '{"time":{"created":1}}');
	INSERT INTO session_part VALUES ('msg_4', 'ses_1', 0, 'text', NULL, 1, 1, '{"type":"text","text":"hal"}');
	INSERT INTO session_message VALUES ('msg_5', 'ses_1', 'user', 21, 1788602501000, 1, '{"text":"next"}');`)
	read(first...)
	run(`UPDATE session_part SET data = '{"type":"text","text":"half done"}' WHERE message_id = 'msg_4';
	UPDATE session_message SET data = '{"time":{"created":1,"completed":2}}' WHERE id = 'msg_4';`)
	read(append(first, "assistant: half done", "user: next")...)
}
