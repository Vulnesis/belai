package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/agent"
	"github.com/vulnesis/belai/internal/agentprofile"
	"github.com/vulnesis/belai/internal/attribution"
	"github.com/vulnesis/belai/internal/audit"
	"github.com/vulnesis/belai/internal/calltrace"
	"github.com/vulnesis/belai/internal/checkpoint"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/credentials"
	"github.com/vulnesis/belai/internal/desktop"
	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/fleet"
	"github.com/vulnesis/belai/internal/forge"
	"github.com/vulnesis/belai/internal/gitsync"
	"github.com/vulnesis/belai/internal/headless"
	"github.com/vulnesis/belai/internal/hostmgmt"
	"github.com/vulnesis/belai/internal/httpclient"
	"github.com/vulnesis/belai/internal/kanban"
	"github.com/vulnesis/belai/internal/mcp"
	"github.com/vulnesis/belai/internal/models"
	"github.com/vulnesis/belai/internal/modes"
	"github.com/vulnesis/belai/internal/netguard"
	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/proc"
	"github.com/vulnesis/belai/internal/profiles"
	"github.com/vulnesis/belai/internal/rc"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sandbox"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/schedule"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionctl"
	"github.com/vulnesis/belai/internal/sessionmeasure"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/testpass"
	"github.com/vulnesis/belai/internal/tools"
	"github.com/vulnesis/belai/internal/trustgate"
	"github.com/vulnesis/belai/internal/turnlog"
	"github.com/vulnesis/belai/internal/vaultenv"
	"github.com/vulnesis/belai/internal/version"
	"github.com/vulnesis/belai/internal/vulnetixcli"
)

// dirList is a repeatable --dir flag.
type dirList []string

func (d *dirList) String() string     { return strings.Join(*d, ",") }
func (d *dirList) Set(v string) error { *d = append(*d, v); return nil }

// cidrList is a repeatable --allow-private-cidr flag.
type cidrList []string

func (c *cidrList) String() string     { return strings.Join(*c, ",") }
func (c *cidrList) Set(v string) error { *c = append(*c, v); return nil }

const rcUsage = `usage: belai rc [--dir PATH]... [--max N] [--max-workers N] [--factory-reserved-workers N]
                [--idle DURATION] [--detach]
                [--web-controls [--web-allow-guardrails-off]] [--web-project-settings]
                [--web-shell] [--allow-private-cidr CIDR]... [--no-clone]
                [--keleustes-manage LEVEL [--keleustes-shell]] [--keleustes-updates=false]
       belai rc --status
       belai rc --stop

Runs Belai remote control: this machine appears under Belai → Sessions on the
Vulnetix website, which can start headless Belai sessions here, follow them
live and prompt them. Sessions run only in projects already trusted on this
machine and in the directories given with --dir.

--web-controls lets a web session change its own mode, model and switches
with the TUI's slash commands and keys, for that session only.
--web-project-settings lets the website edit each offered directory's project
preferences on this host.

--web-shell lets a web session run one shell line at a time on this host. A line
runs out of band under the same permission rules and OS sandbox as the TUI's
!cmd, and lands in the session's transcript. The composer's !cmd attaches its
classified output to the model's next turn; the console drawer's never does.

On a host joined to Keleustes, Keleustes keeps Belai and the Vulnesis CLI on
their latest signed release. --keleustes-updates=false turns that off.

--allow-private-cidr names one private range that WebFetch may reach, for a host
whose own network answers with addresses there (the Pix Sandbox's egress
gateway). Only a private-use range is accepted, never loopback or link-local;
every other private address stays refused. Sessions and workers inherit it.

With agents.clone on (the default), a Software Factory request for a GitHub
repository this machine does not offer clones it under the worktrees directory
(repos/<owner>/<name>), through the GitHub CLI's credential when gh is signed
in, offers it, and starts the workers there. --no-clone turns that off for
this daemon.

--factory-reserved-workers N keeps N slots of the fleet worker cap for
Software Factory dispatches, in place of agents.factory_reserved_workers: any
other start, and a crew topping itself up with no card waiting, stops N short of
the cap. N is clamped below the cap.

Needs a Vulnetix CLI browser login (vulnesis auth login), unless this host
joined a Keleustes server (belai connect <token>): it then serves Keleustes
instead, needs no Vulnetix login, and reports each dispatch through Keleustes.
`

