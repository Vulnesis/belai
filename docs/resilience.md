# Resilient provider retry

Belai's provider path retries transient failures in two layers, mirroring the
model used by the Pi coding agent. A third layer repairs semantic failures
inside the agent loop so the model can self-correct.

```
L0  typed errors      run.ProviderError (status, retry-after, redacted body)
L1  transport retry   pre-first-byte only; rounds trips + streaming connect
L2  turn retry        agent loop re-issues the same turn
L3  semantic repair   malformed / truncated / dangling tool calls -> tool results
L4  pass boundary     goal mode: compact once on overflow, then re-run the pass
```

## Error classification (`internal/resilience`)

The package is intentionally leaf-only: it imports no other belai packages.
Callers supply a `Policy` and a `Classifier`; `resilience.Do` runs the attempt
loop.

Classification is fail-closed:

1. `context.Canceled` / `DeadlineExceeded` → `ClassAborted`, terminal.
2. Typed transport faults → `ClassRetryable` (see "Transport and HTTP/2
   failures" below).
3. Denylist text (`quota`, `billing`, `invalid_api_key` …) → `ClassFatal`.
4. Overflow text (`context length`, `token limit` …) → `ClassOverflow`,
   never retried; the user is told to `/compact`.
5. Explicit `Retry-After` header (seconds or HTTP-date) → `ClassRetryable`,
   delay clamped to the policy ceiling.
6. Rate-limit signalling without `Retry-After` (HTTP 429 or text such as
   `rate limit`, `too many requests`, `throttled`, `requests per minute`,
   the HTTP/2 `ENHANCE_YOUR_CALM` code …) → `ClassRetryable` with a
   low-pressure 60 s default backoff, also clamped to the policy ceiling.
7. `StatusCoder` with 408/409/≥500 → `ClassRetryable`; 400/401/403/404/422
   → `ClassFatal`.
8. Retryable or transport text (`ended without`, `connection reset`,
   `stream error`, `PROTOCOL_ERROR`, `GOAWAY` …) → `ClassRetryable`.
9. Anything else → `ClassFatal`.

`StatusCoder` and `RetryAfterer` are found with `errors.As`, so a
`ProviderError` wrapped by a caller keeps its status and `Retry-After`.

### Transport and HTTP/2 failures

A transport failure means no usable response came back. Retrying one on a
fresh connection is safe and usually works. Step 2 matches these types:

- `io.ErrUnexpectedEOF`
- `ECONNRESET`, `ECONNABORTED`, `ECONNREFUSED`, `EPIPE`
- any `net.Error` whose `Timeout()` is true
- `io.EOF`, but only inside a `*url.Error` (`Post "…": EOF`, meaning the server
  closed a pooled connection). A bare `io.EOF` stays fatal.

Go's bundled HTTP/2 errors aren't exported types, so step 8 matches them by
text:

- stream resets: `stream error … PROTOCOL_ERROR | INTERNAL_ERROR | REFUSED_STREAM`
- connection shutdown: `GOAWAY`, `http2: client connection lost`
- pool and connection faults: `server closed idle connection`,
  `use of closed network connection`, `connection closed before …`
- timeouts: `TLS handshake timeout`, `i/o timeout`, `stream idle timeout`
- incomplete streams: `closed without a done chunk`
- `overloaded` provider events

Edge cases:

- **Only the cause is matched.** For a `*url.Error`, steps 3, 4, 6 and 8 read
  the underlying cause and ignore the full message. The request URL is left
  out, so a host or path containing `payment`, `quota` or `token_limit` can't
  turn a connection reset into a fatal or overflow verdict.
- **Some transport errors stay fatal.** TLS certificate failures (x509) match
  none of the patterns above. A bad certificate won't fix itself.
- **Status beats text.** A response with a status code is classified by that
  status before the transport patterns run. For example, a 400 whose body says
  `INTERNAL_ERROR` is still fatal.
- **The pool is flushed before a retry.** When `client.Do` fails with no
  response, the L1 attempt calls `CloseIdleConnections` before returning. The
  retry then dials fresh instead of reusing an HTTP/2 connection the peer just
  reset or sent `GOAWAY` on. This only closes idle connections, so other
  sessions' in-flight streams aren't touched. A cancelled turn leaves the pool
  alone.
- **Mid-stream resets are retried by L2.** A reset after the first byte
  (`stream read: stream error …`) is past L1's reach, so L2 re-issues the whole
  turn, and the TUI dims the partial bubble.

Backoff honors an explicit `Retry-After` header first, then the rate-limit
default when rate limiting is detected but no header is supplied, and finally
falls back to `min(0.5·2ⁿ, 8) s` with up to 25 % downward jitter. Sleep is a
first-class seam so tests never wait.

### Rate-limit edge cases

- A `Retry-After` value of `0` is treated as absent: Belai falls back to the
  rate-limit default or exponential backoff rather than retrying immediately.
- A missing `Retry-After` header on a 429 does **not** mean "retry instantly";
  the 60 s default gives per-minute inference limits time to clear. If that is
  longer than a configured ceiling, the ceiling wins.
- Denylist text such as `insufficient_quota` overrides the 429 or rate-limit
  text and remains fatal, because retrying a billing or key problem only burns
  budget.
- Overflow text is checked before rate-limit text, so a `context length
  exceeded` response is never mistaken for a rate limit.

### Policy defaults

`Policy` is a plain struct, so a caller may read its fields directly instead of
going through `resilience.Do`. `Do` and `Delay` normalise internally, but a
bare `Policy{}` still has a nil `Rand` and a nil `Sleep` — calling either
panics. `Policy.WithDefaults()` returns a normalised copy and is what any
caller reading those fields (L2 turn retry) must use.

| Field | Zero value becomes | Note |
| ----- | ------------------ | ---- |
| `MaxAttempts` | 3 | inclusive of the first attempt |
| `Base` | 500 ms | |
| `Cap` | 8 s | caps the exponential term |
| `Ceiling` | 60 s | absolute cap; also bounds `Retry-After` |
| `Jitter` | **stays 0** | the one field with no non-zero default: 0 means no jitter. Belai's L1 and L2 policies both opt into 0.25 |
| `Rand` | `rand.Float64` | |
| `Sleep` | context-aware `time.After` | |

Jitter is opt-in rather than defaulted because zero is a legitimate explicit
choice (deterministic backoff in tests) and a Go zero value cannot distinguish
"unset" from "none". Both real policies set it, so every retry Belai issues in
production is jittered.

## Pre-first-byte boundary

The retry boundary is the moment before the first byte of content reaches a
consumer:

- **Blocking** (`run.go`): `client.Do` + `io.ReadAll` + status check is one
  atomic unit; failure anywhere is retryable because nothing was emitted.
- **Streaming** (`stream.go`): `client.Do` returning headers is still
  pre-first-byte. The goroutine that drains the SSE body is not.

`streamTurns` therefore separates into `openStream` (retryable) and `drainStream`
(not). Each failed `openStream` explicitly closes its body before sleeping so a
429 storm does not hold connections open.

## Turn retry and state invariants

A failed model turn has executed no tools yet, so retrying it needs no state
surgery: the same sealed `system` prompt and the same `turns` are reused. The
system prompt is sealed once and reused while its inputs are unchanged;
re-sealing would rotate nonces and
invalidate previously sealed tool-result blocks. The TUI marks a partial
assistant bubble as `Partial` so it is rendered dimly and skipped by
`buildTurns`; retries start a fresh bubble.

The retry budget is **consecutive failures**: any success resets the counter.
There is no circuit breaker or cross-session cooldown.

L2 takes its delay from the classifier's verdict. A rate-limit error with no
`Retry-After` therefore waits the same 60 s default at L2 as it does at L1,
rather than falling back to a 0.5 s exponential retry. An explicit
`Retry-After` on a (possibly wrapped) `ProviderError` still takes precedence.

Each retry event includes the budget of the layer that is retrying
(`resilience.Attempt.Max` → `agent.Event.RetryMax`). The TUI shows it as
`retrying (n/max)`, or as `retrying (n)` when the budget is unknown. L1 retries
count against the fixed transport budget of 3. L2 retries count against
`max_attempts`.

## Fleet workers and provider outages

L1 and L2 cover a blip. An outage that outlasts them ends the worker's turn with
`provider returned 429/5xx`, and the fleet worker (`internal/fleet/worker.go`)
treats that as the provider's failure, not the card's:

- the card goes back where it was claimed from, uncounted as an attempt;
- it is **not** pinned in the worker's skip list, so the same worker can claim
  it again (a card the agent really failed is still skipped until touched);
- the loop waits `outageDelay` (15 s doubling to 5 min, per consecutive
  outage) before the next claim, resets the quiet window so the worker is not
  retired as idle, and resets the streak on the first release that is not an
  outage.

`Once` and single-item runs return after the release as before.

## Configuration

Retry budgets are configurable via `config.Settings.Resilience`:

- `max_attempts`: L2 turn retry budget per model call (default 3, same as
  the internal L1 default).
- `max_iterations`: per-pass tool-loop budget (default 40).
- `max_passes`: goal-mode pass-loop ceiling (default 0 — unbounded). The pass
  loop's own stall detectors are what normally stop it; this exists for CI and
  for anyone who wants a hard bound on spend. When it is reached the loop
  returns `goal pass loop stopped: max passes (N) reached`. The stall
  detectors stop a loop that makes no progress, not one that keeps making
  some: an open-ended objective such as "keep uplifting test coverage" ran 21
  passes and 44M tokens over 7.4 hours (session `f84e8c3a`, 2026-09-25) before
  it was cancelled by hand. Set `max_passes` for open-ended or unattended goals,
  and for headless runs, where nobody is watching the spend. A fleet worker
  that reaches the ceiling without having been told to finalise first gets two
  reserve passes to commit, record its findings and publish before the loop
  stops; its card is then resumed by the next claim (see
  [Budgets and continuations](fleet.md#budgets-and-continuations)). While a
  [run cap](run-caps.md) is set, the model is also told to finalise at
  `run_caps.finalize_at` of this ceiling, and the loop's own stop still ends the
  run; the ceiling is not extended by the run-cap ask.
- `max_clarify_rounds`: bounds the clarify loop (default 3). A round whose
  questions were all asked before ends the loop early.
  A **negative** value is the documented way to disable clarification
  entirely: the accessor passes the sign through unclamped and
  `clarifyRounds` returns immediately on it. Zero is not a disable — zero
  means "use the default", like every other budget here.
- `max_explore_iterations`: the ceiling on a single explore subagent's
  tool-loop budget (default 8). Each task carries its own, smaller budget
  (2–5 rounds by kind; see [architecture.md](architecture.md), "Agentic
  exploration"), and the smaller of the two applies. A subagent the model
  starts with the `Task` tool uses 4 when this is unset, where an explore task
  and the process-recovery subagent use 8.
- `max_process_recoveries`: how many times the recovery subagent may restart one
  supervised process before it is marked `failed` and no further model call is
  made for it (default 3). See
  [Supervised processes](architecture.md#supervised-processes).
- `max_background_processes`: how many processes the model may have running at
  once through `Bash` with `run_in_background` (default 8). A further call is
  refused rather than queued.
- `stuck_repeat` and `stuck_window`: how the in-pass stuck-loop detector is
  tuned (defaults 4 and 12, floors 3 and 6). The detector watches the calls of
  one pass. The same call returning the same result `stuck_repeat` times inside
  the last `stuck_window` calls, or two calls trading places six times, is a
  loop. The first loop injects one fixed directive that asks for a different
  approach. A second loop stops the pass, and the continuation tells the model
  not to repeat the calls. A call that changed a file clears the window. Only an
  eight-byte digest of each call is kept, never its arguments or output. There
  is no off switch, and a project file can only lower both numbers.
- `max_agents`: how many fan-out subagents (explore tasks and background agents)
  run at once across the whole session (default 15). A larger number needs
  provider rate-limit headroom, since each subagent is its own stream of
  requests. The pool resizes when settings reload, without a restart.
- `plan_explore` and `goal_explore`: booleans, off by default. `plan_explore`
  runs the repository survey before the first planning pass, and `goal_explore`
  runs the explore fan-out before a goal whose prompt carries references. Each
  survey held the first pass back for minutes while that pass re-read the same
  files, so both are opt-in.

Zero always means "unset, use the default" — which is why `max_passes` needs
its own rule below, and why a budget genuinely cannot be set to zero.

Project-level values are constrained to the *minimum* of the global and project
values, so a cloned project file cannot raise a budget. That rule covers
`max_attempts`, `max_iterations`, `max_passes`, `max_clarify_rounds`,
`max_explore_iterations`, `max_process_recoveries`,
`max_background_processes`, `stuck_repeat` and `stuck_window`. For `max_passes` an unset global (0, unbounded)
takes the project value: there is no ceiling to lower, and adding one is a
tightening, not a relaxation. The same "unset global takes the project value"
step applies to the others, where it is a relaxation only against a default the
global file never stated.

Three keys are not budgets and do not follow the minimum rule. `max_agents` is
a concurrency preference rather than a spend limit, so a project value replaces
the global one in either direction. `plan_explore` and `goal_explore` are
switches, and the later layer wins. A negative `max_clarify_rounds` in any layer
disables clarification, because disabling is an explicit opt-out.

## Model fallbacks

A tier (the main model, the fast tier, the classifier) is an ordered list: its model, then
its fallbacks (`fallback_models`, `routing.fast_model.fallbacks`, `classifier.fallbacks`;
[settings](settings.md#model-fallbacks)). Every chat call goes through `run.withFallbacks`,
and the decision classifier walks its decision models the same way. What a failure means is
decided once, in `internal/modelhealth`:

| Failure | Action |
| --- | --- |
| 429, 408, 5xx, transport error, timeout, a model slower than `fallback.latency_seconds` | Next model. This one cools for its `Retry-After`, else 2 minutes, and is asked again after that. |
| Any other refusal (a 400 over a parameter one model rejects) | Next model, forgiven the same way. |
| 401, 403, or a refused-key message | This model is disabled until belai restarts. |
| 404, 410, or a message that the model does not exist, was deprecated, or has no endpoints | This model is disabled until belai restarts. |
| 402, or a credit, balance or billing message | Every model call stops with "out of credit" until belai restarts: another model on the same account would fail the same way. |
| Context too long | Returned as it was: compaction answers it, not another model. |
| The caller's own cancellation | Returned. |

A model with a fallback after it gives up sooner than a lone one: it retries a dropped
connection once and does not wait out a rate limit, because the next model can answer now.
The last model asked keeps the full retry budget above. Only a model with a fallback after
it is timed against `fallback.latency_seconds` (default 300 seconds: the response headers
of a stream, the whole reply of a blocking call); once a stream has started, the idle
watchdog guards it as before. Cooling models are asked last rather than skipped, so a list
whose every model is cooling still answers. A list whose every model is disabled fails with
a message naming the fix. Each state change is one line on stderr (`falling back from …`,
`model disabled until restart: …`, `model calls stopped: …`).

Decision classifiers on OpenRouter recognise TypeSafe Jev, Microsoft-Decision
(`microsoft/microsoft-decision-1`) and Liquid d1 (`liquid/d1.3-ultra`). When every decision
model fails or is disabled, the check goes to the chat guard, as it did when the Decisions
endpoint was down; out of credit fails closed.

## Overflow surfacing

`context length` / `token limit` failures are classified `ClassOverflow` and
are never retried at L1 or L2. They are surfaced as a terminal error with a
clear hint: `context length exceeded; use /compact to reduce conversation size`.

## Pass-boundary recovery (goal mode)

The goal pass loop adds the one place an overflow is recoverable. An overflow
escaping a pass is caught **once** per prompt: the loop compacts at the pass
boundary and re-runs the pass. A second overflow is terminal, and every other
error is terminal immediately — L2 already owns the retry budget, so retrying
again here would multiply it.

Compaction runs only at a pass boundary. Mid-pass, `turns` may hold an
assistant turn carrying `tool_calls` whose matching tool turns are not yet
appended; truncating there orphans `tool_call_id`s and providers reject the
payload. The trigger is an estimated context above 70 % of the resolved model
window (`compaction.threshold_pct`; see [compaction.md](compaction.md)). The window resolves as user override → provider catalogue
(`Settings.CatalogWindow`) → built-in `modelinfo` registry →
`defaultCompactWindow` (128k). That last step is load-bearing: the registry
alone answers "unknown" for any model that exists only in a custom provider
catalogue, and an unknown window used to mean *never compact*, so a long goal
run against such a model grew until a request overflowed. Guessing low only
ever compacts sooner, so compaction guesses; the TUI still reports an unknown
window rather than a guessed denominator.

The summary re-enters through Role Manager admission (see
[role-manager.md](role-manager.md), "Compaction at the boundary"), and any
failure — no window, no summary, refused admission — simply skips compaction
for that boundary. After `compaction.breaker_failures` summary failures in a row
the summary step pauses for `compaction.breaker_cooldown_passes` boundaries, and
pruning goes on.

A **broken goal evaluator** is recovered rather than fatal. A reply that is
not a bare sentinel is re-asked once, quoting the rejected text and the three
accepted tokens back, before it counts as malformed; models break the
single-token contract in repairable ways (a leading `Answer:`, a code fence, a
sentence of reasoning). Two malformed verdicts in a row end the loop, but they
return the work so far with `GOAL_PARTIAL` and a warning — never an error. The
passes that ran changed real files, and a garbled classifier token is not a
reason to discard them. An evaluator *transport* failure stays terminal: the
verdict is unknown, and an unknown verdict must not grant compute. The plan
pass loop keeps the stricter contract — no repair round, and two malformed
`PLAN_*` replies are an error. The terminal error still records the plan
artifact before it surfaces (see role-manager.md, "Plan file"), so the
stricter evaluator contract costs no plan text.

Cancellation is the loop's only true ceiling, and it is not an error: `esc` in
the TUI or `SIGINT` on the CLI returns the partial result wrapped in
`ErrPassLoopCancelled`, never a raw `context.Canceled` the transcript would
print as an agent failure. Non-TUI entry points install a
`signal.NotifyContext` root for exactly this reason; a second signal hard-exits
with status 130, because the next pass boundary may be seconds away.

## Errors in the call itself

A failed tool call is either a **verdict** or a **repairable failure**, and the
loop treats them apart (`internal/agent/failures.go`). A verdict is a decision
of the harness: a classifier verdict on content, a permission or hook denial, a
mode, scope or read-only refusal. Asking again cannot change it, so a streak of
verdicts is stopped as before (`withheldRepairDirective`, exhaustion at three,
and the goal loop's broken-surface stop counts verdicts only). A repairable
failure is an error in the call: `tool call rejected:` (a bad argument, a tool
named in the wrong mode, a code script that threw), `tool result withheld:
execution error`, `malformed arguments` and `arguments may be truncated`.

Every mode (agent, goal, plan, code) answers a repairable failure the same way:

- It goes back to the model as a tool result it can read, and the iteration is
  not counted as work (`tool call rejected:` used to count as a success).
- Two such rounds in a row inject a sealed repair directive naming no plan; the
  failed tools and a short excerpt of each error ride its note. Three rounds
  (four in code mode) stop the pass as exhausted with `repairFailures` set, and
  the loop above answers that with a repair request instead of a generic
  continuation: a goal pass loop repairs one empty pass before it stops,
  `agentContinuations` opens its next pass with the repair directive, and the plan
  loop spends one repair pass before it returns the plan so far.
- A panic in a tool is caught in `executeCall` and becomes an execution error;
  it never reaches the process, including from the concurrent read goroutines.
- A call to a tool that was not offered no longer ends the turn under the abort
  policy: every call of the response is answered with the closest offered name
  and the model re-issues. A model that names unavailable tools more than
  `maxMismatchFeedbacks` (2) times still ends the turn with the abort error, so
  the fail-closed default holds.
- A context overflow in agent or code mode is recovered once per turn (compaction,
  or clearing old tool results) exactly as the goal and plan loops already did.

The system prompt tells the model which is which: an error in its own call is to
be fixed and issued again, a permission, hook, mode or scope refusal is a decision
and is not retried.

## Semantic repair

Not all provider output failures should abort the turn:

- Malformed tool JSON → an `isError` tool result for that call only; siblings
  still execute. JSON parsing is deferred until execution so the accumulator
  can hand off the raw text.
- Salvageably truncated JSON (missing closing `}`/`]`/`"`) → append the
  missing delimiter and validate, but only the exact prefix case. No other
  silent truncation is allowed.
- `finish_reason: "length"` with tool calls → refuse the whole set as
  `isError` results with the message
  `"arguments may be truncated; re-issue the tool call with complete arguments"`.
- Dangling tool calls in the transcript → synthesize `"No result provided"`
  results at payload-build time only, never in stored `turns`, and without
  harness delimiters.
