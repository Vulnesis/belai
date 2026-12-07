package hostmgmt

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/sanitize"
)

// session_delete removes one session from this host for good: a third-party
// harness's own files (native_key), belai's record of it (session_id), or
// both. Keleustes names the session, never a path; the host finds the files
// with a scan made for the plan, which also says whether the session still
// runs. The plan is made again when the action runs, and it must be the one
// the owner confirmed.

// SessionRef names the session to delete.
type SessionRef struct {
	NativeKey, SessionID string
	// ConfirmUncertain: the owner says a session that may still run has ended.
	ConfirmUncertain bool
}

// SessionDeletion is what the daemon found to delete.
type SessionDeletion struct{ Parts []nativeport.Deletion }

var nativeKeyRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func pNativeKey(_ *call, v string) (string, error) {
	if !nativeKeyRE.MatchString(v) {
		return "", errors.New("not a native session key")
	}
	return v, nil
}

func planSessionDelete(ctx context.Context, c *call) (*Plan, string) {
	if c.m.o.Hooks.PlanSessionDelete == nil {
		return nil, "this daemon cannot delete sessions"
	}
	if c.p["native_key"] == "" && c.p["session_id"] == "" {
		return nil, "session_delete names a session (native_key or session_id)"
	}
	del, why := c.m.o.Hooks.PlanSessionDelete(ctx, SessionRef{NativeKey: c.p["native_key"], SessionID: c.p["session_id"],
		ConfirmUncertain: c.p["confirm"] == "uncertain"})
	if why != "" {
		return nil, why
	}
	pl := &Plan{Params: map[string]string{}}
	for _, k := range []string{"native_key", "session_id"} {
		if c.p[k] != "" {
			pl.Params[k] = c.p[k]
		}
	}
	for _, d := range del.Parts {
		for _, it := range d.Owned.Items {
			f := FileState{Path: filepath.Join(d.Owned.Root, it.Rel), SHA256: it.SHA256, Size: it.Size}
			if it.Dir {
				f.Files = it.Files
			}
			pl.Files = append(pl.Files, f)
		}
		if len(d.Argv) > 0 {
			pl.Steps = append(pl.Steps, Step{Argv: d.Argv})
		}
		if d.Rows > 0 {
			pl.Files = append(pl.Files, FileState{Path: "database rows", SHA256: d.RowsSHA256, Files: d.Rows})
		}
		pl.Notes = append(pl.Notes, d.Notes...)
	}
	pl.remove = func(ctx context.Context) (int64, error) {
		var freed int64
		for _, d := range del.Parts {
			n, err := d.Run(ctx)
			freed += n
			if err != nil {
				return freed, err
			}
		}
		return freed, nil
	}
	return pl, ""
}

func runSessionDelete(ctx context.Context, c *call, pl *Plan) result {
	freed, err := pl.remove(ctx)
	if c.m.o.Hooks.RescanNative != nil {
		_, _ = c.m.o.Hooks.RescanNative(ctx)
	}
	if err != nil {
		// An error may name a path: the person sees it home-relative.
		return failed(sanitize.Line(strings.ReplaceAll(err.Error(), c.m.o.UserHome, "~"), 300))
	}
	return done(resultJSON(map[string]any{"deleted": true, "bytes_freed": freed}))
}

func runNativeRescan(ctx context.Context, c *call, _ *Plan) result {
	if c.m.o.Hooks.RescanNative == nil {
		return failed("this daemon does not list native sessions")
	}
	n, err := c.m.o.Hooks.RescanNative(ctx)
	if err != nil {
		return failed(sanitize.Line(err.Error(), 200))
	}
	return done(resultJSON(map[string]int{"sessions": n}))
}
