# Third-party harness sessions

A host joined to Keleustes can run another agent harness (Claude Code, Codex,
pi, opencode, goose, GitHub Copilot CLI, Antigravity CLI and the documented
CLI tier) as a Keleustes session. Belai runs the harness's own interactive
TUI on a pseudo-terminal, types each prompt into it, and mirrors the
harness's own native transcript. Nothing runs the harness in a print or
`exec` mode.

## Detection

`internal/harnessdetect` checks every registry harness with a launch profile
(`tools/gen-harnesses/launch.json`, see [harnesses.md](harnesses.md)):

- the binary is looked up on the daemon's `PATH`, then on the login shell's
  `PATH` (`$SHELL -lc`), and the absolute path is kept;
- `<bin> --version` runs with no shell, a scrubbed environment, a 3 s timeout
  and 4 KiB of output; the first line is sanitized to 64 characters;
- states: `launch` (verified profile, binary answered), `unverified` (the
  profile's facts are not checked; listed, never started), `broken` (probe
  failed), `gui` (a desktop app, open only), `configured` (a config
  directory only, which is never read as installed).

## Running a session

The rc daemon starts `belai rc-harness -dispatch ID -session-id SID -harness
ID [-mode M] [-model M] [-resume NATIVE_ID] [-keys MODE] [-controls]
[-arg A ...]` in the offered directory. The first prompt is on stdin; a vault grant is on an
inherited descriptor, as for `belai rc-session`.

- Apart from `-arg`, the argv comes only from the profile. Every element is a literal or a
  closed placeholder; a model must match `^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`;
  a profile's `never_flags` (skip permissions, yolo, print, exec) can never be
  produced.
- `-arg` (repeatable) carries the launch options the person set in Keleustes's
  New session dialog, from the dispatch option `harness_args` (a JSON array
  of strings, at most 32, each at most 16 KiB, no NUL). They are appended
  after the profile's own arguments and checked against `never_flags` with
  the rest: the daemon refuses the dispatch before it starts anything, and
  the argv is checked again when it is built.
- The harness runs as the leader of its own session and process group with
  `TERM=xterm-256color`, belai's scrubbed tool environment and none of
  belai's own variables.
- Per-session files (the A2A bridge config and, for Claude Code, hook
  settings passed with `--settings`) live in `~/.vulnesis/belai/harness/<sid>/`
  (0700) and are removed at the end. The harness's own config is never written.
  The per-session socket the hook and bridge commands dial is in that
  directory, or, when that path is too long for a unix socket, in a fresh
  0700 directory under `XDG_RUNTIME_DIR` (else the temp directory).

### Prompts

A prompt from Keleustes passes `sync.remote_prompts`, `CleanPrompt` and the
kill switch. A prompt that starts with `/`, `!` or `#` is refused: a remote
prompt is never a harness command. Every C0 and C1 control byte except
newline and tab is removed, so a prompt cannot end a bracketed paste early.
The prompt is typed as one bracketed paste and submitted once the harness is
idle, and it is acknowledged only when the harness's own transcript records
it (15 s); otherwise it is refused with "harness did not take the prompt".

### Transcript

`internal/harnesstail` follows the native store read-only, refusing a path
whose real location leaves the store's root: JSONL by byte offset (Claude,
Codex, pi), a rewritten JSON document by message index (Gemini), SQLite
through the read-only `sqlite3` binary (opencode, goose), and aider's
Markdown history. Parsing is `internal/agentstore`'s, shared with
`SearchSessions`. A harness without a readable transcript gets a plain-text
screen snapshot at each turn end. `~/.vulnesis/belai/harness/ledgers/<sid>.jsonl`
maps each mirrored entry to its native offset.

### First-run dialogs

The screen is read through a VT emulator (`charmbracelet/x/vt`) into a cell
grid, so a full-screen TUI that redraws by cursor addressing (Codex) reads as
it looks. The same mechanism maps tool-permission screens: Claude Code's "Do
you want to ..." (1, 2, esc) and Codex's "Would you like to run the following
command?" (y, p, esc) become asks with allow once, allow always and deny.