// runRCCLI implements `belai rc`. It returns the exit code.
func runRCCLI(ctx context.Context, args []string, stdout, stderr io.Writer) int { // nosec VNX-1048 -- flag wiring for belai rc: declares, validates and maps every daemon flag onto rc.Options
	fs := flag.NewFlagSet("rc", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, rcUsage); fs.PrintDefaults() }
	var dirs dirList
	fs.Var(&dirs, "dir", "also offer this directory (repeatable); it is trusted, as with -trust-dir")
	max := fs.Int("max", rc.DefaultMax, "sessions to run at once; when given without --max-workers, also the fleet worker cap in place of agents.max_workers")
	maxWorkers := fs.Int("max-workers", 0, "fleet workers to run at once, in place of agents.max_workers; sessions stay capped by --max")
	reservedWorkers := fs.Int("factory-reserved-workers", 0, "slots of the fleet worker cap only a Software Factory dispatch may fill, in place of agents.factory_reserved_workers")
	idle := fs.Duration("idle", rc.DefaultIdle, "end a session after this long without a prompt")
	detach := fs.Bool("detach", false, "run in the background; logs go to ~/.vulnesis/belai/rc/rc.log")
	status := fs.Bool("status", false, "show whether remote control is running")
	stop := fs.Bool("stop", false, "stop the running remote control and its sessions")
	webControls := fs.Bool("web-controls", false, "let web sessions change their mode, model, guardrails, ask and display with the TUI's slash commands and keys (that session only)")
	webGuardrailsOff := fs.Bool("web-allow-guardrails-off", false, "with --web-controls, let a web session turn its guardrails off")
	webProjectSettings := fs.Bool("web-project-settings", false, "let the website read and edit each offered directory's project preferences on this host")
	webShell := fs.Bool("web-shell", false, "let web sessions run a shell line on this host, under the TUI's `!cmd` permission rules and OS sandbox")
	noClone := fs.Bool("no-clone", false, "never clone a repository a Software Factory request names and this machine does not offer, whatever agents.clone says")
	keleustesManage := fs.String("keleustes-manage", "read", "what a Keleustes console may do on this host: off, read, config or provision (no setting changes it)")
	keleustesShell := fs.Bool("keleustes-shell", false, "with --keleustes-manage=provision, let a Keleustes console run a confirmed argv on this host")
	keleustesUpdates := fs.Bool("keleustes-updates", true, "let a Keleustes console keep Belai and the Vulnesis CLI on this host on their latest signed release, unless --keleustes-manage=off; Belai restarts into a new version only when a person clicks Relaunch")
	var allowCIDRs cidrList
	fs.Var(&allowCIDRs, "allow-private-cidr", "let WebFetch reach this private-use range (repeatable); loopback and link-local are never allowed, and every other private address stays refused")
	resetFlags := fs.Bool("reset-flags", false, "forget the flags a Keleustes relaunch saved for rc's next start, then exit")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *resetFlags {
		return rcResetFlags(stdout, stderr)
	}
	if !*status && !*stop {
		rcApplySavedFlags(fs, stderr)
	}
	// Remote control is for a host nobody sits at, so it never opens a browser
	// here: a person who is needed is told through the website. The daemon, the
	// detached copy rcDetach starts, and every session and worker they start
	// inherit this.
	if err := os.Setenv(desktop.EnvNoBrowser, "1"); err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 1
	}
	allowed, err := netguard.ParseAllowCIDRs(strings.Join(allowCIDRs, ","))
	if err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 2
	}
	if *webGuardrailsOff && !*webControls {
		fmt.Fprintln(stderr, "belai rc: --web-allow-guardrails-off needs --web-controls")
		return 2
	}
	manageLevel, err := hostmgmt.ParseLevel(*keleustesManage)
	if err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 2
	}
	if fs.NArg() > 0 {
		if fs.Arg(0) == "help" {
			fs.Usage()
			return 0
		}
		fmt.Fprintf(stderr, "belai rc: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if flagGiven(fs, "max-workers") && *maxWorkers < 1 {
		fmt.Fprintln(stderr, "belai rc: --max-workers must be at least 1")
		return 2
	}
	if *reservedWorkers < 0 {
		fmt.Fprintln(stderr, "belai rc: --factory-reserved-workers cannot be negative")
		return 2
	}
	url := rc.ManageURL(os.Getenv("VULNESIS_WEB_URL"))

	switch {
	case *status:
		r, live := rc.ReadRecord()
		fmt.Fprint(stdout, rcStatusText(r, live, url))
		if !live {
			return 1
		}
		return 0
	case *stop:
		r, err := rc.Stop(15 * time.Second)
		if err != nil {
			fmt.Fprintln(stderr, "belai rc:", err)
			return 1
		}
		fmt.Fprintf(stdout, "stopped belai rc (pid %d)\n", r.PID)
		return 0
	}

	// rc_restart re-execs in place: the record naming this very pid is ours.
	if r, live := rc.ReadRecord(); live && r.PID != os.Getpid() {
		fmt.Fprintf(stderr, "belai rc is already running (pid %d). Manage hosts at %s\n", r.PID, url)
		return 1
	}

	for _, d := range dirs {
		p, granted, err := rc.TrustArg(d)
		if err != nil {
			fmt.Fprintf(stderr, "belai rc: --dir %s: %v\n", d, err)
			return 2
		}
		if granted {
			fmt.Fprintf(stderr, "trusted %s (from --dir)\n", p)
		}
	}

	if *detach {
		return rcDetach(args, stdout, stderr, url)
	}

	// The sessions and workers this process starts inherit the environment, so
	// the allow list reaches every process that can run WebFetch.
	if len(allowed) > 0 {
		names := make([]string, len(allowed))
		for i, p := range allowed {
			names[i] = p.String()
		}
		netguard.SetAllowedPrefixes(allowed)
		if err := os.Setenv(netguard.EnvAllowPrivateCIDRs, strings.Join(names, ",")); err != nil {
			fmt.Fprintln(stderr, "belai rc: --allow-private-cidr:", err)
			return 1
		}
		fmt.Fprintf(stderr, "WebFetch may reach %s (from --allow-private-cidr); every other private address stays refused.\n", strings.Join(names, ", "))
	}

	wd, _ := os.Getwd()
	settings, err := config.LoadMerged(wd)
	if err != nil {
		fmt.Fprintln(stderr, "belai rc: load settings:", err)
		return 1
	}
	offered, skipped := rc.Collect(dirs, wd)
	hostID := headless.HostID()
	host := sessionsync.Host{Hostname: sessionsync.Hostname(), OS: runtime.GOOS, BelaiVersion: version.Version}
	// A host that joined a Keleustes server serves it, and needs no Vulnetix
	// login; otherwise remote control serves the website.
	home, kp := rcKeleustes()
	var client *sessionsync.Client
	var clientErr error
	pre := rc.PreflightOptions{Workdir: wd, Settings: settings, Dirs: offered}
	if kp != nil {
		url = fmt.Sprintf("Keleustes %q (Fleet)", rcFactoryName(kp))
		pre.Factory = rcFactoryName(kp)
		pre.FactoryServer = func(ctx context.Context) error {
			c, err := factorylink.NewClient(kp)
			if err != nil {
				return err
			}
			defer c.Close()
			return c.Reachable(ctx)
		}
	} else {
		client, clientErr = rcClient(wd)
		pre.Server = func(ctx context.Context, _ string) error {
			if clientErr != nil {
				return clientErr
			}
			if hostID == "" {
				return errors.New("could not create this host's id under ~/.vulnesis/belai/sync")
			}
			return client.PutHost(ctx, hostID, host)
		}
	}

	fmt.Fprintf(stderr, "belai rc · %s\n\n", host.Hostname)
	checks := rc.Preflight(ctx, pre)
	fmt.Fprint(stderr, checks.Render())
	fmt.Fprintln(stderr)
	for _, s := range skipped {
		fmt.Fprintf(stderr, "Not offered: %s (its repository %s is not trusted; run `belai` there once, or pass --dir %s)\n",
			s.Dir.Path, s.Root, s.Root)
	}
	if len(skipped) > 0 {
		fmt.Fprintln(stderr)
	}
	if !checks.OK() {
		fmt.Fprintln(stderr, "Remote control is not running. Fix the ✗ lines above and run `belai rc` again.")
		fmt.Fprintf(stderr, "Once it runs, manage this host at %s\n", url)
		return 1
	}
	fmt.Fprintln(stderr, "Offering:")
	for _, d := range offered {
		fmt.Fprintf(stderr, "  %s  (%s)\n", d.Path, d.Source)
	}
	fmt.Fprintf(stderr, "\nManage hosts and start sessions: %s\n", url)
	switch {
	case *webControls && *webGuardrailsOff:
		fmt.Fprintln(stderr, "Web sessions take session controls, including turning guardrails off. Asks go to the web while ask is on.")
	case *webControls:
		fmt.Fprintln(stderr, "Web sessions take session controls (guardrails stay on). Asks go to the web while ask is on.")
	default:
		fmt.Fprintln(stderr, "Sessions run with asks off: the posture and permission rules decide.")
	}
	if *webShell {
		fmt.Fprintln(stderr, "Web sessions may run a shell line on this host, under the TUI's `!cmd` permission rules and OS sandbox.")
	}
	if *webProjectSettings {
		fmt.Fprintln(stderr, "The website may edit the offered directories' project preferences on this host.")
	}
	fmt.Fprintln(stderr, "Ctrl+C stops remote control and its sessions.")
	fmt.Fprintln(stderr)

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "belai rc: locate belai:", err)
		return 1
	}
	// Sessions and a restart keep working after `brew upgrade` moves the binary.
	exe = vulnetixcli.StableExe(exe)
	logPath := ""
	if os.Getenv("BELAI_RC_DETACHED") == "1" {
		logPath = rcLogPath()
	}
	// A profile the website lists needs the same identity every time, so give
	// older profiles their id before the catalogue is first advertised.
	if n, err := agentprofile.EnsureIDs(); err != nil {
		fmt.Fprintln(stderr, "belai rc: could not give every agent profile an id:", err)
	} else if n > 0 {
		fmt.Fprintf(stderr, "Gave %d agent profile(s) an id.\n", n)
	}
	if n, err := agentprofile.EnsureCrewIDs(); err != nil {
		fmt.Fprintln(stderr, "belai rc: could not give every crew an id:", err)
	} else if n > 0 {
		fmt.Fprintf(stderr, "Gave %d crew(s) an id.\n", n)
	}
	schedules, err := schedule.Open()
	if err != nil {
		fmt.Fprintln(stderr, "belai rc: schedules:", err)
		return 1
	}
	var factory rc.Factory
	var scheduleRemote schedule.Remote
	if kp != nil {
		f, err := factorylink.NewRC(home, kp)
		if err != nil {
			fmt.Fprintln(stderr, "belai rc: keleustes:", err)
			return 1
		}
		// The library sync is the website's; the host's own stored schedules
		// keep firing in factory mode and sync with Keleustes
		// (docs/keleustes.md#schedules).
		factory = f
		if sr, err := factorylink.ActiveSchedules(home); err == nil {
			scheduleRemote = sr
			defer sr.Close()
		}
	}
	updatesOff := rcUpdatesOff(*keleustesUpdates, settings.UpdateCheckEnabled())
	// A host that serves the website takes a teleport from it; a host joined to
	// Keleustes teleports through Keleustes (docs/teleport.md).
	var teleportIn func(context.Context, string, string, bool, func(string)) (rc.TeleportedIn, error)
	if client != nil && hostID != "" {
		teleportIn = rcTeleportIn(client, hostID)
	}
	d, err := rc.New(rc.Options{
		Exe: exe, Client: client, Factory: factory, HostID: hostID, Host: host, Dirs: offered,
		HarnessDetect: true, NativeSessions: true,
		Max: *max, MaxWorkers: workerOverride(fs, *max, *maxWorkers), ReservedWorkers: reservedOverride(fs, *reservedWorkers), Idle: *idle, URL: url, Out: stderr, LogPath: logPath,
		ScheduleRemote: scheduleRemote,
		Schedules:      schedules, DrawAvatar: rcDrawAvatar(wd), Distill: rcDistill(wd), Summarise: rcSummarise(wd), TeleportPush: teleportPushPolicy(wd), TeleportIn: teleportIn,
		ModelJob: rcModelJob(wd), InitDraft: rcInitDraft, ReviewJob: rcReviewJob,
		AdmitText: rcAdmitText,
		Controls:  *webControls, GuardrailsOff: *webGuardrailsOff, ProjectSettings: *webProjectSettings,
		Shell: *webShell, NoClone: *noClone,
		RedeemLogin: rcRedeemLogin, CredentialExpiry: rcCredentialExpiry(wd),
		Manage: manageLevel.String(), ManageShell: *keleustesShell, ManageUpdates: updatesOff == "" && manageLevel != hostmgmt.LevelOff,
		HostManage: rcHostManager(rcHostOptions{home: home, profile: kp, pre: pre, exe: exe, args: args, level: manageLevel,
			shell: *keleustesShell, updatesOff: updatesOff, log: stderr, gates: hostmgmt.Gates{WebControls: *webControls, WebShell: *webShell,
				WebProjectSettings: *webProjectSettings, AllowGuardrailsOff: *webGuardrailsOff, NoClone: *noClone, AllowPrivateCIDR: len(allowCIDRs) > 0}}),
	})
	if err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 1
	}
	if err := d.Run(ctx); err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 1
	}
	return 0
}

