# Audit log

While sync is on, Belai keeps an audit log of what this host and its agents
did, and uploads it to the Vulnetix website. **Belai → History** shows it in
two tabs:

- **Hosts** is the audit of a machine: when it was first seen, each Belai
  version and hostname it has run under, when remote control came online or
  went offline, and every request the website made of it.
- **Agents** is the audit trail of the fleet's work: which agent claimed and
  released which card, the commit it left on the item's branch, each gate it was
  verified against, the pull request and the VEX it produced. Work that was
  about a vulnerability carries the advisory id, so it links to that
  vulnerability.

The **Sessions** tab is the existing session history and is unchanged. See
[session-sync.md](session-sync.md).

## Facts only

The session mirror carries content: prompts, replies, tool output and diffs.
The audit log carries none of that. An event names a kind and a few identifiers
the harness read itself, and nothing else can be recorded.

- **Identifiers and enums.** Every string is reduced to `[A-Za-z0-9._:/@+-]` and
  capped at 256 characters (`audit.Clean`). A commit id is kept only as
  lowercase hex of 40 or 64 digits, an advisory id only in its identifier shape,
  a verdict and an actor kind only from their enums.
- **A closed set of keys.** The event has a fixed set of fields
  (`TestEventKeysClosed`), and its `data` map accepts only the keys listed
  below (`TestDataKeysAllowlist`). A prompt, a reply, a command, tool output, a
  file's contents or a commit message has nowhere to go.
- **The harness stamps it.** The sequence number, time, hostname, scope and
  chain hash belong to the recorder. An emitter supplies a `Fact` and cannot set
  them, and a model's argument never reaches one.
- **Best effort.** With sync off no recorder exists and `audit.Emit` does
  nothing. A write error drops the event. The audit never fails or slows the
  work it records.

### Events

