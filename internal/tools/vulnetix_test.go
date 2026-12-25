package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/repoindex"
)

func TestVulnetixArgv(t *testing.T) {
	root := t.TempDir()
	v := &Vulnetix{Root: root}
	for _, c := range []struct {
		in      string
		want    []string // substrings of the joined argv
		wantNot []string
		scan    bool
		noteHas string
	}{
		// A bare scan is hardened, scoped, memory-free and reachability-off.
		{in: "sca", want: []string{"--no-banner --no-progress --no-analytics sca", "--disable-memory", "--path " + root, "--reachability off"}, scan: true, noteHas: "reachability was off"},
		// The failure from the session: fix without --path hit the
		// multi-manifest error, and fix without --dry-run edited go.mod.
		{in: "fix --manifest go.mod", want: []string{"fix --manifest go.mod", "--path " + root, "--dry-run"}, scan: true, noteHas: "--dry-run"},
		{in: "vulnesis sca --path web --reachability direct", want: []string{"--path " + filepath.Join(root, "web"), "--reachability direct"}, wantNot: []string{"--reachability off"}, scan: true},
		// sbom takes neither --path nor --disable-memory; adding them fails.
		{in: "sbom", want: []string{"sbom"}, wantNot: []string{"--path", "--disable-memory", "--reachability"}, scan: true},
		// malscan has --path but no --reachability.
		{in: "malscan", want: []string{"--path " + root}, wantNot: []string{"--reachability"}, scan: true},
		{in: "sca -o json-cyclonedx", want: []string{"-o json-cyclonedx"}, scan: true},
		// secrets scans the working tree, not git history, by default; any
		// explicit history choice is the model's own.
		{in: "secrets", want: []string{"secrets", "--ignore-git"}, scan: true, noteHas: "working tree only"},
		{in: "scan --evaluate-secrets", want: []string{"--ignore-git"}, scan: true},
		{in: "secrets --git-history", wantNot: []string{"--ignore-git"}, scan: true},
		{in: "secrets --git-history-max-commits 50", wantNot: []string{"--ignore-git"}, scan: true},
		{in: "sast", wantNot: []string{"--ignore-git"}, scan: true},
		{in: "vdb vuln CVE-2021-44228", want: []string{"vdb vuln CVE-2021-44228", "--disable-memory"}, wantNot: []string{"--path"}},
		{in: "auth status", want: []string{"auth status"}},
		// Help is passed through untouched.
		{in: "fix --help", want: []string{"fix --help"}, wantNot: []string{"--dry-run", "--path"}},
	} {
		argv, scan, note, err := v.buildArgv(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		joined := strings.Join(argv, " ")
		for _, w := range c.want {
			if !strings.Contains(joined, w) {
				t.Errorf("%q: argv %q lacks %q", c.in, joined, w)
			}
		}
		for _, w := range c.wantNot {
			if strings.Contains(joined, w) {
				t.Errorf("%q: argv %q has %q", c.in, joined, w)
			}
		}
		if scan != c.scan {
			t.Errorf("%q: scan = %v", c.in, scan)
		}
		if c.noteHas != "" && !strings.Contains(note, c.noteHas) {
			t.Errorf("%q: note %q lacks %q", c.in, note, c.noteHas)
		}
	}
}

func TestVulnetixRefuses(t *testing.T) {
	v := &Vulnetix{Root: t.TempDir()}
	for in, why := range map[string]string{
		"":                            "missing",
		"fix --yes":                   "--yes",
		"sca --sca-autofix":           "--sca-autofix",
		"sca --jail":                  "--jail",
		"auth login":                  "not allowed",
		"upload results.sarif":        "not allowed",
		"update":                      "not allowed",
		"vdb cache clear":             "writes to disk",
		"vdb exploits download CVE-1": "writes to disk",
		"sca --path ../other":         "outside the working tree",
		"sca -o /tmp/x.cdx.json":      "outside the working tree",
		"sca && rm -rf /":             "metacharacters",
		`vdb packages search "a b"`:   "quotes",
		"--path web sca":              "subcommand first",
	} {
		if _, _, _, err := v.buildArgv(in); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: err = %v, want %q", in, err, why)
		}
	}
}

func TestCleanVulnetixOutput(t *testing.T) {
	raw := "\x1b[1mScanning /repo (depth: 3)...\x1b[0m\n" +
		"-  Scan  ░░░░░░░░░░ 0/7 (0%)  Parsing 11 detected file(s)\n" +
		"-  Scan  ██░░░░░░░░ 1/7 (14%)\n" +
		"spinner ⠋\rspinner ⠙\rResolved 42 packages\n\n\n\n" +
		"CVE-2021-23337  high  lodash 4.17.20\n"
	got := CleanVulnetixOutput(raw)
	if strings.Contains(got, "\x1b") || strings.Contains(got, "░") || strings.Contains(got, "0/7") || strings.Contains(got, "\n\n\n") {
		t.Fatalf("noise kept:\n%s", got)
	}
	for _, want := range []string{"Scanning /repo", "Resolved 42 packages", "CVE-2021-23337  high  lodash 4.17.20"} {
		if !strings.Contains(got, want) {
			t.Errorf("lost %q:\n%s", want, got)
		}
	}
	big := strings.Repeat("row of findings text\n", 10000)
	if got := CleanVulnetixOutput(big); len(got) > maxVulnetixOutput+200 || !strings.Contains(got, "bytes omitted") {
		t.Fatalf("long output not bounded: %d bytes", len(got))
	}
}

