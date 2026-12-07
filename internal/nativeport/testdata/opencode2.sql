CREATE TABLE "migration" (id TEXT PRIMARY KEY, time_completed INTEGER NOT NULL);
INSERT INTO migration VALUES ('20261203211648_session_parent_time_updated', 1);
CREATE TABLE project (id text PRIMARY KEY, worktree text NOT NULL, vcs text, name text, time_created integer NOT NULL, time_updated integer NOT NULL, sandboxes text NOT NULL);
CREATE TABLE event_sequence (aggregate_id text PRIMARY KEY, seq integer NOT NULL, owner_id text);
CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL REFERENCES project(id) ON DELETE CASCADE, workspace_id text, parent_id text,
  fork_session_id text, fork_boundary text, slug text NOT NULL, directory text NOT NULL, title text, version text NOT NULL, share_url text,
  time_created integer NOT NULL, time_updated integer NOT NULL);
CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL REFERENCES session_v2(id) ON DELETE CASCADE, type text NOT NULL, seq integer NOT NULL,
  time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);
CREATE UNIQUE INDEX session_message_session_seq_idx ON session_message (session_id, seq);
CREATE TABLE session_part (message_id text NOT NULL REFERENCES session_message(id) ON DELETE CASCADE, session_id text NOT NULL REFERENCES session_v2(id) ON DELETE CASCADE,
  ordinal integer NOT NULL, type text NOT NULL, call_id text, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL, PRIMARY KEY(message_id, ordinal));
INSERT INTO project VALUES ('proj1', '/home/u/proj/belai', 'git', 'belai', 1, 1, '[]');
INSERT INTO event_sequence VALUES ('proj1', 0, NULL), ('ses_1', 13, 'own1');
INSERT INTO session_v2 VALUES ('ses_1', 'proj1', NULL, NULL, NULL, NULL, 'nonce', '/home/u/proj/belai', 'Find the nonce rule', '2.4.5', 'https://example.invalid/s/1', 1788602400000, 1788602460000);
INSERT INTO session_v2 VALUES ('ses_child', 'proj1', NULL, 'ses_1', NULL, NULL, 'sub', '/home/u/proj/belai', 'subagent', '2.4.5', NULL, 1788602400000, 1788602460000);
INSERT INTO session_message VALUES ('msg_1', 'ses_1', 'user', 4, 1788602400000, 1788602400000, '{"time":{"created":1788602400000},"text":"where is the nonce","files":[]}');
INSERT INTO session_message VALUES ('msg_2', 'ses_1', 'assistant', 7, 1788602401000, 1788602401000, '{"time":{"created":1788602401000,"completed":1788602402000},"agent":"build","content":[]}');
INSERT INTO session_part VALUES ('msg_2', 'ses_1', 0, 'tool', 'call_1', 1788602401000, 1788602401000, '{"type":"tool","id":"call_1","name":"read","state":{"status":"completed","input":{"path":"/home/u/proj/belai"}}}');
INSERT INTO session_part VALUES ('msg_2', 'ses_1', 1, 'text', NULL, 1788602401000, 1788602401000, '{"type":"text","text":"in the delimiters"}');
