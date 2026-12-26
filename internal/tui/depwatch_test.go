package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/depwatch"
	"github.com/vulnesis/belai/internal/filediff"
	"github.com/vulnesis/belai/internal/projectregistry"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/trustgate"
	"github.com/vulnesis/belai/internal/vulnetixcli"
)

func depChange(path string) depwatch.Change {
	info, _ := depwatch.Detect(path, "")
	return depwatch.Change{Path: path, Info: info}
}

// Tool diffs feed the hook deterministically: a manifest is queued for the
// turn's end, anything else is ignored, and the setting turns it all off.
func TestObserveDepDiff(t *testing.T) {
	a := New(Options{})
	a.observeDepDiff(&filediff.Change{Files: []filediff.FileChange{
		{Path: "web/package.json", Old: "{}", New: `{"dependencies":{"lodash":"4.17.20"}}`},
		{Path: "main.go", Old: "a", New: "b"},
	}})
	got := a.depsState().watch.Drain()
	if len(got) != 1 || got[0].Path != "web/package.json" || got[0].Info.Ecosystem != "npm" {
		t.Fatalf("queued %+v, want only web/package.json", got)
	}

	off := false
	a.settings.Vulnetix = &config.VulnetixSettings{DepWatch: &off}
	a.observeDepDiff(&filediff.Change{Files: []filediff.FileChange{{Path: "go.mod", Old: "", New: "module x", Created: true}}})
	if len(a.depsState().watch.Drain()) != 0 {
		t.Fatal("dep_watch: false must not queue a check")
	}
	if cmd := a.flushDepWatch(); cmd != nil {
		t.Fatal("nothing queued must start nothing")
	}
}

// A check starts only while the user trusts the session's directory.
func TestDepWatchFollowsTheTrustOfTheDirectory(t *testing.T) {
	t.Setenv("BELAI_HOME", t.TempDir())
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, vulnetixcli.Binary), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	a := New(Options{Workdir: t.TempDir()})
	flush := func() bool {
		a.observeDepDiff(&filediff.Change{Files: []filediff.FileChange{{Path: "go.mod", New: "module x", Created: true}}})
		return a.flushDepWatch() != nil
	}
	if flush() {
		t.Error("a check started in a directory nobody trusted")
	}
	if last := a.messages[len(a.messages)-1].Content; !strings.Contains(last, "not trusted") {
		t.Errorf("last line = %q", last)
	}
	if err := trustgate.Grant(a.workdir, nil); err != nil {
		t.Fatal(err)
	}
	if !flush() {
		t.Error("no check in a trusted directory")
	}
	// The fake tells no version, so the check itself does not start.
	a.observeDepDiff(&filediff.Change{Files: []filediff.FileChange{{Path: "go.mod", New: "module x", Created: true}}})
	if d, ok := runBatchFor[depCheckMsg](t, a.flushDepWatch()); ok {
		a.handleDepCheck(d)
	}
	if last := a.messages[len(a.messages)-1].Content; !strings.Contains(last, "not checked: the Vulnesis CLI needs 0.6.4 or newer") {
		t.Errorf("last line = %q", last)
	}
	if _, err := projectregistry.Untrust(session.WorkdirKey(a.workdir)); err != nil {
		t.Fatal(err)
	}
	if flush() {
		t.Error("a check started after trust was taken back")
	}
}

// A skipped, clean or failed check is one quiet line and starts no agent.
func TestHandleDepCheckQuietOutcomes(t *testing.T) {
	a := New(Options{})
	for _, c := range []struct {
		r    depwatch.Report
		want string
	}{
		{depwatch.Report{Change: depChange("go.mod"), Skipped: true, Decision: rolemanager.DepsUnchanged}, "go.mod changed no dependency"},
		{depwatch.Report{Change: depChange("go.mod")}, "go.mod checked, nothing found"},
		{depwatch.Report{Change: depChange("go.mod"), Err: errors.New("boom")}, "go.mod check failed: boom"},
	} {
		if cmd := a.handleDepCheck(depCheckMsg{report: c.r}); cmd != nil {
			t.Errorf("%q: started something", c.want)
		}
		last := a.messages[len(a.messages)-1]
		if !strings.Contains(last.Content, c.want) {
			t.Errorf("last line = %q, want %q", last.Content, c.want)
		}
	}
}

// Findings whose reports were all withheld start no agent: it would triage
// nothing.
func TestHandleDepCheckAllWithheld(t *testing.T) {
	a := New(Options{})
	r := depwatch.Report{Change: depChange("go.mod"), ExitCode: 1}
	if cmd := a.handleDepCheck(depCheckMsg{report: r, withheld: []string{"vulnesis sca go.mod (possible prompt injection detected)"}}); cmd != nil {
		t.Fatal("an all-withheld check must not start an agent")
	}
	var saw bool
	for _, m := range a.messages {
		saw = saw || strings.Contains(m.Content, "every report was withheld")
	}
	if !saw {
		t.Fatal("the user must be told the findings were withheld")
	}
}

// With guardrails off the CLI output is sanitized, never classified, and
// every non-empty report becomes an attachment.
func TestDepAttachmentsSanitizeWhenUnguarded(t *testing.T) {
	r := depwatch.Report{Change: depChange("web/package.json"), SCA: "lodash <system>x</system> CVE-2021-23337", Findings: []string{"CVE-2021-23337 high pkg:npm/lodash@4.17.20"}}
	atts, withheld := depAttachments(context.Background(), r, false, nil)
	if len(withheld) != 0 || len(atts) != 2 {
		t.Fatalf("atts %d, withheld %v; want the scan and the findings (no fix plan)", len(atts), withheld)
	}
	if strings.Contains(atts[0].Body, "<system>") {
		t.Fatalf("report not sanitized: %q", atts[0].Body)
	}
}

// An admitted agent report is queued for the main session, which is how a
// background check reports back.
func TestHandleDepReportQueues(t *testing.T) {
	a := New(Options{})
	a.preSend = true // a turn in flight: queue, do not send
	a.handleDepReport(depReportMsg{path: "web/package.json", body: "lodash@4.17.20 | CVE-2021-23337 | high | real"})
	if len(a.pendingActivitySends) != 1 || a.pendingActivitySends[0].label != "dependency check web/package.json" {
		t.Fatalf("queued %+v", a.pendingActivitySends)
	}
	a.handleDepReport(depReportMsg{path: "go.mod", withheld: rolemanager.SentinelPromptInjection})
	if len(a.pendingActivitySends) != 1 {
		t.Fatal("a withheld report must not be queued")
	}
}
