package nativeport

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// opencode 2's tables: the session, its messages, its parts and its counter
// follow under fresh ids where they clash; the share link stays behind.
func TestOpenCode2RoundTrip(t *testing.T) {
	bin := sqlite3(t)
	src, dstHome, dstCwd := t.TempDir(), t.TempDir(), t.TempDir()
	srcDB := filepath.Join(src, ".local/share/opencode/opencode.db")
	dstDB := filepath.Join(dstHome, ".local/share/opencode/opencode.db")
	buildDB(t, bin, "opencode2.sql", srcDB, "")
	buildDB(t, bin, "opencode2.sql", dstDB, "")
	from := Source{Harness: "opencode", NativeID: "ses_1", Path: srcDB, Cwd: srcCwd}
	p, res, err := roundTrip(t, from, "sqlite-opencode", Target{Home: dstHome, Cwd: dstCwd}, Options{SQLite: bin})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.NativeID, "ses_1-") {
		t.Fatalf("session not remapped: %+v", res)
	}
	for q, want := range map[string]string{
		"SELECT count(*) FROM project;":                                                                                                               "1",
		"SELECT directory || coalesce(share_url, '') FROM session_v2 WHERE id = :id;":                                                                 dstCwd,
		"SELECT seq || coalesce(owner_id, '') FROM event_sequence WHERE aggregate_id = :id;":                                                          "13",
		"SELECT count(*) FROM session_message WHERE session_id = :id;":                                                                                "2",
		"SELECT count(*) FROM session_part p JOIN session_message m ON m.id = p.message_id AND m.session_id = p.session_id WHERE p.session_id = :id;": "2",
		"SELECT json_extract(data, '$.state.input.path') FROM session_part WHERE session_id = :id AND type = 'tool';":                                 dstCwd,
		"SELECT count(*) FROM session_message WHERE session_id = 'ses_1';":                                                                            "2",
		"PRAGMA foreign_key_check;": "",
	} {
		if got := query(t, bin, dstDB, strings.ReplaceAll(q, ":id", "'"+res.NativeID+"'")); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}

	// A host whose opencode still has the older tables refuses it.
	old := t.TempDir()
	buildDB(t, bin, "opencode.sql", filepath.Join(old, ".local/share/opencode/opencode.db"), "")
	d, _ := For("sqlite-opencode")
	if _, err := d.Import(context.Background(), p, Target{Home: old, Cwd: old}, Options{SQLite: bin}); !errors.Is(err, ErrSchema) {
		t.Errorf("older store: %v", err)
	}
}

func TestOpenCode2Delete(t *testing.T) {
	bin := sqlite3(t)
	db := filepath.Join(t.TempDir(), "opencode/opencode.db")
	buildDB(t, bin, "opencode2.sql", db, "")
	s := Source{NativeID: "ses_1", Path: db}

	// A command that reports success and deletes nothing is not believed.
	look, _ := stub(t, "XDG_DATA_HOME", "")
	d, err := PlanDelete(context.Background(), "sqlite-opencode", s, Options{SQLite: bin, LookPath: look})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Notes) != 1 || !strings.Contains(d.Notes[0], "1 child") {
		t.Fatalf("notes = %v", d.Notes)
	}
	if _, err := d.Run(context.Background()); err == nil {
		t.Fatal("a session still in the store was reported deleted")
	}

	look, _ = stub(t, "XDG_DATA_HOME", "'"+bin+"' '"+db+"' \"DELETE FROM session_v2 WHERE id = 'ses_1' OR parent_id = 'ses_1';\"")
	if d, err = PlanDelete(context.Background(), "sqlite-opencode", s, Options{SQLite: bin, LookPath: look}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}
