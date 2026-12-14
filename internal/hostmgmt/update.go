package hostmgmt

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/updater"
	"github.com/vulnesis/belai/internal/vulnetixcli"
)

// The update right (keleustes docs/updates.md), separate from
// --keleustes-manage and on unless `belai rc --keleustes-updates=false`.
//
// component_update replaces belai or the Vulnesis CLI on disk with a newer
// release, through the channel it was installed from (internal/updater).
// Keleustes's updater may ask for it unattended. The running daemon stays as
// it is until component_relaunch, which only a person's click on Fleet may ask
// for. A relaunch waits for the work this daemon holds and never cuts it off:
// when the work does not end in time the daemon takes work again and says it
// is busy.

const (
	kindUpdate   = "component_update"
	kindRelaunch = "component_relaunch"
	// surfaceAuto is the origin of Keleustes's own updater.
	surfaceAuto = "updates.auto"
)

var (
	// relaunchWait is how long work may take to end before a relaunch.
	relaunchWait = time.Minute
	// updateLockWait is how long another program's update is waited for.
	updateLockWait = time.Minute
)

// lookAgain is how long a look at an installed binary lasts while its file
// stays the same: recognising a release binary needs the network.
const lookAgain = time.Hour

// clicked reports whether a person asked on Keleustes's Fleet screens.
func clicked(a *nodev1.HostAction) bool {
	s := a.GetOrigin().GetSurface()
	return person(a) && (strings.HasPrefix(s, "fleet/") || strings.HasPrefix(s, "fleet.host/"))
}

// updateGate is the part of the gate only the update class has.
func (m *Manager) updateGate(a *nodev1.HostAction) string {
	if m.o.UpdatesOff != "" {
		return "updates from Keleustes are off on this host: " + m.o.UpdatesOff
	}
	auto := a.GetKind() == kindUpdate && person(a) && a.GetOrigin().GetSurface() == surfaceAuto
	if !auto && !clicked(a) {
		return a.GetKind() + " is not allowed from there: a person asks for it on the Fleet screen"
	}
	return ""
}

// seen is an installed program as last looked at.
type seen struct {
	at   time.Time
	file fileID
	ok   bool
	i    updater.Installed
	// held and command: its package manager was told to keep this version.
	held, command string
}

// fileID tells one installed file from the next: Homebrew moves a link, a
// release binary is replaced in place.
type fileID struct {
	path string
	mod  time.Time
	size int64
}

func idOf(path string) fileID {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	id := fileID{path: real}
	if st, err := os.Stat(real); err == nil { // nosec GOSEC-G304 -- the resolved path of this belai executable
		id.mod, id.size = st.ModTime(), st.Size()
	}
	return id
}

func (m *Manager) componentPath(c updater.Component) string {
	if c == updater.Belai {
		return m.o.Exe
	}
	p, _ := m.look(vulnetixcli.Binary)
	return p
}

// component looks at an installed program, or returns the last look. ok is
// false when it is missing or a development build.
func (m *Manager) component(ctx context.Context, c updater.Component) (seen, bool) {
	path := m.componentPath(c)
	if path == "" {
		return seen{}, false
	}
	id, now := idOf(path), m.o.Now()
	m.compMu.Lock()
	defer m.compMu.Unlock()
	s, have := m.comps[c]
	if !have || s.file != id || now.Sub(s.at) > lookAgain {
		i, err := m.up.Inspect(ctx, c, path)
		s = seen{at: now, file: id, ok: err == nil, i: i}
		m.comps[c] = s
	}
	return s, s.ok
}

// components are the inventory's ComponentFacts. With updates off nothing is
// looked up, only said to be off.
func (m *Manager) components(ctx context.Context) []*nodev1.ComponentFact {
	var out []*nodev1.ComponentFact
	for _, c := range []updater.Component{updater.Belai, updater.CLI} {
		f := &nodev1.ComponentFact{Component: string(c)}
		if c == updater.Belai {
			v, ok := updater.ParseVersion(m.o.Version)
			if !ok {
				continue
			}
			f.Running = updater.Plain(v)
		}
		if m.o.UpdatesOff != "" {
			path := m.componentPath(c)
			if path == "" {
				continue
			}
			v, err := m.up.VersionOf(ctx, path)
			if err != nil {
				continue
			}
			f.Installed, f.Channel, f.Blocked = updater.Plain(v), string(updater.Other), cap256(m.o.UpdatesOff)
			out = append(out, f)
			continue
		}
		s, ok := m.component(ctx, c)
		if !ok {
			continue
		}
		f.Installed, f.Channel = updater.Plain(s.i.Version), string(s.i.Channel)
		f.Blocked, f.Command = cap256(s.i.Why), cap256(s.i.Command)
		if s.held != "" {
			f.Blocked, f.Command = cap256(s.held), cap256(s.command)
		}
		out = append(out, f)
	}
	return out
}

