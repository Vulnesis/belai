// Package sandbox runs the commands Belai executes for the model (Bash,
// inline !cmd, supervised processes) under an operating-system boundary:
// bubblewrap on Linux, the kernel's Landlock where bubblewrap cannot run,
// sandbox-exec on macOS. Inside it the filesystem is read-only except for the
// workspace roots, a private /tmp (bubblewrap and sandbox-exec) and (by
// default) the usual tool caches; Belai's own state directory is hidden; and
// the network can be cut off. The policy is computed per call from the settings
// and the live guardrails switch, and rides on the call's context.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/vaultenv"
)

// Modes and network settings.
const (
	ModeOff      = "off"
	ModeAuto     = "auto"
	ModeRequired = "required"

	NetworkAllow = "allow"
	NetworkProxy = "proxy"
	NetworkDeny  = "deny"
)

// Policy is what one command runs under.
type Policy struct {
	// Mode is off, auto (sandbox when a backend exists) or required (refuse
	// to run without one).
	Mode string
	// DenyNetwork cuts the command off from the network. It wins over Egress.
	DenyNetwork bool
	// Egress cuts the command off from the network except for the harness's
	// egress proxy, which connects only to EgressAllow (and the user's session
	// entries). The proxy is started by Wrap.
	Egress      bool
	EgressAllow []string
	// egressSock and egressPort are set by Wrap on its own copy once the proxy
	// is up: the unix socket the in-sandbox relay copies to and the loopback
	// port it listens on.
	egressSock string
	egressPort int
	egressExe  string
	// Writable are the paths the command may write, besides a private /tmp.
	Writable []string
	// Visible are paths the command may read even where the default layout
	// hides them (under the private /tmp). They stay read-only.
	Visible []string
	// Mounts are applied after everything else, in order, each over the
	// last: a writable directory can be narrowed by read-only entries inside
	// it and those re-opened in turn. A fleet worker's git common dir uses
	// this (fleet.Workspace.SandboxMounts).
	Mounts []Mount
	// Env is added to the command's environment when it is sandboxed: a
	// fleet worker's git writes new objects to its own store through it.
	Env []string
	// Hidden are paths the command cannot see at all.
	Hidden []string
}

// Mount is one ordered filesystem rule: Path readable, and writable or not.
type Mount struct {
	Path     string
	Writable bool
}

// EnvMarker is set to 1 in the environment of every sandboxed command.
const EnvMarker = "BELAI_SANDBOXED"

// Nested reports whether this process runs inside a Belai sandbox.
func Nested() bool { return os.Getenv(EnvMarker) != "" }

// ErrUnavailable is returned in required mode when no backend works here.
var ErrUnavailable = errors.New("sandbox required but no sandbox backend is available (Linux: install bubblewrap, or a kernel with Landlock, 5.13+)")

// ErrLandlockVault is returned when a command would hold vault variables and the
// backend is Landlock, which has no pid namespace. The command is not run.
var ErrLandlockVault = errors.New("a command holding vault variables needs its own pid namespace; the Landlock sandbox has none and cannot keep a command from reading other processes' /proc/PID/environ, so the command was not run (install bubblewrap for commands that hold vault variables)")

// ErrEgressUnavailable is returned in required mode with network proxy when the
// egress proxy cannot be set up or the backend cannot confine the command to it.
// In auto mode the command runs as network deny does, never with the network open
// by the proxy's absence. The command is not run.
var ErrEgressUnavailable = errors.New("sandbox required with network proxy, but the egress proxy is not available here, so the command was not run")

// ErrNetworkDeny is returned in required mode with network deny when the
// kernel's Landlock cannot cut the network off. The command is not run.
var ErrNetworkDeny = errors.New("sandbox required with network deny, but Landlock on this kernel cannot cut the network off (needs ABI 4, Linux 6.7+), so the command was not run")

type ctxKey struct{}

// WithPolicy attaches p to ctx for the command about to run.
func WithPolicy(ctx context.Context, p Policy) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// FromContext returns the policy on ctx; absent means off.
func FromContext(ctx context.Context) Policy {
	p, _ := ctx.Value(ctxKey{}).(Policy)
	return p
}

// guardrailsOff reports whether every posture gate is ignore, which is what
// the guardrails switch sets. Off takes the sandbox with it.
func guardrailsOff(p posture.Policy) bool {
	if len(p) == 0 {
		return false
	}
	for _, g := range posture.AllGates {
		if p.Level(g) != posture.Ignore {
			return false
		}
	}
	return true
}

