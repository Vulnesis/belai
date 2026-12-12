// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package hostmgmt

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/updater"
)

func belaiScript(v string) string { return "#!/bin/sh\necho belai " + v + "\n" }

// updateEnv is a host at the default gate running belai 1.2.3 from a release
// binary, with 1.3.0 published and signed.
func updateEnv(t *testing.T, level Level, mut ...func(*Options)) *env {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, v := range []string{"1.2.3", "1.3.0"} {
		h := sha256.Sum256([]byte(belaiScript(v)))
		sums := hex.EncodeToString(h[:]) + "  belai-linux-amd64\n"
		files["/v"+v+"/belai-linux-amd64"], files["/v"+v+"/checksums.txt"] = belaiScript(v), sums
		files["/v"+v+"/checksums.txt.sig"] = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(sums)))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			_, _ = w.Write([]byte(b))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	e := newEnv(t, level, append([]func(*Options){func(o *Options) {
		o.UpdatesOff, o.BelaiReleases, o.CLIReleases = "", srv.URL, srv.URL
		o.ReleaseKey = base64.StdEncoding.EncodeToString(pub)
	}}, mut...)...)
	if err := os.WriteFile(e.o.Exe, []byte(belaiScript("1.2.3")), 0o755); err != nil {
		t.Fatal(err)
	}
	return e
}

func from(surface string) *nodev1.HostOrigin {
	return &nodev1.HostOrigin{Actor: "owner", Surface: surface}
}

func updateTo(v string, o *nodev1.HostOrigin) *nodev1.HostAction {
	return &nodev1.HostAction{Kind: kindUpdate, Params: map[string]string{"component": "belai", "version": v}, Origin: o}
}

func relaunch(o *nodev1.HostOrigin) *nodev1.HostAction {
	return &nodev1.HostAction{Kind: kindRelaunch, Params: map[string]string{"component": "belai"}, Origin: o}
}

func (e *env) belaiFact() *nodev1.ComponentFact {
	for _, f := range e.m.components(context.Background()) {
		if f.GetComponent() == "belai" {
			return f
		}
	}
	return &nodev1.ComponentFact{}
}

func TestUpdateThenRelaunchAtTheDefaultGate(t *testing.T) {
	e := updateEnv(t, DefaultLevel)
	if f := e.belaiFact(); f.GetRunning() != "1.2.3" || f.GetInstalled() != "1.2.3" || f.GetChannel() != "release" || f.GetBlocked() != "" {
		t.Fatalf("before: %v", f)
	}
	e.wantRefused(e.act(relaunch(from("fleet/updates"))), "no newer version is installed")

	// Keleustes's updater asks, with no preview.
	u := last(e.act(updateTo("v1.3.0", from(surfaceAuto))))
	if u.GetState() != stateDone || !strings.Contains(u.GetResultJson(), `"installed":"1.3.0"`) {
		t.Fatalf("update: %v", u)
	}
	if e.reexec != 0 || e.drains != 0 {
		t.Fatal("an update restarted the daemon")
	}
	if f := e.belaiFact(); f.GetRunning() != "1.2.3" || f.GetInstalled() != "1.3.0" {
		t.Fatalf("after: %v", f)
	}

	// Busy: nothing is stopped and the daemon takes work again.
	e.busy = true
	if u := last(e.act(relaunch(from("fleet/updates")))); u.GetState() != stateFailed || !strings.HasPrefix(u.GetError(), "busy:") {
		t.Fatalf("busy: %v", u)
	}
	if e.reexec != 0 || e.undrains != 1 {
		t.Fatalf("busy: reexec %d, undrain %d", e.reexec, e.undrains)
	}
	e.busy = false
	a := relaunch(from("fleet.host/overview"))
	a.Id = "relaunch-1"
	e.act(a)
	if e.reexec != 1 {
		t.Fatalf("reexec %d", e.reexec)
	}
	if ev := e.auditFor("relaunch-1"); len(ev) == 0 {
		t.Fatal("the relaunch was not audited")
	}
}

// The new process settles the relaunch; a version other than the one
// installed rolls back, as after rc_restart.
func TestRelaunchIsSettledByTheNewProcess(t *testing.T) {
	for version, want := range map[string]string{"1.3.0": stateDone, "1.2.3": stateFailed} {
		e := updateEnv(t, DefaultLevel)
		if err := e.m.writeMarker(restartMarker{ActionID: "r1", Expect: "1.3.0", Exe: e.o.Exe}); err != nil {
			t.Fatal(err)
		}
		_ = e.m.q.put(&record{ID: "r1", Kind: kindRelaunch, State: stateRunning, Received: time.Now(), Action: []byte(`{"id":"r1","kind":"component_relaunch"}`)})
		e.o.Version = version
		m, err := New(e.o)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := m.q.get("r1"); got.State != want {
			t.Fatalf("%s: %s, want %s", version, got.State, want)
		}
	}
}

