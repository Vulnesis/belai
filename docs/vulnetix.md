# `/vulnetix` — Vulnetix review + AI Firewall

`/vulnetix` is the Belai entry point for the Vulnetix CLI and the Vulnetix AI
Firewall. It runs Vulnetix review subcommands, surfaces CLI capability state,
keeps a history of projects found on this machine, and toggles the AI Firewall
for LLM traffic.

For how to run a review, what it costs and how to read its report, see
[Vulnetix code review](vulnetix-review.md). This page holds the implementation
rules behind it.

## Business rules

- **Never promote arbitrary repository bytes.** SARIF, CycloneDX, and OpenVEX
  artifacts contain raw snippets and paths from the scanned repository. The
  runner composes only metadata into the system transcript (status, exit code,
  artifact, finding count). The bounded report blocks rendered for triage are
  sanitised and then classified by the Role Manager before they are sent as
  file attachments, and are dropped unless the classifier returns
  `ActionProceed`.
- **Scanners are a fixed, allowlisted table.** The nine review scanners —
  `sca`, `containers`, `sast`, `secrets`, `iac`, `malscan`, `sbom`, `aibom`,
  `cbom` — and the post-scan `fix` activity are the only names in
  `AllowedSubcommands`. `vulnetix.subcommands` is validated against that set
  when settings load (`config.ValidateVulnetix`, which names the key) and again
  when a review starts, so a bad name fails at startup rather than mid-review.
  Flags come from the fixed table only; no user-supplied flags reach
  `exec.Command`. See [Review settings](#review-settings).
- **Eight of the nine scanners start concurrently.** `sca` and `containers`
  share the `sbom` lane because both write `sbom.cdx.json`, so `containers`
  starts only after `sca` finishes. Every scanner except `sca` passes
  `--disable-memory` so `memory.yaml` has a single writer and SCA keeps its
  finding history and auto-resolve. `sbom` is redirected to
  `inventory.cdx.json` to avoid the other shared file.
- **`secrets` scans the working tree, not git history.** The CLI's secrets
  stage walks up to 500 commits and 5000 file versions of history by default,
  which made it the scanner every review waited on. The review passes
  `--ignore-git`. The `.git` directory is never scanned as source either way.
- **Each scanner reports as soon as it finishes.** The runner calls
  `OnScanDone` once per scanner, and once for `fix`, on that scanner's
  goroutine, before a lane successor starts. The outcome carries the
  scanner's own triage blocks (`BuildTriageBlocksFor` over its artifacts
  only), its finding counts, and the facts its artifacts record
  (`scanartifacts.SARIFFacts`, `scanartifacts.CycloneDXFacts`). All outcomes
  and the closing done message travel on one channel, so the TUI sees them
  in the order they happened.
- **Review scans have no timeout unless `vulnetix.timeout` is set.** A scan
  runs until it exits; `x` in the runs panel kills that row's process group, and
  cancelling the parent context (esc/quit) cancels every derived subcontext.
  With `vulnetix.timeout` set, each scan gets that long and a scan that runs
  over is reported as timed out, which does not stop the others. CLI probes
  (`version`, `env`, `auth`) keep the 15-second default whatever the setting.
- **A killed scanner does not stop the run.** The old loop broke on the first
  non-zero exit; the fan-out lets the remaining scanners finish, and only a
  parent-context cancellation stops all of them.
- **Artifacts live under `.vulnesis/`, summary state under `.vulnesis/belai/`.**
  `code-review-summary.md` and `code-review-manifest.json` are written to
  `<workdir>/.vulnesis/belai/` so they stay outside `@file` admission and
  Vulnetix's own scans.
- **Belai's own files are excluded from the manifest.** The manifest uses
  `scanartifacts.Enumerate`, which classifies `settings.json`, `prompts.json`
  (a tombstone for the old library), `credentials.json`,
  `code-review-summary.md`, `code-review-manifest.json`, and anything under
  `belai/`, `plans/`, `goals/`, or `prompts/` as `KindBelai` and skips them.
- **Global cache, never inside the project.** `scanartifacts.Refresh` writes to
  `<GlobalDir>/scan-cache/<WorkdirKey>.json`. Invalidation is stat-only: a
  fingerprint over `(rel, size, mtime)` plus a schema version.
- **AI Firewall is fail-closed.** The firewall routes LLM traffic only when
  four conditions are true: (1) the user toggled it on via `/vulnetix firewall`,
  the `F10` key, or `BELAI_FIREWALL=1`; (2) valid Vulnetix gateway credentials
  are present (`VULNESIS_API_KEY` + `VULNESIS_ORG_ID`, `VVD_ORG` + `VVD_SECRET`,
  or the logged-in Vulnetix CLI credential); (3) the provider maps to a
  gateway slug; and (4) resolving the credential succeeded without error. If any
  condition is missing, the toggle is stored but the run falls back to the
  native provider. A provider whose key could not be stored on the gateway
  (see *Provider keys* below) also stays direct. A repository's
  `.vulnesis/settings.json` can turn the firewall off but never on; the
  per-project toggle (`F10`) overrides the global value, and the CLI flag /
  environment variable overrides both.
- **Gateway routing uses the provider slug, not the URL.** The Vulnetix
  adapter in `internal/firewall` (see [firewall.md](firewall.md)) maps providers (`openai`, `anthropic`, etc.) to gateway paths. The gateway
  base URL is `<gatewayHost>/<slug>/<org>/v1`. Anthropic chat uses
  `/v1/messages`; OpenAI-compatible surfaces use `/v1/chat/completions`. The
  gateway API key replaces the provider key.