// cacheDirs are home-relative tool caches writable in the default
// (dev-friendly) policy, so builds and package managers keep working.
var cacheDirs = []string{
	".cache", "go", ".npm", ".pnpm-store", ".yarn", ".bun", ".deno",
	".cargo", ".rustup", ".m2", ".gradle", ".nuget", ".gem", ".local/share/pnpm",
	".local/share/virtualenvs", ".pyenv", ".cache/pip", ".dotnet",
}

// customTempDir returns TMPDIR when it names a directory the private /tmp does
// not already cover. A host that points TMPDIR elsewhere (the Pix sandbox image
// uses /workspace/tmp) would otherwise get a read-only temp directory, and
// every tool that makes a work dir there (go build, pip, npm) fails. A TMPDIR at
// or under /tmp is left alone: binding the host's /tmp would defeat the private
// one. Where TMPDIR is a macOS per-user folder the seatbelt profile already
// allows it.
func customTempDir(v string) string {
	if v == "" || !filepath.IsAbs(v) {
		return ""
	}
	v = filepath.Clean(v)
	for _, covered := range []string{"/", "/tmp", "/private/tmp", "/var/folders", "/private/var/folders"} {
		if v == covered || (covered != "/" && strings.HasPrefix(v, covered+"/")) {
			return ""
		}
	}
	return v
}

// FromSettings builds the policy for a command. roots are the workspace
// roots. pol is the effective posture: guardrails off turns the sandbox off.
func FromSettings(s *config.SandboxSettings, roots []string, pol posture.Policy) Policy {
	netw := s.NetworkOr()
	p := Policy{Mode: s.ModeOr(), DenyNetwork: netw == NetworkDeny}
	if netw == NetworkProxy {
		p.Egress = true
		p.EgressAllow = s.EgressAllowList()
	}
	if guardrailsOff(pol) {
		p.Mode = ModeOff
	}
	if p.Mode == ModeOff {
		return p
	}
	p.Writable = append(p.Writable, roots...)
	if home, err := os.UserHomeDir(); err == nil && s.CachesOr() {
		// bubblewrap binds only what exists, so on a fresh machine the Go caches
		// (GOPATH ~/go, GOCACHE ~/.cache/go-build) stayed read-only and a worker put
		// them inside its worktree instead. These two are the conventional defaults,
		// present on most machines, so making them is not clutter.
		for _, d := range []string{"go", ".cache"} {
			_ = os.MkdirAll(filepath.Join(home, d), 0o755)
		}
		for _, d := range cacheDirs {
			p.Writable = append(p.Writable, filepath.Join(home, d))
		}
		for _, env := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "XDG_CACHE_HOME", "CARGO_HOME", "npm_config_cache"} {
			if v := os.Getenv(env); v != "" && filepath.IsAbs(v) {
				p.Writable = append(p.Writable, v)
			}
		}
		if t := customTempDir(os.Getenv("TMPDIR")); t != "" {
			p.Writable = append(p.Writable, t)
		}
	}
	if s != nil {
		for _, w := range s.ExtraWritable {
			if filepath.IsAbs(w) {
				p.Writable = append(p.Writable, filepath.Clean(w))
			}
		}
	}
	if g, err := config.GlobalDir(); err == nil {
		p.Hidden = append(p.Hidden, g)
	}
	return p
}

// backendState is what the probe found: the backend to use, or why none works.
type backendState struct {
	// name is "bwrap", "landlock", "sandbox-exec" or "" for none; path is the
	// binary to run (for landlock, this executable).
	name, path string
	// abi is the Landlock ABI the kernel offers, for landlock only.
	abi int
	// why says what failed when name is "", or what bwrap said when landlock
	// stands in for it: "bwrap: ...; landlock: ...".
	why string
	// retry marks a result reached through a transient failure (the machine
	// was out of processes or memory): it is probed again after a cooldown,
	// so a busy minute does not decide the rest of a long-lived process.
	retry bool
	at    time.Time
}

var (
	probeMu    sync.Mutex
	probeDone  bool
	probeState backendState
)