// workerOverride is the fleet worker cap passed to the daemon, or 0 to keep
// agents.max_workers: --max-workers when given, else an explicit --max. The
// session default never lowers the worker cap.
func workerOverride(fs *flag.FlagSet, max, maxWorkers int) int {
	switch {
	case flagGiven(fs, "max-workers"):
		return maxWorkers
	case flagGiven(fs, "max"):
		return max
	}
	return 0
}

// reservedOverride is the reserved worker count passed to the daemon, or nil
// to keep agents.factory_reserved_workers: --factory-reserved-workers when
// given, even as 0.
func reservedOverride(fs *flag.FlagSet, n int) *int {
	if !flagGiven(fs, "factory-reserved-workers") {
		return nil
	}
	return &n
}

// flagGiven reports whether the named flag was set on the command line.
func flagGiven(fs *flag.FlagSet, name string) bool {
	given := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			given = true
		}
	})
	return given
}

// rcApplySavedFlags sets each flag a Keleustes relaunch saved
// (hostmgmt.RCFlagsFile) that the command line did not: a flag typed there
// wins. A saved flag counts as given afterwards, as if it was typed.
func rcApplySavedFlags(fs *flag.FlagSet, stderr io.Writer) {
	home, err := config.GlobalDir()
	if err != nil {
		return
	}
	saved, err := hostmgmt.LoadRCFlags(home)
	if err != nil {
		fmt.Fprintf(stderr, "belai rc: ignoring %s: %v\n", hostmgmt.RCFlagsPath(home), err)
		return
	}
	var used []string
	for _, f := range hostmgmt.RCFlagArgs(saved) {
		if flagGiven(fs, f.Name) {
			continue
		}
		if err := fs.Set(f.Name, f.Value); err != nil {
			fmt.Fprintf(stderr, "belai rc: saved --%s=%s: %v\n", f.Name, f.Value, err)
			continue
		}
		used = append(used, "--"+f.Name+"="+f.Value)
	}
	if len(used) > 0 {
		fmt.Fprintf(stderr, "Flags a relaunch saved: %s (belai rc --reset-flags forgets them)\n", strings.Join(used, " "))
	}
}

// rcResetFlags removes the flags a relaunch saved.
func rcResetFlags(stdout, stderr io.Writer) int {
	home, err := config.GlobalDir()
	if err == nil {
		err = hostmgmt.ResetRCFlags(home)
	}
	if err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 1
	}
	fmt.Fprintln(stdout, "belai rc starts with its command-line flags only")
	return 0
}

// rcClient builds the sync client with the Vulnetix CLI credential, re-read
// every five minutes so a fresh `vulnesis auth login` is picked up.
func rcClient(wd string) (*sessionsync.Client, error) {
	var mu sync.Mutex
	var header string
	var at time.Time
	auth := func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if header != "" && time.Since(at) < 5*time.Minute {
			return header, nil
		}
		h, err := credentials.VulnetixAuthHeader(wd)
		if err != nil {
			return "", err
		}
		if err := sessionsync.UsableCredential(h); err != nil {
			return "", err
		}
		header, at = h, time.Now()
		return header, nil
	}
	return sessionsync.NewClient(sessionsync.BaseURL(os.Getenv("VULNESIS_WEB_URL")), auth, httpclient.Default())
}

// rcKeleustes returns this host's active, unrevoked Keleustes profile, or
// nil. When there is one, remote control serves it instead of the website
// (docs/keleustes.md#remote-control).
func rcKeleustes() (string, *factorylink.Profile) {
	home, err := config.GlobalDir()
	if err != nil {
		return "", nil
	}
	p, err := factorylink.Active(home)
	if err != nil || p.Revoked != "" {
		return home, nil
	}
	return home, p
}

// rcSyncServer is where a remote session mirrors: the Keleustes backend
// when this host has joined a server (client is then nil), else the website.
func rcSyncServer(wd string) (*sessionsync.Client, *factorylink.SyncBackend, error) {
	if home, p := rcKeleustes(); p != nil {
		be, err := factorylink.ActiveBackend(home, "rc")
		return nil, be, err
	}
	client, err := rcClient(wd)
	return client, nil, err
}

// rcRedeemLogin turns the approved grant of a sign-in request into the Vulnetix
// CLI's stored login. The grant was minted for this host's own principal, so
// nobody types a code anywhere; rcClient picks the new login up within five
// minutes.
func rcRedeemLogin(ctx context.Context, deviceCode string) error {
	org, key, err := vulnetixcli.DeviceLogin{}.Redeem(ctx, deviceCode)
	if err != nil {
		return err
	}
	cli, err := vulnetixcli.Detect()
	if err != nil {
		return err
	}
	return cli.SaveLogin(ctx, org, key)
}

// rcCredentialExpiry reads when the current login stops working, for a Bearer
// token login (an ApiKey never expires, so it reports none).
func rcCredentialExpiry(wd string) func() (time.Time, bool) {
	return func() (time.Time, bool) {
		h, err := credentials.VulnetixAuthHeader(wd)
		if err != nil {
			return time.Time{}, false
		}
		return sessionsync.BearerExpiry(h)
	}
}

func rcLogPath() string {
	dir, err := rc.StateDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "rc.log")
}

// rcDetach re-runs `belai rc` without --detach in its own session, logging to
// rc.log, and waits for it to come up or fail.
func rcDetach(args []string, stdout, stderr io.Writer, url string) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 1
	}
	var rest []string
	for _, a := range args {
		if a == "-detach" || a == "--detach" || a == "-detach=true" || a == "--detach=true" {
			continue
		}
		rest = append(rest, a)
	}
	logPath := rcLogPath()
	if logPath == "" {
		fmt.Fprintln(stderr, "belai rc: no state directory for the log")
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 1
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // nosec GOSEC-G304 -- log and state files in belai's own state dirs
	if err != nil {
		fmt.Fprintln(stderr, "belai rc:", err)
		return 1
	}
	defer logFile.Close()
	start, _ := logFile.Seek(0, io.SeekEnd)
	cmd := exec.Command(exe, append([]string{"rc"}, rest...)...) // nosec GOSEC-G204 GOSEC-G702 -- re-executes this belai binary with the user's own rc arguments as argv, no shell
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Env = append(os.Environ(), "BELAI_RC_DETACHED=1")
	if wd, err := os.Getwd(); err == nil {
		cmd.Dir = wd
	}
	if err := proc.Detach(cmd); err != nil {
		fmt.Fprintln(stderr, "belai rc: start in background:", err)
		return 1
	}
	pid := cmd.Process.Pid
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if r, live := rc.ReadRecord(); live && r.PID == pid {
			fmt.Fprintf(stdout, "belai rc is running in the background (pid %d).\n", pid)
			fmt.Fprintf(stdout, "Manage hosts and start sessions: %s\n", url)
			fmt.Fprintf(stdout, "Log: %s · stop with `belai rc --stop`\n", logPath)
			return 0
		}
		if !proc.Alive(pid) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	// It exited (a failed preflight) or never came up: show what it said.
	if b, err := os.ReadFile(logPath); err == nil && int64(len(b)) > start { // nosec GOSEC-G304 -- the daemon log under the belai home dir
		fmt.Fprint(stderr, string(b[start:]))
	}
	fmt.Fprintln(stderr, "belai rc did not start; see", logPath)
	return 1
}

