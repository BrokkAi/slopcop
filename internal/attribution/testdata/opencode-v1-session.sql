-- SYNTHESIZED, not a captured session. The table definitions are those
-- OpenCode 1.18.26 creates (read from a 1.18.26 opencode.db), and the row
-- data follows packages/schema/src/v1/session.ts (assistant messages and
-- tool parts) and the edit, write and apply_patch tools in
-- packages/opencode/src/tool/ at github.com/anomalyco/opencode@v1.18.26.
-- {{repo}} is the repository under test.
CREATE TABLE `session` (
  `id` text PRIMARY KEY,
  `project_id` text NOT NULL,
  `workspace_id` text,
  `parent_id` text,
  `slug` text NOT NULL,
  `directory` text NOT NULL,
  `path` text,
  `title` text NOT NULL,
  `version` text NOT NULL,
  `share_url` text,
  `summary_additions` integer,
  `summary_deletions` integer,
  `summary_files` integer,
  `summary_diffs` text,
  `metadata` text,
  `cost` real DEFAULT 0 NOT NULL,
  `tokens_input` integer DEFAULT 0 NOT NULL,
  `tokens_output` integer DEFAULT 0 NOT NULL,
  `tokens_reasoning` integer DEFAULT 0 NOT NULL,
  `tokens_cache_read` integer DEFAULT 0 NOT NULL,
  `tokens_cache_write` integer DEFAULT 0 NOT NULL,
  `revert` text,
  `permission` text,
  `agent` text,
  `model` text,
  `time_created` integer NOT NULL,
  `time_updated` integer NOT NULL,
  `time_compacting` integer,
  `time_archived` integer
);
CREATE TABLE `message` (
  `id` text PRIMARY KEY,
  `session_id` text NOT NULL,
  `time_created` integer NOT NULL,
  `time_updated` integer NOT NULL,
  `data` text NOT NULL,
  CONSTRAINT `fk_message_session_id_session_id_fk` FOREIGN KEY (`session_id`) REFERENCES `session`(`id`) ON DELETE CASCADE
);
CREATE TABLE `part` (
  `id` text PRIMARY KEY,
  `message_id` text NOT NULL,
  `session_id` text NOT NULL,
  `time_created` integer NOT NULL,
  `time_updated` integer NOT NULL,
  `data` text NOT NULL,
  CONSTRAINT `fk_part_message_id_message_id_fk` FOREIGN KEY (`message_id`) REFERENCES `message`(`id`) ON DELETE CASCADE
);

