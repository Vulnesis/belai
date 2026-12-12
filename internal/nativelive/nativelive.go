// Package nativelive says whether a third-party harness's native session is
// still being written by a running harness (native session adoption,
// docs/harness-sessions.md): resuming or teleporting a session another
// process still writes would give it two writers, so the daemon offers only
// a read-only follow for a live one.
//
// Evidence, strongest first:
//
//   - Claude Code's own registry, ~/.claude/sessions/<pid>.json, names the
//     session each running claude holds; the pid counts only while its
//     /proc/<pid>/stat start time is the procStart the file recorded (a
//     reused pid is not the same process).
//   - A process holding the session's store open (/proc/<pid>/fd).
//   - A harness process whose working directory is the session's: its newest
//     session there is "uncertain" (the process may be on another one).
//   - Codex's session index or the store itself changed in the last minute:
//     "uncertain".
//
// Everything else is "idle". On a host with no /proc (macOS) only the Claude
// registry (by signal 0) and the modification times are read: best effort.
// Every root is injectable so tests run against a fake home and /proc.
package nativelive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/proc"
)

// States.
const (
	Live      = "live"
	Uncertain = "uncertain"
	Idle      = "idle"
)

// RecentWindow is how recently a changed store makes its session uncertain.
const RecentWindow = 60 * time.Second

// Roots are where Detect looks; zero values are the real ones.
type Roots struct {
	// Home holds ~/.claude/sessions and ~/.codex/session_index.jsonl.
	Home string
	// Proc is the proc filesystem ("/proc"); a missing one is read as
	// "no process evidence".
	Proc string
	// Now is the clock (time.Now).
	Now func() time.Time
	// Alive checks a pid where there is no /proc (proc.Alive).
	Alive func(pid int) bool
	// Bins maps a harness id onto the binary names its processes run as
	// (the registry's launch bins when nil).
	Bins map[string][]string
}

func (r Roots) withDefaults() Roots {
	if r.Home == "" {
		r.Home, _ = os.UserHomeDir()
	}
	if r.Proc == "" {
		r.Proc = "/proc"
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.Alive == nil {
		r.Alive = proc.Alive
	}
	return r
}

// Candidate is one native session to judge.
type Candidate struct {
	Harness  string
	NativeID string
	// Path is the store: the session's own file, or the database every
	// session of the harness shares.
	Path    string
	Cwd     string
	ModTime time.Time
	// Shared: Path is a database holding many sessions, so an open
	// descriptor on it does not single this one out.
	Shared bool
}

// State is a candidate's liveness and the process found, if any.
type State struct {
	Live string
	PID  int
}

// Key is the session's identity on this host as Keleustes sees it: the hex
// sha256 of harness, native id and store path. The path never leaves the
// host; the key stands in for it.
func Key(harnessID, nativeID, path string) string {
	sum := sha256.Sum256([]byte(harnessID + "\x00" + nativeID + "\x00" + path))
	return hex.EncodeToString(sum[:])
}

// process is one /proc entry, read lazily.
type process struct {
	pid   int
	names []string
	cwd   string
	fds   map[string]bool
	root  string
}

// openFiles reads the process's open descriptors once.
func (p *process) openFiles() map[string]bool {
	if p.fds != nil {
		return p.fds
	}
	p.fds = map[string]bool{}
	dir := filepath.Join(p.root, strconv.Itoa(p.pid), "fd")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return p.fds
	}
	for _, e := range ents {
		if t, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil {
			p.fds[t] = true
		}
	}
	return p.fds
}

// Detect judges every candidate. The result is in the candidates' order.
func Detect(r Roots, cands []Candidate) []State {
	r = r.withDefaults()
	out := make([]State, len(cands))
	for i := range out {
		out[i].Live = Idle
	}
	_, procErr := os.Stat(r.Proc) // nosec GOSEC-G304 -- proc entries and harness session files discovered on this host
	hasProc := procErr == nil
	claude := claudeLive(r, hasProc)
	codexRecent := codexRecent(r)
	var procs []*process
	if hasProc {
		procs = scanProcs(r.Proc, wantedBins(r, cands))
	}
	now := r.Now()

	// newest[harness+cwd] is the index of the newest candidate there, for the
	// cwd evidence.
	newest := map[string]int{}
	for i, c := range cands {
		k := c.Harness + "\x00" + clean(c.Cwd)
		if j, ok := newest[k]; !ok || c.ModTime.After(cands[j].ModTime) {
			newest[k] = i
		}
	}
	for i, c := range cands {
		if c.Harness == "claude-code" {
			if pid, ok := claude[c.NativeID]; ok {
				out[i] = State{Live: Live, PID: pid}
				continue
			}
		}
		bins := binsFor(r, c.Harness)
		for _, p := range procs {
			if !p.runs(bins) {
				continue
			}
			if !c.Shared && c.Path != "" && p.openFiles()[c.Path] {
				out[i] = State{Live: Live, PID: p.pid}
				break
			}
			if c.Cwd != "" && clean(p.cwd) == clean(c.Cwd) && newest[c.Harness+"\x00"+clean(c.Cwd)] == i && out[i].Live == Idle {
				out[i] = State{Live: Uncertain, PID: p.pid}
			}
		}
		if out[i].Live != Idle {
			continue
		}
		if c.Harness == "codex" && codexRecent[c.NativeID] {
			out[i].Live = Uncertain
			continue
		}
		if !c.ModTime.IsZero() && now.Sub(c.ModTime) < RecentWindow {
			out[i].Live = Uncertain
		}
	}
	return out
}

