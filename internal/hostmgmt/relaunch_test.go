package hostmgmt

import (
	"slices"
	"strings"
	"testing"

	"github.com/vulnetix/belai/internal/factorylink/nodev1"
)

func TestRewriteRCArgsReplacesOnlyTheNamedFlags(t *testing.T) {
	args := []string{"--dir", "/w/a", "-web-shell", "--max", "3", "--keleustes-manage=provision",
		"--web-controls=false", "--allow-private-cidr", "10.9.0.0/16", "--idle=10m"}
	got := rewriteRCArgs(args, map[string]string{
		"web_controls": "true", "web_shell": "false", "max": "5", "idle_s": "600",
	})
	want := []string{"--dir", "/w/a", "--keleustes-manage=provision", "--allow-private-cidr", "10.9.0.0/16",
		"--web-controls", "--max=5", "--idle=600s"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	// Nothing named: the argv is kept as it was.
	if got := rewriteRCArgs(args, map[string]string{}); !slices.Equal(got, args) {
		t.Fatalf("unchanged argv = %q", got)
	}
}

func TestRestartRelaunchesWithNewFlags(t *testing.T) {
	e := newEnv(t, LevelProvision, func(o *Options) {
		o.Args = []string{"--dir", "/w/a", "--keleustes-manage=provision"}
	})
	params := map[string]string{"force_after_s": "0", "web_controls": "true", "web_project_settings": "true"}
	dry := last(e.act(&nodev1.HostAction{Kind: "rc_restart", DryRun: true, Params: params}))
	pv := dry.GetPreviewJson()
	for _, s := range []string{"--web-controls off → on", "--web-project-settings off → on", `"web_controls":"true"`} {
		if !strings.Contains(pv, s) {
			t.Fatalf("preview lacks %q: %s", s, pv)
		}
	}
	e.act(&nodev1.HostAction{Id: "relaunch-1", Kind: "rc_restart", PreviewSha256: dry.GetPreviewSha256(), Params: params})
	want := []string{"--dir", "/w/a", "--keleustes-manage=provision", "--web-controls", "--web-project-settings"}
	if e.reexec != 1 || !slices.Equal(e.reexecArgs, want) {
		t.Fatalf("reexec %d with %q", e.reexec, e.reexecArgs)
	}
}

func TestRestartWithoutFlagsKeepsTheArgv(t *testing.T) {
	e := newEnv(t, LevelProvision)
	dry := last(e.act(&nodev1.HostAction{Kind: "rc_restart", DryRun: true, Params: map[string]string{"force_after_s": "0"}}))
	e.act(&nodev1.HostAction{Id: "restart-k", Kind: "rc_restart", PreviewSha256: dry.GetPreviewSha256(), Params: map[string]string{"force_after_s": "0"}})
	if e.reexec != 1 || e.reexecArgs != nil {
		t.Fatalf("reexec %d with %q", e.reexec, e.reexecArgs)
	}
}

func TestRelaunchRefusesGuardrailsOffWithoutControls(t *testing.T) {
	e := newEnv(t, LevelProvision)
	e.wantRefused(e.act(&nodev1.HostAction{Kind: "rc_restart", DryRun: true,
		Params: map[string]string{"web_allow_guardrails_off": "true"}}), "needs web_controls")
	e.wantRefused(e.act(&nodev1.HostAction{Kind: "rc_restart", DryRun: true,
		Params: map[string]string{"max": "0"}}), "whole number")
	e.wantRefused(e.act(&nodev1.HostAction{Kind: "rc_restart", DryRun: true,
		Params: map[string]string{"web_shell": "yes"}}), "true or false")
}
