// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package nativeport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stub is a program that records its argv and the variable env, then runs body.
func stub(t *testing.T, env, body string) (look func(string) (string, error), log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	bin := filepath.Join(dir, "prog")
	script := "#!/bin/sh\necho \"$* $" + env + "\" >> '" + log + "'\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(string) (string, error) { return bin, nil }, log
}

func TestCodexDeleteRunsItsOwnCommandInItsOwnHome(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".codex-or")
	path := put(t, filepath.Join(root, "sessions/2026/09/08/rollout-2026-09-08T22-31-00-"+otherID+".jsonl"), fixture(t, "codex.jsonl"))
	s := Source{Harness: "codex", NativeID: otherID, Path: path}
	look, log := stub(t, "CODEX_HOME", "rm '"+path+"'")
	d, err := PlanDelete(context.Background(), "jsonl-codex", s, Options{LookPath: look})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("planning ran the command")
	}
	if n, err := d.Run(context.Background()); err != nil || n == 0 {
		t.Fatalf("freed %d, %v", n, err)
	}
	if b, _ := os.ReadFile(log); strings.TrimSpace(string(b)) != "delete --force "+otherID+" "+root {
		t.Fatalf("ran %q", b)
	}
}

func TestCodexDeleteRefusals(t *testing.T) {
	root := t.TempDir()
	path := put(t, filepath.Join(root, "sessions/2026/09/08/rollout-2026-09-08T22-31-00-"+otherID+".jsonl"), []byte("a"))
	s := Source{NativeID: otherID, Path: path}
	look, log := stub(t, "CODEX_HOME", "true")
	d, err := PlanDelete(context.Background(), "jsonl-codex", s, Options{LookPath: look})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "still there") {
		t.Fatalf("a delete that did nothing passed: %v", err)
	}
	_ = os.Remove(log)
	put(t, path, []byte("grown"))
	if _, err := d.Run(context.Background()); !errors.Is(err, ErrOwnedChanged) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("the command ran on a changed session")
	}
	none := func(string) (string, error) { return "", errors.New("no") }
	if _, err := PlanDelete(context.Background(), "jsonl-codex", s, Options{LookPath: none}); err == nil {
		t.Fatal("planned without codex")
	}
}

func TestGooseDelete(t *testing.T) {
	bin := sqlite3(t)
	for name, c := range map[string]struct{ extra, threads, threadMsgs string }{
		"own thread":    {"", "0", "0"},
		"shared thread": {"UPDATE sessions SET thread_id = 'th1' WHERE id = '20260905_2'; INSERT INTO thread_messages (thread_id, session_id, message_id, role, content_json, created_timestamp) VALUES ('th1', '20260905_2', 'm3', 'user', '[]', 1);", "1", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "goose/sessions/sessions.db")
			buildDB(t, bin, "goose.sql", db, c.extra)
			d, err := PlanDelete(context.Background(), "sqlite-goose", Source{NativeID: "20260905_1", Path: db}, Options{SQLite: bin})
			if err != nil {
				t.Fatal(err)
			}
			if d.Rows == 0 || d.RowsSHA256 == "" {
				t.Fatalf("plan = %+v", d)
			}
			if _, err := d.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			for q, want := range map[string]string{
				"SELECT group_concat(id) FROM sessions;":         "20260905_2",
				"SELECT group_concat(message_id) FROM messages;": "m3",
				"SELECT count(*) FROM threads;":                  c.threads,
				"SELECT count(*) FROM thread_messages;":          c.threadMsgs,
			} {
				if got := query(t, bin, db, q); got != want {
					t.Errorf("%s = %q, want %q", q, got, want)
				}
			}
		})
	}
}

// goose 1.62 has no threads, and keeps a session's usage and tags in tables
// of their own.
func TestGooseDeleteWithoutThreads(t *testing.T) {
	bin := sqlite3(t)
	db := filepath.Join(t.TempDir(), "goose/sessions/sessions.db")
	buildDB(t, bin, "goose.sql", db, `DROP TABLE thread_messages; DROP TABLE threads; ALTER TABLE sessions DROP COLUMN thread_id;
		CREATE TABLE usage_ledger (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE);
		CREATE TABLE session_tags (session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, key TEXT NOT NULL);
		INSERT INTO usage_ledger (session_id) VALUES ('20260905_1'), ('20260905_2');
		INSERT INTO session_tags VALUES ('20260905_1', 'a'), ('20260905_2', 'b');`)
	d, err := PlanDelete(context.Background(), "sqlite-goose", Source{NativeID: "20260905_1", Path: db}, Options{SQLite: bin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"SELECT group_concat(id) FROM sessions;":             "20260905_2",
		"SELECT group_concat(message_id) FROM messages;":     "m3",
		"SELECT group_concat(session_id) FROM usage_ledger;": "20260905_2",
		"SELECT group_concat(key) FROM session_tags;":        "b",
	} {
		if got := query(t, bin, db, q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
}

func TestRowsDeleteRefusesAChangedSession(t *testing.T) {
	bin := sqlite3(t)
	db := filepath.Join(t.TempDir(), "goose/sessions/sessions.db")
	buildDB(t, bin, "goose.sql", db, "")
	d, err := PlanDelete(context.Background(), "sqlite-goose", Source{NativeID: "20260905_1", Path: db}, Options{SQLite: bin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(context.Background(), bin, "UPDATE messages SET role = 'x' WHERE message_id = 'm1';", db); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Run(context.Background()); !errors.Is(err, ErrOwnedChanged) {
		t.Fatalf("err = %v", err)
	}
	if got := query(t, bin, db, "SELECT count(*) FROM sessions;"); got != "2" {
		t.Fatalf("sessions = %s", got)
	}
}

func TestOpenCodeDeleteUsesItsOwnCommand(t *testing.T) {
	bin := sqlite3(t)
	data := t.TempDir()
	db := filepath.Join(data, "opencode/opencode.db")
	buildDB(t, bin, "opencode.sql", db, "")
	look, log := stub(t, "XDG_DATA_HOME", "'"+bin+"' '"+db+"' \"DELETE FROM session WHERE id = 'ses_1' OR parent_id = 'ses_1';\"")
	s := Source{NativeID: "ses_1", Path: db}
	d, err := PlanDelete(context.Background(), "sqlite-opencode", s, Options{SQLite: bin, LookPath: look})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Notes) != 1 || !strings.Contains(d.Notes[0], "1 child") {
		t.Fatalf("notes = %v", d.Notes)
	}
	if _, err := d.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(log); strings.TrimSpace(string(b)) != "session delete --standalone ses_1 "+data {
		t.Fatalf("ran %q", b)
	}
	old := filepath.Join(t.TempDir(), ".opencode/opencode.db")
	buildDB(t, bin, "opencode.sql", old, "")
	s.Path = old
	if _, err := PlanDelete(context.Background(), "sqlite-opencode", s, Options{SQLite: bin, LookPath: look}); err == nil {
		t.Fatal("the older database was accepted")
	}
}

func TestDeleteUnknownFormats(t *testing.T) {
	for _, f := range []string{"json-vscode", "json-gemini", "md-aider", "json-generic", ""} {
		if _, err := PlanDelete(context.Background(), f, Source{NativeID: ownedID, Path: "/x"}, Options{}); err == nil {
			t.Errorf("%q was accepted", f)
		}
	}
}
