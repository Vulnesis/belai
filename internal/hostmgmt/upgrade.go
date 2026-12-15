package hostmgmt

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/version"
	"github.com/vulnesis/belai/internal/vulnetixcli"
)

// belai_upgrade and rc_restart (docs/gaps/host-management.md §5.5).

func planBelaiUpgrade(_ context.Context, c *call) (*Plan, string) {
	m := c.m
	exe := m.o.Exe
	if exe == "" {
		return nil, "this daemon does not know its own binary"
	}
	ver := c.p["version"]
	method, _ := vulnetixcli.DetectInstall(exe, nil)
	pl := &Plan{Params: map[string]string{"version": ver, "method": string(method)}}
	switch method {
	case vulnetixcli.InstallBrew:
		pl.Steps = []Step{{Argv: []string{"brew", "upgrade", "--formula", "vulnesis/tap/belai"}}}
	case vulnetixcli.InstallScoop:
		pl.Steps = []Step{{Argv: []string{"scoop", "update", "belai"}}}
	case vulnetixcli.InstallGo:
		if ver == "" {
			return nil, "a go install names the version to pin"
		}
		pl.Steps = []Step{{Argv: []string{"go", "install", "github.com/vulnesis/belai/cmd/belai@" + ver}}}
	default:
		if ver == "" {
			return nil, "a direct upgrade names the release version to pin"
		}
		name := "belai"
		if version.Variant != "" {
			name += "-" + version.Variant
		}
		asset := m.assetName(name)
		base := strings.TrimRight(m.o.BelaiReleases, "/") + "/" + ver + "/"
		pl.Steps = []Step{{Download: &Download{URL: base + asset, Checksums: base + "checksums.txt", Asset: asset, To: exe},
			Backup: filepath.Join(filepath.Dir(exe), "belai.prev")}}
		pl.Params["method"] = "direct"
	}
	pl.Notes = []string{"the running daemon keeps the old binary until rc_restart"}
	return pl, ""
}

// backup copies the binary about to be replaced to its backup path.
func backup(from, to string) error {
	src, err := os.Open(from) // nosec GOSEC-G304 -- the downloaded release binary in belai's own temp dir
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755) // nosec GOSEC-G304 -- staged binary next to the executable being upgraded
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Rename(to+".tmp", to)
}

func planRCRestart(_ context.Context, c *call) (*Plan, string) {
	if c.m.o.Hooks.Drain == nil || c.m.o.Hooks.Reexec == nil {
		return nil, "this daemon cannot restart itself"
	}
	force := c.p["force_after_s"]
	if force == "" {
		force = "300"
	}
	set := relaunchSet(c.p)
	changes, why := relaunchNotes(c.m.o.Gates, set, persists(c.p))
	if why != "" {
		return nil, why
	}
	args := c.m.o.Args
	if len(set) > 0 {
		args = rewriteRCArgs(args, set)
	}
	argv := append([]string{c.m.o.Exe, "rc"}, args...)
	params := map[string]string{"force_after_s": force}
	if v := c.p["expect_version"]; v != "" {
		params["expect_version"] = v
	}
	for k, v := range set {
		params[k] = v
	}
	if !persists(c.p) {
		params["persist"] = "false"
	}
	notes := append([]string{"new dispatches are refused while it drains; it re-execs once sessions and workers reach 0 or force_after_s passes"}, changes...)
	return &Plan{Params: params, Steps: []Step{{Argv: argv}}, Notes: notes}, ""
}

// runRCRestart drains, then re-execs. The update before the re-exec leaves
// the action running; the new process settles it done when it starts
// (queue.recover), and Keleustes checks the new link's version.
func runRCRestart(ctx context.Context, c *call, pl *Plan) result {
	secs, _ := strconv.Atoi(pl.Params["force_after_s"])
	c.line(ctx, "draining: new dispatches are refused")
	c.m.update(ctx, c, &nodev1.HostActionUpdate{State: stateRunning, Step: "drain"}, "")
	forced := c.m.o.Hooks.Drain(ctx, time.Duration(secs)*time.Second)
	if forced {
		c.line(ctx, "force_after_s passed with work still running")
	}
	// The new argv after "rc" when the restart changes flags; nil keeps the
	// daemon's own.
	var args []string
	if set := relaunchSet(pl.Params); len(set) > 0 {
		args = pl.Steps[0].Argv[2:]
		if persists(pl.Params) && c.m.o.Home != "" {
			if err := saveRCFlags(c.m.o.Home, set); err != nil {
				c.line(ctx, "the new flags could not be saved for the next start: "+err.Error())
			} else {
				c.line(ctx, "saved the new flags for the next start ("+RCFlagsFile+")")
			}
		}
	}
	return c.m.reexec(ctx, c, pl.Params["expect_version"], args)
}

// reexec replaces this process with the binary on disk, with args as its argv
// after "rc" (nil keeps the daemon's own). It returns only when that failed,
// with the daemon taking work again.
func (m *Manager) reexec(ctx context.Context, c *call, expect string, args []string) result {
	shown := m.o.Args
	if args != nil {
		shown = args
	}
	c.line(ctx, "re-exec "+strings.Join(displayArgv(m.o.UserHome, append([]string{m.o.Exe, "rc"}, shown...)), " "))
	c.m.update(ctx, c, &nodev1.HostActionUpdate{State: stateRunning, Step: "reexec", Pct: 90}, "")
	mk := restartMarker{ActionID: c.a.GetId(), Expect: expect, Exe: c.m.o.Exe}
	if prev := filepath.Join(filepath.Dir(c.m.o.Exe), "belai.prev"); fileExists(prev) {
		mk.Prev = prev
	}
	if err := c.m.writeMarker(mk); err != nil {
		if m.o.Hooks.Undrain != nil {
			m.o.Hooks.Undrain()
		}
		return failed("the restart marker could not be written; not restarting")
	}
	err := c.m.o.Hooks.Reexec(args)
	if err != nil {
		_ = os.Remove(c.m.markerPath())
	}
	if c.m.o.Hooks.Undrain != nil {
		c.m.o.Hooks.Undrain()
	}
	if err != nil {
		return failed("the re-exec failed; the daemon keeps running the old process")
	}
	return done("")
}
