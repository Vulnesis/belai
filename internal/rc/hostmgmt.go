package rc

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/forge"
	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// Keleustes host management (internal/hostmgmt, wired in cmd/belai) runs
// beside the factory link. The daemon lends it the parts only it knows: its
// offered directories, its caps and counts, its project_prefs and clone
// paths (so a host action takes the same checks a website request does), and
// the drain and re-exec a restart needs.

// HostManager runs host management until ctx ends.
type HostManager func(ctx context.Context, h HostHooks)

// HostLimits are the daemon's caps and live counts.
type HostLimits struct {
	MaxSessions, MaxWorkers, ReservedWorkers, MaxJobs, IdleS int
	Sessions, Workers, Jobs                                  int
}

// HostHooks are the daemon's paths a host action reuses.
type HostHooks struct {
	Dirs            func() []string
	Limits          func() HostLimits
	SetProjectPrefs func(dir string, set map[string]any, unset []string) (string, string)
	Clone           func(ctx context.Context, forgeHost, owner, name, parent, dir string, depth int) (string, string)
	Drain           func(ctx context.Context, forceAfter time.Duration) bool
	DrainOwn        func(ctx context.Context, wait time.Duration) bool
	Undrain         func()
	// DeletePlan and Rescan back session_delete and native_rescan (nativedelete.go).
	DeletePlan func(ctx context.Context, nativeKey, sessionID string, confirmed bool) ([]nativeport.Deletion, string)
	Rescan     func(ctx context.Context) (int, error)
	// Reexec takes the new argv after "rc"; nil keeps this process's own.
	Reexec func(args []string) error
}

// restartingReason is the refusal while the daemon drains for a restart.
const restartingReason = "restarting: this host takes no new work until belai rc is back"

func (d *Daemon) hostHooks() HostHooks {
	return HostHooks{
		Dirs: func() []string {
			var out []string
			for _, dir := range d.dirs() {
				out = append(out, dir.Path)
			}
			return out
		},
		Limits: d.hostLimits,
		SetProjectPrefs: func(dir string, set map[string]any, unset []string) (string, string) {
			return d.setProjectPrefs(sessionsync.Dispatch{Cwd: dir, PrefsSet: set, PrefsUnset: unset})
		},
		Clone:    d.hostClone,
		Drain:    d.drain,
		DrainOwn: d.drainOwn,
		Undrain: func() {
			d.draining.Store(false)
		},
		Reexec:     d.reexec,
		DeletePlan: d.planDelete,
		Rescan:     d.rescanNative,
	}
}

func (d *Daemon) liveWorkers(inv Inventory) int {
	n := 0
	for _, w := range inv.Workers {
		if w.Stopped == 0 {
			n++
		}
	}
	return n
}

func (d *Daemon) hostLimits() HostLimits {
	inv := d.o.Inventory()
	return HostLimits{MaxSessions: d.o.Max, MaxWorkers: inv.MaxWorkers, ReservedWorkers: inv.ReservedWorkers,
		MaxJobs: maxFactoryJobs, IdleS: int(d.o.Idle / time.Second),
		Sessions: d.running(), Workers: d.liveWorkers(inv), Jobs: len(d.jobSlot)}
}

// hostClone clones a repository a host action names into dir under parent
// (docs/gaps/host-management.md §5.6) through rc/clone.go's engine, at depth
// (0 is the full history), trusts it for the directory and offers it.
func (d *Daemon) hostClone(ctx context.Context, forgeHost, owner, name, parent, dir string, depth int) (string, string) {
	c := &sessionsync.DispatchClone{Repo: owner + "/" + name}
	if forgeHost != "github.com" {
		s, err := config.LoadGlobal()
		if err != nil {
			return "", "the host's settings could not be read"
		}
		// forges names a host without its port.
		kind := s.Forges[strings.Split(forgeHost, ":")[0]]
		switch kind {
		case forge.HostGHES, forge.HostGitea, forge.HostForgejo, forge.HostGitLab:
		default:
			return "", "this host does not know the forge at " + forgeHost + " (forges in settings)"
		}
		c.Host, c.Forge = forgeHost, kind
		c.CloneURL = "https://" + forgeHost + "/" + strings.ToLower(owner) + "/" + strings.ToLower(name) + ".git"
	}
	return d.cloneInto(ctx, c, parent, dir, depth)
}

// drain stops the daemon taking new work and waits until its own work and
// the fleet workers end or forceAfter passes; it reports whether it gave up.
func (d *Daemon) drain(ctx context.Context, forceAfter time.Duration) bool {
	return !d.drainUntil(ctx, forceAfter, func() bool { return d.ownIdle() && d.liveWorkers(d.o.Inventory()) == 0 })
}

// drainOwn is drain without the workers, which a re-exec leaves running; it
// reports whether the daemon's own work ended in time.
func (d *Daemon) drainOwn(ctx context.Context, wait time.Duration) bool {
	return d.drainUntil(ctx, wait, d.ownIdle)
}

// ownIdle reports whether a re-exec would cut nothing off: no session, and no
// job or dispatch being worked on or reported (inHand).
func (d *Daemon) ownIdle() bool { return d.inHand.Load() == 0 && d.running() == 0 }

// drainUntil refuses new work until idle holds; false when wait passed first.
func (d *Daemon) drainUntil(ctx context.Context, wait time.Duration, idle func() bool) bool {
	d.draining.Store(true)
	deadline := time.Now().Add(wait)
	for {
		if idle() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(drainPoll):
		}
	}
}

// drainPoll is how often drain looks.
var drainPoll = time.Second

// reexec replaces this process with a fresh copy of itself (reexec_*.go). It
// runs Options.Exe, the path found at start: os.Executable names the version
// this process runs, which a package manager may have replaced or removed.
// args, when not nil, is the new argv after "rc" (an rc_restart relaunch
// with new flags); nil keeps this process's own.
func (d *Daemon) reexec(args []string) error {
	if d.o.Exe == "" {
		return errors.New("this daemon does not know its own binary")
	}
	argv := os.Args
	if args != nil {
		argv = append([]string{os.Args[0], "rc"}, args...)
	}
	return execSelf(d.o.Exe, argv, os.Environ())
}

var errNoReexec = errors.New("this platform cannot re-exec")

// builtinDisabledForRepo is the per-repository switch (agents.builtin.<profile>
// off in the host's preferences for the directory).
func builtinDisabledForRepo(cwd, profile string) bool {
	return config.BuiltinAgentOff(cwd, profile)
}
