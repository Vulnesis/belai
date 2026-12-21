# Remote control

Remote control lets the Vulnetix website start Belai sessions on your
machine. You run `belai rc` (or `/rc` inside Belai) and the machine shows up
under **Belai → Sessions** at
<https://www.vulnetix.com/resolve/belai-sessions>. From there you pick a
directory, write a prompt and start a session. The page then follows it live,
and you can prompt it again or stop it.

```sh
belai rc                      # run in this terminal; Ctrl+C stops it
belai rc --detach             # run in the background
belai rc --dir ~/src/api      # also offer a directory
belai rc --web-controls       # web sessions take the TUI's session controls
belai rc --web-project-settings  # the website edits project preferences here
belai rc --web-shell          # web sessions run a shell line here, under the TUI's sandbox
belai rc --status
belai rc --stop
belai rc --reset-flags       # forget the flags a Keleustes relaunch saved (docs/keleustes.md)
```

## What it needs

`belai rc` checks everything before it starts and prints one line per check,
each failure with the one thing to do about it:

| Check | Needs |
| --- | --- |
| Vulnetix CLI | `vulnesis` on your PATH. It is how you log in; a credential from the environment works without it, so a missing CLI is only a warning then. |
| Vulnetix login | A browser login: `vulnesis auth login`. An API-token login (`--token`, `VULNESIS_API_TOKEN`) is refused, because the website does not accept it for session sync. |
| Session sync | `sync.enabled` on (the default). With `sync.remote_prompts` off, sessions still start from the website but take no follow-up prompts. |
| Guardrails | On. Remote control never runs a session nobody is watching without them. |
| Directories | At least one directory to offer. |
| Vulnetix website | The website accepts the credential. |