func planComponentUpdate(ctx context.Context, c *call) (*Plan, string) {
	comp := updater.Component(c.p["component"])
	to, ok := updater.ParseVersion(c.p["version"])
	if !ok || to.Pre != "" {
		return nil, "version: takes a stable release such as v1.2.3"
	}
	s, ok := c.m.component(ctx, comp)
	if !ok {
		return nil, comp.Label() + " is not installed here as a release, so it is not updated"
	}
	if s.i.Channel == updater.Other {
		return nil, "not updated automatically: " + s.i.Why
	}
	return &Plan{Params: map[string]string{"component": string(comp), "version": to.String(),
		"from": updater.Plain(s.i.Version), "channel": string(s.i.Channel)}}, ""
}

func runComponentUpdate(ctx context.Context, c *call, pl *Plan) result {
	m := c.m
	comp := updater.Component(pl.Params["component"])
	to, _ := updater.ParseVersion(pl.Params["version"])
	release, err := updater.Lock(ctx, updateLockWait)
	if err != nil {
		return failed(err.Error())
	}
	defer release()
	if stopped, _ := m.o.Stopped(); stopped {
		return result{state: stateCancelled, err: "the factory was stopped before the update"}
	}
	s, ok := m.component(ctx, comp)
	if !ok {
		return failed(comp.Label() + " is no longer installed here as a release")
	}
	m.update(ctx, c, &nodev1.HostActionUpdate{State: stateRunning, Step: "install"}, "")
	o, err := m.up.Update(ctx, s.i, to)
	m.compMu.Lock()
	if o.Held != "" {
		s.held, s.command = o.Held, o.Command
		m.comps[comp] = s
	} else {
		delete(m.comps, comp)
	}
	m.compMu.Unlock()
	if err != nil {
		return failed(err.Error())
	}
	if o.SHA256 != "" {
		c.line(ctx, "verified signature and sha256 "+o.SHA256)
	}
	if o.Note == "" {
		c.line(ctx, "installed "+comp.Label()+" "+updater.Plain(o.To))
	} else {
		c.line(ctx, o.Note)
	}
	return done(resultJSON(map[string]string{"component": string(comp), "from": updater.Plain(o.From),
		"installed": updater.Plain(o.To), "channel": string(s.i.Channel), "sha256": o.SHA256, "note": o.Note}))
}

// relaunchTarget is the version a relaunch would start: what the path the
// daemon re-execs reports now.
func (m *Manager) relaunchTarget(ctx context.Context) (vulnetixcli.Version, error) {
	running, ok := updater.ParseVersion(m.o.Version)
	if !ok {
		return running, errors.New("this is a development build, so it is not relaunched")
	}
	v, err := m.up.VersionOf(ctx, m.o.Exe)
	if err != nil {
		return v, errors.New("the installed Belai does not start: " + err.Error())
	}
	if !updater.Newer(v, running) {
		return v, errors.New(updater.Plain(running) + " is running and no newer version is installed")
	}
	return v, nil
}

func planComponentRelaunch(ctx context.Context, c *call) (*Plan, string) {
	m := c.m
	if m.o.GOOS == "windows" {
		return nil, "Belai cannot restart itself on Windows: run `belai rc --stop`, then start `belai rc` again"
	}
	if m.o.Hooks.DrainOwn == nil || m.o.Hooks.Undrain == nil || m.o.Hooks.Reexec == nil || m.o.Exe == "" {
		return nil, "this daemon cannot restart itself"
	}
	v, err := m.relaunchTarget(ctx)
	if err != nil {
		return nil, err.Error()
	}
	return &Plan{Params: map[string]string{"component": c.p["component"], "from": strings.TrimPrefix(m.o.Version, "v"), "to": updater.Plain(v)},
		Notes: []string{"sessions and jobs finish first; nothing is stopped. Fleet workers keep running"}}, ""
}

func runComponentRelaunch(ctx context.Context, c *call, _ *Plan) result {
	m := c.m
	c.line(ctx, "waiting for sessions and jobs to end; new work is refused")
	m.update(ctx, c, &nodev1.HostActionUpdate{State: stateRunning, Step: "drain"}, "")
	if !m.o.Hooks.DrainOwn(ctx, relaunchWait) {
		m.o.Hooks.Undrain()
		return failed("busy: sessions or jobs are still running; nothing was stopped")
	}
	if stopped, _ := m.o.Stopped(); stopped {
		m.o.Hooks.Undrain()
		return result{state: stateCancelled, err: "the factory was stopped before the relaunch"}
	}
	// Looked at again: an update may have landed during the wait, and the new
	// process rolls back when it is not the version named here.
	v, err := m.relaunchTarget(ctx)
	if err != nil {
		m.o.Hooks.Undrain()
		return failed(err.Error())
	}
	return m.reexec(ctx, c, updater.Plain(v), nil)
}
