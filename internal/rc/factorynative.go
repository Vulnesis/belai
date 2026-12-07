package rc

import (
	"context"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/vulnesis/belai/internal/agentstore"
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/harnessdetect"
	"github.com/vulnesis/belai/internal/harnessrun"
	"github.com/vulnesis/belai/internal/nativelive"
	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/sanitize"
)

// Native session adoption (keleustes docs/gaps/harnesses.md G3): the daemon
// lists every past session third-party harnesses keep on this host
// (agentstore.ListSessions), says which are still written by a running
// harness (nativelive) and sends the list to Keleustes as NativeSessions
// frames: the whole list on each connection, then changes. A row is metadata
// only: harness, id, format, directory, a cleaned title, counts, liveness and
// what may be done with it. The store's path stays on the host; the row's key
// (nativelive.Key) stands in for it, and a dispatch names the session by key.

// nativeScanEvery is how often the list is rebuilt (also on SIGHUP).
const nativeScanEvery = 2 * time.Minute

// nativeEntry is one listed session and what only this host knows of it.
type nativeEntry struct {
	pb     *nodev1.NativeSession
	path   string
	format agentstore.Format
}

// nativeIndex is the current list and the one Keleustes last took.
type nativeIndex struct {
	mu      sync.Mutex
	byKey   map[string]nativeEntry
	sent    map[string]*nodev1.NativeSession
	scanned int64
	reg     *agentstore.Registry
	changed chan struct{}
}

// natives is the daemon's native session index.
func (d *Daemon) natives() *nativeIndex {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.native == nil {
		d.native = &nativeIndex{byKey: map[string]nativeEntry{}, changed: make(chan struct{}, 1)}
	}
	return d.native
}

// replace installs a new list and reports whether it differs.
func (n *nativeIndex) replace(entries []nativeEntry, at int64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	next := make(map[string]nativeEntry, len(entries))
	for _, e := range entries {
		next[e.pb.GetKey()] = e
	}
	changed := len(next) != len(n.byKey)
	for k, e := range next {
		if old, ok := n.byKey[k]; !ok || !proto.Equal(old.pb, e.pb) {
			changed = true
			break
		}
	}
	n.byKey, n.scanned = next, at
	if changed {
		select {
		case n.changed <- struct{}{}:
		default:
		}
	}
	return changed
}

// lookup finds a listed session by key.
func (n *nativeIndex) lookup(key string) (nativeEntry, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.byKey[key]
	return e, ok
}

// find finds a listed session by harness and native id.
func (n *nativeIndex) find(harnessID, nativeID string) (nativeEntry, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, e := range n.byKey {
		if e.pb.GetHarness() == harnessID && e.pb.GetNativeId() == nativeID {
			return e, true
		}
	}
	return nativeEntry{}, false
}

// frame is the next NativeSessions frame: the whole list, or the changes
// since the last committed frame (nil when there are none). commit records
// the frame as sent.
func (n *nativeIndex) frame(full bool) (*nodev1.NativeSessions, func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	snap := make(map[string]*nodev1.NativeSession, len(n.byKey))
	for k, e := range n.byKey {
		snap[k] = e.pb
	}
	f := &nodev1.NativeSessions{Full: full, ScannedAtMs: n.scanned}
	for k, pb := range snap {
		if old, ok := n.sent[k]; full || !ok || !proto.Equal(old, pb) {
			f.Upsert = append(f.Upsert, pb)
		}
	}
	if !full {
		for k := range n.sent {
			if _, ok := snap[k]; !ok {
				f.Removed = append(f.Removed, k)
			}
		}
		if len(f.Upsert) == 0 && len(f.Removed) == 0 {
			return nil, nil
		}
	}
	return f, func() {
		n.mu.Lock()
		n.sent = snap
		n.mu.Unlock()
	}
}

// nativeRoots are the roots the scan reads (the real home and /proc unless
// a test sets Options.NativeRoots).
func (d *Daemon) nativeRoots() nativelive.Roots {
	r := d.o.NativeRoots
	if r.Home == "" {
		r.Home, _ = os.UserHomeDir()
	}
	return r
}

