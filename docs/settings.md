# Settings screens

`/settings` (or `f1`, then `s`) is the browser for the settings file. It shares
its layout, the *grouped list* (`internal/tui/grouplist.go`), with the language
server screen (`/settings` → *language servers*, or `f1` then `l`) and the
permissions editor (`/permissions`). The layout rules are in
[TUI design](tui-design.md#grouped-lists); this page is the behaviour.

Nothing on these screens is a new source of settings. Every row still reads the
resolved settings and every edit still goes through the same write path as
before, so the layering, the project-layer limits and the validation in
[Architecture](architecture.md#settings) apply unchanged.

## Layout

- **Wide (100 columns or more).** A rail of groups on the left, the selected
  group's rows on the right, and a detail pane under the rows.
- **Narrow (under 100 columns).** A one-line tab strip replaces the rail. `‹`
  and `›` mean more groups sit off to that side and `n/m` is the position. The
  strip scrolls so the current group is always on screen.
- **Height.** The body is exactly as tall as the terminal leaves after the
  header, the scope line, any notice, error or open editor, and the key line.
  It never falls under 9 rows, so a very short terminal clips rather than
  overlapping. When a group has more rows than fit, the rows scroll inside
  their box with an `↑ n above · ↓ n below` line; the scroll offset is kept
  between frames, and a heading always stays with the row under it.
- **Detail pane.** It holds up to 4 lines (2 when the body is under 12 rows,
  7 from 30 rows) and takes fewer (never under 2) when the row needs fewer. When the text has
  to be cut, the last line survives, because it says where the value comes
  from and where a change is saved.
- **No width overflow.** Every line is cut to the terminal width, so a long
  path, value or note ends in `…`.

## Groups

Every row belongs to exactly one group. A group with no rows is not on the rail.

| Group | Rows |
| --- | --- |
| General | `provider`, `model`, `effort`, `caveman`, `read-only tools`, `session retention`, `update check`, `lint after edits`, `commit mode`, `model-drafted commit message`, `auto-commit per task`, `A2A messaging`, `A2A broadcasts received`, `relay handoff`, `relay shares goal`, `side questions`, `code review` |
| Display | `banner`, `colours`, `spinner`, `reasoning`, `tool calls`, `file edits`, `internal work`, `layout`, `empty composer pane`, `todo panel`, `A2A messages`, `mouse capture`, `macOS keyboard hints`, `session names` |
| Tests | `test pass`, `test pass each turn`, `test scope`, `test on fail`, `test command`, `test report`, `test fix passes`, `test timeout` |
| Agents | `max agents`, `plan explore`, `goal explore`, `clone repositories` |
| Access | `permissions`, `language servers` (each opens its own screen) |
| Budgets | `token budgets` (opens its own screen), `budget cycle`, `budget warnings`, `session intelligence`, `reply cost line`, `plan limits` |
| Voice | `voice input`, `voice key`, `voice mode`, `voice delivery`, `voice cleanup`, `wake word`, `voice commands`, `voice log` |
| Read aloud | `read aloud`, `read reports aloud`, `read aloud voice`, `read aloud speed`, `read aloud cache` |
| Firewall | `permission offers`, `auto-apply permissions` |
| Knowledge | `knowledge per profile`, `knowledge for project`, `knowledge per search`, `knowledge topic chunks`, `knowledge topic documents`, `index source tree`, `source index size`, `source index file size` |
| Jev jobs | one switch per job: `jev bash swap`, `jev compaction prune`, `jev tool selection`, `jev tool search`, `jev lsp triage`, `jev option order`, `jev explore locate`, `jev voice command`, `jev request scale`, `jev handoff clarity`, `jev gate alignment`, `jev request coverage`, `jev goal judge`, `jev knowledge topics`, `jev agent pick`, `jev teleport verify` |
| Jev thresholds | one slider per cut-off, in the sections below |

### A2A

`A2A messaging` is `a2a.enabled` (default on): sessions broadcast what they
work on and can message one another ([A2A messaging](a2a.md)). It takes
effect on the next start. `A2A broadcasts received` is `a2a.filter`: `repo`
(the default) hears broadcasts about this session's repository, `all` hears
every one, `off` hears none and still broadcasts. A project layer may turn
A2A off and narrow the filter, never the reverse. `relay handoff` is `handoff.enabled`
and `relay shares goal` is `handoff.include_goal` (both default on; see [Handoff](handoff.md)). `side questions` is `side.enabled` (default on; see [Side questions](side-question.md)). `code review` is `review.enabled` (default on; see [Code review](review.md)). `A2A messages` in Display is
`ui.show_a2a` (default on): it hides or shows the A2A rows in the thread and
changes nothing else.

### Clone repositories

`clone repositories` in Agents is `agents.clone` (default on), saved to your
global settings only. While it is on, `belai rc` advertises `canClone`: a
Software Factory worker or crew request that names its GitHub repository adopts
a checkout this machine already has (a primary checkout before a linked
worktree), or clones the default branch once at
`<worktrees directory>/repos/<owner>/<name>` (`BELAI_WORKTREES_DIR`, else
`~/.vulnetix/worktrees`). The workers run in that checkout only when the
request is for the default branch and the checkout has it checked out with no
change to a tracked file; otherwise they run in a worktree of it for the
request's branch, so your own work in progress is never touched. It goes
through the engine `belai repo sync` uses (git as an argv, hooks off,
fast-forward only), with the GitHub CLI's own credential helper when `gh` is
signed in. No token is stored or put in a URL; a public repository clones
without `gh`. A failure refuses the request with the reason. `belai rc -no-clone` turns it off for one daemon. A project layer may
turn it off, never on. See [remote-control.md](remote-control.md#cloning-a-repository-for-the-software-factory).

### Reserved worker slots

`agents.factory_reserved_workers` (default 0) has no row in `/settings`; set it
in your global settings file. It keeps that many slots of `agents.max_workers`
for Software Factory dispatches: every other start, and a crew run topping
itself up with no card waiting, stops that many short of the cap. It is clamped
below the cap, a project layer cannot change it, and `belai rc
--factory-reserved-workers N` replaces it for one daemon. See
[fleet.md](fleet.md#settings).

### Layout

`ui.layout` (the `layout` row in Display, and a per-project preference) sets how
the thread is laid out. It is display only: both layouts run the same gates and
write the same record.

| Value | What the thread does |
| --- | --- |
| `clean` (default) | Rows as the thread builds them. A role-manager decision that reaches the TUI after rows that happened later is still placed by its own time, and a belai notice is held below a reply while it streams, so the reply is not interrupted. |
| `chronological` | Strict time order. A notice an event raised is placed by the event's time too (never behind the rows already written, so each is written once), nothing is held below a streaming reply, and the blank line above each panel shows that panel's time as `HH:MM:SS`. A row with no recorded time shows none. |

An unknown value reads as `clean`. A project layer may set it either way.

### macOS keyboard hints

`ui.mac_key_hints` (the `macOS keyboard hints` row in Display) adds the Mac form after
an F key wherever Belai names one: `/help`, the Getting started guide, the
rotating tips, the working hint above the composer and the key bars along the
bottom. `f9` reads `f9 (Fn+⏭)`, `f3` reads `f3 (Fn+Mission Control)`, and so on
for `f1` to `f12`.

A Mac keyboard prints a media or system symbol on each F key, and the key sends
that function until Fn is held. Belai's bindings are the function keys, so the
hint says which printed key to press with Fn. If you turn on *Use F1, F2, etc.
keys as standard function keys* in macOS Keyboard settings, the keys work without Fn.

Unset, the setting follows the platform: shown on macOS, hidden on Linux and
Windows. Set it on to see the hints in a virtual machine or a remote session
running on Mac hardware, or off to hide them on a Mac. It is display only.

### Firewall permissions

`firewall.permission_offers` (the `permission offers` row) shows the card
belai adds when a prompt states a permission the Vulnetix AI Firewall can
enforce. It is on by default. Off, the card is hidden from the thread, but the
offer is still written to the session record, so the console's sandbox
Permissions tab can still apply it.

`firewall.permission_auto_apply` (the `auto-apply permissions` row) applies an
offer's rules as soon as they are written, with no click. It is off by
default. Both rows are saved to your global settings. A project layer may only
turn either one off. See [firewall-permissions.md](firewall-permissions.md).

### Empty composer pane

`ui.idle_pane` (the `empty composer pane` row in Display) picks the one pane
shown above an empty composer while the chat is idle. It is display only: it
reads nothing the pane would not show and changes no permission.

| Value | What shows |
| --- | --- |
| `none` (default) | Nothing: the composer sits on its own. |
| `kanban` | The [kanban pane](kanban.md#the-pane): open items, colour-coded. |
| `activity`, `helpers`, `processes`, `crew`, `git`, `ci`, `intel` | That tab of the runs panel, opened unfocused. A tab that is not offered (`ci` without a pull request, `intel` with `ui.intel` off, `kanban`-board tabs with the board off) shows nothing. |

The pane goes away as soon as you type, attach or start a turn, and comes back
when the composer is empty and the chat idle again. `↓` or `f9` on an empty
composer takes the keyboard in the pane; from then on it is an ordinary runs
panel, so typing leaves it open until you close it with `f9`. A pane you
close stays closed until the composer is next used. An unknown value reads as
`none`. A project layer may set it either way.

**The two Jev groups exist only while a decision backend is configured**
(`Settings.JevConfigured`). Without one they are hidden, not greyed, because no
job runs. See [Jev jobs](jev-jobs.md).

### Jev threshold sections

Every cut-off is in exactly one section, in this order:

| Section | Cut-offs |
| --- | --- |
| security gate | `jev allow at`, `jev deny at` |
| tool and result lists | `jev drop at`, `jev keep at`, `jev strong at` |
| actions | `jev route at`, `jev swap at`, `jev voice at`, `jev simple at` |
| language server triage | `jev triage at` |
| goal judge | `jev goal complete at`, `jev goal rival max`, `jev goal not started at` |
| locate | `jev hit at`, `jev lead at` |
| option order | `jev option hit`, `jev option margin`, `jev option lead` |
| mode choice | `jev mode sure`, `jev mode margin`, `jev mode headless` |
| delivery crew | `jev clear at`, `jev align at`, `jev cover at` |
| knowledge topics | `jev topic at` |

A section heading labels its rows and never takes the cursor.

## Keys

| Key | Action |
| --- | --- |
| `↑` `↓` (`k` `j`) | Move inside the group. It stops at the first and last row; it does not run into the next group. |
| `[` `]`, `tab` `shift+tab` | Previous or next group, wrapping. The cursor lands on the group's first row. |
| `←` `→` | Off a slider, the same as `[` `]`. On a slider they move the value by 0.05 (`shift+←` `shift+→`, `H` and `L` move it by 0.01). |
| `space`, `enter` | Toggle, cycle a choice, open a text editor, or open a submenu. |
| `x` | Unset the value back to its default. |
| `s` | Switch the scope the next edit is written to, between project and global. |
| `/` | Filter. Type to narrow, `enter` keeps the filter, `esc` clears it. |
| `m` | Show only the rows whose value differs from the default. |
| `esc` | Close a filter or the changed-only view first; on the next press, leave the screen. |

The key line drops its least important keys first when the width runs out, so
movement, edit and back always stay.

## Business rules

- **Where a change is saved.** The detail pane's last line says so. Rows the
  project layer may not set are always written to your global settings whatever
  the scope chip shows: `auto-commit per task`, `commit mode`, `model-drafted commit message`, `lint after edits`, `reply cost line`, `plan limits`, `clone repositories`, every `test …`,
  `voice …`, `read aloud …` and `knowledge …` row, `permission offers`,
  `auto-apply permissions`, and every Jev threshold. Other rows follow
  the scope (`s`), which starts as project and is remembered for the session
  once chosen.
- **A higher layer wins.** After an edit, if another layer sets the same key and
  outranks the one written, a notice says which layer wins. The value shown is
  always the effective one.
- **The source column** is blank for a default and shows the layer name
  (`global`, `project`, `project-prefs`, `state`, `env`, `flag`) for anything
  else. The rail's `●` marks a group with at least one such value.
- **Dependent rows dim, and stay editable.** `test …` rows (except `test pass` and `test pass each turn`)
  read as muted while both `test pass` and `test pass each turn` are off; `voice …` rows (except `voice
  input`) while voice input is off; `read aloud …` rows (except `read aloud`)
  while read aloud is off. The detail pane says what they wait on. Dimming never
  blocks an edit, so a value can be prepared before its switch is turned on.
- **Score cut-offs are checked before they are written.** A move that leaves 0
  to 1, or breaks one of the rules below, is refused with the rule's message and
  nothing is saved. Stepping past either end of the track does nothing.
  - `allow at` is at most 0.50 and `deny at` at least 0.50, and `deny at` exceeds
    `allow at` by at least 0.05 (the detail pane shows the live gap).
  - `drop at` does not exceed `keep at`, which does not exceed `strong at`.
  - `voice at`, `simple at` and `goal complete at` are at least 0.50, as is
    `goal not started at`; `goal rival max` is at most 0.50.
  - `lead at` does not exceed `hit at`.
  The project layer cannot set a cut-off, and a saved change applies at once.
- **A track** is 20 cells with a `│` at the default, so a value reads against
  where it starts.
- **Editing a text row** (`provider`, `model`, `session retention`, `max agents`,
  `budget cycle`, `test command`, `test fix passes`, `test timeout`, `knowledge per profile`, `knowledge for project`, `knowledge per search`, `knowledge topic chunks`, `knowledge topic documents`, `source index size`, `source index file size`) opens the
  editor below the list, and the body shrinks by its height. `enter` saves,
  `esc` cancels; a refused value stays open with the reason.
- **Settings with no row.** Some keys are edited in `settings.json` only: the
  library sync switches (`sync.skills`, `sync.prompts`, `sync.commands`, `sync.processes`, `sync.repos`, `sync.budgets`, `sync.rewrites`, `sync.providers`, `sync.mcps`, `sync.hooks`; see
  [session-sync.md](session-sync.md#settings) and [library-items.md](library-items.md))
  and the `repos` list have no row here. A project layer may switch a sync switch off
  and never on, and its `repos` is dropped.

## Edge cases

- **Filter.** It matches a row's label, key and help across every group, ignoring
  case. The rail and tab strip give way to one *Results* list, each row naming
  its group in the detail pane, and `[` `]` do nothing. If the filter hides the
  selected row, the cursor moves to the first match instead of vanishing. With
  no match the list says `no setting matches`.
- **Changed only** combines with a filter: both must hold.
- **A cursor left on a hidden row** (a Jev backend removed while the screen is
  open) snaps to the first visible row.
- **Zero size.** When the terminal height is not yet known (0), nothing is
  clipped, as on the `/model` screen.
- **Sliders and group keys.** Because `←` `→` nudge on a slider row, use `[` `]`
  or `tab` to leave the Jev thresholds group from one.

## Language servers

Rows are split into **Detected** and **Not detected** by the last probe (see
[LSP](lsp.md#tui)). A turned-off language shows `off` in the source column and
is dimmed. The detail pane shows the server, the note and, for a language that
is not detected and has an install command, the exact command. Keys: `↑` `↓`,
`[` `]` (and `←` `→`, `tab`), `space` toggle, `x` unset, `i` install (asks
first, `y` to run), `r` re-detect, `esc`. The edit is saved to the scope chosen
in `/settings`. Windows shows a single line saying servers are unsupported.

## Edit matching

`edit.tolerant` has no row on a settings screen. It is a key in the settings file:
`true` (the default) lets `Edit` apply a whitespace-only relaxed match when it is
the only one, and `false` makes it match byte for byte. Your own layers set it
either way; a project file can only turn it off. See [Tolerant Edit matching](edit.md).

## Patch tool

`patch_tool` and `patch_tolerance` have no row on a settings screen. They are keys
in the settings file: `patch_tool` (`true` by default) offers `apply_patch`, and
`patch_tolerance` (`strict`, `whitespace` by default, or `unicode`) is the loosest
rung a hunk may anchor at. Your own layers set either freely; a project file can
only turn the tool off or move toward `strict`. `/patch-tolerance` changes the level
for one session. See [Patch tool](patch-tool.md).

## Compaction

The `compaction` block has no row on a settings screen. It is a block in the settings
file: `compaction.threshold_pct`, `compaction.keep_recent_turns`,
`compaction.keep_result_chars`, `compaction.keep_tool_results`,
`compaction.breaker_failures` and `compaction.breaker_cooldown_passes`. Your own layers set
any key in its range; a project file can only compact sooner or keep more. See
[Compaction settings](compaction.md).

## Hazard rails

`permissions.hazard_ask`, `permissions.hazard_yolo_waive` and `permissions.protected_paths`
have no row on a settings screen. They are keys in the `permissions` block of the
settings file. `hazard_ask` (`true` by default) keeps the always-ask floor and
`hazard_yolo_waive` (`false` by default) lets ask off skip it; your own layers set
either, and a project file cannot. `protected_paths` adds paths to the fixed file
table from any layer and removes none. `/hazards` shows the result. See
[Hazard rails](hazard-rails.md).

## Run caps

The `run_caps` block has no row on a settings screen. It is a block in the settings
file: `run_caps.max_cost_usd`, `run_caps.max_tokens`, `run_caps.max_wall_minutes`,
`run_caps.finalize_at` and `run_caps.max_extends`. Every cap is off until you set it.
Your own layers and the `-max-cost`, `-max-tokens` and `-max-wall` flags set any key;
a project file can only add a cap or lower one. `/caps` shows the numbers and
`/caps extend` raises them. See [Run caps](run-caps.md).

## Lint loop

The `lint_loop` block has one row on the settings screen, "lint after edits"
(`lint_loop.enabled`, off by default). The numbers are in the settings file:
`lint_loop.timeout_ms` (10000, from 1000 to 60000), `lint_loop.max_attempts` (3, from
1 to 6) and `lint_loop.max_rows` (10, from 1 to 20). Your own layers set any key; a
project file can only turn the loop off or lower a number. `/lint-loop`, `-lint-loop`
and `BELAI_LINT_LOOP` switch it for a session or a run. See [Lint](lint.md#per-edit-loop).

The `checkpoints` block has no row on the settings screen. `checkpoints.enabled`
(on by default), `checkpoints.max_per_session` (50, from 1 to 500),
`checkpoints.max_bytes` (209715200, from 1 MiB to 10 GiB) and
`checkpoints.retain_days` (7, from 1 to 365) are in the settings file. Your own
layers and `-no-checkpoints` set them; a project file can only turn checkpoints
off, never change a limit or the retention. See [File checkpoints](checkpoints.md#settings).

## Symbol index

The `symbol_index` block has no row on the settings screen. `symbol_index.enabled`
(on by default), `symbol_index.max_files` (2000, from 100 to 10000),
`symbol_index.max_results` (50, from 1 to 200) and `symbol_index.refresh_secs` (60,
from 5 to 3600) are in the settings file. Your own layers set any key; a project
file can only turn the index off, and its numbers are dropped with a note. See
[Symbol map](symbol-map.md#settings).

## Commit workflow

Three top-level keys set how the harness commits. `commit_mode` (`off`, `ask` or `auto`, default `off`) has a row on the settings screen, "commit mode"; `commit_draft` (default `false`) has the row "model-drafted commit message"; `commit_exclude` is a list of relative path globs in the settings file (at most 64, each at most 200 characters). The legacy `auto_commit_per_task: true` still means `auto` while `commit_mode` is unset, and an explicit `commit_mode` wins. `commit_mode` and `commit_draft` are read from your own layers only: a project file cannot set either, and the project value is dropped with a note. A project file may add `commit_exclude` patterns, never remove one of yours. See [Commit workflow](commit-workflow.md#settings).

## Finish review

The `finish_review` block has no row on a settings screen. It is a block in the settings
file: `finish_review.enabled` (on by default), `finish_review.max_rounds` (2, from 0 to 5)
and `finish_review.scratch_patterns` (extra file-name patterns that mark an untracked
file as scratch). Your own layers set any key; a project file can only tighten the gate,
so it cannot switch it off or lower the rounds and can add patterns or raise the rounds.
`/finish-review`, `-no-finish-review` and `BELAI_FINISH_REVIEW=0` switch it for a session or
a run. See [Finish review](finish-review.md).

## Instruction files

The `instructions` block has no row on a settings screen. It is a block in the settings
file: `instructions.enabled`, `instructions.nested`, `instructions.max_files`,
`instructions.file_bytes` and `instructions.total_bytes`. Your own layers set any key in
its range; a project file can only turn a switch off or lower a number. See
[Instruction files](instruction-files.md).

## Reviewed handoff

The `handoff` block has two rows on the settings screen, `relay handoff`
(`handoff.enabled`) and `relay shares goal` (`handoff.include_goal`). The size cap
`handoff.max_bytes` (default 16384, clamped to 2048 through 65536) is a settings file
key. Your own layers set any key; a project file can only turn `/relay` off, turn
`include_goal` off or lower `max_bytes`. See [Handoff](handoff.md).

## Side questions

The `side` block has one row, `side questions` (`side.enabled`). The limits
`side.history_turns` (default 6, clamped to 0 through 20) and `side.max_reply_bytes`
(default 4096, clamped to 512 through 8192) are settings file keys. Your own layers
set any key; a project file can only turn `/btw` off or lower a limit. See
[Side questions](side-question.md).

## Code review

The `review` block has one row, `code review` (`review.enabled`). The other keys are
settings file keys: `review.max_diff_kb` (default 400, clamped to 16 through 2048),
`review.post` (`ask` by default, `deny` or `allow`) and `review.rubric_file` (none). Your own
layers set any key; a project file can only turn the review off, lower
`review.max_diff_kb` or set `review.post` to `deny`. See [Code review](review.md).

## Worktrees

The `worktrees` block has no row on a settings screen. It is a block in the settings file:
`worktrees.setup` and `worktrees.teardown` (lists of argv arrays, none by default),
`worktrees.timeout_seconds` (120, from 1 to 600), `worktrees.update_mode` (`off` by default,
`merge` or `rebase`), `worktrees.keep_on_exit` (on) and `worktrees.network` (`deny` by default,
or `allow`). The commands run code, so every key is yours: a project file can only set
`worktrees.update_mode` to `off`, and the rest of what it names is dropped with a note. See
[Worktree sessions](worktrees.md).

## Headless output

The `headless` block has no row on a settings screen. It is a block in the settings
file: `headless.output_format` (`text`, `json` or `stream-json`),
`headless.max_stdin_bytes` and `headless.event_text_cap`. Only your own layers read
it; a project file cannot change what a script that runs Belai receives. See
[Headless structured output](headless.md).

## Prompt cache

The `prompt_cache` block has no row on a settings screen. It is a block in the settings
file: `prompt_cache.ttl` (`5m` or `1h`), `prompt_cache.keepalive_max` (0 to 100, off at 0)
and `prompt_cache.keepalive_every_s` (60 to 3500). Only your own layers read it, because a
longer write and every keep-alive ping spend your tokens; a project file cannot set it.
`/cache` shows and changes it. See [Prompt cache](prompt-cache.md).

## Model fallbacks

Each model tier can name fallbacks, tried in order: `fallback_models` for the main model,
`routing.fast_model.fallbacks` for the fast tier, and `classifier.fallbacks` for the
classifier (decision models for a decision classifier, chat models for an `llm` one). An
entry is `{"provider": "...", "model": "..."}`; with no provider it uses the provider of
the model it backs. `fallback.latency_seconds` (default 300) is how long a model with a
fallback after it may take to answer before the next is asked. A rate limit, an outage, a
timeout or a refused request moves to the next model; a refused key or a model that is gone
leaves that model out until belai restarts; an account out of credit stops every model call
until belai restarts. See [Model fallbacks](resilience.md#model-fallbacks).

```json
{
  "provider": "openrouter",
  "model": "qwen/qwen3.8-27b:free",
  "fallback_models": [{"model": "openrouter/free"}, {"model": "openai/gpt-oss-120b"}],
  "routing": {"fast_model": {"model": "nvidia/nemotron-3-ultra-550b-a55b:free",
                             "fallbacks": [{"model": "deepseek/deepseek-v4.1-flash-1017"}]}},
  "classifier": {"kind": "openrouter-decisions", "provider": "openrouter",
                 "model": "microsoft/microsoft-decision-1",
                 "fallbacks": [{"model": "liquid/d1.3-ultra"}]},
  "fallback": {"latency_seconds": 300}
}
```

## Permissions

Rules are grouped **Deny**, **Allow**, **Ask** in that order (the order the list is
built), each group tinted with its decision colour.
A decision with no rules has no group; with no rules at all the list says every
tool call is allowed. A row's marks are `? unknown tool` (no registered tool has
that name), `! broad` (no argument limit) and `inherited` (from another layer,
shown muted, and never edited or deleted here). Keys: `↑` `↓`, `[` `]` and `tab`
for groups, `a` add, `e` edit, `d` delete, `←` `→` cycle the decision (deny, ask,
allow), `p` preview a call, `s` scope, `esc`. The preview, the editor and an
error sit under the list and take rows from it. Rule matching is unchanged: a
deny fires on any command a line contains and an allow must cover all of them.