func clean(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// runs reports whether the process runs one of bins (as its own binary or
// as the script an interpreter runs).
func (p *process) runs(bins []string) bool {
	for _, n := range p.names {
		for _, b := range bins {
			if n == b {
				return true
			}
		}
	}
	return false
}

func binsFor(r Roots, id string) []string {
	if r.Bins != nil {
		return r.Bins[id]
	}
	if h, ok := harness.ByID(id); ok && h.Launch != nil {
		return h.Launch.Bins
	}
	return nil
}

func wantedBins(r Roots, cands []Candidate) map[string]bool {
	out := map[string]bool{}
	for _, c := range cands {
		for _, b := range binsFor(r, c.Harness) {
			out[b] = true
		}
	}
	return out
}

// scanProcs lists the processes running one of the wanted binaries: argv[0]
// or, for an interpreter (node, python, bun, deno), argv[1].
func scanProcs(root string, wanted map[string]bool) []*process {
	if len(wanted) == 0 {
		return nil
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []*process
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(root, e.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "cmdline")) // nosec GOSEC-G304 -- proc entries and harness session files discovered on this host
		if err != nil || len(raw) == 0 {
			continue
		}
		argv := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		var names []string
		for i, a := range argv {
			if i > 1 {
				break
			}
			names = append(names, filepath.Base(a))
		}
		match := false
		for _, n := range names {
			match = match || wanted[n]
		}
		if !match {
			continue
		}
		p := &process{pid: pid, names: names, root: root}
		p.cwd, _ = os.Readlink(filepath.Join(dir, "cwd"))
		out = append(out, p)
	}
	return out
}

// startTime is field 22 of /proc/<pid>/stat (clock ticks since boot).
func startTime(root string, pid int) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat")) // nosec GOSEC-G304 -- proc entries and harness session files discovered on this host
	if err != nil {
		return "", false
	}
	s := string(raw)
	// The command name (field 2) may hold spaces and parentheses: the fields
	// after it start at the last ")".
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return "", false
	}
	f := strings.Fields(s[i+1:])
	// f[0] is field 3 (state), so field 22 is f[19].
	if len(f) < 20 {
		return "", false
	}
	return f[19], true
}

// claudeLive reads ~/.claude/sessions/<pid>.json: the session id each
// running claude holds, by pid. A file whose pid is gone, or whose process
// started at another time than it recorded, is stale and ignored.
func claudeLive(r Roots, hasProc bool) map[string]int {
	out := map[string]int{}
	dir := harness.ExpandHarness(r.Home, "~/.claude/sessions", os.Getenv)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name())) // nosec GOSEC-G304 -- proc entries and harness session files discovered on this host
		if err != nil || len(raw) > 64<<10 {
			continue
		}
		var rec struct {
			PID       int    `json:"pid"`
			SessionID string `json:"sessionId"`
			ProcStart string `json:"procStart"`
		}
		if json.Unmarshal(raw, &rec) != nil || rec.PID <= 0 || rec.SessionID == "" {
			continue
		}
		if hasProc {
			st, ok := startTime(r.Proc, rec.PID)
			if !ok || (rec.ProcStart != "" && st != rec.ProcStart) {
				continue
			}
		} else if !r.Alive(rec.PID) {
			continue
		}
		out[rec.SessionID] = rec.PID
	}
	return out
}

// codexRecent reads ~/.codex/session_index.jsonl: the sessions Codex
// updated within RecentWindow.
func codexRecent(r Roots) map[string]bool {
	out := map[string]bool{}
	path := harness.ExpandHarness(r.Home, "~/.codex/session_index.jsonl", os.Getenv)
	fi, err := os.Stat(path) // nosec GOSEC-G304 -- proc entries and harness session files discovered on this host
	if err != nil || fi.Size() > 32<<20 || r.Now().Sub(fi.ModTime()) > RecentWindow {
		return out
	}
	raw, err := os.ReadFile(path) // nosec GOSEC-G304 -- proc entries and harness session files discovered on this host
	if err != nil {
		return out
	}
	now := r.Now()
	for _, line := range strings.Split(string(raw), "\n") {
		var rec struct {
			ID      string `json:"id"`
			Updated string `json:"updated_at"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.ID == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, rec.Updated); err == nil && now.Sub(t) < RecentWindow {
			out[rec.ID] = true
		}
	}
	return out
}
