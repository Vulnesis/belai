package nativeconv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/proc"
	"github.com/vulnesis/belai/internal/sanitize"
)

// importTimeout bounds a harness's own import command.
const importTimeout = 2 * time.Minute

// Writable reports whether Place can make a session in a store format.
func Writable(format string) bool {
	switch format {
	case "jsonl-claude", "jsonl-codex", "jsonl-pi", "sqlite-goose", "sqlite-opencode":
		return true
	}
	return false
}

// Place writes the session into the store of the harness that keeps format and
// returns the id to resume. A JSONL store takes a new file; goose and opencode
// import it themselves, so belai never writes their databases for this. undo
// removes what was written.
func (n New) Place(ctx context.Context, format, home string, o nativeport.Options) (id string, undo func(context.Context) error, err error) {
	if o.LookPath == nil {
		o.LookPath = exec.LookPath
	}
	switch format {
	case "sqlite-opencode":
		id, data, err := n.OpenCode()
		if err != nil {
			return "", nil, err
		}
		out, err := n.own(ctx, o, "opencode", id+".json", data, "session", "import", "--standalone", "--directory", n.Cwd)
		if err != nil {
			return "", nil, err
		}
		if !strings.Contains(out, id) {
			return "", nil, errors.New("opencode did not say it imported the session")
		}
		return id, func(ctx context.Context) error {
			return n.remove(ctx, o, "opencode", "session", "delete", "--standalone", id)
		}, nil
	case "sqlite-goose":
		// goose reads pi's format; the id is its own.
		p, err := n.pi()
		if err != nil {
			return "", nil, err
		}
		out, err := n.own(ctx, o, "goose", p.Files[0].Name, p.Files[0].Data, "session", "import")
		if err != nil {
			return "", nil, err
		}
		m := gooseImported.FindStringSubmatch(out)
		if m == nil {
			return "", nil, errors.New("goose did not say which session it imported")
		}
		db := filepath.Join(home, ".local/share/goose/sessions/sessions.db")
		return m[1], func(ctx context.Context) error {
			d, err := nativeport.PlanDelete(ctx, format, nativeport.Source{Harness: "goose", NativeID: m[1], Path: db, Cwd: n.Cwd}, o)
			if err == nil {
				_, err = d.Run(ctx)
			}
			return err
		}, nil
	}
	p, err := n.Write(format)
	if err != nil {
		return "", nil, err
	}
	d, err := nativeport.For(format)
	if err != nil {
		return "", nil, err
	}
	res, err := d.Import(ctx, p, nativeport.Target{Home: home, Cwd: n.Cwd}, o)
	if err != nil {
		return "", nil, err
	}
	return res.NativeID, func(context.Context) error { return os.Remove(res.Path) }, nil
}

// gooseImported is the line goose prints after "Session imported:".
var gooseImported = regexp.MustCompile(`(?m)^(\d{8}_\d+)\b`)

// own runs a harness's own import of data, from a private file that is removed
// after it, and returns what it printed.
func (n New) own(ctx context.Context, o nativeport.Options, prog, name string, data []byte, args ...string) (string, error) {
	bin, err := o.LookPath(prog)
	if err != nil {
		return "", fmt.Errorf("%s is not on PATH on this host, and only it can import a session", prog)
	}
	dir, err := os.MkdirTemp("", "belai-migrate-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	out, err := n.run(ctx, bin, append(args, path)...)
	if err != nil {
		return "", fmt.Errorf("%s could not import the session: %s", prog, sanitize.Line(out+" "+err.Error(), 200))
	}
	return out, nil
}

func (n New) remove(ctx context.Context, o nativeport.Options, prog string, args ...string) error {
	bin, err := o.LookPath(prog)
	if err != nil {
		return err
	}
	_, err = n.run(ctx, bin, args...)
	return err
}

func (n New) run(ctx context.Context, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, importTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...) // nosec GOSEC-G204 -- resolved harness CLI with an argv built here, no shell
	cmd.Dir = n.Cwd
	cmd.Env = proc.ScrubbedEnv()
	out, err := cmd.CombinedOutput()
	return string(out), err
}
