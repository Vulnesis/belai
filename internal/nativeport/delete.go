package nativeport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/agentstore"
	"github.com/vulnesis/belai/internal/proc"
	"github.com/vulnesis/belai/internal/sanitize"
)

// Deletion is how one session is removed for good, worked out before
// anything is touched. Files a harness keeps per session are removed as files
// (Owned). Codex and opencode index their sessions in databases of their own,
// so their own delete command runs (Argv). goose's command asks on a
// terminal, so its rows are deleted in one transaction.
type Deletion struct {
	Owned Owned
	Argv  []string
	// Rows and RowsSHA256 are a database session's rows.
	Rows       int
	RowsSHA256 string
	Notes      []string

	run func(ctx context.Context) (int64, error)
}

// Run deletes the session. It refuses with ErrOwnedChanged when what is there
// is no longer what was planned.
func (d Deletion) Run(ctx context.Context) (int64, error) {
	if d.run != nil {
		return d.run(ctx)
	}
	return d.Owned.Remove()
}

const deleteTimeout = time.Minute

// PlanDelete works out how to delete s, or why belai does not.
func PlanDelete(ctx context.Context, format string, s Source, o Options) (Deletion, error) {
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	switch format {
	case "jsonl-claude", "jsonl-pi":
		owned, err := FilesOf(format, s)
		return Deletion{Owned: owned, Notes: owned.Notes}, err
	case "jsonl-codex":
		return planCodexDelete(s, o)
	case "sqlite-goose", "sqlite-opencode":
		return planRowsDelete(ctx, format, s, o)
	}
	return Deletion{}, errors.New("belai does not know how to delete this harness's sessions")
}

func planCodexDelete(s Source, o Options) (Deletion, error) {
	path := filepath.Clean(s.Path)
	m := codexName.FindStringSubmatch(filepath.Base(path))
	if m == nil || m[4] != s.NativeID || !uuidID.MatchString(s.NativeID) {
		return Deletion{}, errors.New("the Codex rollout is not named after its session")
	}
	// <root>/sessions/YYYY/MM/DD/<rollout>
	sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path))))
	root := filepath.Dir(sessions)
	if filepath.Base(sessions) != "sessions" {
		return Deletion{}, errors.New("the Codex rollout is not in a Codex sessions directory")
	}
	bin, err := o.LookPath("codex")
	if err != nil {
		return Deletion{}, errors.New("codex is not on PATH on this host, and only it can delete its sessions")
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return Deletion{}, err
	}
	owned, err := Owned{Root: root}.collect([]string{rel})
	if err != nil {
		return Deletion{}, err
	}
	d := Deletion{Owned: owned, Argv: []string{bin, "delete", "--force", s.NativeID},
		Notes: []string{"prompts typed in this session stay in Codex's shared history.jsonl"}}
	d.run = func(ctx context.Context) (int64, error) {
		if now, err := (Owned{Root: root}).collect([]string{rel}); err != nil || now.Items[0] != owned.Items[0] {
			return 0, ErrOwnedChanged
		}
		if err := runOwn(ctx, d.Argv, root, "CODEX_HOME="+root); err != nil {
			return 0, err
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return 0, errors.New("codex reported success but the session is still there")
		}
		return owned.Items[0].Size, nil
	}
	return d, nil
}