A profile lists the screens its harness puts up before it takes a prompt
(Claude Code's "Is this a project you created or one you trust?",
Codex's "Trust this folder?"). When one
is on the screen the session posts an ask with the profile's options (Trust,
Don't trust), Keleustes shows it like any other ask, and no prompt is typed
until it is answered. Only the owner's answer sends keys, and only the fixed
keys the profile names for that option; belai never answers a dialog itself.
Every dialog and answer is audited.

Codex draws its input box, with paste mode on, while it is still loading, and
loses what is typed then. A profile's `starting` lines name that screen: while
one of them is a whole line on it, the first prompt waits, for the 20 second
startup limit at most. The screen is checked again
after the security classifier has run, so a dialog that came up meanwhile does
not get the prompt's Enter. Don't trust quits Codex (ctrl-c), because esc there
opens its Agent Command Center instead.

### Questions

When a turn ends and its final reply, read from the native transcript, asks
the owner something (its last paragraph ends with a question mark, or opens
like "Would you like" or "Should I" and holds one), the session posts a
free-text `question` ask. The owner's answer is typed as the next prompt
through the same cleaned, neutralised, kill-switch-checked path, with origin
`owner-answer`; Dismiss closes the ask, and a new prompt supersedes it.

### Usage

The token counts the native transcript records (Claude's `message.usage`,
once per model message; Codex's `token_count`; pi's message usage) become
usage lines that the mirror adds up per provider and model, so Keleustes's
budgets see harness spend. Cost is not in these transcripts and is left to
Keleustes's pricing.

### Resume

`keleustes sessions dispatch --harness <id> --resume <harness_session_id>`,
or Resume on an ended harness session, starts the profile's resume argv
(`claude --resume <uuid>`) in the same directory. The id must have the native
shape and the node must advertise the harness with resume.

### Controls

The owner's `stop` is always taken, with or without `--web-controls` (the rc
Keleustes starts runs without it): it types the exit sequence, then sends
SIGTERM and SIGKILL to the process group. An exit sequence that presses Enter
is not typed while a turn runs or a question is on the screen, because that
Enter could approve it: the stop then starts at SIGTERM. With `belai rc --web-controls`,
`interrupt` sends the profile's
interrupt key; `key <name>` sends only a key the profile allows. Answers,
shell lines, checkouts and slash commands are refused. When Keleustes stops
the factory every harness session is stopped and new prompts, keys, key
hand-offs and A2A sends are refused.

## Keys

The owner sets the key mode in Keleustes, globally, per harness or per vault
key; the dispatch carries the resolved mode in `-keys`:

| Mode | What reaches the harness |
| --- | --- |
| `own_login` (default) | nothing; the harness uses its own login and any grant is dropped unread |
| `handoff` | the vault key the owner chose for this session |
| `always` | the provider's vault key, for every session of that harness |

