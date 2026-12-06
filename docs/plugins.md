# Plugins

**Status:** alpha-20260926. Shipped in an early form; the manifest may still
change.

A plugin bundles skills, hooks, saved prompts and agent profiles, so they can
be shared and installed together from a git repository or a local directory.

- [Manifest](#manifest)
- [Installing](#installing)
- [How components load](#how-components-load)
- [Security model](#security-model)
- [Commands](#commands)
- [Limitations](#limitations)
- [Edge cases](#edge-cases)

## Manifest

A plugin has `belai-plugin.json` at its root:

```json
{
  "name": "go-team",
  "version": "1.2.0",
  "description": "Release skill, vet hook and review prompts for our Go services",
  "skills": ["skills"],
  "hooks": ["hooks"],
  "prompts": ["prompts"],
  "agents": ["agents"]
}
```

Top-level keys:

| Key | Required | Meaning |
| --- | --- | --- |
| `name` | yes | the plugin name, used as the namespace of its components |
| `version` | no | shown in listings and recorded at install |
| `description` | no | shown in the install listing |
| `skills`, `hooks`, `prompts`, `agents` | no | component directories, below |

Each component list names directories relative to the plugin root:

| Key | Directory holds |
| --- | --- |
| `skills` | `<name>/SKILL.md` [skills](skills.md) |
| `hooks` | `*.json` [hook files](hooks.md), with the commands they run (a plugin's hooks stay flat files; [bundles](hooks.md#hook-bundles) are not read from a plugin) |
| `prompts` | `*.md` prompts; the file name is the prompt name: lowercase letters, digits and hyphens, at most 64, not starting with a hyphen |
| `agents` | `*.json` [agent profiles](agent-profiles.md) |

`name` must be lowercase letters, digits and hyphens (at most 40, not starting
with a hyphen), and not `belai`, `user` or `builtin`. Any other manifest key fails validation. Every
component path must be a directory inside the plugin, after following
symlinks. Each component is checked with the validator Belai uses for your
own files, and one invalid component fails the whole plugin.

## Installing

```bash
belai plugin install https://github.com/example/go-team
belai plugin install https://github.com/example/go-team#v1.2.0
belai plugin install ./local/plugin
```

1. Belai fetches the plugin into a staging directory. A git source is cloned
   with a fixed command: no submodules, repository hooks disabled, the
   `file://` transport refused, no credential prompts, and the scrubbed
   environment. A `#ref` suffix checks out that tag, branch or commit. A local
   directory is copied without `.git`, symlinks or special files.
2. It validates the manifest and every component.
3. It prints everything the plugin would add, including each hook's event
   and the command it runs, and asks you to confirm. Without a terminal it
   installs only with `-yes`, and still prints the listing.
4. The plugin is stored at `~/.vulnesis/belai/plugins/<name>/`, and
   `plugins.json` beside it records the source and the commit it is pinned to
   (`local` for a directory copy).

`belai plugin disable <name>` stops loading a plugin's components without
removing it, and `belai plugin enable <name>` turns it back on.

`belai plugin update <name>` fetches the recorded source again (or a new one
given after the name), prints the new listing with a count of what the
installed version holds, and asks again before replacing it.

## How components load

Enabled plugins load next to your own files, namespaced by plugin name, so
they never shadow yours or Belai's:

| Component | Appears as |
| --- | --- |
| skill `release` | `go-team:release` in the skill list and the `Skill` tool |
| hook `vet` | `go-team:vet`, running from its own directory in the plugin |
| prompt `review.md` | `/prompt:go-team:review` in the slash popup |
| agent profile `reviewer` | `go-team:reviewer` in the agent strip and `/agent` |

Changes to plugins apply to sessions built afterwards; `/clear` starts one.

## Security model

- A plugin's hooks are executables. Install lists each one with its command,
  and each command must resolve inside the hook's directory in the plugin,
  exactly as your own hooks must resolve inside the hooks directory.
- Skill bodies and hook output from a plugin are classified like any other
  (`skill` and `hook` tool kinds).
- A plugin cannot add providers, credentials, MCP servers, settings or
  permission rules; the manifest has no key for them.
- Install and enable are yours alone. Plugins live in the global state
  directory, and nothing in a repository's settings can install, enable or
  propose one.
- Text shown at install (names, descriptions, commands) is stripped of
  control and bidi characters first.

## Commands

| CLI | TUI | Does |
| --- | --- | --- |
| `belai plugin list` | `/plugin` or `/plugin list` | installed plugins, version, state and commit |
| `belai plugin install [-yes] <url\|dir>` | | install after confirming |
| `belai plugin update [-yes] <name> [source]` | | fetch, show, confirm, replace |
| `belai plugin enable <name>` / `disable <name>` | `/plugin enable <name>` / `disable <name>` | stop or resume loading its components |
| `belai plugin remove <name>` | `/plugin remove <name>` | delete it |

Install and update run from the CLI only, because they need you to read the
listing before confirming.

## Limitations

- There is no plugin index or search; install from a URL or directory you
  trust.
- A repository cannot recommend plugins yet.

## Edge cases

- Installing a plugin whose name is already installed is refused; use
  `update`.
- An update whose source now names a different plugin is refused.
- An update keeps the plugin's enabled or disabled state.
- A disabled plugin keeps its files and registry entry; none of its
  components load.
- A plugin directory whose manifest no longer reads, or names a different
  plugin than its registry entry, is skipped at load.
- A prompt file whose name breaks the rule above, or which is larger than
  64 KiB (exactly 64 KiB is read), is skipped, and the rest of the plugin still
  loads.
- A component path that is missing, is a file rather than a directory, or
  leads outside the plugin (including through a symlink) fails the install.
