CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP);
INSERT INTO schema_version (version) VALUES (9), (10);
CREATE TABLE threads (id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT 'New Chat', user_set_name BOOLEAN DEFAULT FALSE, working_dir TEXT,
  created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, archived_at TIMESTAMP, metadata_json TEXT DEFAULT '{}');
CREATE TABLE sessions (id TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', description TEXT NOT NULL DEFAULT '', user_set_name BOOLEAN DEFAULT FALSE,
  session_type TEXT NOT NULL DEFAULT 'user', working_dir TEXT NOT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
  updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, extension_data TEXT DEFAULT '{}', total_tokens INTEGER, provider_name TEXT,
  goose_mode TEXT NOT NULL DEFAULT 'auto', thread_id TEXT);
CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, message_id TEXT, session_id TEXT NOT NULL REFERENCES sessions(id), role TEXT NOT NULL,
  content_json TEXT NOT NULL, created_timestamp INTEGER NOT NULL, timestamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP, tokens INTEGER, metadata_json TEXT);
CREATE TABLE thread_messages (id INTEGER PRIMARY KEY AUTOINCREMENT, thread_id TEXT NOT NULL REFERENCES threads(id), session_id TEXT, message_id TEXT,
  role TEXT NOT NULL, content_json TEXT NOT NULL, created_timestamp INTEGER NOT NULL, metadata_json TEXT DEFAULT '{}');
INSERT INTO threads (id, name, working_dir) VALUES ('th1', 'Fix the nonce', '/home/u/proj/belai');
INSERT INTO sessions (id, name, working_dir, updated_at, thread_id) VALUES ('20260905_1', 'Fix the nonce', '/home/u/proj/belai', '2026-09-05 10:00:00', 'th1');
INSERT INTO sessions (id, name, working_dir, updated_at) VALUES ('20260905_2', '', '/home/u/other', '2026-09-05 09:00:00');
INSERT INTO messages (message_id, session_id, role, content_json, created_timestamp) VALUES
  ('m1', '20260905_1', 'user', '[{"type":"text","text":"where is the nonce"}]', 1788602400),
  ('m2', '20260905_1', 'assistant', '[{"type":"text","text":"in the delimiters; it''s a | pipe"}]', 1788602401),
  ('m3', '20260905_2', 'user', '[{"type":"text","text":"list the files"}]', 1788598800);
INSERT INTO thread_messages (thread_id, session_id, message_id, role, content_json, created_timestamp) VALUES
  ('th1', '20260905_1', 'm1', 'user', '[{"type":"text","text":"where is the nonce"}]', 1788602400);