// rcStatusText describes the daemon for `belai rc --status`.
func rcStatusText(r rc.Record, live bool, url string) string {
	var b strings.Builder
	if !live {
		fmt.Fprintf(&b, "belai rc is not running. Start it with `belai rc` (or /rc in Belai).\nManage hosts: %s\n", url)
		return b.String()
	}
	state := "connected"
	if !r.Online {
		state = "not connected"
		if r.Error != "" {
			state += " (" + r.Error + ")"
		}
	}
	fmt.Fprintf(&b, "belai rc is running (pid %d, since %s) · %s\n", r.PID, r.Started.Format(time.RFC822), state)
	fmt.Fprintf(&b, "sessions: %d of %d\n", len(r.Sessions), r.Max)
	for _, s := range r.Sessions {
		fmt.Fprintf(&b, "  %s  %s  started %s\n", s.ID[:8], s.Cwd, s.Started.Format("15:04"))
	}
	fmt.Fprintf(&b, "offering %d director%s\n", len(r.Dirs), map[bool]string{true: "y", false: "ies"}[len(r.Dirs) == 1])
	fmt.Fprintf(&b, "manage hosts: %s\n", r.URL)
	if r.LogPath != "" {
		fmt.Fprintf(&b, "log: %s\n", r.LogPath)
	}
	return b.String()
}