-- The session, a subagent's session under it, and an unrelated session.
INSERT INTO session (id, project_id, parent_id, slug, directory, title, version, time_created, time_updated) VALUES
  ('ses_1a2b3c4d5e6fV1RootSessionAA', 'prj_1', NULL, 'calm-heron', '{{repo}}', 'Fix the parser', '1.18.26', 1764000000000, 1764000100000),
  ('ses_1a2b3c4d5e6fV1ChildSessionA', 'prj_1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 'calm-heron-task', '{{repo}}', 'Subagent task', '1.18.26', 1764000010000, 1764000020000),
  ('ses_1a2b3c4d5e6fV1OtherSession', 'prj_1', NULL, 'quiet-lynx', '{{repo}}', 'Something else', '1.18.26', 1764000000000, 1764000100000);

INSERT INTO message (id, session_id, time_created, time_updated, data) VALUES
  ('msg_u1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 1, 1, '{"role":"user","time":{"created":1},"agent":"build","model":{"providerID":"anthropic","modelID":"claude-sonnet-5-5","variant":"high"}}'),
  ('msg_a1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 2, 2, '{"role":"assistant","parentID":"msg_u1","modelID":"claude-sonnet-5-5","providerID":"anthropic","mode":"build","agent":"build","variant":"high","path":{"cwd":"{{repo}}","root":"{{repo}}"},"cost":0,"tokens":{"input":0,"output":0,"reasoning":0,"cache":{"read":0,"write":0}},"time":{"created":2}}'),
  ('msg_a2', 'ses_1a2b3c4d5e6fV1RootSessionAA', 3, 3, '{"role":"assistant","parentID":"msg_u1","modelID":"gpt-6-luna","providerID":"openai","mode":"build","agent":"build","variant":"default","path":{"cwd":"{{repo}}","root":"{{repo}}"},"cost":0,"tokens":{"input":0,"output":0,"reasoning":0,"cache":{"read":0,"write":0}},"time":{"created":3}}'),
  ('msg_c1', 'ses_1a2b3c4d5e6fV1ChildSessionA', 4, 4, '{"role":"assistant","parentID":"msg_cu","modelID":"claude-haiku-5-5","providerID":"anthropic","mode":"general","agent":"general","path":{"cwd":"{{repo}}","root":"{{repo}}"},"cost":0,"tokens":{"input":0,"output":0,"reasoning":0,"cache":{"read":0,"write":0}},"time":{"created":4}}'),
  ('msg_o1', 'ses_1a2b3c4d5e6fV1OtherSession', 5, 5, '{"role":"assistant","parentID":"msg_ou","modelID":"claude-opus-5-5","providerID":"anthropic","mode":"build","agent":"build","path":{"cwd":"{{repo}}","root":"{{repo}}"},"cost":0,"tokens":{"input":0,"output":0,"reasoning":0,"cache":{"read":0,"write":0}},"time":{"created":5}}');

INSERT INTO part (id, message_id, session_id, time_created, time_updated, data) VALUES
  -- edit names a path relative to the session's directory; write an
  -- absolute one.
  ('prt_01', 'msg_a1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 1, 1, '{"type":"tool","callID":"call_01","tool":"edit","state":{"status":"completed","input":{"filePath":"a.go","oldString":"x","newString":"y"},"output":"Edit applied successfully.","title":"a.go","metadata":{},"time":{"start":1,"end":2}}}'),
  ('prt_02', 'msg_a1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 2, 2, '{"type":"tool","callID":"call_02","tool":"write","state":{"status":"completed","input":{"filePath":"{{repo}}/pkg/c.go","content":"package pkg\n"},"output":"Wrote file successfully.","title":"pkg/c.go","metadata":{},"time":{"start":1,"end":2}}}'),
  -- A failed edit, a read, an edit outside the repository and one still
  -- running are not attributed.
  ('prt_03', 'msg_a1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 3, 3, '{"type":"tool","callID":"call_03","tool":"edit","state":{"status":"error","input":{"filePath":"b.go","oldString":"x","newString":"y"},"error":"oldString not found in content","time":{"start":1,"end":2}}}'),
  ('prt_04', 'msg_a1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 4, 4, '{"type":"tool","callID":"call_04","tool":"read","state":{"status":"completed","input":{"filePath":"{{repo}}/r.go"},"output":"","title":"r.go","metadata":{},"time":{"start":1,"end":2}}}'),
  ('prt_05', 'msg_a1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 5, 5, '{"type":"tool","callID":"call_05","tool":"write","state":{"status":"completed","input":{"filePath":"/elsewhere/x.go","content":""},"output":"","title":"x.go","metadata":{},"time":{"start":1,"end":2}}}'),
  ('prt_06', 'msg_a1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 6, 6, '{"type":"tool","callID":"call_06","tool":"edit","state":{"status":"running","input":{"filePath":"d.go"},"time":{"start":1}}}'),
  ('prt_07', 'msg_a1', 'ses_1a2b3c4d5e6fV1RootSessionAA', 7, 7, '{"type":"text","text":"Done."}'),
  -- apply_patch: an update, a move that writes its destination and a delete
  -- that writes nothing; a failed patch is not attributed.
  ('prt_08', 'msg_a2', 'ses_1a2b3c4d5e6fV1RootSessionAA', 8, 8, '{"type":"tool","callID":"call_08","tool":"apply_patch","state":{"status":"completed","input":{"patchText":"*** Begin Patch\n*** End Patch"},"output":"Success.","title":"Success. Updated the following files","metadata":{"diff":"","files":[{"filePath":"{{repo}}/e.go","relativePath":"e.go","type":"update","patch":"","additions":1,"deletions":1},{"filePath":"{{repo}}/old.go","relativePath":"pkg/moved.go","type":"move","movePath":"{{repo}}/pkg/moved.go","patch":"","additions":0,"deletions":0},{"filePath":"{{repo}}/gone.go","relativePath":"gone.go","type":"delete","patch":"","additions":0,"deletions":3}],"diagnostics":{},"truncated":false},"time":{"start":1,"end":2}}}'),
  ('prt_09', 'msg_a2', 'ses_1a2b3c4d5e6fV1RootSessionAA', 9, 9, '{"type":"tool","callID":"call_09","tool":"apply_patch","state":{"status":"error","input":{"patchText":"*** Begin Patch\n*** End Patch"},"error":"apply_patch verification failed","time":{"start":1,"end":2}}}'),
  ('prt_10', 'msg_c1', 'ses_1a2b3c4d5e6fV1ChildSessionA', 10, 10, '{"type":"tool","callID":"call_10","tool":"write","state":{"status":"completed","input":{"filePath":"{{repo}}/a.go","content":""},"output":"","title":"a.go","metadata":{},"time":{"start":1,"end":2}}}'),
  ('prt_11', 'msg_o1', 'ses_1a2b3c4d5e6fV1OtherSession', 11, 11, '{"type":"tool","callID":"call_11","tool":"edit","state":{"status":"completed","input":{"filePath":"{{repo}}/z.go"},"output":"","title":"z.go","metadata":{},"time":{"start":1,"end":2}}}');
