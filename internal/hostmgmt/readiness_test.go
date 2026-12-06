package hostmgmt

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
)

// The same vector as kls-scan machine.rs: both reporters land on one key.
func TestReadinessMachineKeyMatchesKeleustes(t *testing.T) {
	if got := machineKeyOf("m1", "alice"); got != "8c55b29528c6077d8766971d2e2d949aac66bb12c142da55a99a6b559c1eb55f" {
		t.Fatalf("machine key %s", got)
	}
}

// The cases kls-scan ci.rs tests, so both reporters read CI the same way.
func TestCITokensMatchKeleustes(t *testing.T) {
	gh := `
name: ci
on: [push]
jobs:
  scan:
    runs-on: ubuntu-latest
    container: { image: "returntocorp/semgrep:latest" }
    steps:
      - uses: actions/checkout@v4
      - uses: GitHub/CodeQL-Action/init@v3
      - run: |
          sudo apt-get install -y jq
          FOO=1 semgrep ci --config auto | tee out.txt
          cargo +nightly audit && echo ok
      - uses: ${{ matrix.action }}
  provenance:
    uses: slsa-framework/slsa-github-generator/.github/workflows/generator_generic_slsa3.yml@v2.0.0
`
	tk := ciTokens([]byte(gh))
	for _, want := range []string{"uses:actions/checkout", "uses:github/codeql-action/init", "image:returntocorp/semgrep:latest", "run:apt-get", "run:semgrep", "run:cargo", "run:cargo audit"} {
		if !slices.Contains(tk, want) {
			t.Errorf("missing %q in %v", want, tk)
		}
	}
	for _, x := range tk {
		if strings.Contains(x, "tee") || strings.Contains(x, "echo") || strings.Contains(x, "matrix") {
			t.Errorf("unexpected %q", x)
		}
	}
	gl := `
image: golang:1.23
variables:
  RUNNER_GENERATE_ARTIFACTS_METADATA: "true"
  DEPLOY_TOKEN: hunter2
lint:
  image: { name: golangci/golangci-lint:v1.61 }
  before_script: [ "go mod download" ]
  script:
    - golangci-lint run
    - /usr/local/bin/trivy fs .
`
	want := []string{"image:golang:1.23", "var:RUNNER_GENERATE_ARTIFACTS_METADATA", "image:golangci/golangci-lint:v1.61", "run:go", "run:golangci-lint", "run:trivy"}
	if got := ciTokens([]byte(gl)); !reflect.DeepEqual(got, want) {
		t.Fatalf("gitlab tokens\n got %v\nwant %v", got, want)
	}
	bb := `
pipelines:
  default:
    - step:
        image: python:3.12
        script:
          - pipx run semgrep --config auto
          - pipe: atlassian/git-secrets-scan:0.5.1
`
	tk = ciTokens([]byte(bb))
	if !slices.Contains(tk, "run:pipx") || !slices.Contains(tk, "run:semgrep") || !slices.Contains(tk, "image:python:3.12") {
		t.Fatalf("bitbucket tokens %v", tk)
	}
	if ciTokens([]byte("{{ not yaml")) != nil {
		t.Fatal("bad yaml gives tokens")
	}
}

func TestRemotesLoseCredentials(t *testing.T) {
	r := parseRemotes("origin\thttps://user:ghp_x@github.com/a/b.git (fetch)\norigin\thttps://user:ghp_x@github.com/a/b.git (push)\nup\tgit@gitlab.com:c/d.git (fetch)\n")
	if len(r) != 2 || r[0].Url != "https://github.com/a/b.git" || r[1].Url != "git@gitlab.com:c/d.git" {
		t.Fatalf("remotes %v", r)
	}
	if remoteHost("git@gitlab.com:c/d.git") != "gitlab.com" || remoteHost("https://x@GitHub.com:443/a") != "github.com" {
		t.Fatal("remote hosts")
	}
}

type fakeReadiness struct {
	sent []*nodev1.ReadinessReport
	acks []*nodev1.ReadinessAck
}

func (f *fakeReadiness) Readiness(_ context.Context, in *nodev1.ReadinessReport) (*nodev1.ReadinessAck, error) {
	f.sent = append(f.sent, in)
	a := f.acks[0]
	f.acks = f.acks[1:]
	return a, nil
}

// belai heartbeats first and walks nothing while another reporter owns the
// machine; once it owns it and Keleustes wants facts, it scans.
func TestReadinessStaysIdleUnlessOwner(t *testing.T) {
	m := &Manager{o: Options{UserHome: t.TempDir(), Version: "t"}}
	cfg := &nodev1.ReadinessConfig{Roots: []string{"~"}, Tools: []string{"git|git"}}
	f := &fakeReadiness{acks: []*nodev1.ReadinessAck{
		{Owner: false, Want: "none", HeartbeatS: 20, Config: cfg},
		{Owner: false, Want: "none", HeartbeatS: 20},
		{Owner: true, Want: "full", HeartbeatS: 20},
		{Owner: true, Want: "digest", HeartbeatS: 20, Rescans: []*nodev1.ReadinessRescan{{Id: "r1", MachineOnly: true, Fix: "git_config"}}},
		{Owner: true, Want: "digest", HeartbeatS: 20},
	}}
	st := &readinessState{heartbeat: 20 * time.Second, interval: 30 * time.Minute}
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := m.readinessStep(ctx, f, st); err != nil {
			t.Fatal(err)
		}
	}
	sc := func(i int) *nodev1.ReadinessScope { return f.sent[i].GetScope() }
	if !sc(0).GetDigestOnly() || !sc(1).GetDigestOnly() || !sc(2).GetDigestOnly() {
		t.Fatal("not owner yet: heartbeats only")
	}
	if sc(3).GetDigestOnly() || !sc(3).GetComplete() || sc(3).GetGeneration() == 0 {
		t.Fatalf("owner and wanted: a full report, got %v", sc(3))
	}
	if got := sc(4).GetAnswers(); len(got) != 1 || got[0] != "r1" {
		t.Fatalf("rescan answered: %v", got)
	}
	if fr := sc(4).GetFixResults(); len(fr) != 1 || fr[0].GetOk() {
		t.Fatalf("belai refuses fixes: %v", fr)
	}
	if f.sent[0].GetMachine().GetKey() == "" || f.sent[0].GetMachine().GetReporter() != "belai" {
		t.Fatal("machine")
	}
}