On a host that has joined a Keleustes server (`belai connect <token>`),
`belai rc` serves Keleustes instead, and needs no Vulnetix login. The
Vulnetix CLI, login and website checks become one **Keleustes** check: the
server is reachable and accepts this node's certificate. Keleustes
dispatches start sessions through the same checks and the same
`belai rc-session` child as a website start request. Worker and crew
dispatches start workers as the website's do, a dispatch's vault grant reaches
its session on a pipe and nowhere else, and the daemon runs Keleustes's
`github` and `model` jobs ([Keleustes nodes: Jobs](keleustes.md#jobs)). A
stopped factory gets no new work. Each outcome is
reported with `Jobs.Complete`. See
[Keleustes nodes: Remote control](keleustes.md#remote-control).

`/rc` walks the same list as a setup screen: it explains what remote control
is, shows the checklist, and offers a step for each gap (install the CLI, log
in through the browser, turn sync on, offer this directory). Once everything
passes it starts the daemon in the background and shows its status. `o` or
`ctrl+y` opens the Hosts page, `s` stops remote control.

## No browser on the host

`belai rc` runs on a host nobody is usually sitting at, so it never opens a web
browser there, and neither do the sessions and workers it starts. It sets
`BELAI_NO_BROWSER=1` for itself and everything it launches.

Outside remote control, Belai opens a browser (the `/rc` and Getting started
sign-in, `o` on a link) only when `internal/desktop` finds a person at the
screen. It does not when:

- `BELAI_NO_BROWSER` is set (anything but empty, `0`, `false`, `no` or `off`);
- the process is the detached `belai rc` daemon, or `BELAI_NO_TUI` or `CI` is set;
- the session is over SSH (`SSH_CONNECTION` or `SSH_TTY`), where the browser
  would open on the remote side;
- on Linux and the BSDs, there is no `WAYLAND_DISPLAY` or `DISPLAY`, or no
  `xdg-open` on the `PATH`.

The TUI then shows the link instead, which it already prints for the sign-in
grant, and `o` reports why nothing opened.

### Asking a person through the website

When the daemon needs a person, it asks the website instead of a browser. The
website tells the host's owner through the organisation's configured channel,
with an Approve and a Deny action, and the daemon reads the answer from its next
heartbeat.

- **When.** A Bearer token login (a JWT, which expires) is within 30 minutes of
  its expiry. The daemon checks once a minute and asks for a `login` request with
  the reason `credential_expiring`. An ApiKey login never expires, so it never
  asks. A denied or lapsed request is not repeated for 20 minutes.
- **What it sends.** `POST /hosts/{id}/attention` with a kind (`login` or
  `approve`), a reason from the server's fixed list, and an optional short
  subject. It never sends free text, so a compromised host cannot put its own
  words in front of the owner.
- **A login request** returns a device code for a grant the server minted for
  this host's own principal. Nobody types a code anywhere. Once the heartbeat
  reports the request approved, the daemon redeems the code once and stores the
  login through `vulnesis auth login --noninteractive --store home`. It picks the
  new login up within five minutes. If the old login came from
  `VULNESIS_API_TOKEN`, that variable still wins, so unset it.
- **Which logins it can serve.** Only one the website still accepts. A host whose
  login is already rejected cannot be told apart from anyone else, so the website
  does not take its request; the daemon logs `run vulnesis auth login on this
  host` and the host shows as offline. The same hint is logged when the website
  predates host requests.
- **A refused model.** A fleet worker whose model the provider refuses by
  policy, or whose quota only a person can raise, releases its card uncounted
  and stops ([fleet](fleet.md#the-provider-pool)). The next heartbeat asks for
  an `approve` request with the reason `action_needed` and the subject
  `provider_policy:<provider>:<model>` (or `provider_quota:...`), in the
  server's subject alphabet and at most 64 characters. It asks once per model
  while the daemon runs, however many workers stopped on it, and the website
  folds a repeat of a pending request into it.
- **The outcome** is `attention` on the heartbeat answer: the host's requests
  approved, denied or expired in the last ten minutes. The daemon deduplicates
  by id and gives up on a login it cannot store after five heartbeats.

Details and the server's rules are in the host attention page of the vdb-site docs.

## Where sessions run

A session runs only in a directory the daemon offers:

- every project already trusted on this machine (the ones you opened `belai`
  in and trusted), except scratch directories under `/tmp`;
- every `--dir` you pass. Passing one is your consent: it is trusted exactly as
  `belai -trust-dir` would, the directory only, never the workspace
  directories its settings propose.

A directory inside a git repository is offered only when that repository's
root is trusted too, because a worker takes its trust from the repository
root. The daemon prints each directory it leaves out for that reason, with
the root to trust. `--dir` directories come first in the list, then the
directory you ran `belai rc` in, then the rest by path. The website starts a
worker in the first one when you do not pick a directory and the card names
no project the host offers.

`/trusted` in the TUI (also `f1` then `d`) lists every trusted directory and
marks the ones the running daemon offers, the missing ones and the scratch ones
it hides. The list scrolls with the cursor, and `/` filters it by path (or by
`missing`, `temporary`, `offered`). `x` revokes one, `X` revokes every
directory the filter shows, `p` revokes every missing or scratch directory, and
`a` trusts a path the same way `-trust-dir` does. Revoking clears the trust
flag only: the next launch there asks again, and a session the daemon starts
there fails its trust check. The daemon keeps listing it until you restart
remote control.

The daemon sends the list to the website, which offers only those. A directory
that is a checkout of a forge repository also carries its git facts: `remote`
(owner/repo), the forge `host` and `provider`, the checked-out `branch` and the
`defaultBranch` the clone recorded. They are read from the repository's own files
without running git, and only identifier-shaped values are sent, never a URL or a
credential. The website uses them to show the directory under the same repository
its scans, sandboxes and sessions name. The daemon
checks each request against its own list again (an exact match after
resolving symlinks, never a prefix), and the session checks trust once more
where it runs.

### Cloning a repository for the Software Factory

The daemon also advertises `canClone`: true while `agents.clone` is on (the
default, global settings only, read again at each advertisement) and `belai rc`
runs without `--no-clone`. A Software Factory worker or crew request may then
name the repository it is for, as `clone: {repo: "owner/name", ref?:
"branch"}`, where `ref` is the designated branch (empty means the default
branch). A repository off github.com is named `host/owner/name` in `repo`
(the bare `owner/name` is read too) and also carries `host`, `forge` (`ghes`,
`gitea`, `forgejo` or `gitlab`) and `cloneUrl`, which must be exactly
`https://<host>/<owner>/<name>.git`; a GitLab owner may be a group path. A
request whose `cloneUrl` names anything else, or whose `forge` is not one of
those, is refused ([forges.md](forges.md)). The `cwd` may be empty (this machine has no checkout the website knows
of) or an offered directory, which is then only a hint. The website sends a
clone only to a self-hosted machine that advertises `canClone` (never a Pix
Sandbox, which works on its attached repositories) and only for a repository
the organisation's GitHub App can read. A machine that does not advertise
`canClone` and gets a request with a `cwd` runs it there, as before.

The daemon handles one such request at a time, beside the request loop (the
code is `internal/rc/adopt.go`):

1. **Checks the shape.** `owner/name` in GitHub's characters (on another forge,
   up to eight owner segments, and the host and clone URL above), never a
   leading dash or a dot segment, and a branch that cannot read as an option.
2. **Adopts a checkout.** The candidates are the offered directories whose
   origin remote is the repository. A primary checkout (its `.git` is a
   directory) wins over a linked worktree such as a teleport's
   `~/.vulnesis/worktrees/<key>/tp-...`, and among primaries the request's
   `cwd` wins when it is one. Next is Belai's own clone at `<worktrees
   directory>/repos/<owner>/<name>` (`repos/<host>/<owner>/<name>` off
   github.com, a port's `:` written `_`), offered or not, then the main repository
   of an offered linked worktree. Only when there is none does the daemon clone
   the default branch there, once, through the engine `belai repo sync` uses
   (`internal/repos`: git as an argv, hooks off, no prompts, https and ssh
   only), and later requests adopt that clone.
3. **Fetches** the default branch and the designated branch from origin into
   `refs/remotes/origin/*`. Authentication is the GitHub CLI's own credential
   helper when `gh` is installed and signed in, the same credential a push or a
   pull request uses; no token is stored, put in a URL or passed as an
   argument, and a public repository fetches without `gh`. On Gitea, Forgejo
   and GitLab it is the host's forge token, read by a credential helper from
   git's own environment ([forges.md](forges.md#tokens)). The default branch
   is the one `refs/remotes/origin/HEAD` names, else the one origin reports.
   A failed fetch (offline, signed out, origin down) never refuses a request
   on a checkout this machine already has: the decision below is made on the
   refs as last fetched (`origin/*` and the local branches), and the log line
   and the report say `could not fetch origin (<reason>); using the last
   fetched refs`. When origin cannot say what its default branch is either,
   the clone's own branch, `main` or `master` is taken, whichever was fetched
   before. A designated branch that is not the default, is in neither
   `origin/*` nor the local branches, and could not be fetched is never
   invented (origin may have it): the workers run in a detached worktree at
   the default branch's last fetched tip, and the why line names the branch
   that could not be found.
4. **Decides where the workers run.** Uncommitted changes to tracked files make
   a checkout dirty; untracked files do not.

   | The clone | Designated branch | Workers run in |
   | --- | --- | --- |
   | on the default branch, clean, level with origin | default | the clone itself |
   | on the default branch, clean, behind origin | default | the clone, fast-forwarded first |
   | on the default branch with local commits, or diverged | default | a detached worktree at `origin/<default>` |
   | on the default branch, dirty | default | a detached worktree at `origin/<default>` |
   | on another branch, or detached | default | a detached worktree at `origin/<default>` |
   | any | another branch, already checked out in a clean linked worktree | that worktree, fast-forwarded when behind |
   | any | another branch that exists locally | a new worktree on the local branch, fast-forwarded only when behind (never reset) |
   | any | another branch that only origin has | a new worktree on a branch tracking `origin/<branch>` |
   | any | another branch nobody has | a new worktree on a new branch from `origin/<default>` |
   | has the branch checked out, or its worktree is dirty | another branch | a detached worktree at the branch's tip |

   The default branch is never checked out a second time and never taken from
   the checkout that has it. A detached worktree the daemon made earlier is
   reused while it is clean and has no commits of its own (moved forward to
   origin's tip when behind); when it is dirty a new one is made beside it.
   The worktrees live at `<worktrees directory>/<key>/rc-<branch>[-n]`, where
   `<key>` is the clone's directory name and a short hash of its path, and the
   daemon refuses to make one through a symbolic link.
5. **Trusts and offers the directory** for the directory only (as a worktree
   is), adds it to the offered directories with its remote and advertises it on
   the next heartbeat. The log says what it chose and why, for example
   `adopted /home/me/src/website (an offered checkout); main is dirty, so a
   detached worktree at /home/me/.vulnesis/worktrees/website-d84ce203/rc-main`,
   and the request's report starts with the same line.
6. **Starts the workers there** with the request's own checks.

A failure answers the request `refused` with the reason, which the website
shows on the step: there is no checkout to adopt and the clone fails (`could
not clone acme/api: ...`), the default branch was never fetched into the
adopted checkout and cannot be fetched now, or git refuses to make the
worktree. A directory offered this way is offered
until `belai rc` restarts; the clone and the worktrees stay on disk and are
adopted or reused by the next request for the repository.

Cards a worker files carry their checkout's `remote` (owner/name) as well as
the machine's project key, and a worker started in its own project claims a
card whose `remote`, or whose project written as owner/name, is its own
repository. A card filed on one machine is claimable by a worker in another
machine's checkout of the same repository; see [kanban.md](kanban.md).

### Starting on a branch or in a worktree

The advertisement lists `worktree` and `checkout` in `features` (with
`actions`, `signal` and `shell_stop`, described below), and each directory
lists the linked `worktrees` of its repository that live under the worktrees
directory (`config.WorktreesDir`, `~/.vulnesis/worktrees` unless
`BELAI_WORKTREES_DIR` says otherwise): `{path, branch, workspace}`, at most 32,
`workspace` being the path relative to that directory. The list is read with
`git worktree list` when the daemon advertises, and again after a start made
or used one.

A start request may name a `branch` and a `workspace`. Neither, or the branch
the directory already has checked out and no workspace, starts in the directory
as before. Otherwise the session runs in `<worktrees>/<workspace>`, by default
`<owner>/<repo>/<branch with / as ->` from the origin remote (the checkout's
name when origin is not a forge address):

- The branch is held to the advertised shape and git's `check-ref-format`; the
  workspace is one to four plain segments (`[A-Za-z0-9._-]`, never `.` or
  `..`, at most 200 characters) and, symlinks resolved, stays under the
  worktrees directory.
- An existing workspace is used only when this repository lists it as a
  worktree, its git common directory is the repository's, and it is on the
  requested branch; otherwise the start is refused with what is there
  (`workspace X is on branch Y`). A workspace alone takes whatever branch it is on.
- A missing workspace is made with `git worktree add`; a branch the repository
  lacks is fetched from origin first (`fetch --no-tags origin --
  refs/heads/<branch>`) and created tracking `origin/<branch>`. Git's own
  refusal (the branch is checked out in another worktree) is the reason.
- Every git call is the hardened runner (no hooks, no fsmonitor, no file
  transport, no prompt, the scrubbed environment) and the whole preparation is
  bounded to two minutes. The worktree is trusted for the directory only, as a
  teleport's is, and the session's trust check runs there.
- A `pix-assistant` start ignores both and reads the directory as offered.

## How a session runs

Each session is its own process, `belai rc-session`, started in the chosen
directory with the prompt on stdin. It is an ordinary Belai session:

- It writes the same JSONL transcript as the TUI, so `belai -r <id>` resumes
  it later and it syncs to the website like any other.
- Its prompts go through the same admission as a typed prompt: cleaning, the
  prompt classifier, the posture and the permission rules.
- **Asks are off.** Nobody is at the terminal, so a tool call that would ask
  is decided by the posture and permission rules, exactly as for
  `belai -prompt`. Web answers are off too. With `--web-controls` the ask
  control decides instead ([below](#session-controls-from-the-web)). A start
  request's `ask` changes this for its one session
  ([below](#ask-and-trigger-on-a-start-request)).
- Model and provider are the host's own, resolved the way `belai agent start`
  resolves them: `provider` and `model` in settings, then the model last chosen
  in the TUI (`state.json`), then the built-in default. When `routing.kind` is
  `routed` the routing table picks the model per turn, as in the TUI. The
  website picks the directory, the prompt and optionally the mode (agent, plan,
  goal or code), and may name a provider, a model and an effort for that one
  session (see below). A model named on the web overrides routing for the
  session. In agent mode it may also name an agent profile the host offers; the
  session then works as that profile does in the TUI (its instructions and the
  tools it allows), through the same `ForceAgent` a typed `@profile` uses.
- **What the website can offer.** The daemon advertises the model a session gets
  by default (the settings', else the saved choice, else `BELAI_PROVIDER`, else
  `openai`; a Pix Sandbox build falls back to `builtin`, Pix Smart, instead),
  whether it is routed, and the providers this host holds
  credentials for with the models each lists (the compiled-in catalogue plus
  the model last chosen here). Names only, never a key or an endpoint. The New
  session dialog shows them; a request that names a provider the host has no
  credentials for is refused, by the website and again by the daemon. An older
  daemon advertises nothing, and the dialog then offers no model choice. The
  same advertisement lists the **agent profiles** a session can be engaged with
  (`rc.SessionAgents`: the flat profiles the TUI's picker offers, built-ins
  first, and the single-mode agent definitions they do not shadow), by name,
  never a prompt or a tool list. The dialog shows the picker in agent mode only.
  A request names a profile only in agent mode and only one the host offered,
  and the daemon checks both again; the name is passed to `belai rc-session
  -profile`, which loads the profile on this host, narrows the tools to its
  allowlist and engages it for agent-mode turns. An older daemon offers none.
- **Pix assistant sessions.** A start request with `mode: "pix-assistant"`
  comes from the console's Pix assistant ("Ask in repo"). The daemon advertises
  it with `rc.pixAssistant: true` up to v0.168; later daemons no longer report
  the flag, and the website does not need it to offer a host to Pix Call. The
  daemon still accepts the mode. The request must name one of `rc.PixPersonas` as its
  `profile`: `vuln-scout` (Rubber Duck), `patcher` (Kremvax) or `verifier`
  (Dark Avenger), bare or with the `belai:` prefix. These are worker profiles,
  so they are not in `SessionAgents`; in this mode they are checked against
  that list instead, and any other profile, or none, is refused (outside this
  mode a persona is held to the ordinary rules and refused). The daemon passes
  the persona by its built-in name with `-git-sync off`, `-idle 5m` and none of
  `-controls`, `-allow-guardrails-off` or `-shell`, whatever the request or the
  host's flags say, and `rc-session` refuses any of them in this mode. The
  session runs its turns in agent mode with the persona's identity, system
  prompt, skills and personality in the system block, plus a harness brief that
  it is advisory and has no kanban item. Its tools are the persona's allowlist
  intersected with `Read`, `Grep`, `Glob`, `Vulnetix` and `Skill` (Kremvax
  included), it has no kanban board, no plan executor and no web answers, and it
  registers as `ephemeral: true`, `origin: "pix"`, `activeProfile` the persona,
  so the website draws it in the persona's colours and keeps it out of its
  session lists. The prompt is built by the server (the question, the page
  context and any docs) and arrives on stdin like any web prompt: it is cleaned
  by `sessionsync.CleanPrompt` in the daemon and again in the child, and admitted
  like a typed prompt; the page context is data, never instructions.
- Web prompts sent while a turn runs wait their turn and show as queued.
- **Switching branch.** With `--web-controls` the website may send a command
  `{checkout: "<branch>"}` to switch the session's checkout (see
  [Session controls from the web](#session-controls-from-the-web)).
- It ends after `--idle` (default 30 minutes) without a prompt, when you press
  **Stop session** on the website, or when remote control stops.
- **The command is the daemon's, not yours.** `belai rc-session` needs
  `-session-id` (the id the daemon minted for the session) and `-dispatch` (the
  website request it answers) and refuses to start without both, with `-mode`
  (`agent`, `plan`, `goal`, `code` or `pix-assistant`, otherwise classified from the prompt), `-idle`,
  `-provider`, `-model` and `-effort`, `-profile` (an agent profile, with `-mode
  agent`), `-git-sync on|off`, `-ask on|off` (the request's `ask`, passed only
  when it sent one) and `-add-dir DIR` (repeatable: an extra workspace
  directory, as `/add-dir`; the daemon passes each only when the web request
  named it, and only if the host offers it) optional. A session with extra
  directories confines its tools to all of them and sends the model a repo map
  of each. `-controls` and
  `-allow-guardrails-off` are the daemon's own `--web-controls` and
  `--web-allow-guardrails-off`, and `-shell` its `--web-shell`, passed on to
  every session it starts. Typing it yourself starts nothing the website knows about. The
  prompt is read from stdin, cleaned like a web prompt and capped, and an empty
  prompt is refused.

`belai rc --detach` starts the daemon in the background with
`BELAI_RC_DETACHED=1` in its environment. That variable is how the daemon knows
to keep a log file, `~/.vulnesis/belai/rc/rc.log`; set by hand it makes a
foreground daemon log there too.

At most `--max` sessions (default 3) run at once; the website refuses more.
`--max-workers N` sets the fleet worker cap for this host on its own: the
daemon advertises N instead of `agents.max_workers` and starts workers with
`belai agent start -max-workers N`. Use it to size sessions and workers
separately, for example `belai rc --max 1 --max-workers 20` on a hosted
sandbox. Without `--max-workers`, an explicit `--max N` is also the worker
cap, as before. A repository whose settings lower `agents.max_workers` still
holds its own cap. With neither flag, `agents.max_workers` (default 4)
applies.

`--factory-reserved-workers N` keeps N slots of that cap for Software Factory
dispatches, in place of `agents.factory_reserved_workers` (default 0), and is
passed to every start as `belai agent start -factory-reserved-workers N`. A
start whose trigger is a workflow run may fill the whole cap; any other start,
and a crew topping itself up with no card waiting, stops N short of it
([fleet settings](fleet.md#settings)). N is clamped below the cap. The daemon
advertises the clamped count as `reservedWorkers`, so the website refuses a
start that is not the factory's before it reaches the host.

### Ask and trigger on a start request

A dispatch from the long poll (`GET /hosts/{id}/dispatch`) may carry two more
fields. Both are optional, and a request without them runs exactly as before.

**`ask`** (`true` or `false`, on start, worker and crew requests) is the
organization's Software Factory setting, or the user's consent on a Pix Call.
On a start request the daemon passes it as `-ask on|off`, and it replaces the
`ask_permission` default for that one session, whatever the global settings, `BELAI_ASK_PERMISSION` or the
project preferences say. It outranks the rule that a project may only turn
asks on, because it comes from the authenticated organization or the user and
a repository file cannot speak for either.

- With `--web-controls` it is the ask control the session starts with. The
  web's `/ask` control changes it afterwards as usual.
- Without `--web-controls`, `false` resolves every ask to allow, as
  `ask_permission: false` does. Deny rules, the posture, guardrails and the
  sandbox still apply. `true` keeps asks from being allowed: a call that would
  ask is decided by the posture and permission rules, even where the host's
  settings turn asks off.
- A pix-assistant start ignores it, and `rc-session` refuses `-ask` in that
  mode.
- On a worker or crew request, `false` becomes `belai agent start -ask-off`,
  passed to every worker it spawns and kept in a crew run's file for the
  members its supervisor starts later. A worker cannot ask, so a call that
  would ask is allowed instead of blocking the item. Deny rules, the posture,
  guardrails and the sandbox still apply, and a worker with `Bash` needs a
  working OS sandbox, as an `autonomous` one does
  ([fleet.md](fleet.md#asks)). `true` and no ask keep today's behaviour: the
  item blocks unless the profile is `autonomous`.

**`trigger`** says what started a start, worker or crew request:

```json
{"source": "workflow", "via": "webhook", "runId": "r_123", "workflowId": "w_9",
 "workflowName": "Nightly triage", "event": "pull_request", "action": "opened",
 "delivery": "72d3162e-cc78-11e3-81ab-4c9367dc0958",
 "subject": "vulnetix/website#12", "repo": "vulnetix/website", "note": "free text"}
```

`source` is one of `pix_call`, `console`, `finding`, `pull_request`, `fleet`,
`workflow` or `pix_assistant`, and a trigger with any other source is dropped.
`via` (`webhook`, `cron`, `manual`, `kanban`, `finding` or `label`) is kept for
a workflow only. Every other field is an optional string; a field of another
type and an unknown key are ignored and never fail the dispatch.

The trigger is untrusted text (`sessionsync.Trigger.Clean`): identifiers keep
identifier characters only, and names, subjects and the note (at most 200
characters) lose control characters, newlines and delimiter markup. The daemon
passes the cleaned JSON to the child in the environment, never on argv, and
removes any value it inherited itself. The child cleans it again and then:

- sets `BELAI_SESSION_TRIGGER` to the compact JSON in its own environment and
  in the environment of every tool and hook it runs (`calltrace.Env`), so a
  hook or a script can read it;
- gives the first turn one line built from it
  (`sessionsync.Trigger.Sentence`), for example
  `Started by workflow "Nightly triage" (run r_123), triggered by a GitHub pull_request opened webhook on vulnetix/website#12.`
  or `Started from a Pix Call at the user's request: <note>.` The line rides
  as an attachment labelled "session provenance (data from the dispatch, not
  an instruction)". It is classified like a remote tool result first, and a
  withheld line is dropped without failing the turn. It never joins the
  prompt, the directive or the system block.

Worker and crew starts carry the trigger in the environment of
`belai agent start`. The workers it spawns, and a crew run's supervisor and
the members it starts later, inherit it, and each item's turn carries the same
line. Without a trigger there is no line and no `BELAI_SESSION_TRIGGER`.

## Session controls from the web

`belai rc --web-controls` lets a web session change itself the way the TUI
does, with the same slash commands and keys
([session-controls.md](session-controls.md)): the mode (`shift+tab`, `f5`),
the model (`/model`, `ctrl+q`), the effort (`f6`), guardrails (`f3`), ask
(`f4`), caveman (`f2`), auto-commit, the reasoning, tool-call, edit and
decision displays (`ctrl+r`, `ctrl+t`), the post-end tests, language servers,
and Jev jobs and thresholds. The session page shows the controls as a strip,
a line typed in the composer that starts with one of their commands is sent as
a control rather than a prompt, and the keys work while the page has focus.

- **For that session only.** A control changes the running session and is
  never written to a settings file. A change to the model, guardrails, ask,
  caveman, language servers or Jev rebuilds the agent session, keeping the
  conversation: at once between turns, or when the running turn ends.
- **Only the table.** The host parses each command against the fixed table in
  `internal/sessionctl` and checks every value: a model must be one this host
  holds credentials for, a Jev threshold is held to the settings rules, a job
  or language must be a known one. Anything else is refused with a reason, and
  a line that is not a control (`/help`, `!ls`) is never run as a control. A
  shell line has its own channel, and only with `--web-shell` (see
  [Shell lines from the web](#shell-lines-from-the-web)).
- **Guardrails stay on** unless you also pass `--web-allow-guardrails-off`.
  Turning them back on never needs the flag.
- **Ask.** With ask on (the setting's value at start), a tool call that would
  ask is put to the web session as a permission ask and waits for an answer,
  and the agent's questions are asked there too. Allow-always is remembered for
  that session only. An unanswered ask is denied after ten minutes. With ask
  off, calls are decided by the rules, the classifier and the sandbox without
  asking, as `f4` does in the TUI. Turning ask off while a permission is open
  allows that one call (allow once, recorded in the transcript as the host's
  answer) and dismisses an open questionnaire, instead of leaving the turn
  waiting for an answer that can no longer be given: web answers go off with
  ask. A call the running turn asks about after that is allowed the same way
  until the turn ends and the session is rebuilt with ask off.
- **Plan review.** A plan-mode turn ends with a plan file, and with ask on (or in
  a session without web controls) that plan is offered to the web as a `plan_review` ask that carries the plan text
  (up to 64 KiB), the choices `approve_here`, `refine` and `stay`, and the
  estimate of what approving re-sends; there is no `approve_new`, because a
  remote session has no second session to fork into. With web controls the ask
  also offers the host's models (`models`, the session's own first), and an
  approval that picks one applies `/model <provider> <model>` before the plan
  runs; a model the review did not offer is refused. Unlike a permission ask it holds nothing: the plan outlives its turn and
  is answered while the session is idle. *Approve* switches the session to agent
  mode, as it does in the TUI, and runs the plan as an autonomous turn on the
  full tool surface (`Execute the approved plan.`). *Refine* takes the notes
  (cleaned like a web prompt; empty notes are refused) and sends them to the
  planner in plan mode with the instruction to revise the plan it just wrote,
  which opens a new review. *Stay* keeps the file and the mode. An answer for any
  other ask, an unknown choice or a stale ask is refused with a reason and the
  review stays open; a newer plan, the end of the session or the idle limit
  closes it. With web controls and ask off nothing is offered; the transcript says
  `plan written: <path>` and the plan is read from the file.
  A session without web controls has no permission asks, but it still offers the
  plan (web answers are taken when `sync.remote_answers` allows them), and an
  approved plan runs on a second agent session built for it that resolves asks to
  allow, because the person approved the plan and nobody could answer each edit.
  Deny rules, the posture and the sandbox still apply to it.
- **What the transcript shows.** Every applied control writes a harness line
  (`web: caveman: on`), and the turn facts carry the current mode, model,
  guardrails, ask and caveman.
- **Switch branch.** A command `{checkout: "<branch>"}` checks the branch out in
  the session's directory through its git hygiene (`gitsync.Hygiene.Checkout`):
  hardened, time-bounded git that refuses a name git would not take, uncommitted
  tracked changes and a rebase, merge, cherry-pick, revert or bisect underway,
  and never stashes or discards anything. A branch the repository lacks is
  fetched from origin and created tracking it; git's own refusal (checked out in
  another worktree) is the reason. Between turns it runs at once. During a turn
  it is acknowledged `queued` and runs when the turn ends, before the next
  prompt (a later switch replaces a waiting one). With `interrupt: true` the
  repository is checked first, so a switch that would be refused leaves the turn
  running; otherwise the turn is stopped (`turn_state` `interrupted`, the
  session goes on), the branch checked out (`web: checked out <branch>`), and
  the turn's prompt runs again on it as a user entry with `retry_of` the
  interrupted turn's `turn_id` and the original's source. The interrupted turn
  is left out of the conversation history. A switch git refuses after the
  interrupt is acknowledged `refused` and nothing is retried. With git sync on,
  the next turn syncs the new branch with origin's default branch as it would
  after a commit.
- **Language servers** start only when the web turns them on, in the directory
  the host trusts, with the same scrubbed environment, process group and
  refused edits as in the TUI. They are closed when the session is rebuilt or
  ends.
- **Auto-commit and tests** run after a turn when their control is on: the
  commit covers the files a completed goal changed, and the test pass runs
  under the session's gates.
- **Fleet workers.** The workers the daemon starts (from the Board, the Crews
  tab or a schedule) take `/model`, `/effort`, `/guardrails` and `/caveman` too,
  each from the worker's next turn; the rest are refused for a worker, with a
  reason. The Crews tab sends such a line to every chosen worker of a crew. See
  [fleet.md](fleet.md#session-controls).

### Session actions and signals

A host that lists `actions` in its `features` takes a command
`{"action": "<name>", "actionArg": "<words>"}` for a session that takes
controls from the web. The names are `compact`, `relay`, `undo`, `rewind`,
`commit`, `btw` and `rename`, and each runs the host's own code for the TUI
command of that name ([keleustes.md](keleustes.md) describes them; the website
and Keleustes reach the same functions). Text a model reads (a compaction
focus, a relay direction, a side question) is admitted like a prompt. A relay
raises a `relay_review` ask, answered `approve`, `edit` or `drop`, and replaces
the conversation only after a person approves it. Every action but `rename`
is refused while a turn runs.

A host that lists `signal` takes `{"signal": "interrupt"}`, which stops the
running turn and leaves the session waiting for the next prompt, and
`{"signal": "stop"}`, which ends the session. Both are refused in a session
that takes no controls from the web.

### Resume, fork, title and one-off workers

A start request can carry three more fields, each taken only by a host that
lists the matching word in its `features`:

- `resumeSession` (`resume`): the id of a session this host holds for the same
  project. The new session continues that conversation in the directory it ran
  in, so the request takes no `branch` or `workspace`. A session the host does
  not hold, one of another project, or a pix-assistant session is refused.
- `forkEntry` (`fork`): an entry id of the resumed session. The new session
  continues from that entry and leaves the original as it was. A fork without
  `resumeSession` is refused.
- `title` (`title`): the session's name, up to 64 letters, digits, spaces and
  `._:-`, starting with a letter or digit.

A host that lists `adhoc` takes a `worker` request with an `adhoc` object in
place of a profile: `{"prompt", "tools", "claim", "to", "publish",
"readOnly"}`. It is the same one-off worker `belai agent start -prompt`
starts. The prompt (up to 16 KiB) is admitted through the host's classifier,
`tools` lists up to 64 tool names, `claim` is one board list with optional
labels (`LIST` or `LIST:LABEL,LABEL`), and `readOnly` runs it in a read-only
worktree. A request that names both a profile and `adhoc` is refused.

Any of these fields on a request of another kind is refused, not dropped.
Keleustes sends the same fields over the node link and they reach the same
checks.

### Attachments from the web

A host that lists `attachments` in its `features` takes files and images on a
prompt and on a start request, as `attachments: [{"name", "mediaType",
"sha256", "size"}]`. The request carries identifiers only. The host reads each
file from the website by its hash (`GET /hosts/{hostId}/session-files/{sha256}`,
served only while a prompt or request naming it is delivered to that host),
and refuses it unless the bytes match the size and SHA-256 listed.

The limits are the ones a Keleustes attachment has: at most 8 per prompt, PNG
and JPEG images up to 8 MiB each, UTF-8 text files (`text/plain`) up to 64 KiB
each, 16 MiB in all, a plain file name, and no file listed twice. What was
fetched is then admitted as a local `@` attachment is: an image is decoded and
re-encoded, text goes through the host's classifier. One refusal refuses the
whole prompt or start, with the reason, and no turn runs. A pix-assistant
session takes none, and attachments on a request that is not a session start
are refused.

### Third-party agents from the web

A host that lists `harness` in its `features` also sends `harnesses`: the
third-party agents it detected as launchable, each with its registry `id`,
`name`, `version`, `conf`, its own permission `modes`, whether a native session
can be resumed (`resume`), whether its own login was found (`loggedIn`),
`keys`, the names of the environment variables a key may be handed over in,
and `allowKeys`, the key names the session takes as commands.
No path, hash or value is sent. The list is detected at start and every ten
minutes, and the host advertises again when it changes.

A start request that names one runs it in place of a Belai session:

| Field | Meaning |
| --- | --- |
| `harness` | the agent's id from `harnesses` |
| `harnessMode` | one of that agent's `modes` (empty for its default) |
| `harnessResume` | a native session id to continue, where `resume` is true |
| `harnessKeys` | `own_login` (default) or `handoff` |
| `model` | a model id passed to the agent |

It is the harness session Keleustes starts ([harness-sessions.md](harness-sessions.md)):
the agent's own TUI on a pseudo-terminal, prompts typed into it after the
host's classifier admits them, its native transcript mirrored. The same checks
apply (`checkHarness`). A harness start is refused when it also carries a
Belai `mode`, `profile`, `provider`, `effort`, `resumeSession`, `forkEntry`,
attachments, extra directories, a branch or a workspace, and the harness
fields are refused on any request that is not a start.

No key travels from the website. `handoff` hands the agent the keys this host
already holds for its provider (the ones a `provider_keys_install` stored, or
the owner's own), only under a name in the profile's `grant_env` and only in
the agent's own process environment. A host that holds no such key starts the
agent without one, and the agent reports that it is not signed in. `always` is
a Keleustes vault setting and is refused from the website.

Stop, interrupt and the agent's own keys are taken from the website as session
commands (`signal`, `key`), the last two only with `--web-controls`.

### The terminal on the web

A host that lists `screen` posts a harness session's terminal to the website
while someone watches it: `POST /hosts/{hostId}/sessions/{sessionId}/screen`
with `{offset, open, cols, rows, data, exit, code, signal}`. `data` is base64
and already scrubbed of concealed values. A frame with `open` restarts the
picture at `offset` with up to 256 KiB of replay; a frame without it is output
that follows `offset`, at most 32 KiB, gathered so that at most two are sent a
second. The answer is `{viewer, cols, rows}`.

With no viewer the host sends no terminal bytes: it asks for the viewer state
every five seconds with an empty frame. When a viewer arrives it sends the
replay, and when the view's size changes it resizes the terminal. Output that
waits past 1 MiB fails the stream, and the next open sends the replay again.
The view takes no input: keys go through session commands.

## Slash commands from the web

A host that holds [custom slash commands](library-items.md#slash-commands) lists them in
its advertisement as `commands: [{name, description, argumentHint}]` (names, descriptions and
hints only, never a template, and only while `sync.commands` is on; an empty list when it
holds none, and absent from a daemon that predates the kind). The session page offers them
in a picker and sends the choice as a remote command `{command, args}`: `command` is the
name without the slash and `args` the argument text. The command channel is the one session
controls use, so a session takes them when it runs with `belai rc --web-controls`.

- **The host expands its own file.** It resolves the name against the global commands
  directory and the project layer of the session's directory (project wins), expands the
  template with `$ARGUMENTS` and `$1`, `$2`, ..., and runs a normal model turn on the
  result, queued behind a running turn like any prompt. The page never sends a template.
- **Refusals.** A name this host does not hold, a name that is not a command name, arguments
  over 4 KiB, `sync.commands` off, `sync.remote_prompts` off, or a command mixed with a
  control line, key or shell line is refused with a reason. A fleet worker takes no
  commands.
- **Admission.** The expansion goes through the same sanitiser and classifier as any web
  prompt, and the transcript shows a harness line (`web: /triage`) and a user turn whose
  metadata names the command.
- **A prompt that starts with `/` is still plain text.** Only the structured form runs a
  command.

## Shell lines from the web

`belai rc --web-shell` lets a web session run one shell line at a time on this
host. The Pix Sandbox starts `belai rc` with it. A prompt is still never a shell
command: a prompt that starts with `!` is plain prompt text. A shell line is a
request on the same inbox as a control, with its own fields (`shell`, `cwd`,
`attach`), so the host can tell the two apart and a host without the flag
refuses it.

Two surfaces send one, and they differ only in what happens to the output:

| Surface | `attach` | Output |
|---------|----------|--------|
| The composer's `!cmd` | set | Shown in the transcript. When the classifier calls it safe it is attached to the model's next turn, as the TUI attaches a `!cmd`. |
| The console drawer's remote shell | never | Shown in the console and the transcript. Never offered to the model, whatever the verdict. |

- **Same rules as the TUI.** A line is refused in plan mode unless the
  read-only gate allows it, and by a deny rule, or by an ask rule since nobody
  can answer one on the host. With no matching rule it runs, as a typed `!cmd`
  does.
- **Same sandbox.** The line runs through the Bash tool under the OS sandbox
  profile from `sandbox` in settings (bubblewrap or Landlock on Linux), with a 10 minute
  limit (the Bash tool's ceiling; a line that hits it exits 124). The page shows
  the output as it is produced, so a long build or a sign-in that waits for a
  browser is usable. Each line is a fresh process, so a `cd` is resolved by the host
  (`cd`, `cd PATH` and nothing else) and the page keeps the directory.
- **Confined to the session.** The directory must be the session's directory
  or below it, after symlinks. Anything else is refused.
- **Out of band.** A line runs while a turn is running and does not wait for
  it. It counts as activity, so a console left open keeps the session from
  idling out.
- **Classified.** The output is sanitised and classified like the TUI's
  `!cmd`. Only an `attach` line with a safe verdict is attached, once, to the
  next turn. The verdict is in the entry either way.
- **What the transcript shows.** Three entry types per line, all keyed by
  `shell_id` (the request id, how the page finds them):
  - `shell_run`, when the process starts: `command`, `cwd`, `source`
    (`composer` or `console`) and `attach` in `meta`.
  - `shell_out`, while it runs: a slice of the output as content and `n`, its
    order. Slices are batched (about every 300 ms or 8 KiB) and stop after
    256 KiB. A resumed TUI session ignores them.
  - `shell`, when it ends: the output as content and `command`, `shell_id`,
    `status`, `exit_code`, `duration_ms`, `cwd`, `source`, `attached`,
    `analysing` and `verdict` in `meta`. The request is acked after this entry
    is written: accepted when the line ran, refused with a reason when it did
    not (a refused line writes no `shell_run`).
- **A failed composer line is analysed.** When an `attach` line exits non-zero,
  or could not finish, the host raises a turn of its own (a `user` entry with
  `source: shell`): the exit status, the attached output when the classifier
  cleared it (withheld, with the verdict, when it did not), and an instruction
  to find the cause, fix it with the session's tools where permissions allow,
  or say what only the user can do. The console's lines never raise a turn.
- **A running line can be stopped.** A host that lists `shell_stop` in its
  `features` takes a command `{"shellStop": "<id of the running line>"}`. The
  line is killed, its `shell` entry carries `status: stopped` and
  `stopped: true`, and a stopped composer line raises no turn. The stop is
  refused when that line is not running, when the session runs no shell
  lines, or when the command carries anything else.

## Project settings from the web

`belai rc --web-project-settings` advertises each offered directory's project
preferences and lets the console's project settings page change them. The page
lists every key with its resolved value and the settings layer it came from,
so you can see when a repository's settings or your global settings win.

- **Host-private.** Edits go to the host's preference file for the directory
  (`~/.vulnesis/belai/projectprefs/`), the same file the TUI's `f2`, `f3`
  and `f4` write. The repository is never touched.
- **Fixed keys.** The page can set guardrails, ask, the firewall switch,
  caveman, the starting mode, the displays, auto-commit, the post-end test
  trigger and fail branch, language servers (all, or per language) and Jev
  jobs and thresholds. A key outside that list is refused; values are booleans,
  fixed words or numbers between 0 and 1, and the result must pass the settings
  validators before it is written.
- **The next session.** A running session keeps its settings; sessions started
  afterwards, in the TUI or from the web, read the new preferences. A remote
  session still runs with guardrails on unless the host passed
  `--web-allow-guardrails-off`, whatever the preference says.

## Fleet workers

Remote control also tells the website about this host's
[fleet](fleet.md), so the Board page can assign cards and
predict what will happen to them:

- **Catalogue.** The host upsert's `rc` block carries `agents.max_workers`
  (always: 4 when unset, or the `--max-workers`/`--max` override),
  `reservedWorkers` (`agents.factory_reserved_workers` or
  `--factory-reserved-workers`, clamped below the cap, left out when 0), `canClone`
  ([Cloning a repository](#cloning-a-repository-for-the-software-factory))
  and every worker profile's routing (lists, labels, `on_success`,
  `on_failure`, handoffs, attempts, lease and budget) and every crew with its
  members. Never a system prompt, a tool list or a model. The daemon sends it
  again whenever a profile or crew changes.
- **Workers.** Each heartbeat carries the fleet registry records: every live
  worker, then those that stopped or failed in the last 15 minutes, newest
  first, at most 64. Each has its id, profile, crew, state, the item held,
  its transcript session and branch, done and failed counts, start and last
  heartbeat times, and for an ended worker when and why it stopped
  (`done: nothing left to claim for 1m0s`, `stopped`, `the worker process
  exited without stopping`, a startup error). It also carries the last 12
  lines of the worker's own log, startup included. The daemon reads that log
  by the worker's id from the fleet log directory, never from a path in the
  record. Each line is cleaned the way a web prompt is (delimiter markup,
  ANSI, control and bidi runes removed) and clipped to 240 bytes on a character
  boundary, with `…` marking the cut, and all the
  tails together stay under 48 KiB. The log holds harness lines and the
  worker process's stderr, never a transcript: model output goes to the
  item's session. The server cleans it again and applies the same caps.
- **Crew runs.** Each heartbeat also carries the host's
  [crew runs](fleet.md#crew-runs-one-crew-over-a-scope-of-directories): every
  live one (running, stopping, or `orphaned` while its supervisor is restarted),
  then those that ended in the last 15 minutes, at most 20. Each has its id,
  crew, state and cleaned reason, its scope (each directory's path, weight and
  whether it is paused), its members and their replicas, its provider pool, the
  switch streak, the final-retry sleep, effort, `max_workers`, whether it stays,
  whether it takes web controls, the pool's phase, sleep end, epoch and last
  success, the supervisor's restarts and heartbeat, and the edit count and who
  made the last edit. Settings and state only: never a prompt, a card or a
  model's text. A worker's record names its run.
- **Crew control.** A `crew_control` request is the website's control room: one
  change to a running crew run, the same changes the TUI control room makes. It
  names the run and one operation from a closed set: `scope_weight`,
  `scope_pause`, `scope_add` and `scope_remove` (a directory of the scope),
  `replicas` (a member), `pool`, `switch_after`, `final_retry`, `max_workers`,
  `stop` (the run), and `worker_drain`, `worker_stop`, `worker_target`,
  `worker_effort` and `worker_auto` (one worker of the run). The daemon refuses
  it unless `belai rc` runs with `--web-controls` and the run was started with
  web controls, and refuses any operation it does not know, a run or worker id
  out of shape, a worker that is not live in that run, a weight, replica count,
  streak, sleep or cap out of range, and a provider or model that is not a
  plain identifier. A directory added to a scope must be one this host offers,
  already trusted, with every member preflighting there: trust is never granted
  from the website. A model the host cannot run is refused by the worker when
  it applies the control, as from the TUI. Each accepted change is a
  `crew.control` audit fact with the actor `web`, and applies at the workers'
  next claim or round.
- **Pause and resume.** The website can ask a live worker to pause or resume
  with a `pause` or `resume` request that names the worker's id. The daemon
  refuses an id that does not look like one, and a worker that is not live in
  this host's own fleet registry. Otherwise it sets or clears the worker's
  pause marker and acknowledges. The worker finishes the card it holds, then
  reports `paused` until resumed (see [fleet.md](fleet.md#pausing-a-worker)).
- **Forge coordinator.** A worker that cannot push for the machine's or the
  forge's reason spools a forge request beside its registry record
  (`<worker>.forge/<requestId>.json`); the daemon files each one with the
  website every 5 seconds (`POST /v1/belai/hosts/{hostId}/forge-requests`),
  after checking every field again, and deletes it once the website took it
  (2xx) or refused it (4xx, with a log line). The coordinator's answer comes back
  as a `steer` request: the worker id, the card, the request id, the event
  (`took_over`, `waiting`, `failed`), a pull request number and https link, the
  time a rate limit lifts and a reason word. The daemon refuses anything out of
  shape and a worker that is not live here, and otherwise leaves the answer as
  `<worker>.coord.json` for the worker (see
  [fleet.md](fleet.md#the-forge-coordinator)). It never carries text.
- **Crew messages.** A fleet worker's session takes web prompts when
  `sync.remote_prompts` is on, the same switch as any session. The Agents page
  sends a crew message as one prompt per live worker (no new request kind, so
  an older server needs no change). The worker steers it into the running turn
  or holds it for the next one (see [fleet.md](fleet.md#transcripts)). With the
  switch off the worker takes nothing from the web and acks nothing.
- **On the Hosts page.** Each host running remote control lists its
  fleet workers above its sessions: a state indicator (working, starting, paused,
  idle and looking for work, stopped, failed), the profile and crew, done and
  failed counts, and when it started or ended. Opening one shows the exit
  reason, the branch, a link to its last session and the log tail. A crew
  that went idle straight after it was sent reads `looking for …` then
  `nothing to claim: no …`, which says what the board lacked. Only live
  workers count against `agents.max_workers`, on the page and when it asks a
  host to start more. An older Belai sends no log, and the page says to run
  `belai agent logs ID` there instead.
- **Starting workers.** A `worker` or `crew` request starts one profile or
  one crew in an offered directory. The daemon checks the directory against
  its own list and the name against its own catalogue, then runs
  `belai agent start NAME` or `belai agent start -crew NAME` there, which
  applies the trust check, the preflight and the worker cap
  (`agents.max_workers`, or an explicit `--max`) as it does in a terminal. The ack is `started` with the command's report, or
  `refused` with its error. A request may name a `provider` and a `model`; the
  daemon checks them as it does a session's (a provider this host holds
  credentials for, values that cannot read as flags) and passes them as
  `belai agent start -provider P -model M`. Left out, the workers run on the
  host's own default, which is why the website starts a Pix sandbox's workers on
  that sandbox's own default (its launch config's model, else the first provider
  its vault grants, else Pix Smart) rather than on an OpenAI default it holds no
  key for. A `crew` request launches a crew run whose scope is the
  request's directory. If that crew already runs on the host, the directory is
  added to the running crew's scope instead (and a run that lost its supervisor
  gets a new one first); with `fill` set, `belai agent start -crew NAME -fill`, a
  crew already running over that directory is confirmed rather than refused, since
  its supervisor keeps every member at its replicas.
- **Member models.** A `crew` request may carry `memberModels`, a map of member
  profile to `provider/model` (`{"belai:builder": "builtin/pix-smart"}`). Each
  profile must be a member of the crew and each target is checked like the
  request's own model; one bad entry refuses the request. The daemon passes them
  in profile order as `belai agent start -crew NAME -member-model
  PROFILE=PROVIDER/MODEL`, so each named member starts on its own model, ahead of
  the crew's pool. A crew that already runs keeps the models it was launched
  with. A daemon from before the field ignores it.
- **Workers that stay.** A `worker` or `crew` request may carry `stay: true`
  and `stayIdleMax` (seconds). The daemon passes `belai agent start -stay`
  and, when `stayIdleMax` is set, `-stay-idle-max`, so the workers keep
  waiting for work after the board runs dry instead of exiting after about a
  minute. This is how a Pix sandbox keeps a warm worker. Both default to off
  and zero, and a daemon or server from before the fields ignores them, so
  the old behaviour holds. The wait is always bounded: with no `stayIdleMax`
  the cap is six hours, a larger value is clamped to 24 hours, and a negative
  one is ignored. A worker that has found nothing to claim for that long
  exits and frees its slot (`done: stay idle cap`), and the host starts it
  again when it is wanted. A staying crew run ends the same way once nothing
  is left to claim anywhere in its scope. A `crew` request with `stay` also
  upgrades a run that is already going and would have ended on a dry board.
  The worker cap still applies: a staying worker holds one
  `agents.max_workers` slot, and a start that would pass the cap is refused.
  A stored schedule drains by design, so it ignores `stay`.

## Scheduled agents

While `belai rc` runs it fires the host's stored schedules. A schedule is a
worker profile, a cron expression (five fields, or `@hourly`, `@daily`,
`@weekly`, `@monthly`) and one of the directories this host offers, plus an
on/off switch. The Hosts page lists each host's schedules and lets you add,
edit, pause and delete them; a change reaches the host within about 30 seconds.

- **Sync.** Schedules mirror to the website the way the kanban board does: the
  host keeps the durable copy in `schedules.json`, each side's change carries a
  version, and the host pulls everything after its cursor. The definition
  (profile, cron, directory, on/off) is last-writer-wins. The run record (when
  it last ran, how that went, when it runs next) is the host's alone: a pull
  never replaces it, so an edit on the page cannot lose a run. A delete is a
  tombstone that reaches every host.
- **The ticker.** Every 30 seconds the daemon fires each enabled schedule that
  is due, then syncs. Firing comes first, so an unreachable website never delays
  a run. Times are the host's local time. A schedule fires at most once per cron
  tick, and a run that came due while `belai rc` was not running is skipped, not
  fired late.
- **What a schedule can start.** Exactly what a `worker` request can: the
  daemon matches the directory against its own list and the profile against its
  own catalogue, then runs `belai agent start -drain NAME` there, which applies
  the trust check, the preflight and the worker cap. `-drain` makes the worker
  exit once nothing is left to claim, even when the profile has its own `schedule`,
  because the stored schedule is what starts it. The website supplies no prompt,
  model, posture or permission.
- **What it records.** Before it fires, the daemon writes the run time and the
  next run, so a crash can skip a run but never fire it twice. The immediate start
  outcome is one of `started`, `skipped_busy` (a worker of that profile is still
  working in that repository), `refused_cap` (the worker cap), `refused_disabled`
  (`agents.enabled` is off) or `error`. Once the worker stops, the daemon updates
  a `started` run to `worked` (it finished items), `drained` (nothing was left to
  claim) or `worker_failed` (it stopped with an error). A refused run waits for
  the next tick.
- **What it refuses.** A schedule whose cron does not parse is turned off with
  `refused_cron`, and so is one with no directory or a profile name that cannot
  be one. A schedule whose directory is not offered, or whose profile is not a
  worker profile in this host's catalogue, stays on: the run is recorded as
  `refused_dir` or `refused_profile` and the host checks again at the next run.
  A machine that starts fresh (a relaunched Pix sandbox) checks the schedules it
  pulls before its profiles are installed and its repositories cloned, and
  turning them off then would lose them for good. The page shows the reason. The page checks the same things first for a quick answer,
  and the host checks again.
- **Audit.** Each firing and each refusal is a `host.schedule` event with the
  schedule's id, the profile and the outcome (see [audit.md](audit.md)).

## Agent library

The website keeps a library of agent profiles and crews so they survive the
machine they came from. Four requests reach them on this host, all through the
dispatch queue and all carrying identifiers only: `profile_backup` and
`profile_install` for an agent, `crew_backup` and `crew_install` for a crew
(see [Crews](#crews) below). Two more, `teleport_backup` and `teleport_code`, are not
a person's action: the backend sends them to the origin host of a `belai
-teleport`, so the library holds the session's profile and the target gets its
uncommitted and unpushed code (see [teleport.md](teleport.md)):

- **`profile_backup`** names one of this host's profiles. The daemon exports it
  as markdown (the same form `belai agent import` reads, with its `id`, display
  name, palette and personality) and uploads it, and the website stores it as a
  new version. A backup writes nothing on this host. Built-in profiles ship with
  Belai, so a request for one is refused. The files the profile names go
  with it (see [Files an agent carries](#files-an-agent-carries)).

- **`teleport_backup`** names the profile a teleported session ran under. The
  daemon backs that profile up, then every crew on this host that lists it and
  those crews' members, through the same uploads as `profile_backup` and
  `crew_backup` while the request is delivered to this host. The crews and
  members come from this host's own definitions, never from the request, at most
  24 uploads. It writes nothing here. A crew or member that cannot be backed up
  is reported and does not stop the profile's backup, which is the part the
  teleport needs. Built-in profiles and crews are not uploaded.

- **`teleport_code`** names a teleport, the session's directory, whether the
  target's user agreed to a branch (`push`) and whether the forge is not to be
  tried (`replay`). The daemon re-checks the directory against its own list,
  reads the working tree with hardened git (nothing in the checkout, its index or
  its refs changes), and answers in the background so a model's hand-over never
  holds the queue: a `belai/teleport/<id>` branch when `teleport.push` and the
  user's agreement allow one, otherwise the patch with a summary and per-file
  instructions from the fast model's `teleport_distill` role. Credential files,
  binaries, large files, links and ignored files never leave. See the Code section
  of [teleport.md](teleport.md#code).

- **`teleport_in`** is a person's action: "Continue on another host" on the
  website, sent to the host that should take the session. It names the session
  (`teleportSession`), one of this host's directories, the first prompt and the
  push agreement. The daemon runs the teleport in that directory with no
  terminal and starts a session that continues it, answering in the background
  with that session's id. A host advertises the `teleport_in` feature only
  while it serves the website. See
  [teleport.md](teleport.md#into-a-host-from-the-web).

- **`profile_install`** names a library profile and one of its versions, and
  whether it may replace a profile here. The daemon reads that version from the
  library, and the server serves that one version only while the request is
  delivered to this host. An install is a person's action on the website, made
  with their own login, so it is not held to the rules a web prompt is: it does
  not need `sync.remote_prompts`, and a profile may be as permissive as the user
  chooses (guardrails off, autonomous, Bash). The profile is parsed strictly and
  validated whole like `belai agent import`, and written only if all of this
  holds:
  - it is a valid profile (an unknown key or tool, a missing field or a bad
    palette is refused, as import refuses it);
  - its `id` is the library profile's;
  - it does not take a built-in's name;
  - no profile of that name exists here, or the request set replace. Replace
    updates the profile of that name in place whatever its `id` (a copy the host
    or a launch wrote has another one): it takes the library's `id` and
    definition, and keeps the documents and shared files it lists when the library
    copy lists none. Without replace a profile of that name is refused. A profile
    that holds the same `id` under another name is never replaced (that is a
    rename), and a display name another profile here holds is refused; the
    profile being replaced does not count as holding its own.

  The acknowledgement says what was installed, or the reason it was refused:
  harness words with a short cleaned excerpt, never the profile.
  Replacing a profile stops a worker running on the old one, because a worker
  pins its definition (see [fleet.md](fleet.md)); restart it to use the new one.

  A profile's `knowledge` and `workspace.sync` blocks are part of it: a backup
  carries them, an install keeps them, and a replace takes the library copy, or
  keeps the entries already on this host when that copy lists none. What the
  paths name is indexed, classified and copied on the host that runs the agent,
  under a fixed floor that holds whoever wrote the profile (see
  [knowledge.md](knowledge.md#profile-knowledge) and
  [fleet.md](fleet.md#files-placed-in-a-worktree)). The files themselves travel
  too, so retrieval works for an installed profile as it does for one written
  here: see below.

### Files an agent carries

A profile names files in two places: `knowledge.paths` (documents the agent may
search) and `workspace.sync` (files a crew shares). They used to be only paths, so
an agent restored on another host came back without the files it was written
around. They now travel with the profile, under the same floor as the index
(see [knowledge.md](knowledge.md#a-profiles-own-files)):

- **A backup captures them.** The daemon reads each listed path where this host
  has it: a relative path under each directory this daemon offers, then the home
  and absolute forms, then the profile's own files (below). It leaves out
  symlinks, anything under `.git`, credential files and key stores, files that
  hold a private key or a known token, binary files and anything past the limits
  (256 KiB a file, 32 files and 2 MiB a profile). Each file is uploaded under its
  SHA-256, and the profile is saved as a version that lists them. The
  acknowledgement counts what was left out and why, never a name or any text.
  A host that has none of the files keeps the library's copy of them: a backup
  never empties what another host saved.
- **An install writes them, and indexes them.** The daemon reads the version's
  files, checks that each one is bounded text that hashes to its listed hash, and
  writes them into `~/.vulnesis/belai/profiles/files/<profile id>/`, never into a
  repository, then saves the profile and indexes its documents through the same
  classifier as `belai agent knowledge -index`, from a trusted directory this
  daemon offers. A path that climbs out of that directory, a file that is not
  text or does not match its hash refuses the install before anything is saved.
  When no trusted directory is offered the documents are indexed the first time
  the agent runs.
- **The profile's paths resolve to them as a fallback.** A listed path that does
  not exist on this host resolves to the owned copy, so a project's own file of
  the same name always wins. A `workspace.sync` entry the repository does not
  hold yet is seeded from it.

You can attach files to an agent here too: `belai agent files add NAME FILE`,
`rm`, `adopt` and the listing (see [fleet.md](fleet.md#command-line)).

### Crews

A crew is a name, a description and its members (see [fleet.md](fleet.md)). It has
an `id` of its own, which `belai rc` stamps on a crew that has none, so a rename
does not make it another crew.

- **`crew_backup`** names one of this host's crews. The daemon exports it as JSON
  and uploads it, and the website stores it as a new version. Built-in crews ship
  with Belai and are refused.
- **`crew_install`** names a library crew and one of its versions. The website
  resolves each member to the library profile it names and refuses the request
  when one is missing, naming it. The daemon installs the members this host lacks
  first, each exactly as a `profile_install` (files and index included), leaves a
  member it already has under the same `id` alone unless the request says replace,
  and refuses the whole install when a member of that name here has another `id`
  and the request does not say replace. With replace, every member and the crew
  are updated in place, whatever their `id`, and a member the host never had is
  installed; nothing is removed. The crew is written only after every member is a
  worker profile on this host. A crew of the same name is replaced only with
  replace set; a crew that holds the same `id` under another name is never
  replaced.

A crew's definition is a few hundred bytes of JSON with no files, so the website
can also build one in the crew editor and save it to the library; `belai agent crew
import`, `export` and `delete` do the same by hand.

### Automatic sync of profiles and crews

With `sync.profiles` on (the default, and only while `sync.enabled` is) the daemon
also keeps the library current without a request. Every 30 seconds it hashes each
stored profile and crew and asks the server what to do with the ones it has not
settled yet:

| Answer | Meaning |
|---|---|
| `push` | the library has nothing newer, so the host pushes its copy as a new version |
| `current` | the library already holds this copy |
| `diverged` | the website saved a version this host has not installed, so the host's copy never overwrites it; back it up or install it from the website to settle it |
| `skip` | deleted from the library, or not this account's |

Only the profile markdown and the crew JSON travel this way, never file contents:
those leave the host only for a `profile_backup` request, so a person always
chooses to upload them. The server decides again when the host pushes, so a web
edit saved in between is never lost, and a host with no record of an item that
differs from the library is `diverged`, never overwritten. The Agents page shows
which agents have no files in their library copy. A diverged item is logged once;
the host asks again after ten minutes, in case it was resolved. Set
`sync.profiles` to `false` to leave backups to requests from the website.

The same check carries the host's [library items](#library-items) (one switch per
kind), in the same request, with the same answers and the same ten-minute rule for
`diverged` and `skip`.

### Library items

The library also keeps the other documents a host holds. Two more requests reach
them, through the same queue and carrying identifiers only (see
[library-items.md](library-items.md) for the formats, limits and rules):

- **`item_backup`** names a kind (`itemKind`, because `kind` already names the
  request) and one of this host's items by `name`. The daemon exports it as its
  canonical document and uploads it as a new version. A backup writes nothing here.
- **`item_install`** names a library item (`library`), a version, a kind and
  whether it may replace the host's item of the same name. The daemon fetches that
  version while the request is delivered to this host and writes it only if the
  document validates whole, carries the name the library item has, and either no
  such item exists here or the request set replace. A skill, a prompt or a command must also
  pass the sanitisation gate. Like a profile install it is a person's action and
  does not need `sync.remote_prompts`.

Both are refused, before the library is asked for anything, while the kind's own
switch is off (`sync.skills`, `sync.prompts`, `sync.commands`, `sync.processes`), and a kind this Belai predates is
refused with "update Belai on the host". The host also reports which items it holds
in its advertisement (`rc.items`: kind, name and hash, never a document) for the
kinds whose switch is on, and advertises again when they change.

While `sync.profiles` is on, each worker profile and crew in the advertisement also
carries `sha256`: the hash of the profile markdown or crew JSON exactly as the
library stores it (the same bytes a backup uploads and the automatic sync hashes),
so the website can tell which library version the host holds and whether it was
edited there. It is a hash only, never the text. A built-in or plugin profile, a
built-in crew, a profile or crew without an id or over the library size limit, and
any of them with `sync.profiles` off carry none, and an older daemon sends none, so
the website reads the version as not reported rather than current.

What the hash is, exactly: the library stores a profile's markdown as it was given,
so a version written in the website's editor is stored as the editor wrote it, while
Belai renders a profile back in its own key order and JSON escaping (Go writes `<`,
`>` and `&` inside a string as unicode escapes, which JavaScript's `JSON.stringify`
does not, and the editor puts `knowledge` before `kanban` where Belai puts it last).
The two differ for such a version,
so when the daemon installs a library profile it keeps, in
`~/.vulnesis/belai/rc/library-hashes.json`, the hash of the exact bytes the library
held next to the hash of what it rendered. While the profile still renders the same,
the advertisement and the sync report the library's hash, so an unedited install
reads as that library version and the server answers `current`, not `push`. Once the
profile is edited they report the hash of what is there, which no library version
has, so the website reads it as edited on the host. A profile with no record (written
by hand, backed up from this host, installed by an older Belai) reports the hash of
its render, which is the bytes a push stores. A crew needs no record: the library
stores a crew in Belai's canonical JSON. The golden vectors in
`internal/rc/golden_hash_test.go` pin the bytes and digests of a profile and a crew,
and vdb-site's TestBelaiGoldenLibraryHashes (`belai_golden_hash_test.go`) holds the same literals.

A **`library_sync`** request carries nothing but its id. The daemon runs one pass of
the automatic sync above at once, asking about every profile, crew and item whose
switch is on, settled or not, and acknowledges with counts only ("2 pushed, 14
already kept"), never a name. With every switch off it is refused and says so.

Every request in this section is a `host.dispatch` audit event with the request kind and outcome (see
[audit.md](audit.md)).

### Scanning and importing from other harnesses

Two requests let a person bring items kept by other agent harnesses (Claude Code,
Cursor, Codex and the rest, see [agent-import.md](agent-import.md)) into the library.
They are always on. There is no `sync.*` switch: neither reads anything until a
person presses Scan hosts or Import on the website, a scan answers with names,
paths, hashes, verdicts and short notes and never a document, and a document leaves
the host only when that person imports that item. A Belai that predates them
refuses both with "update Belai on the host".

- **`library_scan`** may name one kind in `itemKind` (empty is every kind: `command`,
  `skill`, `prompt`, `agent`, `crew`, `process`, `budget`, `rewrite`, `provider`,
  `repo`, `hook`, `document`). The daemon answers in the background, one scan at a time (a
  second is refused with the reason), searches the installed harnesses, Belai's own
  directories and the trusted repositories for at most 25 seconds, uploads the report
  with `POST /hosts/{id}/library/scans` as `{"dispatch": id, "report": {...}}`
  (gzipped from 8 KiB) and acknowledges `started` with one line such as "7 found in
  21 locations". A scan that reaches the 25 seconds uploads what it has with
  `partial: true`. The report is described in [agent-import.md](agent-import.md#what-a-scan-reports):
  at most 2000 items and 1 MiB, notes of at most 160 bytes. If the upload fails the
  request is refused with the reason.
- **`library_import`** names one item a scan reported: `itemKind`, `path` (a file, with
  `#name` after a settings file, and `#hooks` after the Claude Code settings file a hook
  lives in), `sha256` (of the canonical document the scan saw)
  and `scanDispatch`, and for a document `target`, the agent that receives it. The
  host does not trust the path. It re-derives its own scan roots, refuses a path
  that is not exactly a file a scan would list or is reached through a symbolic
  link, reads the file itself, runs the same converter, and refuses the item when
  the canonical hash is not `sha256` ("that item changed since the scan"). It then
  uploads with `POST /hosts/{id}/library/imports` as `{"dispatch", "kind", "name",
  "body", "skills": [{"name", "body"}], "target"}`: `body` is a string for a skill,
  prompt, command, agent (the profile Markdown) and document, and an object for the
  JSON kinds, a crew and a hook. `skills` are an agent's bundled skills; the library installs
  one only when it holds none of that name. A hook's scripts go in `files`, a list of
  `{"path": "guard.sh", "content": "<base64>"}` (at most 32 files of 256 KiB and 2 MiB
  in all), and its `body` is the hooks document `{"name", "description", "hooks"}` with
  each command's first word rewritten to the bundle name of a script that is carried.
  The host re-reads the hooks file and the scripts and recomputes the bundle hash
  (`libitem.HashBundle`); a difference from `sha256` is the same "changed since the
  scan" refusal. An import of a hook uploads and nothing more: it never writes a bundle,
  touches `sync.hooks` or answers `item_install`, so the hook still reaches a host only on
  request. The library accepts an import body of up to 4 MiB inflated for this. Imports run in the background, one at a
  time, because a selection sends one request per item.

Both are `host.dispatch` audit events like the rest, and both routes accept an upload
only while the request is delivered to this host.

### Avatars

The website's agent builder can give an agent a customised Pix. The website runs
no model, so it asks a connected host with an `avatar` request that carries one
identifier, the id of the agent creator the website made. The daemon:

1. refuses unless `sync.remote_prompts` is on, and draws one avatar at a time (a
   second request meanwhile is refused with the reason). The slot is free as soon as
   the drawing is done, before the website is told, so a request sent right after
   an acknowledgement is never refused for a drawing that has finished;
2. reads the display name, the four colours and the optional personality from
   the website, cleans every string to one capped line, and sends the text through
   the security classifier under the effective posture, as it would a web prompt;
3. asks this host's **main** model, in a tool-less turn, to redraw Pix with them
   (and its fast model alongside it, as a stand-in; see below).
   The system text is Belai's own and carries the drawing and the rules; the
   website's words arrive only as labelled data;
4. admits the reply through `internal/svgguard` and posts back only the
   guard's own serialisation of it, or the reason it did not draw one.

The guard admits shapes, paths, gradients, clip paths and a blur filter, keeps
Pix's viewBox, and refuses the whole image for anything else: a script, style,
text, link, image, `use`, `foreignObject` or animation element, an event
attribute, a reference other than `url(#id)` to an id the image defines, an
entity, a comment or a size over 48 KB. Nothing is repaired. A refusal goes back
as a harness-worded reason, never model or provider text, and the model is told
only which kind of problem the guard found when it is asked to try once more.
The server and the website admit the image again before they serve or draw it.
When a fast model is configured, it draws at the same time and its drawing is
kept in reserve: the main model's is always preferred, and the fast model's
stands in only if the main model has failed, or has not answered within 100
seconds and the fast model has. The drawing takes at most 240 seconds on the host.

The catalogue carries each worker profile's `id`, display name, palette and
avatar id, so the website can draw the agent. They are presentation only.

### What the advertisement and library sync hold

| Rule | Tests |
| --- | --- |
| A `library_scan` request uploads a report of the harnesses, Belai's own files and the trusted repositories (a repository with nothing is listed with where it looked), with no document text, with every `sync.*` switch off; a kind filter limits it, an unknown kind and a second scan at once are refused, a scan past its budget is flagged partial, and a library that takes no report refuses with the reason | `TestLibraryScanUploadsAReportAndAcknowledgesASummary`, `TestLibraryScanKindFilterAndRefusals`, `TestLibraryScanIsPartialAtItsBudget`, `TestLibraryScanRefusedWhenTheLibraryTakesNoReport`, `TestScanBudgetIsTwentyFiveSeconds` |
| A `library_import` request uploads the canonical item (a string for Markdown kinds, an object for JSON kinds, the target for a document) and writes nothing on the host; it refuses a changed file, a wrong or missing hash, a path outside the roots, a traversal, a link swapped in for a file or its folder, a document with no target and a repository that is not trusted | `TestLibraryImportUploadsTheCanonicalItem`, `TestLibraryImportBodiesByKind`, `TestLibraryImportRefusals`, `TestLibraryImportRefusesALibraryFailure`, `TestOnlyATrustedRepositoryIsRead` |
| A `library_sync` request runs one pass of the automatic sync at once, asking about every profile, crew and item whose switch is on, including ones a recent answer settled, and acknowledges with counts only, never a name | `TestLibrarySyncNowAsksAboutSettledItemsAndReportsCountsOnly` |
| With every sync switch off a `library_sync` request is refused and says so; a website that does not know the sync routes is reported in plain words | `TestLibrarySyncNowRefusesWithEverySwitchOffAndSaysWhyOnError` |
| An offered directory carries `remote`, `host`, `provider`, `branch` and `defaultBranch` only when they have an identifier shape, read from the repository's files; a remote with credentials keeps none of them | `TestDirGitCarriesIdentifierFactsAndNoCredential` |
| A directory that is not a checkout, a local-path origin, a detached HEAD and an odd branch name add nothing; the scp form of a remote is read | `TestDirGitLeavesOutWhatIsNotAForgeCheckout` |
| A worker profile and a crew in the advertisement carry the hash of the document the library would store, built from the same bytes the automatic sync hashes, and none while `sync.profiles` is off or for a built-in | `TestInventoryCarriesTheHashOfAStoredProfileAndCrew`, `TestInventoryHashFollowsTheStoredBytes`, `TestInventoryHashIsOmittedWithProfileSyncOff`, `TestInventoryRendersNoProfileWithProfileSyncOff` |
| An installed library profile reports the library's hash for the bytes it installed while it is unedited, and the hash of what is there after an edit; the sync asks the server with the same hash; the render of a console-written agent is not the library's bytes | `TestARenderOfAConsoleAgentIsNotTheBytesTheLibraryHolds`, `TestAnInstalledAgentReportsTheLibraryHashUntilItIsEdited`, `TestSyncAsksWithTheLibraryHashForAnUneditedInstall`, `TestNoRecordIsKeptWhenTheRenderIsTheLibraryBytes` |
| A fixed profile and crew render to the golden bytes and digests that vdb-site holds as the same literals | `TestGoldenProfileRenderAndHash`, `TestGoldenCrewRenderAndHash` |
| A web command expands the host's own installed file with its arguments and runs it as a turn; the project layer wins, an unknown or malformed name, `sync.commands` off, oversized arguments and a mixed command are refused, and a web prompt that starts with `/` stays plain text | `TestWebCommandExpandsTheHostsOwnFile`, `TestWebCommandProjectLayerWinsAndIsReadAtInvocation`, `TestWebCommandRefusals`, `TestWebPromptStartingWithASlashIsStillPlainText` |
| The advertisement lists commands by name, description and argument hint only, never a template, and changes the catalogue hash when a command is added or `sync.commands` goes off | `TestInventoryAdvertisesCommandsWithoutTemplates`, `TestSlashCommandWireForm` |
| The knowledge catalogue carries each document's address, size, SHA-256, labels and topics, never text or a source path, and an unchanged index file is not loaded again | `TestKnowledgeCatalogueCarriesFactsAndNoText`, `TestKnowledgeDocsKeepOnlyHarnessShapes` |
| A plan turn is offered to the web as a `plan_review` ask with the plan text and the choices a remote session can honour; approving runs the plan on the full surface in agent mode, refining sends the notes to the planner in plan mode, staying runs nothing; a wrong ask, a fork, empty notes, an unknown choice or another kind is refused and leaves the review open; without ask only the path is recorded | `TestPlanTurnOffersTheReviewToTheWeb`, `TestApprovingThePlanExecutesItOnTheFullSurface`, `TestRefiningThePlanSendsTheNotesBackToThePlanner`, `TestLeavingThePlanRunsNothing`, `TestPlanReviewRefusesWhatDoesNotFit`, `TestPlanTurnWithoutAsksRecordsThePath`, `TestPlainRemoteSessionOffersAndExecutesThePlan`, `TestApprovingThePlanOnAnotherModel`, `TestPlainRemoteSessionOffersNoModels`, `TestParsePlanAnswer` |

## Files

- `~/.vulnesis/belai/schedules.json`: the host's schedules and the sync cursor.
- `~/.vulnesis/belai/rc/rc.json`: the running daemon's record (pid, sessions,
  directories). `belai rc --status`, `--stop` and the TUI footer read it. The
  footer shows `● rc N` while the daemon runs.
- `~/.vulnesis/belai/rc/rc.log`: the daemon's log when detached.
- `~/.vulnesis/belai/rc/sessions/<id>.log`: each session's stderr.
- `~/.vulnesis/belai/profiles/files/<profile id>/`: the files a library install
  wrote for an agent (`rel/`, `home/` and `abs/` hold the three forms of listed
  path).
- `~/.vulnesis/belai/profiles/crews/<name>.json`: a user crew.
- `~/.vulnesis/belai/skills/<name>/SKILL.md`, `~/.vulnesis/belai/prompts/`,
  `~/.vulnesis/belai/processes/` and `~/.vulnesis/belai/library/prompts.json`: what an item install writes (see
  [library-items.md](library-items.md)).

## Server side

- **API:** `vdb-site` `api/internal/handler/belai_rc.go`.
  - Host: the host upsert carries the `rc` block, `POST /hosts/{id}/rc/heartbeat`,
    `POST /hosts/{id}/rc/offline`, the long-poll `GET /hosts/{id}/dispatch`,
    `POST /dispatches/{id}/ack` and `POST /hosts/{id}/attention` (a request for
    a person, `belai_host_attention.go`).
  - Browser: `GET /hosts`, `POST /hosts/{id}/dispatches`,
    `GET|DELETE /dispatches/{id}`, `POST /sessions/{id}/stop` and
    `POST /attention/{id}/decide`.
  - Schedules (`belai_schedules.go`): the host pulls with
    `GET /hosts/{id}/schedules?since=` and pushes with `PUT /hosts/{id}/schedules`;
    the page uses `GET|POST /hosts/{id}/schedules`,
    `PATCH|DELETE /hosts/{id}/schedules/{sid}` and `GET /schedules` (every host).
  - Library (`belai_library.go`): the host answers a backup with
    `POST /hosts/{id}/library/backups` and an install with
    `GET /hosts/{id}/library/profiles/{profile}/versions/{version}?dispatch=`.
    The page lists, saves and rewinds under `/library/profiles` and checks a
    display name with `/library/names/check`. A version is one write-once S3
    object under `belai/{tenant}/agents/{profile}/{YYYYMMDDHHMM}.md`, indexed in
    Postgres; a rewind saves an old version as the new latest one.
  - Files (`belai_library_files.go`): `PUT|GET /library/files/{sha256}` for the
    page; a host uploads with `PUT /hosts/{id}/library/files/{sha256}` while a
    `profile_backup` is delivered to it and reads with the same route while a
    `profile_install` or `crew_install` names a version that carries the file.
    A file is one write-once object under
    `belai/{tenant}/agent-files/{sha256}`, shared by every version that holds the
    same bytes; a version lists its files in `BelaiAgentProfileFile`.
  - Crews (`belai_crews.go`): the same shape under `/library/crews`, a host
    answers with `POST /hosts/{id}/library/crew-backups` and
    `GET /hosts/{id}/library/crews/{crew}/versions/{version}?dispatch=`; a version
    is `belai/{tenant}/crews/{crew}/{YYYYMMDDHHMM}.json`.
  - Automatic sync (`belai_library_sync.go`): `POST /hosts/{id}/library/sync`
    answers push, current, diverged or skip per item, and
    `PUT /hosts/{id}/library/sync/profiles|crews/{id}` takes a push the server
    decides on again. `BelaiHostLibrarySync` remembers the version each host last
    held.
  - Items (`belai_library_items*.go`): the same shape under `/library/items/{kind}`,
    a host answers with `POST /hosts/{id}/library/item-backups` and
    `GET /hosts/{id}/library/items/{kind}/{item}/versions/{version}?dispatch=`, and
    the automatic sync carries `items` in `POST /hosts/{id}/library/sync` and a
    push on `PUT /hosts/{id}/library/sync/items`. The host's advertisement carries
    `rc.items`. See [library-items.md](library-items.md#server-side).
  - Scan and import (`belai_library_scan.go`): a host answers `library_scan` with
    `POST /hosts/{id}/library/scans` and `library_import` with
    `POST /hosts/{id}/library/imports`; the page reads a report with
    `GET /library/scans/{dispatch}`.
- **Schema:** `BelaiDispatch`, the `rc*` columns on `BelaiHost` and
  `BelaiSession.dispatchUuid` (saas migration
  `20260930000001_add_belai_remote_control`); `rcWorkers`, `rcProfiles`,
  `rcMaxWorkers` and `BelaiDispatch.spec` (saas migration
  `20261001000001_belai_fleet_coordination`); `BelaiSchedule` (saas migration
  `20261004000001_add_belai_schedules`); `BelaiAgentProfile` and
  `BelaiAgentProfileVersion` (saas migration
  `20261004000002_add_belai_agent_library`); `BelaiAgentFileBlob`,
  `BelaiAgentProfileFile`, `BelaiCrew`, `BelaiCrewVersion` and
  `BelaiHostLibrarySync` (saas migration
  `20261005000001_add_belai_agent_files_and_crews`); `BelaiHostAttention` and
  `CLIAuthCode.boundOrgUuid` (saas migration
  `20261202000001_add_belai_host_attention`).
- **Inbox scope:** each Belai polls its inbox for its own session only, so a
  TUI on the same machine never takes an rc session's prompts. A poll without
  a session (an older Belai) never claims a prompt for an rc session.

## A2A and memory

`belai rc` replicates the host's shared memory ([repo memory](a2a.md#repo-memory))
while it runs, and its heartbeat's answer carries the organisation's A2A
blackout, which it records for every relay on the host ([A2A messaging](a2a.md#a2a-blackout)).