// scanNative lists the host's native sessions now.
func (d *Daemon) scanNative(ctx context.Context) []nativeEntry {
	roots := d.nativeRoots()
	idx := d.natives()
	idx.mu.Lock()
	if idx.reg == nil {
		idx.reg = agentstore.New(roots.Home, "")
	}
	reg := idx.reg
	idx.mu.Unlock()
	dirs := d.dirs()
	var paths []string
	for _, dir := range dirs {
		paths = append(paths, dir.Path)
	}
	srcs, err := reg.ListSessions(ctx, agentstore.ListQuery{Dirs: paths})
	if err != nil {
		return nil
	}
	var cands []nativelive.Candidate
	var keep []agentstore.Source
	for _, s := range srcs {
		h := agentstore.HarnessID(s.Agent)
		if h == "" || s.SessionID == "" {
			continue
		}
		keep = append(keep, s)
		cands = append(cands, nativelive.Candidate{Harness: h, NativeID: s.SessionID, Path: s.Path, Cwd: s.Project,
			ModTime: s.ModTime, Shared: s.Format == agentstore.FormatSQLiteGoose || s.Format == agentstore.FormatSQLiteOpenCode})
	}
	states := nativelive.Detect(roots, cands)
	out := make([]nativeEntry, 0, len(keep))
	for i, s := range keep {
		out = append(out, nativeEntry{pb: nativeSessionPB(s, states[i], dirs, harnessdetect.Default), path: s.Path, format: s.Format})
	}
	return out
}

// nativeSessionPB is a listed session's row: what Keleustes may offer for it
// and, when an action is not offered, why.
func nativeSessionPB(s agentstore.Source, st nativelive.State, dirs []Dir, cat *harnessdetect.Catalog) *nodev1.NativeSession {
	h := agentstore.HarnessID(s.Agent)
	_, offered := Allowed(dirs, s.Project)
	parsed := agentstore.Parsed(s.Format)
	resumable, resumeWhy := false, ""
	switch {
	case !harnessrun.Supported || runtime.GOOS == "windows":
		resumeWhy = "this host cannot run harness sessions"
	case !parsed:
		resumeWhy = "belai does not read this harness's session store"
	case !harness.NativeIDShape.MatchString(s.SessionID):
		resumeWhy = "the session's id cannot be passed to its harness"
	default:
		if hd, ok := cat.Get(h); !ok || !hd.Launchable() {
			resumeWhy = "the harness is not installed and working on this host"
		} else if !hd.Resume {
			resumeWhy = hd.Name + " cannot resume a session from belai"
		} else {
			resumable = true
		}
	}
	teleportable, teleWhy := nativeport.Teleportable(string(s.Format))
	if st.Live == nativelive.Live { // an uncertain one moves with the owner's confirmation
		teleportable = false
	}
	refusal := ""
	switch {
	case st.Live == nativelive.Live:
		refusal = "the session is still running; follow it read-only instead"
	case st.Live == nativelive.Uncertain:
		refusal = "the session may still be running (it changed in the last minute, or its harness runs in that directory); continuing it needs the owner's confirmation"
	case !offered:
		refusal = "this host does not offer the directory the session ran in"
	case !resumable:
		refusal = resumeWhy
	case teleWhy != "":
		refusal = "it cannot be teleported: " + teleWhy
	}
	return &nodev1.NativeSession{Harness: h, NativeId: sanitize.Ident(s.SessionID, 64), Format: string(s.Format),
		Cwd: sanitize.Line(s.Project, 1024), Title: sanitize.Line(s.Title, agentstore.MaxTitle), ModifiedMs: s.ModTime.UnixMilli(),
		SizeBytes: max(s.Size, 0), Turns: clampUint32(s.Turns), Live: st.Live, LivePid: clampInt32(st.PID),
		Resumable: resumable, Teleportable: teleportable, CwdOffered: offered, Refusal: sanitize.Line(refusal, 200),
		Key: nativelive.Key(h, s.SessionID, s.Path)}
}

// clampInt32 and clampUint32 narrow a count or pid to the proto's width:
// negative is 0, too large is the type's maximum.
func clampInt32(v int) int32 {
	if v <= 0 {
		return 0
	}
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(v)
}

func clampUint32(v int) uint32 {
	if v <= 0 {
		return 0
	}
	if uint64(v) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(v)
}

// watchNative keeps the native list current: at start, every two minutes
// and on SIGHUP, calling changed after a scan that changed it.
func (d *Daemon) watchNative(ctx context.Context, changed func()) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP)
	defer signal.Stop(sig)
	t := time.NewTicker(nativeScanEvery)
	defer t.Stop()
	for {
		entries := d.scanNative(ctx)
		if ctx.Err() != nil {
			return
		}
		if d.natives().replace(entries, time.Now().UnixMilli()) && changed != nil {
			changed()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-sig:
		}
	}
}

// sqlite3Bin is the sqlite3 binary the SQLite dialects use ("" when absent).
func sqlite3Bin() string {
	p, _ := exec.LookPath("sqlite3")
	return p
}