// runRCSessionCLI implements the hidden `belai rc-session`: one headless,
// synced session the rc daemon started. Its prompt arrives on stdin.
func runRCSessionCLI(ctx context.Context, args []string, stdin io.Reader, stderr io.Writer) int {
	fs := flag.NewFlagSet("rc-session", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dispatch := fs.String("dispatch", "", "the website request this session answers")
	sessionID := fs.String("session-id", "", "the session id the daemon minted")
	modeFlag := fs.String("mode", "", "agent, plan, goal, code or pix-assistant (default: classified)")
	idle := fs.Duration("idle", rc.DefaultIdle, "end after this long without a prompt")
	providerFlag := fs.String("provider", "", "provider for this session (default: the host's own)")
	modelFlag := fs.String("model", "", "model for this session (default: the host's own)")
	effortFlag := fs.String("effort", "", "effort for this session (default: the host's own)")
	gitSyncFlag := fs.String("git-sync", "", "on or off: sync the branch with origin's default branch before turns (default: git.sync in settings)")
	askFlag := fs.String("ask", "", "on or off: the start request's permission-ask switch for this session (default: ask_permission in settings)")
	controls := fs.Bool("controls", false, "take session controls from the web (belai rc --web-controls)")
	allowGuardrailsOff := fs.Bool("allow-guardrails-off", false, "with -controls, a web session may turn guardrails off")
	shell := fs.Bool("shell", false, "run shell lines from the web (belai rc --web-shell)")
	var addDirs stringList
	fs.Var(&addDirs, "add-dir", "an extra workspace directory for the session (repeatable; the daemon checked each is offered)")
	var factoryOpts stringList
	fs.Var(&factoryOpts, "factory-option", "a Keleustes crew or step setting, key=value (repeatable; rc.ApplyFactoryOptions checks each)")
	profileFlag := fs.String("profile", "", "engage this agent profile for agent-mode turns (a web request's choice, with -mode agent), or the persona of a -mode pix-assistant session")
	resumeFlag := fs.String("resume", "", "continue this stored session of the project in the new session (a Keleustes resume; the daemon checked it)")
	forkFlag := fs.String("fork", "", "with -resume, continue from this entry of it (a Keleustes fork)")
	answersFlag := fs.String("answers", "", "answer the session's questions from this file (the daemon wrote it, its notes admitted); removed once read")
	attachmentsFlag := fs.String("attachments", "", "the dispatched prompt's attachments, admitted by the daemon (a Keleustes dispatch); removed once read")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *forkFlag != "" && *resumeFlag == "" {
		fmt.Fprintln(stderr, "belai rc-session: -fork needs -resume")
		return 2
	}
	if *allowGuardrailsOff && !*controls {
		fmt.Fprintln(stderr, "belai rc-session: -allow-guardrails-off needs -controls")
		return 2
	}
	if *sessionID == "" || *dispatch == "" {
		fmt.Fprintln(stderr, "belai rc-session: -session-id and -dispatch are required (the rc daemon starts this)")
		return 2
	}
	mode := modes.Mode(*modeFlag)
	switch mode {
	case "", modes.ModeAgent, modes.ModePlan, modes.ModeGoal, modes.ModeCode, modes.ModePixAssistant:
	default:
		fmt.Fprintf(stderr, "belai rc-session: unknown mode %q\n", *modeFlag)
		return 2
	}
	var pix *rc.PixSession
	if mode == modes.ModePixAssistant {
		if *askFlag != "" {
			fmt.Fprintln(stderr, "belai rc-session: a pix-assistant session takes no -ask")
			return 2
		}
		ps, code := rcPixStart(*profileFlag, *gitSyncFlag, *controls, *shell, stderr)
		if code != 0 {
			return code
		}
		pix = &ps
		// The persona rides as the session's persona, not as an engaged
		// profile, and the session ends after a short wait for a follow-up.
		*profileFlag, *gitSyncFlag, *idle = "", "off", rc.PixIdle
	} else if *profileFlag != "" {
		if mode != modes.ModeAgent {
			fmt.Fprintln(stderr, "belai rc-session: -profile needs -mode agent")
			return 2
		}
		if !rc.ValidAgentName(*profileFlag) {
			fmt.Fprintf(stderr, "belai rc-session: %q is not an agent profile name\n", *profileFlag)
			return 2
		}
	}
	// A vault grant arrives on its own inherited descriptor, never in argv or
	// the environment, and is read before anything else runs.
	grant, err := readSessionGrant()
	if err != nil {
		fmt.Fprintln(stderr, "belai rc-session:", err)
		return 1
	}
	defer grant.Drop()
	raw, err := io.ReadAll(io.LimitReader(stdin, 2*sessionsync.MaxPromptBytes))
	if err != nil {
		fmt.Fprintln(stderr, "belai rc-session: read prompt:", err)
		return 1
	}
	prompt := sessionsync.CleanPrompt(string(raw))
	if prompt == "" {
		fmt.Fprintln(stderr, "belai rc-session: empty prompt")
		return 1
	}
	pick := rcModelPick{Provider: *providerFlag, Model: *modelFlag, Effort: *effortFlag, Profile: *profileFlag,
		Controls: *controls, AllowGuardrailsOff: *allowGuardrailsOff, Shell: *shell, Dirs: addDirs, Pix: pix, Grant: grant,
		Resume: *resumeFlag, Fork: *forkFlag, Answers: *answersFlag, Attachments: *attachmentsFlag}
	if pix != nil && (pick.Resume != "" || pick.Answers != "") {
		fmt.Fprintln(stderr, "belai rc-session: a pix-assistant session takes no -resume or -answers")
		return 2
	}
	for _, kv := range factoryOpts {
		k, v, _ := strings.Cut(kv, "=")
		if pick.Options == nil {
			pick.Options = map[string]string{}
		}
		pick.Options[k] = v
	}
	switch *gitSyncFlag {
	case "":
	case "on", "off":
		on := *gitSyncFlag == "on"
		pick.GitSync = &on
	default:
		fmt.Fprintf(stderr, "belai rc-session: -git-sync must be on or off, not %q\n", *gitSyncFlag)
		return 2
	}
	switch *askFlag {
	case "":
	case "on", "off":
		on := *askFlag == "on"
		pick.Ask = &on
	default:
		fmt.Fprintf(stderr, "belai rc-session: -ask must be on or off, not %q\n", *askFlag)
		return 2
	}
	// The daemon sets BELAI_SESSION_TRIGGER for a start that carried a
	// trigger and clears it otherwise. It is cleaned again here, and the
	// cleaned form is what tools and hooks see.
	pick.Provenance, pick.Trigger = rc.Provenance(os.Getenv(calltrace.EnvTrigger))
	applyTriggerEnv(pick.Trigger)
	if err := runRCSession(ctx, *dispatch, *sessionID, mode, prompt, *idle, pick, stderr); err != nil {
		fmt.Fprintln(stderr, "belai rc-session:", err)
		return 1
	}
	return 0
}

// rcPixStart checks the flags of a -mode pix-assistant session and loads its
// persona. The daemon never passes -controls, -shell or -git-sync on for one,
// so any of them is refused rather than ignored.
func rcPixStart(profile, gitSync string, controls, shell bool, stderr io.Writer) (rc.PixSession, int) {
	if controls || shell {
		fmt.Fprintln(stderr, "belai rc-session: a pix-assistant session takes no -controls or -shell")
		return rc.PixSession{}, 2
	}
	if gitSync != "" && gitSync != "off" {
		fmt.Fprintln(stderr, "belai rc-session: a pix-assistant session runs with -git-sync off")
		return rc.PixSession{}, 2
	}
	if _, ok := rc.PixPersonaName(profile); !ok {
		fmt.Fprintf(stderr, "belai rc-session: -mode pix-assistant needs -profile vuln-scout, patcher or verifier, not %q\n", profile)
		return rc.PixSession{}, 2
	}
	ps, err := rc.LoadPixPersona(profile)
	if err != nil {
		fmt.Fprintln(stderr, "belai rc-session:", err)
		return rc.PixSession{}, 1
	}
	return ps, 0
}

// rcModelPick is what a web request chose for the session: provider, model
// and effort (empty means the host's own default) and the git sync switch
// (nil means git.sync in settings).
type rcModelPick struct {
	Provider, Model, Effort string
	// Profile is the agent profile engaged for agent-mode turns; empty is the
	// default agent.
	Profile string
	GitSync *bool
	// Controls and AllowGuardrailsOff are the daemon's --web-controls and
	// --web-allow-guardrails-off, passed on as fixed argv.
	Controls, AllowGuardrailsOff bool
	// Shell is the daemon's --web-shell: the session runs shell lines the
	// website sends (internal/rc shell.go).
	Shell bool
	// Dirs are the extra workspace directories (/add-dir) beyond the working
	// directory; each is trust-checked before the session starts.
	Dirs []string
	// Options are a Keleustes dispatch's crew and step settings (-factory-option),
	// applied to the starting controls by rc.ApplyFactoryOptions.
	Options map[string]string
	// Pix, when set, makes this a pix-assistant session: agent mode with the
	// persona's text in the system block, its tools narrowed to rc.PixTools,
	// no kanban board, and registered as ephemeral with origin "pix".
	Pix *rc.PixSession
	// Ask is the start request's switch for permission asks (-ask); nil
	// leaves the resolved ask_permission (rcAskDisabled).
	Ask *bool
	// Provenance is the trigger's sentence for the first turn and Trigger its
	// cleaned JSON; both "" without a trigger.
	Provenance, Trigger string
	// Grant is the Keleustes vault grant the daemon passed on the inherited
	// descriptor (GrantFDEnv), or nil. Its keys answer this session's provider
	// resolution only, and it ends the session when it expires.
	Grant *factorylink.Grant
	// Resume and Fork are a Keleustes resume or fork of a stored session of
	// this project (rcResume); Answers the file of admitted answers (-answers).
	Resume, Fork, Answers string
	// Attachments is the file of the dispatched prompt's admitted attachments
	// (-attachments, row 53).
	Attachments string
}

// rcAskDisabled is the AskDisabled a remote session without web controls is
// built with. nil keeps today's rule: the resolved ask_permission decides, and
// a call that would ask is otherwise decided by the posture and permission
// rules because nobody can answer it. A request's ask outranks every settings
// layer for this one session, including the rule that a project may only turn
// asks on: it comes from the authenticated organization's factory setting or
// the user's explicit consent on a Pix Call, which a repository file cannot
// speak for. Off resolves asks to allow, as ask_permission false does; deny
// rules, the posture and the sandbox still apply. On keeps asks from being
// allowed even where the host's settings turn them off.
func rcAskDisabled(ask *bool) *bool {
	if ask == nil {
		return nil
	}
	off := !*ask
	return &off
}

// rcInitialAsk is the ask control a session with web controls starts with:
// the request's switch when it sent one (see rcAskDisabled for why it
// outranks the settings), else the resolved ask_permission. The web's /ask
// control changes it afterwards as usual.
func rcInitialAsk(settingsAsk bool, ask *bool) bool {
	if ask != nil {
		return *ask
	}
	return settingsAsk
}

// applyTriggerEnv makes the cleaned trigger this process's
// BELAI_SESSION_TRIGGER, for the process and for every tool and hook it runs
// (calltrace.Env adds it after the BELAI_ scrub). "" clears both.
func applyTriggerEnv(trigger string) {
	if trigger == "" {
		_ = os.Unsetenv(calltrace.EnvTrigger)
	} else {
		_ = os.Setenv(calltrace.EnvTrigger, trigger)
	}
	calltrace.SetTrigger(trigger)
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func runRCSession(ctx context.Context, dispatch, sessionID string, mode modes.Mode, prompt string, idle time.Duration, pick rcModelPick, stderr io.Writer) error { // nosec VNX-1048 -- rc session child wiring: trust checks, provider and posture resolution, mirror, controls and A2A, assembled once before rc.RunSession
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	// The daemon already checked the directory; check again here, where the
	// work happens, and fail closed.
	st, err := trustgate.Check(cwd)
	if err != nil {
		return fmt.Errorf("check trust for %s: %w", cwd, err)
	}
	if !st.Trusted {
		return fmt.Errorf("%s is not trusted on this host", cwd)
	}
	// Each extra directory is held to the same bar: the daemon checked it is
	// offered, and it is checked again here, failing closed.
	for _, d := range pick.Dirs {
		dst, err := trustgate.Check(d)
		if err != nil {
			return fmt.Errorf("check trust for %s: %w", d, err)
		}
		if !dst.Trusted {
			return fmt.Errorf("%s is not trusted on this host", d)
		}
	}
	roots := append([]string{cwd}, pick.Dirs...)
	// The resolved settings, the host's per-project preferences included (the
	// project settings page edits those), as a TUI session reads them.
	eff, err := config.Resolve(cwd, os.Getenv, config.Settings{})
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}
	settings := eff.Settings
	var startNote string
	if !settings.GuardrailsEnabled() {
		switch {
		case pick.AllowGuardrailsOff:
			// The host said a web session may run without them.
		case eff.Origin["guardrails"] == config.SourceProjectPrefs:
			// A preference (f3 in the TUI, or the project settings page) is
			// not the host's consent for remote sessions: they run with
			// guardrails on.
			on := true
			settings.Guardrails = &on
			startNote = "guardrails are on for this remote session: the project's preference to turn them off applies only where the host allows it"
		default:
			return errors.New("guardrails are off; remote sessions never run without them")
		}
	}
	// A Keleustes dispatch's harness gates (rc/factorygates.go) tighten this
	// session's settings only; the daemon already left out and audited any
	// that would loosen them, and ApplyGateOptions checks again.
	if ignored := rc.ApplyGateOptions(&settings, pick.Options); len(ignored) > 0 {
		startNote = strings.TrimPrefix(startNote+"; ", "; ") + "the host kept its own " + strings.Join(ignored, ", ") + " setting"
	}
	if err := run.PreloadClassifier(run.ResolveSecurityClassifier(settings.Classifier)); err != nil {
		return fmt.Errorf("load embedded classifier: %w", err)
	}
	projectPol, _ := posture.Load(cwd)
	basePol := posture.Defaults().Override(projectPol)
	pol := basePol
	if !settings.GuardrailsEnabled() {
		pol = posture.AllIgnore()
	}
	resolver, err := newResolver(cwd)
	if err != nil {
		return err
	}
	if g := pick.Grant; g != nil {
		// The grant's keys answer this session's provider resolution, and the
		// session ends when the grant does. Names only in the log.
		names := g.Apply(resolver)
		fmt.Fprintf(stderr, "rc-session: provider keys from %s: %s\n", g, strings.Join(names, ", "))
		if exp := g.Expires(); !exp.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, exp)
			defer cancel()
		}
	}
	// The host's own choice, as every other headless entry point resolves it:
	// settings, then the saved TUI selection. Without this an empty provider
	// falls through to the built-in openai default.
	if pick.Effort != "" {
		settings.Effort = pick.Effort
	}
	// A model named on the web is the user's explicit choice for the whole
	// session, so the host's routing table does not second-guess it.
	if pick.Provider != "" || pick.Model != "" {
		settings.Routing = nil
	}
	wantProvider, wantModel := workerModel(pick.Provider, pick.Model, settings, config.LoadState)
	// A model alone belongs to the host's default provider, not to openai.
	if pick.Provider == "" && pick.Model != "" {
		wantProvider, _ = workerModel("", "", settings, config.LoadState)
		wantModel = pick.Model
	}
	cfg, err := run.ResolveWithSource(wantModel, wantProvider, os.Getenv, resolver)
	if err != nil {
		return err
	}
	cfg, err = withClassifier(cfg, settings, resolver)
	if err != nil {
		return err
	}

	mcpMgr := mcp.StartAsync(ctx, effectiveMCP(settings, cwd), withBuiltinMCP(mcp.Options{
		Workdir:      cwd,
		HTTPClient:   httpclient.Default(),
		VulnetixAuth: func() (string, error) { return credentials.VulnetixAuthHeader(cwd) },
		Sandbox: func() sandbox.Policy {
			return sandbox.FromSettings(settings.Sandbox, roots, pol)
		},
	}, settings, cwd))
	mcp.SetActive(mcpMgr)
	defer mcpMgr.Close()
	defer startTelemetry(settings, cwd)()
	defer flushKanban(settings, cwd)
	defer recordUsage(sessionID, settings, nil)()

	// The transcript: the same JSONL a TUI session keeps, so the session
	// resumes with `belai -r`, and the syncer mirrors it to the website.
	store, err := session.NewStore()
	if err != nil {
		return err
	}
	key, err := session.KeyFor(cwd)
	if err != nil {
		return err
	}
	// A pix-assistant session is recorded under its own mode name and runs
	// its turns in agent mode.
	metaMode := mode
	activeProfile := ""
	if pick.Pix != nil {
		metaMode, mode, activeProfile = modes.ModePixAssistant, modes.ModeAgent, pick.Pix.Name
	}
	startMeta := session.Meta{Cwd: cwd, Mode: string(metaMode), ActiveProfile: activeProfile}
	var w *session.Writer
	var history []run.Turn
	if pick.Resume != "" {
		// A Keleustes resume or fork: the stored conversation is copied into
		// this new session and replayed as it was admitted.
		if w, history, err = rcResume(store, key, sessionID, pick.Resume, pick.Fork, startMeta); err != nil {
			return err
		}
	} else if w, err = session.NewWriter(store, key, sessionID, startMeta); err != nil {
		return err
	}
	answers, err := rcAnswers(pick.Answers, stderr)
	if err != nil {
		return err
	}
	name := "web · " + firstLine(prompt, 60)
	if pick.Pix != nil {
		name = "pix · " + firstLine(prompt, 60)
	} else if t := rc.TakeTitle(); t != "" {
		// A Keleustes dispatch's title, held to ThreadNameShape.
		name = t
	}
	w.Name(name)

	// The session mirrors to Keleustes when this host has joined one (the
	// daemon that started it serves Keleustes then too), else to the website.
	client, keleustes, err := rcSyncServer(cwd)
	if err != nil {
		return err
	}
	if keleustes != nil {
		defer keleustes.Close()
	}
	// Git hygiene: the session's branch is brought up to date with origin's
	// default branch before its first turn and after each commit. The request
	// (or git.sync in settings) says whether; the website can switch it for the
	// running session, and what it reads of the repository flows back with the
	// session's registration.
	gitOn := settings.GitSyncEnabled()
	if pick.GitSync != nil {
		gitOn = *pick.GitSync
	}
	gs := gitsync.New(cwd, gitOn, nil)
	go gs.Watch(ctx, gitsync.InfoEvery, nil)
	var backend sessionsync.Backend
	if keleustes != nil {
		backend = keleustes
	}
	syncer := sessionsync.New(sessionsync.Options{
		Client: client, Backend: backend, HostID: headless.HostID(),
		Host:          sessionsync.Host{Hostname: sessionsync.Hostname(), OS: runtime.GOOS, BelaiVersion: version.Version},
		RemotePrompts: settings.SyncRemotePromptsEnabled(),
		// Without session controls the only question a remote session puts to
		// the web is the review of a plan it wrote (permission asks are off), so
		// answers are taken whenever the sync setting allows them. With
		// controls, the ask control turns web answers on.
		RemoteAnswers:  settings.SyncRemoteAnswersEnabled(),
		RemoteCommands: pick.Controls,
		RemoteShell:    pick.Shell,
		Git:            gs.Raw,
		OnControls: func(_ string, c sessionsync.Controls) {
			if c.GitSync != nil && gs.Enabled() != *c.GitSync {
				gs.SetEnabled(*c.GitSync)
				gs.Kick()
			}
		},
	})
	// The mirror outlives ctx (a stop cancels it) long enough to upload the
	// last lines and end the session on the website.
	syncer.Start(context.Background())
	defer syncer.Close(5 * time.Second)
	info := sessionsync.SessionInfo{
		ID: sessionID, Path: store.SessionPath(key, sessionID), ProjectKey: string(key),
		ProjectName: key.Project(), Cwd: cwd, Name: name, Model: cfg.Model, Provider: cfg.Provider,
		Mode: string(metaMode), DispatchID: dispatch, ActiveProfile: activeProfile,
	}
	if pick.Pix != nil {
		info.Ephemeral, info.Origin = true, rc.PixOrigin
	}
	syncer.Activate(info)

	// A pix-assistant session is advisory: it gets no board, so no kanban
	// tool joins its read-only surface.
	var board *kanban.Store
	var src *kanban.Source
	if pick.Pix == nil {
		board, src = cliKanban(cwd, sessionID, settings)
	}
	if board != nil {
		// The session runs for hours: take the website's board before the first
		// turn and keep it current, or a card filed after the sandbox started
		// never reaches KanbanSearch. The deferred flushKanban above still runs.
		// The board goes where the host belongs: its Keleustes server, else
		// the website.
		if remote, done := headless.KanbanRemote(settings, cwd); remote != nil {
			defer done()
			defer startKanbanSync(ctx, board, remote)()
		}
	}
	tlog := turnlog.New(w)
	if startNote != "" {
		tlog.System(startNote)
	}
	// Every role-manager decision this session makes is written to its
	// transcript, shown or not.
	defer tlog.AttachRoleManager()()

	opts := rc.SessionOptions{
		Log: tlog, Mirror: syncer, Dispatch: dispatch,
		Prompt: prompt, Mode: mode, Profile: pick.Profile, Idle: idle, Out: stderr, Provenance: pick.Provenance,
		Workdir: cwd, SlashCommands: settings.SyncItemEnabled("command"),
		Models: rc.LocalModels, ContextWindows: settings.ContextWindows,
		Facts: map[string]any{
			"mode": string(metaMode), "provider": cfg.Provider, "model": cfg.Model, "effort": cfg.Effort,
			"guardrails": settings.GuardrailsEnabled(), "routing": cfg.Routing.Kind,
		},
		History: history,
	}
	if opts.Attachments, err = rc.ReadAttachmentsFile(pick.Attachments); err != nil {
		return fmt.Errorf("read attachments: %w", err)
	}
	if answers != nil {
		opts.Scripted = answers.answer
	}
	if keleustes != nil {
		opts.PlanFile = func(name, path string) { rcPlanFile(tlog, name, path) }
	}
	// Row 53: a later prompt's attachments are admitted here with the host's
	// classifier for this directory; the dispatched prompt's were admitted by
	// the daemon. Keleustes sends the bytes; a website prompt names them by
	// hash and they are fetched from the website first.
	opts.AdmitAttachments = func(ctx context.Context, raw []sessionsync.RemoteAttachment) ([]run.Attachment, error) {
		return rc.AdmitAttachments(ctx, raw, func(ctx context.Context, subject, text string) (string, error) {
			return rcAdmitText(ctx, cwd, subject, text)
		})
	}
	if keleustes == nil && client != nil && pick.Pix == nil {
		opts.FetchAttachments = func(ctx context.Context, refs []sessionsync.AttachmentRef) ([]sessionsync.RemoteAttachment, error) {
			return rc.FetchAttachmentRefs(ctx, client, headless.HostID(), refs)
		}
	}
	// File checkpoints back the console's undo and rewind: kept in a session
	// with web controls, or one whose dispatch asked for them.
	var ckpt *checkpoint.Tracker
	if pick.Pix == nil && (pick.Controls || pick.Options["checkpoints"] == "on") {
		ckpt = rcCheckpoints(settings, cwd, sessionID, roots, tlog)
	}
	narrow, persona := rcProfileNarrow(pick.Profile), ""
	if pick.Pix != nil {
		narrow, persona = rcNarrow(pick.Pix.Tools, pick.Pix.Skills), pick.Pix.Persona
	}
	// A2A: the session broadcasts its work, hears matching broadcasts and
	// answers messages in a side-turn (docs/a2a.md). One endpoint for the
	// session's life, whatever the controls rebuild.
	link := headless.OpenA2A(ctx, headless.Params{Cfg: cfg, Client: httpclient.Default(), Posture: pol, Workdir: cwd,
		Settings: settings, SessionID: sessionID, GitSync: gs}, activeProfileOr(pick.Profile, activeProfile), "", tlog.A2A)
	defer link.Close()
	if !pick.Controls {
		// Asks off exactly as for `belai -prompt`: nobody can answer one, so a
		// call that would ask is decided by the posture and permission rules.
		// AskDisabled stays with the settings unless the start request said
		// otherwise (rcAskDisabled): it resolves every ask to allow.
		sess, err := headless.NewSession(ctx, headless.Params{
			RunCaps: rcRunCaps(settings, sessionID), Checkpoints: ckpt,
			Cfg: cfg, Client: httpclient.Default(), Posture: pol, Workdir: cwd, Settings: settings,
			WorkspaceDirs: pick.Dirs, PlanMode: mode == modes.ModePlan, SessionID: sessionID,
			AllowAsk: false, AskDisabled: rcAskDisabled(pick.Ask),
			MCP: mcp.Active(), Kanban: board, KanbanSource: src, GitSync: gs,
			Narrow: narrow, Persona: persona, A2A: link,
		})
		if err != nil {
			w.System("remote session could not start: " + err.Error())
			syncer.Nudge()
			return err
		}
		opts.Agent = sess
		if pick.Pix != nil {
			// Nothing to review and nothing to execute: no plan executor, no
			// web answers, no shell.
			return rc.RunSession(ctx, opts)
		}
		if settings.SyncRemoteAnswersEnabled() {
			// The web can review a plan this session writes. An approved plan
			// runs on a session that resolves asks to allow: the person
			// approved it, and nobody could answer each edit's ask.
			opts.Answers = syncer
			opts.Executor = func() (rc.Runner, error) {
				allow := true
				return headless.NewSession(ctx, headless.Params{
					RunCaps: rcRunCaps(settings, sessionID), Checkpoints: ckpt,
					Cfg: cfg, Client: httpclient.Default(), Posture: pol, Workdir: cwd, Settings: settings,
					WorkspaceDirs: pick.Dirs, SessionID: sessionID, AllowAsk: false, AskDisabled: &allow,
					MCP: mcp.Active(), Kanban: board, KanbanSource: src, GitSync: gs,
					Narrow: rcProfileNarrow(pick.Profile), A2A: link,
				})
			}
		}
		if pick.Shell {
			// Shell lines arrive on the commands channel; there are no
			// controls to take, so the settings and posture are fixed.
			opts.Commands = syncer.Commands()
			opts.AckCommand = syncer.AckCommand
			opts.Shell = rcShellRunner(cwd, func() (config.Settings, posture.Policy) { return settings, pol },
				cfg, httpclient.Default(), rcShellCache())
		}
		return rc.RunSession(ctx, opts)
	}

	// Session controls from the web: the state starts from the resolved
	// settings and the request, and each change rebuilds the agent session
	// from a copy of the settings with the state overlaid. Nothing is written.
	modeName := string(mode)
	if modeName == "" {
		modeName = "auto"
	}
	ctlState := sessionctl.FromSettings(settings, modeName, cfg.Provider, cfg.Model, settings.Effort)
	if err := rc.ApplyFactoryOptions(&ctlState, pick.Options, pick.Controls); err != nil {
		return err
	}
	ctlState.Ask = rcInitialAsk(ctlState.Ask, pick.Ask)
	env := rcControlEnv(cfg, pick.AllowGuardrailsOff)
	var prevDiag io.Closer
	build := func(st sessionctl.State) (rc.Runner, error) {
		s := st.Apply(settings)
		p := basePol
		if !s.GuardrailsEnabled() {
			p = posture.AllIgnore()
		}
		c := cfg
		if st.Provider != cfg.Provider || st.Model != cfg.Model {
			// A model picked on the web outranks the routing table.
			s.Routing = nil
			nc, err := run.ResolveWithSource(st.Model, st.Provider, os.Getenv, resolver)
			if err != nil {
				return nil, err
			}
			if nc, err = withClassifier(nc, s, resolver); err != nil {
				return nil, err
			}
			c = nc
		}
		// code.model follows the controls: re-resolve it against the model
		// this build runs on.
		if withCode, err := run.WithCode(c.Routing, c, s.Code, resolver); err == nil {
			c.Routing = withCode
		}
		config.SetActiveJevThresholds(s.JevThresholds())
		// Language servers run only when the web turned them on, in this
		// directory the host trusts (internal/lsp scrubs their environment,
		// gives them their own process group and refuses every applyEdit).
		gate := rolemanager.DiagnosticsGateFromSettings(s, roots, st.LSP && s.LSPEnabled())
		askOff := !st.Ask
		sess, err := headless.NewSession(ctx, headless.Params{
			RunCaps: rcRunCaps(s, sessionID), Checkpoints: ckpt,
			Cfg: c, Client: httpclient.Default(), Posture: p, Workdir: cwd, WorkspaceDirs: pick.Dirs, Settings: s,
			SessionID: sessionID, AllowAsk: st.Ask, AskDisabled: &askOff,
			AskDecider: cliAskDecider(st.Ask, s, cwd),
			MCP:        mcp.Active(), Kanban: board, KanbanSource: src, GitSync: gs,
			Diagnostics: &gate, Narrow: rcProfileNarrow(pick.Profile), A2A: link,
		})
		if err != nil {
			closeDiagnoser(gate.Diagnoser)
			return nil, err
		}
		if prevDiag != nil {
			_ = prevDiag.Close()
		}
		prevDiag, _ = gate.Diagnoser.(io.Closer)
		return sess, nil
	}
	defer func() {
		if prevDiag != nil {
			_ = prevDiag.Close()
		}
	}()
	ctl, err := rc.NewController(ctlState, env, build)
	if err != nil {
		w.System("remote session could not start: " + err.Error())
		syncer.Nudge()
		return err
	}
	opts.Controls = ctl
	opts.Commands = syncer.Commands()
	opts.AckCommand = syncer.AckCommand
	opts.Changed = syncer.SetSessionControls
	opts.Answers = syncer
	// The console session actions (rc/actions.go), each the host's own code.
	opts.Actions = rcActionEnv{cfg: cfg, settings: settings, pol: pol, cwd: cwd, sessionID: sessionID, writer: w,
		tlog: tlog, ckpt: ckpt, runner: ctl.Runner, branch: func() string {
			if in := gs.Info(ctx, false); in != nil {
				return in.Branch
			}
			return ""
		}}.actions()
	// A branch switch from the web runs through the session's git hygiene:
	// hardened, time-bounded git that refuses a dirty tree or an operation
	// underway, and refreshes what the website shows of the repository.
	opts.Checkout, opts.CheckoutCheck = gs.Checkout, gs.CanCheckout
	if pick.Shell {
		// A web control can turn guardrails off or change the mode, so a
		// line is judged by the session's settings and posture as they are now.
		opts.Shell = rcShellRunner(cwd, func() (config.Settings, posture.Policy) {
			s := ctl.State().Apply(settings)
			p := basePol
			if !s.GuardrailsEnabled() {
				p = posture.AllIgnore()
			}
			return s, p
		}, cfg, httpclient.Default(), rcShellCache())
	}
	opts.AfterTurn = func(ctx context.Context, prompt string, res run.Result, paths []string) {
		rcAfterTurn(ctx, ctl, settings, cfg, pol, cwd, sessionID, tlog, prompt, res, paths)
	}
	return rc.RunSession(ctx, opts)
}