// Probe tunables, shortened by tests.
var (
	probeTries   = 4
	probeBackoff = 250 * time.Millisecond
	// probeRetryAfter is how long a result reached through a transient failure
	// stands before the next call probes again.
	probeRetryAfter = 5 * time.Second
	// runBwrapProbe runs the one command that proves bubblewrap works here and
	// returns what it printed with its error.
	runBwrapProbe = func(path string) (string, error) {
		out, err := exec.Command(path, "--ro-bind", "/", "/", "--dev", "/dev", "--", "true").CombinedOutput() // nosec GOSEC-G204 -- bwrap probes with fixed argv; the only script interpolates a pid integer
		return string(out), err
	}
	// runLandlockProbe asks this executable, as the helper, which Landlock ABI
	// the kernel offers; the error says why it offers none.
	runLandlockProbe = landlockProbe
)

// transientProbeFailure reports a failure that says the machine was out of
// processes, threads or memory at that moment, not that bubblewrap cannot work
// here: a fork refused with EAGAIN, or an allocation refused. A fleet of
// workers on a small machine reaches this, and a probe that took it as "no
// backend" would refuse every autonomous worker with Bash until the process
// that probed ended.
func transientProbeFailure(msg string) bool {
	m := strings.ToLower(msg)
	for _, t := range []string{
		"resource temporarily unavailable", "cannot allocate memory", "eagain",
		// The Landlock helper is this executable: with no thread left to make,
		// the Go runtime dies before it can say any of the above.
		"failed to create new os thread", "newosproc", "max user processes",
	} {
		if strings.Contains(m, t) {
			return true
		}
	}
	return false
}

// shortReason flattens a probe's output and error into one line.
func shortReason(out string, err error) string {
	why := strings.TrimSpace(strings.Join(strings.Fields(out+" "+err.Error()), " "))
	if len(why) > 200 {
		why = why[:200]
	}
	return why
}

// probeBwrap tries bubblewrap: path and ok when it works, else why and whether
// the failure was transient.
func probeBwrap() (path string, ok bool, why string, transient bool) {
	p, err := exec.LookPath("bwrap")
	if err != nil {
		return "", false, "not installed", false
	}
	for try := 0; try < probeTries; try++ {
		out, err := runBwrapProbe(p)
		if err == nil {
			return p, true, "", false
		}
		why = shortReason(out, err)
		if !transientProbeFailure(why) {
			return p, false, why, false
		}
		time.Sleep(probeBackoff << try)
	}
	return p, false, why, true
}

// runProbes finds the backend for this platform. On Linux bubblewrap comes
// first; a kernel with Landlock stands in when bubblewrap is absent or cannot
// start, and when bubblewrap only failed for want of processes the result is
// marked for another look, so bubblewrap wins back once the machine is quiet.
func runProbes() backendState {
	switch runtime.GOOS {
	case "linux":
		bpath, ok, bwhy, btransient := probeBwrap()
		if ok {
			return backendState{name: "bwrap", path: bpath}
		}
		exe, err := os.Executable()
		var abi int
		var lwhy string
		ltransient := false
		if err != nil {
			lwhy = err.Error()
		} else if abi, err = runLandlockProbe(exe); err != nil {
			lwhy = shortReason("", err)
			ltransient = transientProbeFailure(lwhy)
		}
		if err == nil {
			return backendState{name: "landlock", path: exe, abi: abi, why: "bwrap: " + bwhy, retry: btransient}
		}
		return backendState{why: "bwrap: " + bwhy + "; landlock: " + lwhy, retry: btransient || ltransient}
	case "darwin":
		if p, err := exec.LookPath("sandbox-exec"); err == nil {
			return backendState{name: "sandbox-exec", path: p}
		}
	}
	return backendState{}
}

// backend returns the probe's result, probing on the first call and again
// after the cooldown when the last result went through a transient failure.
func backend() backendState {
	probeMu.Lock()
	defer probeMu.Unlock()
	if probeDone && (!probeState.retry || time.Since(probeState.at) < probeRetryAfter) {
		return probeState
	}
	probeState = runProbes()
	probeState.at = time.Now()
	probeDone = true
	return probeState
}

// Backend returns the working backend's name ("bwrap", "landlock",
// "sandbox-exec") and path, or "" when none works here. It is probed once per
// process: bwrap can be installed yet unusable when unprivileged user
// namespaces are off, and then a kernel with Landlock is used instead. A probe
// that fails because the machine is out of processes or memory is tried again
// a few times before it counts, and such a result is probed again after a
// cooldown; BackendProblem says why a probe failed.
func Backend() (name, path string) {
	s := backend()
	return s.name, s.path
}