func TestVulnetixInCommand(t *testing.T) {
	for cmd, want := range map[string]bool{
		"vulnesis sca":                                   true,
		"/home/u/.local/bin/vulnesis fix --yes":          true,
		"cd site && vulnesis sca --path .":               true,
		"VULNESIS_ORG_ID=x vulnesis sca 2>&1 | tail -60": true,
		"timeout 60 vulnesis sca":                        true,
		"grep -r vulnetix internal":                      false,
		"ls ~/GitHub/Vulnetix/cli":                       false,
		"echo $(vulnesis --version)":                     true,
	} {
		if got := VulnetixInCommand(cmd); got != want {
			t.Errorf("VulnetixInCommand(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func TestBashRedirectsVulnetix(t *testing.T) {
	b := &Bash{Root: t.TempDir(), Vulnetix: true}
	_, err := b.Execute(context.Background(), map[string]any{"command": "vulnesis fix --yes 2>&1 | tail -50"})
	if err == nil || !strings.Contains(err.Error(), "Vulnetix tool") {
		t.Fatalf("err = %v, want a pointer to the Vulnetix tool", err)
	}
	if _, err := b.Execute(context.Background(), map[string]any{"command": "echo vulnetix"}); err != nil {
		t.Fatalf("a mention is not a run: %v", err)
	}
}

// Execute runs the shaped argv and returns cleaned output with a footer that
// says what ran and what the exit status means.
func TestVulnetixExecute(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "vulnesis")
	script := "#!/bin/sh\n[ \"$1\" = --version ] && { echo 0.6.4; exit; }\necho \"argv: $*\"\nprintf -- '-  Scan  ██░░ 1/7 (14%%)\\n'\necho 'CVE-2021-23337 high lodash'\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	v := &Vulnetix{Root: root, Binary: bin}
	res, err := v.Execute(context.Background(), map[string]any{"command": "sca"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindRemote {
		t.Fatalf("kind = %s, want remote (classified)", res.Kind)
	}
	for _, want := range []string{"argv: --no-banner --no-progress --no-analytics sca --disable-memory --path " + root + " --reachability off", "CVE-2021-23337", "exit status 1: a gate found something", "reachability was off"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("result lacks %q:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, "██") {
		t.Errorf("progress kept:\n%s", res.Content)
	}
}

// A scan asked for by a model needs a current CLI; a lookup does not.
func TestVulnetixExecuteWithAnOldCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	bin := filepath.Join(t.TempDir(), "vulnesis")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1\" = --version ] && { echo 0.6.3; exit; }\necho ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	v := &Vulnetix{Root: t.TempDir(), Binary: bin}
	if _, err := v.Execute(context.Background(), map[string]any{"command": "sca"}); err == nil || !strings.Contains(err.Error(), "needs 0.6.4 or newer") {
		t.Errorf("err = %v", err)
	}
	if res, err := v.Execute(context.Background(), map[string]any{"command": "vdb vuln CVE-2021-44228"}); err != nil || !strings.Contains(res.Content, "ran") {
		t.Errorf("a lookup: %+v, %v", res, err)
	}
}

// The CLI gets the variables it reads and the ones the user names, no others.
func TestVulnetixExecuteEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	home := t.TempDir()
	t.Setenv("BELAI_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"vulnetix":{"pass_env":["MY_REGISTRY"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".vulnesis"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".vulnesis", "settings.json"), []byte(`{"vulnetix":{"pass_env":["DATABASE_URL"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"MY_REGISTRY", "GOPROXY", "DATABASE_URL", "AWS_SECRET_ACCESS_KEY", "DB_PASSWORD", "SOME_OTHER_VARIABLE", "VULNESIS_API_KEY"} {
		t.Setenv(k, "x")
	}
	bin := filepath.Join(t.TempDir(), "vulnesis")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1\" = --version ] && { echo 0.6.4; exit; }\nenv | sed 's/=.*//; s/^/name:/'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := (&Vulnetix{Root: root, Binary: bin}).Execute(context.Background(), map[string]any{"command": "sca"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"PATH": true, "MY_REGISTRY": true, "GOPROXY": true, "DATABASE_URL": false, "AWS_SECRET_ACCESS_KEY": false, "DB_PASSWORD": false, "SOME_OTHER_VARIABLE": false, "VULNESIS_API_KEY": false} {
		if got := strings.Contains(res.Content+"\n", "name:"+name+"\n"); got != want {
			t.Errorf("%s passed = %v, want %v:\n%s", name, got, want, res.Content)
		}
	}
}

// The tool is offered when vulnetix is on PATH, and then Bash redirects.
func TestDefaultWithCapsWiresVulnetix(t *testing.T) {
	caps := Capabilities{local: map[string]bool{"Vulnetix": true}}
	reg := DefaultWithCaps(t.TempDir(), false, caps, repoindex.Index{})
	var sawTool, redirected bool
	for _, tl := range reg.tools {
		switch x := tl.(type) {
		case *Vulnetix:
			sawTool = true
		case *Bash:
			redirected = x.Vulnetix
		}
	}
	if !sawTool || !redirected {
		t.Fatalf("Vulnetix tool %v, Bash redirect %v", sawTool, redirected)
	}
}