- **`BELAI_BASE_URL` wins.** If the user sets `BELAI_BASE_URL`, it overrides
  the firewall gateway URL for that run. This lets tests and local gateways
  observe firewall-on traffic without hitting the production gateway.

## Command surface

| Input | Effect |
| --- | --- |
| `/vulnetix` | Run the nine review scanners plus the post-scan `fix` activity, report each in the main thread as it finishes, then open the artifacts screen and start the triage turn |
| `/vulnetix run` | Same as bare `/vulnetix` |
| `/vulnetix review` | Same as bare `/vulnetix` |
| `/vulnetix configure` | Open the CLI capability screen |
| `/vulnetix list` | Open the project history screen |
| `/vulnetix status` | Print CLI capabilities as plain text |
| `/vulnetix firewall` | Make the Vulnetix AI Firewall the active firewall, or toggle it on/off when it already is |
| `/vulnetix mcp` | Add the hosted Vulnetix MCP server, authenticated with the CLI's credential (see *Vulnetix MCP server*) |
| `/vulnetix mcp remove` | Remove it from the global settings and stop it |
| `/vulnetix mcp status` | Show its state and tools |
| `/vulnetix setup` | Open the Getting started view again (see *Getting started*) |
| `/vulnetix help` | Show the available subcommands |

The capability screen and `/vulnetix status` report the CLI's version, whether
a newer one exists, and whether the API is reachable at `$VULNESIS_API_URL`
(default `https://api.vdb.vulnetix.com/v1`), and whether the credential is
accepted when the CLI is logged in.

Every run Belai starts itself gets a fixed list of environment variables, the
ones the CLI and the programs it starts read (`internal/proc/clienv.go`):

- the system's own: `PATH`, `HOME`, the locale, temporary and `XDG_` directories;
- proxies and certificates (`HTTPS_PROXY`, `NO_PROXY`, `SSL_CERT_FILE`, …);
- toolchains: Go (`GOPROXY`, `GOPRIVATE`, `GOFLAGS`, …), `CARGO_HOME`,
  `VIRTUAL_ENV`, `DOCKER_HOST`, `DOCKER_CONFIG`, `GH_HOST` and the like;
- the build context of a CI job, such as `GITHUB_SHA` or `CI_COMMIT_SHA`, without
  its token;
- `VULNESIS_*` settings and `VVD_ORG`.

Values pass unchanged. A proxy address or a `GOPROXY` that holds a user name and
password arrives with them.

The list does not cover a `vulnesis` that something else starts: the model's
`Bash` tool, a background process, a hook whose own script calls it, or an install
or update that remote control runs on a host. Those get the environment of the
command they are part of.

`VULNESIS_API_URL`, `VULNESIS_WEB_URL`, `VULNESIS_ORG_ID`,
`VULNESIS_CREDENTIALS_DIR` and `VULNESIS_BRAND` are among those settings. The
credentials `VULNESIS_API_TOKEN`, `VULNESIS_API_KEY` and `VVD_SECRET` reach the
runs Belai makes itself (the review, the capability screen, sign-in and the
dependency hook), not the ones a model asks for with the Vulnetix tool or a CLI
job. `NO_COLOR=1`, `TERM=dumb` and `HOMEBREW_NO_AUTO_UPDATE=1` are set for
Belai's own runs.

Scans need CLI 0.6.4 or newer. With an older one, or one whose version cannot be
read, Belai starts no scan by itself: the dependency hook, crews and scans a
model asks for are left out, with a line that names the update command. Nothing
else in the session changes. [Hooks](hooks.md) that run `vulnesis` do not run
either, and one that guards an event denies. `/vulnetix`, which you
start yourself, shows the same line and runs. It runs only in a directory you trust.
Pre-release and source builds of 0.6.4 count as older.

To pass another variable, name it in `vulnetix.pass_env` in your own
`settings.json`:

```json
{"vulnetix": {"pass_env": ["SSH_AUTH_SOCK", "GITHUB_TOKEN", "CARGO_REGISTRIES_INTERNAL_TOKEN"]}}
```

`SSH_AUTH_SOCK` lets Git fetch private dependencies with the keys of your SSH
agent. When `SSH_AUTH_SOCK`, `GIT_SSH_COMMAND`, `GITHUB_TOKEN`, `GH_TOKEN`,
`NPM_TOKEN` or a `CARGO_REGISTRIES_*_TOKEN` is set and not passed, Belai says so
once on this machine, by name, when it runs the CLI, and again only when another of
them is added. A crew writes the line to its log, and you are still told in your
own session.

Belai reads only `VULNESIS_*` variables. The names from before v0.6.0, which
started `VULNETIX_`, are ignored without a message, so rename them wherever they
are set. Until CLI v0.2.0 is the oldest CLI Belai runs, Belai repeats each
`VULNESIS_*` variable under its old name for the commands it starts, because
CLI v0.1.0 reads only those. Keys stay out of the agent's shell under both names.

`VULNESIS_BRAND` selects the hosts Belai talks to: `vulnesis` (the default,
`vulnes.is`) or the retired `vulnetix` (`vulnetix.com`, which only redirects), in
any case; any other value is `vulnesis`. Under `vulnesis` the Vulnesis credential
may also be sent to `https://*.vulnes.is`. Explicit settings such as
`$VULNESIS_API_URL`, `$VULNESIS_WEB_URL` or a configured gateway URL still win.
The variable passes through to the CLI, which honours it the same way.