// BackendProblem is why Backend found no working backend, in a few words, or
// "" when it found one (or has not been asked). It is what a refusal quotes, so
// the person reading it can tell a machine out of processes from one that
// cannot run bubblewrap at all. With Landlock standing in for bubblewrap it
// says what bubblewrap said.
func BackendProblem() string {
	return backend().why
}

// Describe names the backend in use with what it can do: "bwrap",
// "sandbox-exec", "landlock (ABI 4, network deny supported)", or "" for none.
func Describe() string {
	s := backend()
	if s.name != "landlock" {
		return s.name
	}
	if s.abi >= landlockNetABI {
		return fmt.Sprintf("landlock (ABI %d, network deny supported)", s.abi)
	}
	return fmt.Sprintf("landlock (ABI %d, network deny needs ABI %d: Linux 6.7+)", s.abi, landlockNetABI)
}

// Limits lists what the backend in use cannot do that bubblewrap can, one line
// each, for /sandbox. Empty for bubblewrap and sandbox-exec.
func Limits() []string {
	s := backend()
	if s.name != "landlock" {
		return nil
	}
	out := []string{
		"no private /tmp: commands share the host's /tmp",
		"no pid namespace: commands holding vault variables are refused",
		"a hidden directory can be listed, though nothing in it can be read",
	}
	if s.abi < landlockNetABI {
		out = append(out, fmt.Sprintf("network deny is not enforced: Landlock ABI %d cannot cut the network off (needs ABI %d, Linux 6.7+)", s.abi, landlockNetABI))
		out = append(out, fmt.Sprintf("network proxy is unavailable: Landlock ABI %d cannot restrict TCP to the proxy (needs ABI %d, Linux 6.7+)", s.abi, landlockNetABI))
	} else {
		out = append(out, "network proxy confines TCP only: UDP and unix sockets still pass")
	}
	return out
}

// NetworkDenyEnforced reports whether a policy's DenyNetwork is really applied
// by the backend in use: always for bubblewrap and sandbox-exec, and for
// Landlock only from ABI 4 (TCP only).
func NetworkDenyEnforced() bool {
	s := backend()
	return s.name != "" && (s.name != "landlock" || s.abi >= landlockNetABI)
}

// ResetProbeForTests forgets the probe's result, so the next call probes
// again. For tests that change PATH or the probes.
func ResetProbeForTests() {
	probeMu.Lock()
	defer probeMu.Unlock()
	probeDone, probeState = false, backendState{}
}

// ErrPIDIsolation is returned when a command would hold vault variables and the sandbox
// can neither give it its own pid namespace nor show that it cannot read another
// process's /proc/PID/environ. The command is not run.
var ErrPIDIsolation = errors.New("a command holding vault variables needs its own pid namespace, bubblewrap cannot mount /proc in one here, and the sandbox does not keep a command from reading other processes' environments, so the command was not run")

// pidMode is how a command that holds vault variables is kept from reading another
// process's /proc/PID/environ.
type pidMode int

const (
	// pidNone: neither works. Such a command must not run.
	pidNone pidMode = iota
	// pidNamespace: bwrap mounts a fresh /proc in its own pid namespace.
	pidNamespace
	// pidUserNS: no fresh /proc, but the user namespace bwrap always creates already
	// makes another process's environ unreadable, which the probe checked.
	pidUserNS
)

var (
	pidOnce  sync.Once
	pidState pidMode
	// pidModeFn is swapped by tests.
	pidModeFn = pidIsolation
)

// pidIsolation probes once. A container that masks paths under /proc (Cloudflare
// containers do: acpi, kcore, keys) refuses a fresh /proc mount in a new pid namespace
// ("Can't mount proc on /proc: Operation not permitted"); the namespace is then
// replaced only when a command inside the sandbox demonstrably cannot read the
// environment of a process outside it, never on an assumption.
func pidIsolation() pidMode {
	pidOnce.Do(func() {
		name, path := Backend()
		if name != "bwrap" {
			return
		}
		base := []string{"--ro-bind", "/", "/", "--dev", "/dev"}
		if exec.Command(path, append(append([]string{}, base...), "--proc", "/proc", "--unshare-pid", "--", "true")...).Run() == nil { // nosec GOSEC-G204 -- bwrap probes with fixed argv; the only script interpolates a pid integer
			pidState = pidNamespace
			return
		}
		holder := exec.Command("sleep", "30") // nosec GOSEC-G204 -- bwrap probes with fixed argv; the only script interpolates a pid integer
		holder.Env = append(os.Environ(), "BELAI_PIDPROBE=1")
		if holder.Start() != nil {
			return
		}
		defer func() { _ = holder.Process.Kill(); _ = holder.Wait() }()
		// Exit 3: the probe cannot read its own environ, so it proves nothing. Exit 0:
		// it read the other process's. Exit 4: it could not.
		script := fmt.Sprintf("( : < /proc/self/environ ) || exit 3; ( : < /proc/%d/environ ) 2>/dev/null && exit 0; exit 4", holder.Process.Pid)
		args := append(append([]string{}, base...), "--proc", "/proc", "--tmpfs", "/tmp", "--", "sh", "-c", script)
		if err := exec.Command(path, args...).Run(); err != nil { // nosec GOSEC-G204 -- bwrap probes with fixed argv; the only script interpolates a pid integer
			if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 4 {
				pidState = pidUserNS
			}
		}
	})
	return pidState
}