| Scope | Kind | Recorded when |
|---|---|---|
| host | `host.first_seen` | this machine reports for the first time |
| host | `host.version_changed` | the Belai version differs from the last one reported |
| host | `host.rc_online`, `host.rc_offline` | `belai rc` starts and stops |
| host | `host.dispatch` | the host answers a request from the website (`start`, `stop`, `worker`, `crew`, `pause`, `resume`, `profile_backup`, `profile_install`, `crew_backup`, `crew_install`, `avatar`, `item_backup`, `item_install`, `provider_keys_install`, `provider_keys_remove`, `mcp_secrets_install`, `mcp_secrets_remove`, `library_sync`, `library_scan`, `library_import`, `project_prefs`, `teleport_backup`, `teleport_code`, `teleport_in`, `steer`, `crew_control`) |
| host | `host.teleport` | this host opened a session teleported in from another (`belai -teleport`); the event names the new session, and `from` is the origin session |
| host | `host.schedule` | `belai rc` fires, skips or refuses a stored schedule, updates it to `worked`/`drained`/`worker_failed`, or turns a schedule off because it cannot accept it |
| host | `host.action.accepted`, `host.action.refused`, `host.action.needs_human`, `host.action.finished` | `belai rc` accepts, refuses, hands to a person (`reason` `needs_root` or `needs_browser`) or settles (`state` `done`, `failed` or `cancelled`) a Keleustes host action; `action` is its id, `kind` and `class` the action's, the actor `owner` when a person asked, `surface`, `run`, `workflow`, `plan`, `plan_run` and `step` the origin's identifiers, `digest` the sha256 of its params, `preview` the confirmed preview's sha256 and `control` `stopped` while the factory was stopped; never a value, an argv or output |
| agent | `worker.started`, `worker.state`, `worker.stopped` | a worker starts, is paused or resumed, and stops |
| agent | `worker.fault` | a worker or the item it holds fails; `class` is the fault code, never the error text |
| agent | `worker.fallback` | a worker moves to another `target` of its crew's provider pool (such as `openai/gpt-5`), outcome `switch`, or finds the whole pool failing, outcome `pool_exhausted` |
| agent | `crew.control` | an operator or the harness changes a running crew: a pause, a drain, a model, pool or scope change, a bulk card action, or the harness moving the crew through its pool (`pool_sleep`, `final_retry`, `pool_recovered`, `pool_exhausted`), or restarting a crew's supervisor that died (`supervisor_restarted`, `supervisor_failed`) |
| agent | `card.claimed`, `card.released` | a worker claims a card and hands it back |
| agent | `card.lease_lapsed` | the harness reaps a claim whose lease ran out |
| agent | `card.candidate` | a best-of-N candidate attempt was run and its branch checked ([Best-of-N attempts](fleet.md#best-of-n-attempts)); `candidate` is its number, `met` and `total` the gates met of those run, `files` and `tokens` counts, and the outcome the enum `eligible`, `failed`, `blocked`, `regressed` or `scanner_present` |
| agent | `card.candidate_selected` | the harness chose among the candidates, outcome `selected` or `none`; `candidates` is how many ran, `candidate` the winner and `reason` the first rule that separated it from the runner-up (`only`, `gates_met`, `scanner`, `changes`, `files`, `tokens`, `order`) |
| agent | `repo.commit` | the tip of an item's work, or a commit the TUI's commit workflow made or refused (outcome `commit_ask`, `auto_commit` or `refused`, with the commit id and never the message; see [Commit workflow](commit-workflow.md#records-and-audit)) |
| agent | `repo.publish` | a draft pull request is opened for the item's branch |
| agent | `gate.verified` | a gate, or a regression check, is decided by its exit code |
| agent | `vex.written` | the harness writes the VEX for a verdict |
| agent | `finding.carded`, `finding.reconciled` | the sweep files a finding card, or finds it gone or closed |
| agent | `a2a.sent`, `a2a.received` | an A2A envelope this host sent (outcome `local` or `relayed`) or received and showed (`matched`) ([A2A messaging](a2a.md)) |
| agent | `a2a.withheld` | an A2A envelope held back: by the A2A blackout from the relay, or by the classifier from the model |
| agent | `a2a.blackout` | the organisation's A2A blackout switched, outcome `on` or `off` |
| agent | `run_cap` | a run cap (`reason` is the cap word `cost`, `tokens`, `passes` or `wall`, `passes` a count) told the model to finalise (outcome `finalise`), was extended by the user (`extended`) or stopped the run (`stopped`, `stopped_keep`) ([run caps](run-caps.md)); no text and no ceiling |
| agent | `hazard.asked`, `hazard.denied` | the always-ask floor put a call to a person, and a call it withheld or the person refused ([hazard rails](hazard-rails.md)); `id` holds the hazard identifiers joined by `+` and `tool` the tool name, never a command or a path |
| agent | `egress.denied` | the sandbox egress proxy refused connections ([egress proxy](sandbox.md#egress-proxy)); recorded for the first refusal of each `reason` (`not_allowed`, `port`, `invalid`, `address`, `resolve`, `limit`) and again at the 10th, 100th and every 1000th, with `count` the running total for that reason; never a host name |

`data` keys: `action`, `attempt`, `candidate`, `candidates`, `change`, `checkpoint`, `class`, `commit`, `control`, `conversation`, `count`, `decision`, `digest`, `dispatch`, `ecosystem`, `exit`,
`files`, `forge`, `from`, `gate`, `hops`, `id`, `justification`, `kind`, `left`, `list`, `message_id`, `met`, `os`,
`package`, `passes`, `path`, `peer`, `plan`, `plan_run`, `pr`, `preview`, `previous`, `profile`, `prompts`, `reason`,
`regressed`, `removed`, `restored`, `retries`, `rewound`, `rule`, `run`, `safety`, `schedule`, `severity`, `state`, `status`, `step`,
`suite`, `surface`, `target`, `to`, `tokens`, `tool`, `total`, `version`, `worker`, `workflow`. `schedule` is a schedule's UUID.
A console `undo` or `rewind` (`host.dispatch`, `dispatch` `session_action`, `itemId` the Keleustes inbox
item) records `checkpoint` (its id), `conversation` (`rewound` or `unchanged`), the file counts `restored`,
`removed` and `left`, `safety` (the checkpoint holding what the restore overwrote) and, for a rewound
conversation, `from` and `to` (the entry ids it left and returns to), `rewound` (entries that left it) and
`prompts` (user prompts that left it).
`class` is a fault code (`provider_auth`, `provider_rate_limit`, …; see [fleet.md](fleet.md#the-provider-pool)), `retries` a count and
`target` a `provider/model` pair; `message_id` an A2A `a2a-<ulid>`, `kind` an envelope kind, `peer` an Agent Card id
(`<hostId>:<sessionId>`) and `decision` an acknowledgement's enum, never a text part; all reduced by `audit.Clean`. Adding one is adding something that can leave the machine, so it
needs a line here and a change to `TestDataKeysAllowlist`.

A card links to a vulnerability (`vulnId`) only when it is a security card: one
the sweep labelled `vuln`, `gone` or `needs-verify`, or one a verifier has
recorded a verdict or VEX on (`kanban.Item.VulnID`). A failing-test or coverage
card also carries a finding id, but it is not vulnerability work and does not
link.

## Tamper evidence

Each process run (the TUI, a worker, the rc daemon) is one **stream**. It
appends to its own file, `~/.vulnesis/belai/sync/audit/<pid>.<stream-id>.jsonl`,
so there is no lock between processes. Each line is an event with:

- `seq`, its line index, which makes an upload idempotent;
- `prev`, the previous event's `hash` (empty for the first);
- `hash`, the SHA-256 of the event's canonical text (`audit.Canonical`).

Editing, dropping or reordering a line breaks every hash after it. The server
recomputes the chain on upload and stores an event that does not continue it
with the stream flagged, never dropping it, so the log records that a break
happened. The website's verify check also re-walks the stored rows, so a row
edited or removed in the database reads as broken at its `seq`.

The canonical text is pinned on both sides by a golden vector
(`internal/audit/audit_test.go` here, `belaiAuditGolden` in vdb-site), so a
change to either side fails both.

## Upload

The upload is the session mirror's machinery on a second stream
(`sessionsync.AuditSyncer`): it tails the stream file and sends each line by
line index, in batches of up to 100 events or 2 MiB, gzipped above 8 KiB, with
the same client, origin allowlist and credential as sessions.

1. `PUT /hosts/{host}/audit/{stream}` registers the stream and returns the
   server's cursor, so a restarted process sends only what is missing.
2. `POST` on the same path uploads events. A repeat is ignored.
3. A failure backs off and retries. The file is re-read, never rewritten.

A stream that uploaded completely is removed when its process exits. A crashed
or killed process leaves its file, named for its pid, and a later run finishes
it: a file whose pid is no longer running is uploaded from the server's cursor
and removed once the server holds all of it. A file whose process is alive is
never touched. A stream stops recording after 100,000 events.

## Settings

The audit log goes where session sync goes: it runs only with `sync.enabled`,
a usable Vulnetix CLI credential and an allowed origin. The project layer may
turn sync off, never on, so a repository cannot start it.