func TestWhoMayAskForUpdates(t *testing.T) {
	e := updateEnv(t, DefaultLevel)
	e.wantRefused(e.act(relaunch(from(surfaceAuto))), "not allowed from there")
	for _, o := range []*nodev1.HostOrigin{from("plan:1"), from("workflow:1"), from("a2a"), from(""),
		{Actor: "agent", Surface: "fleet/updates"}, {Actor: "owner", Surface: "fleet/updates", RunId: "r"},
		{Actor: "owner", Surface: surfaceAuto, WorkflowId: "w"}} {
		e.wantRefused(e.act(updateTo("v1.3.0", o)), "not allowed from there")
		e.wantRefused(e.act(relaunch(o)), "not allowed from there")
	}
	planned := updateTo("v1.3.0", from("fleet/updates"))
	planned.PlanRunId = "p"
	e.wantRefused(e.act(planned), "not allowed from there")

	auto := from(surfaceAuto)
	e.wantRefused(e.act(updateTo("v1.3.0-rc.1", auto)), "stable release")
	e.wantRefused(e.act(updateTo("latest", auto)), "version")
	other := updateTo("v1.3.0", auto)
	other.Params["component"] = "broker"
	e.wantRefused(e.act(other), "component")
	e.stopped = true
	e.wantRefused(e.act(updateTo("v1.3.0", auto)), "the factory is stopped")
	e.wantRefused(e.act(relaunch(from("fleet/updates"))), "the factory is stopped")
	if b, _ := os.ReadFile(e.o.Exe); string(b) != belaiScript("1.2.3") || e.reexec != 0 {
		t.Fatal("a refused action changed something")
	}
}

func TestUpdatesTurnedOff(t *testing.T) {
	e := updateEnv(t, LevelProvision, func(o *Options) { o.UpdatesOff = "belai rc runs with --keleustes-updates=false" })
	e.wantRefused(e.act(updateTo("v1.3.0", from("fleet/updates"))), "--keleustes-updates=false")
	e.wantRefused(e.act(relaunch(from("fleet/updates"))), "--keleustes-updates=false")
	if f := e.belaiFact(); f.GetInstalled() != "1.2.3" || !strings.Contains(f.GetBlocked(), "--keleustes-updates=false") {
		t.Fatalf("fact: %v", f)
	}
	off := updateEnv(t, LevelOff)
	off.wantRefused(off.act(updateTo("v1.3.0", from(surfaceAuto))), "host management is off")
}

// A dry run says what would happen and changes nothing.
func TestUpdateDryRun(t *testing.T) {
	e := updateEnv(t, DefaultLevel)
	a := updateTo("v1.3.0", from("fleet/updates"))
	a.DryRun = true
	if u := last(e.act(a)); u.GetState() != stateDone || !strings.Contains(u.GetPreviewJson(), `"from":"1.2.3"`) {
		t.Fatalf("%v", u)
	}
	if b, _ := os.ReadFile(e.o.Exe); string(b) != belaiScript("1.2.3") {
		t.Fatal("a dry run installed")
	}
}

func TestAnotherUpdateHoldsThisOne(t *testing.T) {
	e := updateEnv(t, DefaultLevel)
	defer func(d time.Duration) { updateLockWait = d }(updateLockWait)
	updateLockWait = 0
	release, err := updater.Lock(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if u := last(e.act(updateTo("v1.3.0", from(surfaceAuto)))); u.GetState() != stateFailed || !strings.Contains(u.GetError(), "another Vulnesis program") {
		t.Fatalf("%v", u)
	}
	release()
	if u := last(e.act(updateTo("v1.3.0", from(surfaceAuto)))); u.GetState() != stateDone {
		t.Fatalf("%v", u)
	}
}

func TestUpdateKindsAreAdvertised(t *testing.T) {
	e := updateEnv(t, DefaultLevel)
	for _, k := range []string{kindUpdate, kindRelaunch} {
		if !slices.Contains(e.m.advertised(), k) || ClassOf(k) != ClassUpdate {
			t.Fatalf("%s is not advertised as an update", k)
		}
	}
}
