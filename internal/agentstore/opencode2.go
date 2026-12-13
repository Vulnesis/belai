package agentstore

import (
	"context"
	"encoding/json"
	"strings"
)

// opencode 2 keeps its sessions in new tables of the same database:
// session_v2, session_message (a person's text is in data) and session_part
// (what the model wrote, and its tool calls, in order). An older database has
// session, message and part.

// OpenCode2 reports whether db has opencode 2's tables.
func OpenCode2(ctx context.Context, sqlite, db string) (bool, error) {
	rows, err := SQLiteJSON(ctx, sqlite, db, "SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'session_v2';")
	return len(rows) > 0, err
}

const (
	opencode2Sources = "SELECT id, directory, time_created FROM session_v2 ORDER BY time_created DESC LIMIT 5000;"
	opencode2List    = "SELECT s.id AS id, s.title AS name, s.directory AS dir, s.time_updated AS updated, " +
		"(SELECT count(*) FROM session_message m WHERE m.session_id = s.id AND m.type IN ('user','assistant')) AS turns, " +
		"(SELECT coalesce(sum(length(m.data)), 0) FROM session_message m WHERE m.session_id = s.id) + " + // nosec GOSEC-G202 -- a constant query with no values spliced in
		"(SELECT coalesce(sum(length(p.data)), 0) FROM session_part p WHERE p.session_id = s.id) AS size " +
		"FROM session_v2 s WHERE s.parent_id IS NULL ORDER BY s.time_updated DESC LIMIT 5000;"
)

// opencode2Turns are a session's messages. A reply's row is there while it is
// still being written; the latest one is left out, with what was queued
// behind it, until it is complete, so a turn never changes once it was read.
func opencode2Turns(ctx context.Context, sqlite, db, sid string) ([]Turn, error) {
	rows, err := SQLiteJSON(ctx, sqlite, db, "SELECT m.id AS id, m.type AS role, m.time_created AS at, "+
		"json_extract(m.data, '$.text') AS text, json_extract(m.data, '$.time.completed') AS completed, p.data AS part "+
		"FROM session_message m LEFT JOIN session_part p ON p.message_id = m.id AND p.type = 'text' "+
		"WHERE m.session_id = '"+sqlQuote(sid)+"' AND m.type IN ('user','assistant') ORDER BY m.seq, p.ordinal;") // nosec GOSEC-G202 -- sqlite3 CLI script; the id is a quoted literal via sqlQuote
	if err != nil {
		return nil, err
	}
	var turns []Turn
	last, open, cur := -1, false, ""
	for _, r := range rows {
		if id := jsonString(r["id"]); id != cur || len(turns) == 0 {
			cur = id
			t := Turn{Index: len(turns), Role: jsonString(r["role"]), Text: jsonString(r["text"])}
			if n := jsonInt(r["at"]); n > 0 {
				t.At = numberTime(n)
			}
			if t.Role == "assistant" {
				last, open = len(turns), jsonInt(r["completed"]) == 0
			}
			turns = append(turns, t)
		}
		var part struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(jsonString(r["part"])), &part) == nil && part.Text != "" {
			t := &turns[len(turns)-1]
			t.Text = strings.TrimPrefix(t.Text+"\n"+part.Text, "\n")
		}
	}
	if open {
		turns = turns[:last]
	}
	return turns, nil
}
