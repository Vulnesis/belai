package rc

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/nativelive"
	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/session"
)

// rescanNative lists the native sessions now, outside the two-minute timer.
func (d *Daemon) rescanNative(ctx context.Context) (int, error) {
	if !d.nativeOn() {
		return 0, errors.New("this host does not list native sessions")
	}
	entries := d.scanNative(ctx)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.natives().replace(entries, time.Now().UnixMilli())
	return len(entries), nil
}

// planDelete finds what a session keeps on this host: the native session
// nativeKey names, belai's own record of sessionID, or both. The scan is made
// now, so a session that started running since it was listed is refused.
func (d *Daemon) planDelete(ctx context.Context, nativeKey, sessionID string, confirmed bool) ([]nativeport.Deletion, string) {
	var out []nativeport.Deletion
	if nativeKey != "" {
		if _, err := d.rescanNative(ctx); err != nil {
			return nil, sanitize.Line(err.Error(), 200)
		}
		e, ok := d.natives().lookup(nativeKey)
		if !ok {
			return nil, "that native session is not on this host"
		}
		switch e.pb.GetLive() {
		case nativelive.Idle:
		case nativelive.Uncertain:
			if !confirmed {
				return nil, "that session may still be running; deleting it needs the owner's confirmation"
			}
		default:
			return nil, "that session is still running; stop it first"
		}
		del, err := nativeport.PlanDelete(ctx, string(e.format), nativeport.Source{Harness: e.pb.GetHarness(), NativeID: e.pb.GetNativeId(),
			Path: e.path, Cwd: e.pb.GetCwd()}, nativeport.Options{SQLite: sqlite3Bin()})
		if err != nil {
			return nil, sanitize.Line(err.Error(), 200)
		}
		out = append(out, del)
	}
	if sessionID != "" {
		if !session.ValidID(sessionID) {
			return nil, "that is not a belai session id"
		}
		if d.isRunning(sessionID) {
			return nil, "that session is still running; stop it first"
		}
		del, err := d.ownRecord(sessionID)
		if err != nil {
			return nil, sanitize.Line(err.Error(), 200)
		}
		if len(del) == 0 && nativeKey == "" {
			return nil, "that session is not on this host"
		}
		out = append(out, del...)
	}
	return out, ""
}

// ownRecord is what belai keeps of a session: its harness ledger, its log
// and its transcript, the transcript last.
func (d *Daemon) ownRecord(sid string) ([]nativeport.Deletion, error) {
	var out []nativeport.Deletion
	add := func(root, rel string) error {
		o, err := nativeport.OwnedUnder(root, rel)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if len(o.Items) > 0 {
			out = append(out, nativeport.Deletion{Owned: o})
		}
		return nil
	}
	home, err := config.GlobalDir()
	if err != nil {
		return nil, err
	}
	if err := add(home, filepath.Join("harness", "ledgers", sid+".jsonl")); err != nil {
		return nil, err
	}
	if log := d.sessionLog(sid); log != "" {
		if err := add(filepath.Dir(log), filepath.Base(log)); err != nil {
			return nil, err
		}
	}
	store := d.o.Sessions
	if store == nil {
		if store, err = session.NewStore(); err != nil {
			return nil, err
		}
	}
	paths, err := filepath.Glob(filepath.Join(store.Root, "*", sid+".jsonl"))
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		rel, err := filepath.Rel(store.Root, p)
		if err != nil {
			return nil, err
		}
		if err := add(store.Root, rel); err != nil {
			return nil, err
		}
	}
	return out, nil
}