## Review settings

The review reads a `vulnetix` block in `settings.json`, and two top-level keys
for the project sweep. Settings are validated when they load: a value outside
the rules below shows as `settings error: …` naming the key at startup, and
Belai runs with its default settings until the file is fixed.

| Key | Default | Effect |
| --- | --- | --- |
| `vulnetix.subcommands` | every scanner | The scanners a review runs, from `sca`, `containers`, `sast`, `secrets`, `iac`, `malscan`, `sbom`, `aibom`, `cbom` and `fix`. They run in the fixed table order whatever order you list them, so `sca` still precedes `containers` in the `sbom` lane. `fix` is always reported: it is the post-scan activity, not a scanner. A name outside this list is refused. |
| `vulnetix.timeout` | none | A Go duration such as `10m` or `1h30m`, longer than zero and at most `24h`. Each scan gets that long. `0s`, a negative value, a value over a day and text that is not a duration are refused. |
| `vulnetix.autofix` | `false` | When true, the review runs `vulnesis fix --yes` after the SCA scan. When false it attaches the `--dry-run` plan to the triage turn and changes nothing. |
| `vulnetix.gateway_url` | `https://guardrails.vulnetix.com` | The AI Firewall host for a self-hosted deployment. Your own layers only. |
| `vulnetix.firewall_enabled` | off | The legacy firewall switch, read as `firewall.enabled` when that key is unset. Writers use `firewall.enabled`. |
| `vulnetix.dep_watch` | `true` | The [dependency hook](#dependency-hook). |
| `vulnetix.pass_env` | none | Names of up to 32 further environment variables that runs of the CLI get, without their values. Your global `settings.json` only. |
| `vulnetix.continue_on_error`, `vulnetix.org_id` | | Accepted when present and ignored. A failing scanner never stops the others (see *A killed scanner does not stop the run*), and the organisation is the one the Vulnetix CLI is logged in to. |
| `vulnetix_sweep_enabled` | `true` | The background sweep for other `.vulnesis` projects, below. |
| `vulnetix_sweep_roots` | `$HOME` and the working directory's parent | The directories the sweep walks. Each must be an absolute path. |

Which layer may set what follows the rule used everywhere else: a repository
file can tighten and never loosen.

- `autofix` and `dep_watch` follow their direction. A project `settings.json`
  may turn `autofix` off but never on, because it lets a review change the tree,
  and may turn `dep_watch` on but never off, because it is a check.
- `subcommands`, `timeout`, `pass_env` and `vulnetix_sweep_roots` come from your own layers
  only, so a repository cannot narrow the scanners that look at it or choose
  where the sweep walks. `vulnetix_sweep_enabled` can be turned off by a project
  file and never on.

**The sweep** runs when `/vulnetix list` opens, and at most once every 24 hours
(the project registry records the last run). It walks the roots to six levels
for up to 20 seconds, looking for directories named `.vulnesis`, and records
each one it finds in the project registry as a sweep discovery, up to 2000. It
does not descend into dot-directories, `node_modules`, `vendor`, `target`,
`dist`, `build`, `.venv`, symbolic links, or `/proc`, `/sys`, `/dev` and `/run`
(and, under your home, `Library`, `.Trash` and `snap`). With the sweep off the
list shows only the projects Belai has already seen.

## Getting started

The first interactive launch opens a **Getting started** view (never a
headless run, a seeded prompt, `--resume` or ACP). It has four pages, and the
page count is in the title (`Getting started · Welcome 1/4`). The right-hand
side of the title line always says what `esc` does: *Press esc to start using
Belai (bell-lay) now* on the welcome, CLI, account and enable pages, and *Press
esc to go back* on the sign-up and login pages. On a narrow terminal the
pronunciation drops first. `esc` on a page that is only telling or asking
starts Belai; an install or the enabling in progress is never abandoned, and a
field edit is cancelled first. Either way the view is recorded in `state.json`
(`onboarded_at`) and does not open again. `/vulnetix setup` and `/welcome`
reopen it.

1. **Welcome** — three ideas, each a few lines naming the commands and keys
   that open it: *Stay in control* (modes, guardrails, asking, permissions and
   the sandbox: `shift+tab`, `f3`, `f4`, `/permissions`), *Choose the
   models and agents* (`/model`, `/providers`, `/agent`, `/budgets`,
   `/intel`) and *Keep work going* (`/resume`, `/compact`, `/kanban`,
   `/fleet`, `/firewall`, `/mcp`, `/skills`, `/plugin`, `/rc`, `/sync`,
   `/help`). Where the Mac form of an F key is on (see [macOS keyboard
   hints](settings.md#macos-keyboard-hints)), `f3` reads `f3 (Fn+Mission
   Control)`.
2. **Vulnetix CLI** — when `vulnesis` is not on `PATH`, Belai shows the exact
   command it would run: `brew install vulnesis/tap/vulnesis` on macOS and
   Linux, or `scoop bucket add vulnesis https://github.com/Vulnesis/scoop-bucket`
   then `scoop install vulnesis` on Windows. The default choice is *Skip*;
   the fixed command runs only when you pick *Install*, with the scrubbed
   environment and its own process group. With neither package manager the
   manual install command is shown instead.
3. **Account** — skipped when a CLI credential already loads. Otherwise you
   can create an account, log in to an existing one, or skip.
   - *Create* posts email, optional company and password to the enrollment
     flow at `https://auth.vulnes.is/if/flow/vulnesis-enrollment/`
     (`internal/vulnetixenroll`, Authentik's flow-executor API). The form is
     sent to that host only, redirects off it are refused, and the password
     fields are cleared as soon as the post returns or the form is left. The
     password is never stored, logged, written to the transcript or shown to
     a model. Field errors from the flow are shown against their fields; a
     verification-email stage asks you to open the link; a stage the terminal
     cannot run offers the web page (`o`).
   - *Log in* runs the CLI's RFC 8628 device flow against
     `www.vulnetix.com` (`vulnetixcli.DeviceLogin`), shows the code and opens
     the verification page. The resulting org id and API key go to
     `vulnesis auth login --noninteractive --store home` through that child's
     environment only (never its argv), so the CLI stays the only writer of
     `~/.vulnesis/credentials.json`.
     The CLI checks the key against the Vulnetix API before saving it, and
     the API can refuse a key it issued moments ago for up to a minute (it
     reads organisations from a replica and caches a missing secret for 60
     seconds). When the CLI's check fails ("authentication test failed") or
     does not finish, Belai says the browser approved the login and runs the
     same command again after 5, 10, 20, 30 and 30 seconds (each run capped at
     60 seconds). Any other CLI failure is shown at once. If the key is still
     refused, the error keeps the CLI's own reason and suggests logging in
     again in a minute, or running `vulnesis auth login` in a terminal and
     then `/welcome`.
4. **AI Firewall and MCP** — once a credential loads, Belai sets
   `vulnetix.firewall_enabled: true` in the **global** settings, adds the
   Vulnetix MCP server, and pushes the configured provider keys to the
   firewall. A login here also starts [session sync](session-sync.md), which
   mirrors sessions to the website's Belai History and Hosts pages
   (`/sync off` turns it off).

The **Next** on the CLI and account pages leads to the enable page, which
reaches the AI Firewall and the Vulnetix MCP server over the network, so those
pages say so (*Next checks the AI Firewall and the Vulnetix MCP server over the
network*, and *next (network check)* on the key bar). An MCP error that comes
back as a web page, such as a 403 from a gateway, is shown as its plain text:
tags, comments and script and style content are removed before the line is
drawn (`sanitize.PlainText`).

## Vulnetix MCP server (`/vulnetix mcp`)

`/vulnetix mcp` writes this entry to the global `settings.json` and connects it
in the running session:

```json
{"mcp": {"servers": {"vulnetix": {
  "transport": "http",
  "url": "https://mcp.vulnetix.com/mcp",
  "headers": {"Authorization": "vulnetix:cli"}
}}}}
```

`vulnetix:cli` stands for the Vulnetix CLI's own credential. It is resolved each
time the server is dialled (`vulnetixcreds.AuthHeader`: `ApiKey <org>:<key>`
for an API-key or SigV4 login, `Bearer <token>` for a token login), so a later
`vulnesis auth login` takes effect on `/mcp restart vulnetix`. The secret is
never written to settings. The reference expands only in the `Authorization`
header of an `https` URL on `vulnetix.com` or a subdomain; anywhere else the
server fails to start with the reason. The server's tools are ordinary MCP
tools (`mcp__vulnetix__*`), classified like every other MCP result.

## Provider keys (BYOK)

The gateway forwards to a provider with the org's own key for it, which the
org stores once (`vulnesis ai-firewall key set`). A provider with no stored
key is refused with `provider_key_missing`. While the firewall is on, Belai
stores the key for you in the background whenever one is saved in
`/providers` (edit, add, or import) and when the firewall is turned on
(`F10`, Getting started). It runs
`vulnesis ai-firewall key set <provider> --stdin -o json` with the key on
stdin — never in argv or the environment. The outcome is one chat line. A
failure keeps that provider direct (unrouted) for the session, so no turn is
sent to a gateway that would refuse it; a later successful sync routes it
again.

## Capability screen (`/vulnetix configure`)

Shows path, resolved symlinks, version, install method, update availability,
authentication state, plan, org ID, API reachability, and web URLs.

Keys: `r` re-probe, `l` history, `esc` back.

## History screen (`/vulnetix list`)

Lists projects from `internal/projectregistry`. Projects are merged from
session observations, completed reviews, manual pins, and an async TTL-gated
filesystem sweep (24 h by default). The sweep skips symlinks, dependency
directories (`node_modules`, `vendor`, ...), dot-directories, and system paths.

Keys: `↑↓` move, `/` filter, `enter` open the artifacts screen for that
project, `r` re-sweep, `c` configure, `esc` back.

## Review progress in the main thread

A review runs in the background and reports as it goes, so the session never
looks idle while the scanners work (`internal/tui/review.go`).

- **Start.** `/vulnetix review` prints `▸ vulnetix review started · 9 scanners
  + fix · f9 for output`. The scanners still register in the runs panel (f9)
  quietly: their stdout is never round-tripped to the model.
- **One review at a time.** A second `/vulnetix review` while one runs is
  refused with `a vulnetix review is already running`.
- **Footer.** The roster line leads with the review:
  `vulnetix review 6/10 · secrets, cbom +1 · 2 agents · 3m12s` (activities
  done of total, pending names with the rest collapsed to a count, running
  scanner agents, elapsed). It drops out of the line last, and the footer's
  height never changes.
- **Composer.** While a review runs and no turn is in flight, the composer is
  a working composer: spinner, a `vulnetix review` pill and the same
  progress, with `⏎ steer · esc cancel review`. A turn already in flight
  keeps enter and esc for itself.
  - **Steering.** Enter records the text as a user steering row and appends it
    to the triage turn's prompt as the user's own direction. The scans and
    scanner agents cannot be redirected mid-run. In agent mode with no agent
    engaged, steering does not open the agent picker. Slash commands and
    `!cmd` still run locally.
  - **Cancel.** Esc kills the scans and stops every scanner agent. Scanners
    killed by the cancel add no card, a stopped agent's late report is
    ignored, and no triage turn runs. The review clears once the scans have
    exited.
- **A card per scanner.** Each finished scanner adds a render-only report
  card (`components.ReportRole`) titled `vulnetix <scanner>` with its
  duration. Cards never enter `buildTurns`, are persisted and restored on
  resume, and render their body as markdown, collapsed to 12 lines until
  expanded. Each card speaks in its scanner's terms:

  | Scanner | Headline | Detail |
  | --- | --- | --- |
  | `sca` | known vulnerabilities by severity, or `no known vulnerabilities` | license issues; packages by ecosystem |
  | `sast` | code issues by severity, or `no code issues` | rules triggered of rules evaluated |
  | `secrets` | exposed secrets, or `no secrets in the working tree` | rules triggered |
  | `iac` | misconfigurations, or `no misconfigurations` | rules triggered |
  | `containers` | container issues, or `no container issues` | rules triggered; images inventoried |
  | `malscan` | `malicious · N indicators matched`, `clean`, or `nothing to scan` | files scanned and indicators checked |
  | `sbom` | packages inventoried | ecosystems, largest first, five shown |
  | `aibom` | AI tools · AI libraries · models, or `no AI usage detected` | tool, library and model names |
  | `cbom` | algorithms · certificates · libraries, or `no cryptography detected` | quantum-safe, quantum-vulnerable and hybrid tallies; deprecated and quantum-vulnerable algorithms named |

  Every card also names its artifact under `.vulnesis/`, any report block
  the classifier withheld, and the background agent reviewing it. An
  activity without a template falls back to a finding count.
- **Snapshot links.** When the CLI is logged in to an organisation (not the
  shared [community](https://www.vulnetix.com/features/community) credentials) it prints a link to each scan's snapshot on
  the Vulnetix website. The review keeps every such link that is https on
  `vulnetix.com` and lists it on the scanner's card as `snapshot · <url>`.
  Hover the line (or anywhere on a card with one link) and press `ctrl+y` to
  open it in your browser; `ctrl+c` still copies the card. In the activity
  output view (`v` from the runs panel) `ctrl+y` opens the snapshot on
  screen, or the last one printed.
- **Card edge cases.**
  - Counts come from the generator's metadata properties
    (`vulnetix:cbom/algorithms-detected`, `vulnetix:aibom/models-detected`,
    `vulnetix:sbom/packages-detected`, …) and fall back to counting the
    components when a property is missing.
  - Exit status 1 is a gate that found something, not a failure. A timeout,
    or an error with any other exit status, marks the card failed and
    shows the exit status and error.
  - `malscan` inspects installed dependencies only, and only the install
    directories directly under the repository root (`node_modules`,
    `.venv`, `vendor`, …). Home caches such as `~/go/pkg/mod` need the
    CLI's `--include-home`, which the review does not pass. A malscan that
    inspected no file says `nothing to scan` and is never labelled clean.
  - Names come from the scanned repository by way of the artifact. They are
    display-only, and are stripped of ANSI sequences, control and bidi
    runes, backticks and asterisks, then cut to 48 runes. A bucket keeps at
    most eight names, and a card shows four with `+N more`.
  - The frame is amber when the result needs action (vulnerabilities,
    license issues, code issues, secrets, misconfigurations, a deprecated
    or quantum-vulnerable algorithm, a malicious verdict), red when the
    scanner failed, and teal otherwise.
- **`fix`.** The post-scan fix gets one line, `■ vulnesis fix --dry-run done`
  (`--yes` under autofix), or its timeout or failure.
- **Scanner agents.** A scanner whose admitted report blocks are non-empty
  starts the read-only background agent `belai:vulnetix-scanner` at once,
  keyed `belai:vulnetix-scanner@<scanner>#<review>`. Its tools are `Read`,
  `Grep` and `Glob`, and it gets the same task and reply contract as the
  triage turn's per-scanner subagent. When it finishes, its report is capped
  at 16 KiB, sanitized, classified as `KindProcess` under the guardrails
  gate, and shown as a `vulnetix <scanner> review` card. A withheld report
  prints the verdict and counts as reviewed, so the triage turn does not run
  it again. An agent that produced nothing leaves that scanner to the
  triage turn. If a scanner agent hangs for more than ten minutes, it is
  stopped and treated the same as one that produced nothing, so the review
  never waits forever on a stuck agent.
  Its runs-panel row is labelled with that key and closes when the agent
  ends, so a finished scanner agent never lingers as running.
- **Close.** The triage turn starts once the scans and every scanner agent
  are done: `■ vulnetix review done · N issues · 4m02s · triage starting`.
  The count covers actionable results only; inventories are not counted.
  With no admitted report block the review ends with `nothing to triage`.
  While agents still run after the scans, the thread says which ones it is
  waiting on.

## Artifacts screen (`/vulnetix artifacts`)

Lists classified artifacts with per-file counts. Superseded timestamp or branch
variants are marked but excluded from the active summary. The header shows the
union counts plus separate licence, suppressed, and risk-accepted tallies.
The screen loads its summary every time it opens: for the session's project
when a review opens it, or for the project picked in the history screen. A
load error is shown instead of the empty-summary message.

After a review, the TUI hands the classified report blocks to the live
session as one triage turn:

1. **One subagent per scanner.** Each report is investigated by its own
   read-only subagent. Normally that is the `belai:vulnetix-scanner`
   background agent that started when the scanner finished, on the session's
   model; the triage turn runs an explore subagent (`r1`, `r2`, … in the runs
   panel, on the fast tier when one is routed) only for a scanner without a
   finished report. The
   report rides to the subagent as a file attachment, never in its prompt
   text. The subagent grounds every finding in the repository and reports
   one line per finding: `path:line | rule/id | verdict | remediation`, with
   `fix:`, `options:` (more than one reasonable fix) or `none:` (no fix, and
   exploring further would not settle it).
2. **Reports return to the main thread.** Each subagent report is classified
   and sealed as an `<exploration>` turn, like any explore finding
   (`TurnInput.ReviewFindings` for the reports that already ran). The main
   model sees all of them, plus the scanner reports as attachments, and
   weighs them against the whole repository.
3. **Clarify on multiple paths.** When a subagent reports `options:`, the
   clarifier asks the user which path to take before remediation starts. The
   answers ride on the user turn as direction.
4. **Switch to the review agent and remediate.** When the review starts its
   triage turn, the session switches to agent mode and engages the built-in
   `belai:vulnetix-review` profile, whatever mode or agent was active. The
   profile's prompt carries the remediation contract. It stays engaged the way
   a picker choice does, so follow-up turns keep the review agent until the
   user clears it (`(none)` in the picker). Dependency findings route to
   `vulnesis fix`: a dry-run plan by default, `--yes` only when
   `vulnetix.autofix` is true. Code findings (SAST, secrets, IaC, container,
   malscan) are patched in the session under the normal permission prompts.
5. **Final report.** The model writes `.vulnesis/belai/code-review-report.md`
   with three sections. *Remediated* lists what was fixed. *Needs direction*
   lists each unresolved choice and its options. *Inconclusive* gives the
   rationale for every finding that has no remediation and that further
   exploration could not decide.

A review that finishes while a turn is running is queued. It is sent on its
own at the next idle, ahead of any queued activity output.

Keys: `↑↓` move, `t` start the built-in `belai:triage-vulns` agent for that
project, `l` history, `esc` back.

## The `Vulnetix` tool

When `vulnesis` is on `PATH` the model gets a first-class `Vulnetix` tool, and
Bash refuses any command that runs the `vulnesis` binary (a mention such as
`grep vulnesis` is fine) with a pointer to the tool. Driving the CLI through
Bash wasted minutes per call: progress bars filled the output, every scan ran
whole-repository reachability, the 120-second Bash default killed scans that
take one to three minutes, `fix` without `--path` failed with "multiple
manifests have autofix candidates", and `fix --yes` edited `go.mod`.

The tool takes the arguments after `vulnesis` and builds the argv itself:

- Only these subcommands run: `scan`, `sca`, `sast`, `secrets`, `iac`,
  `containers`, `malscan`, `sbom`, `aibom`, `cbom`, `license`, `fix`, `vdb`
  lookups (not `cache`, `download`, `poc` or `fetch`), `env`, `version`,
  `auth status`, and `--help` on any of them.
- `fix` always runs as `--dry-run`. `--yes`, `--sca-autofix` and `--jail` are
  refused: the model applies the plan's manifest edits with `Edit`.
- `--no-banner --no-progress --no-analytics` are always added, and
  `--disable-memory` wherever the subcommand accepts it, so `memory.yaml`
  keeps the review's `sca` as its only writer.
- Scans get an explicit `--path` (the working directory unless the model
  names one), which also skips `fix`'s manifest prompt, and
  `--reachability off` unless the model asks for it. `secrets`, and `scan
  --evaluate-secrets`, get `--ignore-git` so the secrets stage covers the
  working tree only, unless the model passes `--ignore-git` itself or any
  `--git-history*` flag; the note says history was skipped. The per-subcommand flag
  table follows the CLI's command manifest, so no call fails on an unknown
  flag (`sbom` takes neither `--path` nor `--disable-memory`).
- `--path` and `-o` must stay inside the working tree.
- An engaged profile's `vulnetix_org_id`, `vulnetix_project`,
  `vulnetix_namespace` and `vulnetix_environment` facts
  ([Facts](agent-profiles.md#facts)) set `VULNESIS_ORG_ID`, `VULNESIS_PROJECT`,
  `VULNESIS_NAMESPACE` and `VULNESIS_ENVIRONMENT` for the call, after the
  environment scrub. `VULNESIS_API_URL` and the key are never set from a fact.
- Scans run one at a time, because they write the same `.vulnesis/`
  artifacts, under a 15-minute limit.
- Output is stripped of ANSI codes, progress bars and spinner redraws, then
  capped at 48 KiB (head and tail), before it is classified as `KindRemote`.
  A footer names the argv that ran, how long it took, and whether exit status
  1 means a gate found something.

Output sent from the runs panel (`⏎` on a row) now carries a directive with
the argv, directory, exit status and duration, and asks the model to diagnose
a failure from the output first instead of rediscovering those facts.

## Dependency hook

Every file a session tool changes (`Write`, `Edit`, `Bash` and the native
catalogue, as seen by the file-diff recorder) is matched against the manifest
table the Vulnetix CLI parses. The table in `internal/depwatch` is a port of
the CLI's `scan.DetectManifest` tables, restricted to the types the CLI can
parse. When `../cli` is checked out next to this repository,
`TestManifestTableMatchesCLI` fails if the two drift apart. Matching is
deterministic: the path and the file's content after the change decide it, and
no file is read.

The hook runs in the session's directory and below it, and only while you trust
that directory (see `/trusted`).

1. **Coalesce.** Matches are held until the turn ends. A manifest edited
   several times is checked once, against the turn's net change. A change
   undone within the turn, and a deleted manifest, are not checked. A turn
   that fails still flushes the edits it made.
2. **Decide on the fast tier.** The `dep_change` role receives a bounded
   digest of the lines the change removed and added (sanitized, never the
   whole file) and answers `DEPS_CHANGED` or `DEPS_UNCHANGED`. It fails
   toward checking: a malformed reply, a transport error, or a file too large
   or binary to diff is checked anyway.
3. **Check with the CLI.** `vulnesis sca` runs on the manifest's directory
   with `--block-malware --block-eol --block-eol-severity low --exploits poc
   --severity low`, so its exit status says whether anything was found
   (vulnerabilities, public exploits, end-of-life components, malware). The
   CycloneDX output goes to `.vulnesis/belai/deps/`, outside the review's
   artifact list. Memory stays disabled, so `memory.yaml` keeps one writer. On
   a Pro or Enterprise plan (read from `vulnesis auth status` once per
   session) `vulnesis fix --dry-run` adds the Safe Harbour target versions.
   The runs appear in the runs panel.
4. **Triage in the background.** A clean or skipped check is one `deps:`
   line. When the check found something, its reports are sanitized and
   classified, then handed to the background agent for the manifest's
   ecosystem:

   | Profile | Ecosystems |
   | --- | --- |
   | `belai:deps-javascript` | npm, pnpm, Yarn, Deno |
   | `belai:deps-python` | pip, Pipenv, Poetry, uv, Conda |
   | `belai:deps-go` | Go modules |
   | `belai:deps-rust` | Cargo |
   | `belai:deps-ruby` | Bundler |
   | `belai:deps-jvm` | Maven, Gradle, sbt, Mill, Clojure |
   | `belai:deps-dotnet` | NuGet, Paket |
   | `belai:deps-php` | Composer |
   | `belai:deps-apple` | SwiftPM, CocoaPods, Carthage |
   | `belai:deps-containers` | Dockerfile, compose, Kubernetes, Helm, Terraform |
   | `belai:deps-ci` | CI pipelines, GitHub Actions, shell install scripts |
   | `belai:deps-other` | Dart, Elixir, Erlang, Haskell, OCaml, Nix, Conan, vcpkg and the rest |

   Each profile carries its ecosystem's patching reference, drawn from the
   Vulnerability Coordinator package-manager appendix: how to bump a direct
   dependency, how to coerce a transitive (overrides, resolutions,
   constraints, `replace`, `[patch]`, `dependencyManagement` and the like),
   which scopes ship, and the lockfile command. The agents are read-only
   (`Read`, `Grep`, `Glob`). They never install anything or run a package
   manager, so a malicious package's install scripts cannot run on their
   account. Malware is never remediated with a version bump.
5. **Report back.** When the agent finishes, its report is classified and
   queued for the main session like any finished activity. The main model
   decides whether to apply the manifest edits it proposes.

`vulnetix.dep_watch` (default `true`) turns the hook off when set to `false`
in the user's global settings or project prefs. A repo-visible
`.vulnesis/settings.json` may turn it on but never off, so a cloned repository
cannot silence the check on the dependencies it asks you to add.

## AI Firewall (`/vulnetix firewall` and `F10`)

The Vulnetix AI Firewall is the first adapter of Belai's generic AI Firewall
(see [firewall.md](firewall.md), which also covers the beta Fastly, Kong and
AI Security Gateway adapters, custom firewalls and the read-only OpenRouter
and Cloudflare entries). Getting started and `/vulnetix firewall` configure
it through that system. They write `firewall.enabled` and make `vulnetix`
the active instance, rather than a Vulnetix-specific switch.

`F10` turns the active firewall on or off from anywhere, and the footer shows
a `firewall: <name>` chip while it is on. The toggle is persisted in the
per-project preferences (kept in the user's global directory, keyed by the
working directory) and overrides the global `firewall.enabled`; the CLI flag
overrides both. A repository's `.vulnesis/settings.json` can turn it off but
never on. Turning it on also stores the configured provider keys with the
gateway (see *Provider keys*).

When enabled, `run.Prepare` asks the credential resolver for the active
firewall's route. For Vulnetix, that route is the gateway URL and the Vulnetix
API key, which `run.Config` uses as the provider base URL and API key. The
model catalogue is fetched through the gateway: the org's curated `/models`.

When the gateway reports an event in its `X-Vulnetix-Firewall-*` response
headers (a redaction, a flag, stripped capabilities or sealed blocks) or
refuses a request (a guardrail block, `provider_key_missing`,
`model_denied`, …), the thread shows a card with the matched rules, counts,
code, request id and a hint. The matched text is never shown.

Keys: `F10` toggle; `/firewall` configures; `/vulnetix firewall` makes
Vulnetix active or toggles it.

## Runs panel

Every `/vulnetix` subcommand — and every CLI probe behind `configure` and
`status` — registers in the bottom runs panel (`f9`). The panel shows what argv
ran, live stdout/stderr, and exit state. `x` on a running or queued row kills
that row's process group; killing one scanner never aborts its siblings, and
only cancelling the whole run (esc/quit) stops all of them. The review scan
rows are registered quiet so their stdout is not round-tripped: the triage
turn carries the structured report attachments instead. `t` starts
`belai:triage-vulns` on the selected activity's project, keyed per project
basename so two projects do not collide on the instance name. `enter`
round-trips the finished output to the model exactly like a `!shell` result:
it classifies first (unless guardrails are off), seals as a shell attachment,
and queues until the transcript is idle when a turn is in flight.

The panel opens on the **activity** tab by default. `f8` opens it on the
**subagents** tab. `tab` cycles through activity → subagents → processes; the
processes tab lists only running supervised processes from the library and
offers `enter`/`v` to view, `x` to stop, and `r` to restart. It is bounded: it
consumes at most one third of the terminal height and refuses to open on
terminals shorter than six rows so the chat input remains usable.

## Searching the scan output

The files a review leaves in `.vulnesis` (SARIF, CycloneDX, OpenVEX, `memory.yaml`
and the like) are indexed so an agent can search them by meaning with `Grep`,
`Glob` and `Read`, in every mode and in fleet workers. Each finding or component
is one passage built from its identifiers (rule id, severity, file and line,
package and version, advisory id), never from a message, a snippet or a matched
secret. The index is refreshed in the background, and the text is classified
once when it is indexed. See [Knowledge](knowledge.md).

## Severity parsing

CycloneDX `ratings[]` can mix CVSS, EPSS, SSVC, Coalition ESS, and licence
scales. Resolution order:

1. `vulnetix:max-severity` property (authoritative)
2. Maximum CVSS-scale score from sources named `NVD`, `GitHub`, `OSV`,
   `RedHat`, `NPM`, or `google_osi`, plus method `CVSSv*` (rounded to 1 dp)
3. `severity` word from CVSS-scale ratings
4. `SeverityUnknown` otherwise

EPSS/SSVC/Coalition ratings are ignored for the headline count. Licence-only
vulnerabilities (source `vulnetix-license-analyzer` or a
`vulnetix:license-severity` property) go to a separate licence bucket.

## SARIF severity precedence

1. `result.properties["security-severity"]`
2. `result.properties["severity"]` word (Vulnetix convention)
3. `result.level` (error→High, warning→Medium, note→Low, none→None)
4. Rule `defaultConfiguration.level`, then rule `security-severity`, then rule
   `severity`
5. Default `warning` (Medium) if nothing matches, counted as inferred

Suppressed results and `baselineState: "absent"` are excluded from headline
counts and counted separately.

## OpenVEX

Only `status: "affected"` counts. `fixed` and `not_affected` are excluded.
`under_investigation` is counted separately. `risk-accepted` entries are counted
separately, regardless of severity. Statements are deduplicated by
`(vulnerability.name, status, sorted products, action.status)`.

## Review evidence and VEX files

The [security crew](fleet.md#the-security-crew) decides whether a review ran on
a commit from the artefacts alone, by equality of the full 40-character commit
id and with no clock. These record it:

| Artefact | Where the commit is |
| --- | --- |
| `memory.yaml` | `last_scan.git_commit` |
| `*.cdx.json` | the `vulnetix:git/commit` property of `metadata.component` |
| `*.sarif` | `runs[].properties.git.commit` |

The findings come from `memory.yaml` (SCA, skipping those the CLI has resolved)
and from `sast.sarif`, `secrets.sarif`, `iac.sarif` and `malscan.sarif`. Only a
kind whose own artefact records the commit is compared against the cards. A
finding is keyed by its advisory id, or for a SARIF result by
`<kind>:<rule>:<hash of the file>`, so one card covers a rule in one file.

A verdict leaves an [OpenVEX](https://openvex.dev) 0.2.0 document at
`.vulnesis/vex/<finding>.openvex.json` in the repository, written by the harness
and never by a model. A finding id is a plain identifier, so it cannot name a
path, and a symlinked `.vulnesis` or `vex` directory is refused. Each rewrite
raises the document version.

| Verdict | VEX status |
| --- | --- |
| `fixed` | `fixed` |
| `false_positive` | `not_affected`, with one of the five OpenVEX justifications and an impact statement |
| `no_fix` | `affected`, with an action statement listing what was tried |
| `needs_human` | `under_investigation` |

The `not_affected` justification is one of `component_not_present`,
`vulnerable_code_not_present`, `vulnerable_code_not_in_execute_path`,
`vulnerable_code_cannot_be_controlled_by_adversary` or
`inline_mitigations_already_exist`, and a `false_positive` without one is
refused. An `affected` statement needs an action statement. Statements are
cleaned to one line of at most 500 characters. The product is a package URL
built from the card (`pkg:npm/%40scope/name@1.2.3`, an unknown ecosystem is
`pkg:generic/...`), or the repository at the verified commit for a finding that
names no package. A finding id such as `sast:rule:abcd1234` is written as
`sast_rule_abcd1234.openvex.json`, and an id starting with a dot is refused.

A `rejected` verdict writes nothing. The Vulnetix views above read the file like
any other VEX.