// Wrap rewrites cmd to run under p. It returns true when the command is now
// sandboxed. In auto mode with no backend it leaves cmd alone; in required
// mode it returns ErrUnavailable and cmd must not run.
func Wrap(cmd *exec.Cmd, p Policy) (bool, error) {
	if p.Mode == "" || p.Mode == ModeOff {
		return false, nil
	}
	st := backend()
	name, path := st.name, st.path
	if name == "" {
		if p.Mode == ModeRequired {
			if st.why != "" {
				return false, fmt.Errorf("%w: %s", ErrUnavailable, st.why)
			}
			return false, ErrUnavailable
		}
		return false, nil
	}
	if name == "bwrap" && vaultenv.Default.HasActive(time.Now()) && pidModeFn() == pidNone {
		return false, ErrPIDIsolation
	}
	// Network proxy: start the egress proxy and confine the command to it. Where
	// that cannot be done, required refuses and auto runs as network deny does,
	// never with the network open.
	if p.Egress && !p.DenyNetwork {
		planned, err := planEgress(p, st)
		if err != nil {
			if p.Mode == ModeRequired {
				return false, err
			}
			p.DenyNetwork = true
		} else {
			p = planned
		}
	}
	var landlockEnv string
	if name == "landlock" {
		// Landlock has no pid namespace and no way to keep /proc/PID/environ
		// private short of denying /proc, so a vault command never runs under it.
		if vaultenv.Default.HasActive(time.Now()) {
			return false, ErrLandlockVault
		}
		if p.DenyNetwork && st.abi < landlockNetABI && p.Mode == ModeRequired {
			return false, fmt.Errorf("%w (this kernel offers ABI %d)", ErrNetworkDeny, st.abi)
		}
		pol := landlockPolicyFrom(p)
		if err := landlockPolicyProblem(pol); err != nil {
			return false, err
		}
		js, err := json.Marshal(pol)
		if err != nil {
			return false, err
		}
		landlockEnv = landlockPolicyEnv + "=" + string(js)
	}
	// Mark the command as sandboxed, so a test that would nest a second
	// sandbox inside this one (bubblewrap cannot reliably see the outer
	// sandbox's private /tmp) knows to skip.
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, EnvMarker+"=1")
	if len(p.Env) > 0 {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, p.Env...)
	}
	if p.egressPort > 0 {
		cmd.Env = append(cmd.Env, proxyEnv(p.egressPort)...)
	}
	target := cmd.Path
	if target == "" && len(cmd.Args) > 0 {
		target = cmd.Args[0]
	}
	argv := append([]string{target}, cmd.Args[1:]...)
	var args []string
	runPath := path
	switch name {
	case "bwrap":
		inner := argv
		if p.egressPort > 0 {
			// The relay runs inside the sandbox, beside the command. The
			// helper is this executable, kept visible even where it sits under
			// the private /tmp (a binary built by go run or go test).
			inner = append(append([]string{p.egressExe}, egressPrefix(p)...), argv...)
			p.Visible = append(append([]string(nil), p.Visible...), p.egressExe)
		}
		args = BwrapArgs(p, cmd.Dir, inner)
	case "landlock":
		// The helper reads the policy from its environment and takes it out
		// before it execs the command.
		cmd.Env = append(cmd.Env, landlockEnv)
		args = append([]string{LandlockCommand, "--"}, argv...)
		if p.egressPort > 0 {
			// The relay runs outside the Landlock domain, as this process's
			// child; only the command is restricted, and it may connect to the
			// relay's port and nowhere else.
			args = append(append(egressPrefix(p), path), args...)
		}
	case "sandbox-exec":
		args = append([]string{"-p", SeatbeltProfile(p), "--"}, argv...)
		if p.egressPort > 0 {
			runPath = p.egressExe
			args = append(append(egressPrefix(p), path), args...)
		}
	}
	path = runPath
	cmd.Path = path
	cmd.Args = append([]string{path}, args...)
	cmd.Err = nil
	return true, nil
}

