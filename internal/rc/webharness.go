package rc

import (
	"runtime"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/harnessdetect"
	"github.com/vulnesis/belai/internal/harnessrun"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// Third-party agents from the website (docs/remote-control.md, "Third-party
// agents from the web"). A website start that names Dispatch.Harness runs
// the same harness session a Keleustes dispatch does (startHarness): the
// agent's own TUI on a pseudo-terminal, its transcript mirrored, prompts
// admitted by the host's classifier before they are typed. What differs is
// the key: no vault grant travels from the website, so "handoff" hands over
// the keys this host already holds for the agent's provider (cmd/belai
// hostGrant), and only in the variables the profile lists in grant_env.

// maxWebHarnesses bounds the advertised catalogue.
const maxWebHarnesses = 64

// webHarnesses is the catalogue the host PUT carries: the agents detected as
// launchable. Identifiers, names and lists from the registry; the version
// line is the binary's own output, kept to one cleaned line.
func webHarnesses() []sessionsync.RCHarness {
	if !harnessrun.Supported || runtime.GOOS == "windows" {
		return nil
	}
	if g, err := config.GlobalDir(); err == nil {
		harnessdetect.Default.Preload(harnessdetect.DetectFile(g))
	}
	return webHarnessList(harnessdetect.Default.All())
}

func webHarnessList(found []harnessdetect.Harness) []sessionsync.RCHarness {
	var out []sessionsync.RCHarness
	for _, h := range found {
		if !h.Launchable() || len(out) == maxWebHarnesses {
			continue
		}
		e := sessionsync.RCHarness{ID: h.ID, Name: sanitize.Line(h.Name, 64), Version: sanitize.Line(h.Version, 64),
			Conf: h.Conf, Modes: h.Modes, Resume: h.Resume, LoggedIn: h.LoggedIn, Transcript: h.Transcript, AllowKeys: h.AllowKeys}
		if r, ok := harness.ByID(h.ID); ok && r.Launch != nil {
			e.Keys = r.Launch.GrantEnv
		}
		out = append(out, e)
	}
	return out
}

// checkWebHarness refuses harness fields that do not fit a website request,
// before anything is looked up. checkHarness then checks them against what
// this host detected.
func checkWebHarness(r sessionsync.Dispatch) string {
	if r.Harness == "" {
		if r.HarnessMode != "" || r.HarnessResume != "" || r.HarnessKeys != "" {
			return "a harness mode, resume or key mode comes with a harness"
		}
		return ""
	}
	switch {
	case r.Kind != "start":
		return "a harness applies to a session start"
	case r.Resume != "" || r.Fork != "":
		return "a harness session continues its own native session (harnessResume), not a Belai one"
	case len(r.Refs) > 0 || len(r.Attachments) > 0:
		return "a harness session takes no attachments"
	case r.Branch != "" || r.Workspace != "" || len(r.Dirs) > 0:
		return "a harness session runs in the offered directory as it is"
	case r.Profile != "" || r.Provider != "" || r.Effort != "":
		return "a harness session takes a harness and a model, not a Belai profile, provider or effort"
	case r.Mode != "":
		return "a harness session takes one of the harness's own modes (harnessMode)"
	case r.HarnessKeys == harnessrun.KeysAlways:
		return "the website hands a key over per session (handoff) or not at all"
	}
	return ""
}

// startWebHarness starts a harness session for a website request.
func (d *Daemon) startWebHarness(r sessionsync.Dispatch) (string, string) {
	return d.startHarness(r, HarnessStart{ID: r.Harness, Mode: r.HarnessMode, Resume: r.HarnessResume, Keys: r.HarnessKeys}, nil)
}
