# State directories

Belai keeps its state in `~/.vulnesis/belai/` and a project's state in
`<project>/.vulnesis/`. These are the only directories it reads. The
`.vulnetix` names from before the Vulnesis rename are not read at all, not
even as a fallback.

## Migration from `.vulnetix`

Every start runs `internal/dirmigrate` before anything else reads state:

| What | Moves to | When |
| --- | --- | --- |
| `~/.vulnetix/` (belai's state is `~/.vulnetix/belai/`) | `~/.vulnesis/` | once per host, key `vulnetix-to-vulnesis-home` |
| `<user cache>/vulnetix/` (the Vulnesis CLI's caches) | `<user cache>/vulnesis/` | with the home move |
| `<project>/.vulnetix/` for the working directory and its git work tree root | `<project>/.vulnesis/` | once per project, key `vulnetix-to-vulnesis-project:<absolute path>` |

Each finished migration is written to `migrations` in the global settings
file (`~/.vulnesis/belai/settings.json`, or under `BELAI_HOME`):

```json
"migrations": {
  "vulnetix-to-vulnesis-home": {
    "version": "v0.3.0-rc.1",
    "date": "2026-12-06T10:00:00Z",
    "from": "/home/me/.vulnetix",
    "to": "/home/me/.vulnesis"
  }
}
```

A key that is present means that migration never runs again on this host,
even if a `.vulnetix` directory turns up later (for example from checking out
an old branch). Delete the key to run it again.

The home key is also written to `~/.vulnesis/config.json`, the host file the
Vulnesis CLI (`vulnesis`) records its runs in. Whichever tool starts first moves the home
directory, and the other then finds nothing left to move and only records the
key.

## Rules

- **Nothing newer is overwritten.** When the destination does not exist the
  directory is renamed in one step. When it does, entries are merged one by
  one: an entry only one side has is moved, directories are merged
  recursively, and for a file present on both sides the newer one (by
  modification time) stays at the live path. The older copy is kept under
  `<destination>/.migration-conflicts/<UTC timestamp>/` at the same relative
  path, and the record's `conflicts` names that directory.
- **One record for both tools.** The home key is also written to the host file
  `~/.vulnesis/config.json`, and a key in either the tool's own file or the
  host file means done for both tools. Without this, upgrading one tool while
  an older version of the other kept running (and recreated a small
  `~/.vulnetix`) let the second tool merge that newer, near-empty skeleton
  over the moved data, which put append-only histories such as
  `belai/memory/*.jsonl` into `.migration-conflicts` (2026-12-06). A
  `~/.vulnetix` that reappears after the migration is left alone and not read.
- **Never under `go test`.** A test binary that reaches a start does nothing
  to the real home; tests pass `Home` explicitly.
- **A failure is not recorded.** Belai prints a warning and starts anyway, and
  the next start tries again. Entries already moved stay moved.
- **One migrator at a time.** A lock file, `~/.vulnesis.migrate.lock`, stops
  two starts (belai and the CLI, or several fleet workers) from merging at
  once. A start that finds the lock skips the migration. A lock older than 10
  minutes is treated as left behind by a crash and taken over.
- **Root never migrates another user's home.** Run as root in a home another
  user owns (`sudo -E` keeps `HOME`), the migration is skipped, because it
  would leave files that user cannot write. Their own next run does it.
- **Across filesystems** a move is a copy that keeps modes and modification
  times, then a removal of the source.
- **Project directories are renamed, not committed.** A tracked `.vulnetix/`
  shows up as a rename in `git status`; commit it. Belai prints a line for
  every directory it moved.
