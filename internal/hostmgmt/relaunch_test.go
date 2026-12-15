package hostmgmt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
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
	// The flags are kept for rc's next start, and the inventory says so.
	saved, err := LoadRCFlags(e.home)
	if err != nil || saved["web_controls"] != "true" || saved["web_project_settings"] != "true" || len(saved) != 2 {
		t.Fatalf("saved %v, %v", saved, err)
	}
	g := e.m.gates()
	if !g.GetKeepsFlags() || g.GetSavedFlags()["web_controls"] != "true" {
		t.Fatalf("inventory gates %v", g)
	}
}

func TestRelaunchForThisDaemonOnlySavesNothing(t *testing.T) {
	e := newEnv(t, LevelProvision)
	params := map[string]string{"force_after_s": "0", "web_shell": "true", "persist": "false"}
	dry := last(e.act(&nodev1.HostAction{Kind: "rc_restart", DryRun: true, Params: params}))
	if pv := dry.GetPreviewJson(); !strings.Contains(pv, "last as long as this daemon") || !strings.Contains(pv, `"persist":"false"`) {
		t.Fatalf("preview: %s", pv)
	}
	e.act(&nodev1.HostAction{Id: "relaunch-2", Kind: "rc_restart", PreviewSha256: dry.GetPreviewSha256(), Params: params})
	if e.reexec != 1 || !slices.Equal(e.reexecArgs, []string{"--web-shell"}) {
		t.Fatalf("reexec %d with %q", e.reexec, e.reexecArgs)
	}
	if saved, err := LoadRCFlags(e.home); err != nil || saved != nil {
		t.Fatalf("saved %v, %v", saved, err)
	}
	e.wantRefused(e.act(&nodev1.HostAction{Kind: "rc_restart", DryRun: true,
		Params: map[string]string{"persist": "maybe"}}), "true or false")
}

func TestSavedFlagsMergeAndBecomeRCFlags(t *testing.T) {
	home := t.TempDir()
	if err := saveRCFlags(home, map[string]string{"web_shell": "true", "idle_s": "600", "max": "3"}); err != nil {
		t.Fatal(err)
	}
	if err := saveRCFlags(home, map[string]string{"web_shell": "false", "no_clone": "true"}); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadRCFlags(home)
	if err != nil {
		t.Fatal(err)
	}
	got := RCFlagArgs(saved)
	want := []RCFlag{{"web-shell", "false"}, {"no-clone", "true"}, {"max", "3"}, {"idle", "600s"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	// A hand-edited file sets only what a relaunch could.
	if err := os.WriteFile(RCFlagsPath(home), []byte(`{"keleustes_manage":"provision","max":"0","web_controls":"true"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if saved, _ := LoadRCFlags(home); len(saved) != 1 || saved["web_controls"] != "true" {
		t.Fatalf("loaded %v", saved)
	}
	if err := ResetRCFlags(home); err != nil {
		t.Fatal(err)
	}
	if saved, err := LoadRCFlags(home); err != nil || saved != nil {
		t.Fatalf("after reset %v, %v", saved, err)
	}
	if err := ResetRCFlags(home); err != nil {
		t.Fatalf("second reset: %v", err)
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

// reportFails is a transport whose reports fail until ok is set.
type reportFails struct {
	*fakeTransport
	ok bool
}

func (r *reportFails) Report(ctx context.Context, in *nodev1.HostInventory) error {
	if !r.ok {
		return errors.New("rpc error: PermissionDenied")
	}
	return r.fakeTransport.Report(ctx, in)
}

func TestAFailedReportIsLoggedOncePerReason(t *testing.T) {
	var logs []string
	e := newEnv(t, LevelRead, func(o *Options) {
		o.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	})
	rf := &reportFails{fakeTransport: e.ft}
	e.m.t = rf
	for range 3 {
		_ = e.m.report(context.Background(), true)
	}
	if e.m.ReportError() == "" || len(logs) != 1 || !strings.Contains(logs[0], "PermissionDenied") {
		t.Fatalf("error %q, logs %q", e.m.ReportError(), logs)
	}
	rf.ok = true
	if err := e.m.report(context.Background(), true); err != nil || e.m.ReportError() != "" {
		t.Fatalf("report %v, error %q", err, e.m.ReportError())
	}
	if len(logs) != 2 || !strings.Contains(logs[1], "reported again") {
		t.Fatalf("logs %q", logs)
	}
}