// rcProfileNarrow limits a web session engaged with an agent profile to the
// tools that profile lists (a flat profile's, or the definition's), exactly as
// the TUI does for an engaged agent. No profile, or one that lists none, keeps
// every tool.
func rcProfileNarrow(name string) func(*tools.Registry) *tools.Registry {
	if name == "" {
		return nil
	}
	var allow, skillNames []string
	if p, err := profiles.Load(name); err == nil {
		allow = p.Tools
	} else if p, err := agentprofile.Load(name); err == nil {
		allow, skillNames = p.Tools, p.Skills
	}
	return rcNarrow(allow, skillNames)
}

// rcNarrow limits a registry to the allowed tools and the Skill tool to the
// named skills. Nothing to narrow by keeps every tool.
func rcNarrow(allow, skillNames []string) func(*tools.Registry) *tools.Registry {
	if len(allow) == 0 && len(skillNames) == 0 {
		return nil
	}
	return func(r *tools.Registry) *tools.Registry { return fleet.NarrowTools(r, allow).WithSkills(skillNames) }
}

// rcControlEnv is what a web session's controls may name on this host: a
// provider it holds credentials for, the effort levels the model takes, the
// fast tier for ctrl+q, and guardrails off only with the host's flag.
func rcControlEnv(cfg run.Config, allowGuardrailsOff bool) sessionctl.Env {
	main := [2]string{cfg.Provider, cfg.Model}
	return sessionctl.Env{
		AllowGuardrailsOff: allowGuardrailsOff,
		CheckModel:         rc.CheckModel,
		Efforts: func(p, m string) []string {
			if l := models.Efforts(p, m); len(l) > 0 {
				return l
			}
			return models.DefaultEfforts()
		},
		Swap: func(st sessionctl.State) (string, string, bool) {
			f := cfg.Routing.Fast
			if f == nil || f.Model == "" {
				return "", "", false
			}
			if st.Provider == f.Provider && st.Model == f.Model {
				return main[0], main[1], true
			}
			return f.Provider, f.Model, true
		},
	}
}