// BwrapArgs builds the bubblewrap command line (without the bwrap binary).
func BwrapArgs(p Policy, dir string, argv []string) []string {
	args := []string{
		"--die-with-parent",
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
	}
	// Visible paths are re-exposed read-only after the private /tmp, and
	// before the writable binds so a writable path inside one stays writable.
	for _, v := range uniq(p.Visible) {
		args = append(args, "--ro-bind-try", v, v)
	}
	for _, w := range uniq(p.Writable) {
		args = append(args, "--bind-try", w, w)
	}
	for _, m := range p.Mounts {
		if m.Writable {
			args = append(args, "--bind-try", m.Path, m.Path)
		} else {
			args = append(args, "--ro-bind-try", m.Path, m.Path)
		}
	}
	for _, h := range uniq(p.Hidden) {
		if _, err := os.Stat(h); err == nil { // nosec GOSEC-G304 -- a fixed system path probed for the sandbox
			args = append(args, "--tmpfs", h)
		}
	}
	if p.DenyNetwork || p.egressPort > 0 {
		args = append(args, "--unshare-net")
	}
	// The proxy socket is bound in last, over the hidden state directory it
	// lives in: the command sees that one file and nothing else there.
	if p.egressSock != "" {
		args = append(args, "--bind", p.egressSock, p.egressSock)
	}
	// With vault variables in the command's environment, give it its own pid
	// namespace: it cannot see another process (a background command, an earlier
	// call's leftovers) to read its /proc/PID/environ.
	// Where a fresh /proc cannot be mounted in one, pidIsolation has checked that the
	// user namespace bwrap always makes keeps another process's environ unreadable
	// anyway, and the flag is left off; Wrap refuses when neither holds.
	if vaultenv.Default.HasActive(time.Now()) && pidModeFn() != pidUserNS {
		args = append(args, "--unshare-pid")
	}
	if dir != "" {
		args = append(args, "--chdir", dir)
	}
	args = append(args, "--")
	return append(args, argv...)
}

// SeatbeltProfile builds the sandbox-exec profile for p.
func SeatbeltProfile(p Policy) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n")
	b.WriteString("(allow file-write* (subpath \"/private/tmp\") (subpath \"/private/var/folders\") (literal \"/dev/null\") (regex #\"^/dev/tty\")")
	for _, w := range uniq(p.Writable) {
		fmt.Fprintf(&b, " (subpath %s)", quote(w))
	}
	b.WriteString(")\n")
	// Seatbelt lets a later rule override an earlier one, which gives the
	// ordered mounts the same layering bubblewrap does.
	for _, m := range p.Mounts {
		if m.Writable {
			fmt.Fprintf(&b, "(allow file-write* (subpath %s))\n", quote(m.Path))
		} else {
			fmt.Fprintf(&b, "(deny file-write* (subpath %s))\n", quote(m.Path))
		}
	}
	for _, h := range uniq(p.Hidden) {
		fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %s))\n", quote(h))
	}
	if p.DenyNetwork {
		b.WriteString("(deny network-outbound (remote ip))\n(deny network-inbound (local ip))\n")
	} else if p.egressPort > 0 {
		// Only the relay's loopback port; the later rule overrides the deny.
		fmt.Fprintf(&b, "(deny network-outbound (remote ip))\n(deny network-inbound (local ip))\n(allow network-outbound (remote ip \"localhost:%d\"))\n", p.egressPort)
	}
	return b.String()
}

// quote renders a path as a sandbox profile string literal.
func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = filepath.Clean(s)
		if s == "" || s == "." || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// Status is the one-word footer state: on, off or n/a (wanted, but no
// backend here).
func Status(s *config.SandboxSettings, pol posture.Policy) string {
	if s.ModeOr() == ModeOff || guardrailsOff(pol) {
		return "off"
	}
	if name, _ := Backend(); name == "" {
		return "n/a"
	}
	return "on"
}
