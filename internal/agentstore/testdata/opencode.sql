CREATE TABLE "migration" (id TEXT PRIMARY KEY, time_completed INTEGER NOT NULL);
INSERT INTO migration VALUES ('20260101000000_init', 1), ('20260605042240_add_context_epoch_agent', 2);
CREATE TABLE project (id text PRIMARY KEY, worktree text NOT NULL, vcs text, name text, time_created integer NOT NULL, time_updated integer NOT NULL, sandboxes text NOT NULL);
CREATE TABLE session (id text PRIMARY KEY, project_id text NOT NULL, parent_id text, slug text NOT NULL, directory text NOT NULL, title text NOT NULL,
  version text NOT NULL, share_url text, time_created integer NOT NULL, time_updated integer NOT NULL,
  CONSTRAINT fk_session_project FOREIGN KEY (project_id) REFERENCES project(id) ON DELETE CASCADE);
CREATE TABLE message (id text PRIMARY KEY, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL,
  CONSTRAINT fk_message_session FOREIGN KEY (session_id) REFERENCES session(id) ON DELETE CASCADE);
CREATE TABLE part (id text PRIMARY KEY, message_id text NOT NULL, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL,
  CONSTRAINT fk_part_message FOREIGN KEY (message_id) REFERENCES message(id) ON DELETE CASCADE);
CREATE TABLE todo (session_id text NOT NULL, content text NOT NULL, status text NOT NULL, priority text NOT NULL, position integer NOT NULL,
  time_created integer NOT NULL, time_updated integer NOT NULL, CONSTRAINT todo_pk PRIMARY KEY(session_id, position),
  CONSTRAINT fk_todo_session FOREIGN KEY (session_id) REFERENCES session(id) ON DELETE CASCADE);
CREATE TABLE session_share (session_id text PRIMARY KEY, id text NOT NULL, secret text NOT NULL, url text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL,
  CONSTRAINT fk_share_session FOREIGN KEY (session_id) REFERENCES session(id) ON DELETE CASCADE);
INSERT INTO project VALUES ('proj1', '/home/u/proj/belai', 'git', 'belai', 1, 1, '[]');
INSERT INTO session VALUES ('ses_1', 'proj1', NULL, 'nonce', '/home/u/proj/belai', 'Find the nonce rule', '1.0.0', NULL, 1788602400000, 1788602460000);
INSERT INTO session VALUES ('ses_child', 'proj1', 'ses_1', 'sub', '/home/u/proj/belai', 'subagent', '1.0.0', NULL, 1788602400000, 1788602460000);
INSERT INTO message VALUES ('msg_1', 'ses_1', 1788602400000, 1788602400000, '{"id":"msg_1","sessionID":"ses_1","role":"user","path":{"cwd":"/home/u/proj/belai","root":"/home/u/proj/belai"}}');
INSERT INTO message VALUES ('msg_2', 'ses_1', 1788602401000, 1788602401000, '{"id":"msg_2","sessionID":"ses_1","role":"assistant"}');
INSERT INTO part VALUES ('prt_1', 'msg_1', 'ses_1', 1788602400000, 1788602400000, '{"type":"text","text":"where is the nonce","messageID":"msg_1","sessionID":"ses_1"}');
INSERT INTO part VALUES ('prt_2', 'msg_2', 'ses_1', 1788602401000, 1788602401000, '{"type":"text","text":"in the delimiters","messageID":"msg_2","sessionID":"ses_1"}');
INSERT INTO todo VALUES ('ses_1', 'check the hash', 'pending', 'high', 0, 1, 1);
INSERT INTO session_share VALUES ('ses_1', 'sh1', 'TOPSECRET', 'https://example.invalid/s/1', 1, 1);