A start from the website ([remote-control.md](remote-control.md#third-party-agents-from-the-web))
carries no vault grant: `handoff` there means the keys the host already holds
for the agent's provider, under the same `grant_env` rule, and `always` is
refused.

A handed-off key is set only in the harness child's environment, only under a
name in the profile's `grant_env` (never a URL, endpoint, proxy or host
variable), and is concealed by the vault scrubber in everything belai records
and mirrors. Belai forgets its copy once the child starts; the session ends
when the grant expires. The harness, its own tools and the same user's
`/proc/<pid>/environ` can read the key, so the mode is an explicit choice.
Every hand-off is audited with the grant id, harness, node, session and mode.

## A2A

When `a2a.enabled` is on and the host's classifier is available, every
harness session has A2A, by one of two routes (the advert's `a2a_via`):

- **MCP** (`mcp`): a harness whose profile wires MCP gets the
  `belai a2a-mcp --sock PATH` MCP server with the tools `peers`, `send`,
  `announce`, `inbox`, `reply` and `ack`. The config is a file in the
  session's own 0700 directory, passed by flag or environment variable; no
  harness config file of the user's is written. A wiring at `conf: "L"`
  (vendor docs only) is used only when the installed binary's help names its
  flag; otherwise the session falls back to the CLI route.
- **CLI** (`cli`): every other harness (pi, aider, ...) has
  `BELAI_A2A_SOCK` in its environment, and its agent runs
  `belai a2a peers|inbox|send|reply|ack|announce`, which talks to the same
  session socket. The command's output wraps every peer text as
  `untrusted_peer_message` under a fixed note.

The socket's directory is 0700 and the socket 0600. On Linux each caller is
also checked with `SO_PEERCRED`: the same account, and either the session
process or one of the harness's (a descendant, or in its process group or
session). Anything else is refused and audited.

Received items (messages, replies, announces, acks to this session's
announces, broadcasts) are classified (`KindPeer`) by `internal/a2alink`
before the bridge holds them, carry their ids, and come back only as tool or
command results marked `untrusted_peer_message`. `inbox` also lists
`pendingAcks`, the announces the session must still ack (`noop` with a short
reason, or `plan` with the plan, at most 4 KB). When an item arrives the
session types a fixed notice line that holds no peer text, at most once until
the harness's turn ends: `NoticeLine` for MCP, `NoticeLineCLI` naming
`belai a2a inbox` for the CLI route. An announce left unacked is reminded of
once. The A2A blackout empties `inbox` and refuses `send`, `announce` and
`ack`; a stopped factory refuses them too.

`belai harness-hook --sock PATH --event NAME` is the hook command Claude
Code's per-session settings run: it forwards the event and always exits 0
with no output.

## Tests

`internal/harnessrun/testdata/fakeharness` stands in for a harness: it turns
on bracketed paste, reads prompts from its terminal and writes a Claude-shaped
transcript under `$HOME`. Its switches are environment variables the tests
set: `FAKE_RAW` (a file that records every line typed), `FAKE_NOPASTE` (no
bracketed paste), `FAKE_IGNORE_EXIT` (ignore the exit line and SIGTERM, to
test escalation), `FAKE_ENV_FILE` (write the variable names it got) and
`FAKE_ECHO` (print one variable's value, to test the scrubber), `FAKE_SPLASH` (show a loading screen for that long), `FAKE_TRUST` (put up a folder trust dialog first) and
`FAKE_KEY_ENV` (answer the prompt "show key" with whether that variable is
set, never its value), `FAKE_NO_REPLY` (record the prompt and never answer), `FAKE_PERMISSION` (ask
for permission on each prompt and take Enter as yes; `known` draws a screen the
profile knows) and
`FAKE_FORK` (resume into a different session id, to test continuity). A prompt `a2a peers`, `a2a inbox` or
`a2a send <to> <text>` makes it call that tool of the bridge it was given
with `--mcp-config`.

## Hardening

- **Continuity.** A resume is offered only for a profile with a continuity
  method (`session-id-match`). Before launch the recorded native file must
  exist; after it, the native records written by the resumed harness (or
  Claude Code's prompt hook) must name the resumed id. Anything else stops
  the session with the closed reason `continuity_unverified`.
- **Timing.** The runner measures spawn to first output (`startupMs`, also a
  `first output` transcript line), spawn to ready, spawn to first reply and
  wall time. Each startup is appended to `<belai home>/harness/timing.jsonl`,
  and detection advertises the p50 and p95 of the last 50 per harness.
- **Outcome.** A session whose last typed prompt got no final assistant turn
  ends as `adapter_error`; one with no reply and no change in the work tree
  gets an `empty_result` warning. Whether the process group is gone after
  the end is recorded as termination verified or unverified.
- **Capabilities and caveats.** The advert carries kill, asks, named and
  continuity flags and the profile's caveats (`{code, note}`).
- **Config directories.** Transcript and login paths under `~/.claude` and
  `~/.codex` follow `CLAUDE_CONFIG_DIR` and `CODEX_HOME`, and project stores
  are named after the real path of the directory.
- **Answers.** An ask's answer may be `{"decision": "<option>"}`, a plain
  option, or `{"answers": {"<ask id>": "<option>"}}`; anything else is
  refused with the list of valid options.

## Native sessions

With Keleustes, `belai rc` also lists the sessions third-party harnesses keep
on this host, including ones started outside belai (`internal/agentstore`
`ListSessions`, `internal/rc/factorynative.go`). The list is rebuilt at
start, every two minutes and on SIGHUP, and sent as `NativeSessions`: in full
on each connection, then as changes. A row carries the harness, the native
id, the store format, the directory, a sanitized title (at most 120
characters), turn and byte counts, liveness and what may be done with it,
with a reason when an action is not offered. The store's path never leaves
the host; the row's key, hex sha256 of `harness NUL native_id NUL path`,
stands in for it. Copilot CLI and Antigravity stores are listed, never
resumed: belai cannot read their format.

Liveness (`internal/nativelive`) is `live` when Claude Code's
`~/.claude/sessions/<pid>.json` names the session and that pid (with its
start time) still runs, or a harness process holds the store open; it is
`uncertain` when a harness process runs in the session's directory, Codex's
session index updated it in the last minute, or the store changed in the
last minute; otherwise `idle`.

A dispatch adopts a row by key with `native_adopt`:

- `resume` continues it as a harness session in its own directory, which
  must be offered. A live session is refused (follow it instead); an
  uncertain one needs the owner's confirmation, `native_confirm=uncertain`
  in the dispatch options, which is audited.
- `follow` mirrors a live or uncertain session read-only: the daemon starts
  `belai rc-harness -follow -native-id ID -native-path PATH [-live-pid PID]`,
  which tails the store from the start and stops when that pid exits. No PTY
  is opened and nothing is typed; the session is advertised with mode
  `follow` and every input refused.
- `teleport_in` downloads the teleport named by `teleport_id`, checks its
  key, header and payload, imports it into this host's store under the
  dispatch's offered directory (`internal/nativeport`) and resumes it.
- `migrate` converts it and continues it in another harness (see
  [Migrating to another harness](#migrating-to-another-harness)).

A teleport job naming a `nativeKey` (or a stopped harness session) exports
the store natively: JSONL for Claude Code, Codex and pi, and the session's
rows for goose and opencode (same schema version on both hosts, ids that
clash remapped, one transaction with foreign keys on; opencode share
secrets are never carried). A session its harness is still running is
refused.

With `sidecars` in the job, a Claude Code session also brings the files it keeps
beside its transcript (those listed under [Deleting a session](#deleting-a-session))
as `sidecars.tar`. The archive is there even when it is empty, so a bundle without
one is known to be partial; they are left out when the bundle would be too large.
The target checks every entry (a regular file, a relative name, a place Claude Code
keeps for that session) before it writes any, and an import that fails is taken
back. Hosts that send and take them advertise `native_sidecars`.

opencode 2 keeps its sessions in new tables of the same database
(`session_v2`, `session_message`, `session_part`). belai lists, follows,
teleports and deletes those when the database has them, and reads the older
tables otherwise. Files attached to an opencode 2 message are stored apart from
it and are not teleported.

The `native_rescan` host action (`read`) rebuilds the list at once.

## Migrating to another harness

`native_adopt=migrate` continues a stopped session in another harness, on the
same host and in the same directory. `harness` names the target and
`options.migrate_mode` what is carried over. A host that takes it advertises
`native_migrate`. The source is only read; the new session has its own id.

| `migrate_mode` | What the new session starts from | Targets |
|---|---|---|
| `history` | the messages, as if the conversation had been held there | Claude Code, Codex, pi, goose, opencode, belai |
| `summary` | a fresh session whose first prompt is a hand-over | any harness this host starts, and belai |

Sources are Claude Code, Codex, pi, goose and opencode
(`internal/nativeconv`). belai reads what the source itself would replay: the
active branch, from its latest compaction.

- Tool calls and results become labelled text in the assistant's messages. One
  result keeps at most 8 KiB and one call 4 KiB, with a note where it was cut.
- Hidden reasoning, system prompts, account records and subagent transcripts are
  left out. An image or a file is replaced by a note.
- A Codex compaction only its provider can read is passed over, and the messages
  before it are carried instead.
- A history takes at most 480 KiB of text. Over that, the oldest tool results are
  left out first; if the messages alone are too long, the migration is refused
  and a summary suggested.

Claude Code, Codex and pi get a new session file. goose and opencode import the
session with their own commands, so belai does not write their databases. If the
target does not start, the new copy is removed.

The summary is written by this host's main model (the
[`session_handoff` role](role-manager.md#session-hand-over-role)) from the first
request and the latest messages. Without a usable model those messages are handed
over as they are. Either way the target's model provider receives the text.

## Deleting a session

The `session_delete` host action removes one session from the host for good.
It needs `--keleustes-manage=config` and a preview the owner confirmed.
Keleustes names the session by `native_key`, belai's own record of it by
`session_id`, or both; it never sends a path. belai scans again for the
preview and once more when the action runs. A running session is refused, one
that may still run needs `confirm=uncertain`, and a session that changed since
the preview is refused as stale.

| Harness | What is deleted | How |
|---|---|---|
| Claude Code | the transcript, its `<id>/` directory (subagents, tool results), `session-env/<id>`, `uploads/<id>` and plan files named with the id | as files |
| pi | the session file | as a file |
| Codex | the rollout and Codex's own index of it | `codex delete --force <id>` |
| opencode | the session and the child sessions it started | `opencode session delete --standalone <id>` |
| goose | the session's rows, and its thread when no other session is on it | one transaction through `sqlite3` |
| belai | the transcript, the harness ledger and the session log | as files |

A symbolic link in the store is refused, never followed. Prompt histories that
every session shares (`history.jsonl`) are left as they are, and the preview
says so. Gemini CLI, aider and VS Code sessions are listed but not deleted.
