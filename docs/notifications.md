# Desktop notifications

**Status:** alpha-20260926. Shipped in an early form; the settings may still
change.

Belai can tell you when it needs you: a permission ask is waiting, a long turn
finished, a plan is ready for review, or goal mode ended. Useful when the
terminal is in another window or on another desktop.

- [Triggers](#triggers)
- [Backends](#backends)
- [Security model](#security-model)
- [Settings](#settings)
- [Limitations](#limitations)
- [Edge cases](#edge-cases)

## Triggers

| Event name | When |
| --- | --- |
| `permission` | a tool call is waiting on a permission ask |
| `clarify` | the agent asked you a clarifying question or a mode choice |
| `plan_ready` | a plan was written and waits for review |
| `turn_done` | a non-goal turn finished and took at least `min_turn_seconds` |
| `goal_done` | goal mode (or an approved plan) completed |
| `goal_stalled` | goal mode stopped before completing |
| `agent_done` | a background agent finished |
| `worker_blocked` | a [fleet worker](fleet.md) moved an item to blocked for you (a permission it could not ask for, withheld item text, or too many failed attempts) |
| `worker_failed` | a fleet worker process stopped with an error |
| `crew_fault` | a crew worker hit a fatal fault on an item; the body names only the worker, and the fault class and detail are in [`belai crew log`](fleet.md#crew-log) |
| `crew_sleeping` | every provider and model in a [crew run](fleet.md#the-provider-pool)'s pool failed, so the crew sleeps before its final retry; the body names only the crew |
| `crew_stopped` | a crew run ended on its own: its pool failed again after the final retry, or its supervisor kept exiting; the body names only the crew, and why is in [`belai crew log`](fleet.md#crew-log) |

Every trigger also fires the `notification` [hook](hooks.md) with the event
name in the `notification` field, whether or not desktop notifications are
on. That lets you route the same moments somewhere else (a phone push
service, a chat webhook) without Belai knowing about it.

## Backends

| Backend | How |
| --- | --- |
| `osc` | an escape sequence written to the terminal: OSC 777 for kitty, WezTerm, foot, rxvt and Konsole; OSC 9 for iTerm2, Windows Terminal, Ghostty and ConEmu. Inside tmux the sequence is wrapped for passthrough |
| `bell` | the terminal bell (`BEL`) |
| `notify-send` | Linux desktop notification, fixed argv |
| `osascript` | macOS `display notification`, fixed argv |
| `auto` | `osc` when the terminal is recognised, else `notify-send` or `osascript` when installed, else `bell` |

`auto` recognises a terminal from its environment: `KITTY_WINDOW_ID`,
`TERM_PROGRAM=WezTerm`, a `TERM` starting `foot` or `rxvt`, or `KONSOLE_VERSION`
select OSC 777; `TERM_PROGRAM=iTerm.app` or `ghostty`, `WT_SESSION` or
`ConEmuPID` select OSC 9. `TMUX` being set wraps the sequence for tmux. On Linux
and the BSDs the platform notifier is `notify-send`; on macOS it is `osascript`.

Escape sequences are written straight to `/dev/tty`, not through the screen
renderer, which strips OSC sequences from everything it draws.

## Security model

The notification text is written by the harness from a fixed set of
templates, for example `Permission needed for Bash`. The only variable part is
a tool or agent name, reduced to letters, digits and `_.:-` and capped at 48
characters. Model output, tool output and file names never appear, so a
notification cannot show you text a repository or web page chose. The
external backends run a fixed argv with the scrubbed environment and a
five-second timeout, off the UI goroutine.

## Settings

```json
{
  "notifications": {
    "enabled": false,
    "backend": "auto",
    "events": ["permission", "clarify", "plan_ready", "goal_done", "goal_stalled"],
    "min_turn_seconds": 30
  }
}
```

| Key | Default | Project layer |
| --- | --- | --- |
| `enabled` | `false` | dropped |
| `backend` | `auto` (an unknown value also means `auto`) | dropped |
| `events` | as above; add `turn_done`, `agent_done` or `crew_fault` to opt in. A [fleet](fleet.md) worker also notifies `worker_blocked` and `worker_failed`, and a crew run's supervisor and workers `crew_sleeping` and `crew_stopped`, when `events` is left out | dropped |
| `min_turn_seconds` | `30` | dropped |

Notifications are a per-user preference, so the whole key is ignored in a
project's `.vulnesis/settings.json`. Set it in your global `settings.json`.

## Limitations

- Belai cannot tell whether the terminal has focus, so a notification may
  fire while you are looking at the window.
- Inside tmux, OSC sequences need `set -g allow-passthrough on`.
- Headless `-prompt` runs do not notify.

## Edge cases

- `events` left out means the default set: `permission`, `clarify`, `plan_ready`,
  `goal_done` and `goal_stalled`. `events: []` means no desktop
  notifications at all; the `notification` hook still fires.
- An unknown name in `events` is ignored. An unknown `backend` means `auto`.
- `min_turn_seconds` of 0 or less means 30.
- A goal or an approved plan notifies `goal_done` or `goal_stalled` when its
  report starts, never `turn_done` as well.
- A background agent notifies once, when its loop ends.
- A detached fleet worker has no terminal, so `osc` and `bell` would only write
  escape codes into its log. It uses `notify-send` or `osascript` when one is
  installed and otherwise sends nothing; an explicit `osc` or `bell` backend
  sends nothing for it.
- A backend that fails (no `notify-send`, no terminal) is dropped silently:
  a notification never interrupts the turn.