// rcAfterTurn runs the auto-commit and the post-end test pass for a web
// session's finished turn, each when its control is on. Both go through the
// same paths as the TUI's and the CLI's: the commit is the harness's own, of
// the paths the goal's tools changed, and the pass runs under the session's
// gates. Their lines go to the transcript.
func rcAfterTurn(ctx context.Context, ctl *rc.Controller, settings config.Settings, cfg run.Config, pol posture.Policy, cwd, sessionID string, tlog *turnlog.Log, prompt string, res run.Result, paths []string) {
	st := ctl.State()
	s := st.Apply(settings)
	if !s.GuardrailsEnabled() {
		pol = posture.AllIgnore()
	}
	if st.AutoCommit && res.GoalSentinel == rolemanager.GoalComplete && len(paths) > 0 {
		msg := attribution.Message(forge.TaskCommitMessage(firstLine(prompt, 200), paths), sessionID)
		sha, err := forge.CommitPaths(ctx, forge.NonInteractiveRunner, cwd, paths, msg)
		switch {
		case err != nil:
			tlog.System("auto-commit: " + forge.CleanErr(err))
		case sha != "":
			tlog.System(fmt.Sprintf("auto-commit %s %s", sha, msg))
			if c, cerr := sessionmeasure.ReadHead(ctx, forge.NonInteractiveRunner, cwd); cerr == nil {
				tlog.Commit(c)
			}
			project, _ := kanban.ProjectFor(cwd)
			audit.Emit(audit.Fact{Kind: audit.RepoCommit, ActorKind: audit.ActorAgent, Actor: "belai",
				SessionID: sessionID, Repo: project, Commit: forge.HeadCommit(ctx, forge.NonInteractiveRunner, cwd), Outcome: "auto_commit"})
		}
	}
	if st.Mode == "plan" {
		return
	}
	trigger := testpass.TriggerSession
	if res.GoalSentinel == rolemanager.GoalComplete {
		trigger = testpass.TriggerGoal
	}
	if !headless.ShouldPostEnd(ctx, s, cwd, trigger) {
		return
	}
	sess, _ := ctl.Runner().(*agent.Session)
	out := headless.RunPostEnd(ctx, headless.PostEnd{
		Cfg: cfg, Client: httpclient.Default(), Posture: pol, Workdir: cwd, Settings: s,
		Session: sess, Trigger: trigger, Observe: tlog.Observe, Checks: tlog.CheckRuns,
		Notify: tlog.System,
	})
	tlog.Flush()
	tlog.System(out.Line())
	if out.Report != "" {
		tlog.System(out.Report)
	}
}