// runOwn runs a harness's own delete command with a fixed argv and no input.
func runOwn(ctx context.Context, argv []string, dir string, env ...string) error {
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // nosec GOSEC-G204 -- runs the harness's own delete argv or sqlite3 with hex-literal values
	cmd.Dir = dir
	cmd.Env = append(proc.ScrubbedEnv(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s could not delete the session: %s", filepath.Base(argv[0]), sanitize.Line(string(out), 200))
	}
	return nil
}

func planRowsDelete(ctx context.Context, format string, s Source, o Options) (Deletion, error) {
	if !filepath.IsAbs(s.Cwd) {
		// Export wants the directory to rebase; a delete does not use it.
		s.Cwd = string(filepath.Separator)
	}
	read := func(ctx context.Context) (Deletion, int64, error) {
		p, err := dialects[format].Export(ctx, s, o)
		if err != nil {
			return Deletion{}, 0, err
		}
		d, size := Deletion{RowsSHA256: p.rowsSum()}, int64(0)
		for _, t := range p.Tables {
			if t.Name == "project" { // shared by the project's other sessions
				continue
			}
			d.Rows += len(t.Rows)
			for _, r := range t.Rows {
				for _, v := range r {
					size += int64(len(v))
				}
			}
		}
		return d, size, nil
	}
	d, size, err := read(ctx)
	if err != nil {
		return Deletion{}, err
	}
	table := "sessions"
	remove := func(ctx context.Context) error {
		have, err := tables(ctx, o.SQLite, s.Path)
		if err != nil {
			return err
		}
		_, err = run(ctx, o.SQLite, gooseDelete(s.NativeID, have["threads"] && have["thread_messages"]), s.Path)
		return err
	}
	if format == "sqlite-opencode" {
		// opencode's command works on its own database only, found through
		// XDG_DATA_HOME: <data>/opencode/opencode.db.
		dir := filepath.Dir(filepath.Clean(s.Path))
		if filepath.Base(dir) != "opencode" {
			return Deletion{}, errors.New("that session is in an older opencode database, which opencode no longer manages")
		}
		bin, err := o.LookPath("opencode")
		if err != nil {
			return Deletion{}, errors.New("opencode is not on PATH on this host, and only it can delete its sessions")
		}
		table = "session"
		if v2, err := agentstore.OpenCode2(ctx, o.SQLite, s.Path); err != nil {
			return Deletion{}, err
		} else if v2 {
			table = "session_v2"
		}
		kids, err := agentstore.SQLiteJSON(ctx, o.SQLite, s.Path, "SELECT id FROM "+quoteIdent(table)+" WHERE parent_id = "+quoteLiteral(s.NativeID)+";") // nosec GOSEC-G202 -- sqlite3 script: values are hex literals and identifiers are quoted
		if err != nil {
			return Deletion{}, err
		}
		if len(kids) > 0 {
			d.Notes = append(d.Notes, fmt.Sprintf("opencode also deletes the %d child sessions it started", len(kids)))
		}
		// --standalone: without it opencode starts a background service and
		// leaves it running.
		d.Argv = []string{bin, "session", "delete", "--standalone", s.NativeID}
		remove = func(ctx context.Context) error {
			return runOwn(ctx, d.Argv, dir, "XDG_DATA_HOME="+filepath.Dir(dir))
		}
	}
	d.run = func(ctx context.Context) (int64, error) {
		now, _, err := read(ctx)
		if err != nil {
			return 0, err
		}
		if now.RowsSHA256 != d.RowsSHA256 {
			return 0, ErrOwnedChanged
		}
		if err := remove(ctx); err != nil {
			return 0, err
		}
		left, err := agentstore.SQLiteJSON(ctx, o.SQLite, s.Path,
			"SELECT id FROM "+quoteIdent(table)+" WHERE id = "+quoteLiteral(s.NativeID)+";") // nosec GOSEC-G202 -- sqlite3 script: values are hex literals and identifiers are quoted
		if err != nil {
			return 0, err
		}
		if len(left) > 0 {
			return 0, errors.New("the harness's store still holds the session")
		}
		return size, nil
	}
	return d, nil
}

// gooseDelete deletes a goose session's rows, and its thread when no other
// session is on it (newer goose versions have no threads). Foreign keys are
// on: what goose ties to the session goes with it, and a row elsewhere that
// still needs it fails the whole transaction rather than being orphaned.
func gooseDelete(id string, threads bool) string {
	if !threads {
		return strings.Join([]string{".bail on", "PRAGMA foreign_keys = ON;", "BEGIN IMMEDIATE;",
			"DELETE FROM messages WHERE session_id = " + quoteLiteral(id) + ";", // nosec GOSEC-G202 -- sqlite3 script built here: values are hex literals and identifiers are quoted
			"DELETE FROM sessions WHERE id = " + quoteLiteral(id) + ";",         // nosec GOSEC-G202 -- sqlite3 script built here: values are hex literals and identifiers are quoted
			"COMMIT;", ""}, "\n")
	}
	return strings.Join([]string{".bail on", "PRAGMA foreign_keys = ON;", "BEGIN IMMEDIATE;",
		"CREATE TEMP TABLE gone AS SELECT thread_id AS id FROM sessions s WHERE s.id = " + quoteLiteral(id) + // nosec GOSEC-G202 -- sqlite3 script built here: values are hex literals and identifiers are quoted
			" AND thread_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM sessions x WHERE x.thread_id = s.thread_id AND x.id <> s.id);",
		"DELETE FROM messages WHERE session_id = " + quoteLiteral(id) + ";",                                              // nosec GOSEC-G202 -- sqlite3 script built here: values are hex literals and identifiers are quoted
		"DELETE FROM thread_messages WHERE session_id = " + quoteLiteral(id) + " OR thread_id IN (SELECT id FROM gone);", // nosec GOSEC-G202 -- sqlite3 script built here: values are hex literals and identifiers are quoted
		"DELETE FROM sessions WHERE id = " + quoteLiteral(id) + ";",                                                      // nosec GOSEC-G202 -- sqlite3 script built here: values are hex literals and identifiers are quoted
		"DELETE FROM threads WHERE id IN (SELECT id FROM gone);",
		"COMMIT;", ""}, "\n")
}