func closeDiagnoser(d rolemanager.Diagnoser) {
	if c, ok := d.(io.Closer); ok {
		_ = c.Close()
	}
}

func firstLine(s string, n int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}

// activeProfileOr is the profile an rc session's Agent Card names: the
// engaged one, else the session's active persona.
func activeProfileOr(profile, active string) string {
	if profile != "" {
		return profile
	}
	return active
}

// rcFactoryName is how the log and the preflight name a Keleustes server.
func rcFactoryName(p *factorylink.Profile) string {
	if p.ServerName != "" {
		return sanitize.Line(p.ServerName, 64)
	}
	return p.ServerID
}

// readSessionGrant reads the vault grant the rc daemon wrote to the
// descriptor GrantFDEnv names, or returns nil when it named none. The
// variable is cleared at once so nothing this session starts sees it, and
// the process is hardened (non-dumpable) before the keys are held.
func readSessionGrant() (*factorylink.Grant, error) {
	v := os.Getenv(factorylink.GrantFDEnv)
	if v == "" {
		return nil, nil
	}
	_ = os.Unsetenv(factorylink.GrantFDEnv)
	fd, err := strconv.Atoi(v)
	if err != nil || fd < 3 || fd > 64 {
		return nil, errors.New("the vault grant descriptor is not one the daemon opens")
	}
	f := os.NewFile(uintptr(fd), "keleustes-grant")
	if f == nil {
		return nil, errors.New("the vault grant descriptor is not open")
	}
	defer f.Close()
	vaultenv.Protect()
	return factorylink.ReadGrant(f, time.Now())
}
