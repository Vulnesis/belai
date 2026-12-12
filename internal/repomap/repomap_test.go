// nosec GOSEC-G204 -- tests run fixed programs (go, git, the built binaries) with argv

package repomap

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.test/repo\n\ngo 1.22\n")
	write("main.go", "package main\n\nfunc main() {}\n")
	write("cmd/tool/main.go", "package main\n\nfunc main() {}\n")
	write("pkg/x.go", "package pkg\n")
	write("justfile", "build:\n\tgo build ./...\n")
	write("AGENTS.md", "some instructions\n")
	write("README.md", "prose\n")

	// git init and a commit so gitinfo.Detect resolves.
	if _, err := exec.LookPath("git"); err != nil {
		return root
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		_ = cmd.Run()
	}
	run("init", "-q")
	run("add", ".")
	run("-c", "user.name=t", "-c", "user.email=t@t", "commit", "--no-gpg-sign", "-qm", "init")
	return root
}

func TestScanFixtureRepo(t *testing.T) {
	root := fixtureRepo(t)
	m := Scan(context.Background(), root)
	if m.Module != root {
		t.Fatalf("Module = %q, want %q", m.Module, root)
	}
	if m.Head == "" {
		t.Fatal("Head should be set after a commit")
	}
	if len(m.Commands.Build) == 0 || len(m.Commands.Test) == 0 {
		t.Fatalf("Commands = %+v, want go/just build and test", m.Commands)
	}
	if len(m.Entrypoints) < 2 {
		t.Fatalf("Entrypoints = %v, want main.go and cmd/tool/main.go", m.Entrypoints)
	}
	foundGo := false
	for _, l := range m.Languages {
		if l.Ext == "go" && l.Files >= 3 {
			foundGo = true
		}
	}
	if !foundGo {
		t.Fatalf("Languages = %v, want go with files", m.Languages)
	}
	foundAgents := false
	for _, a := range m.AgentsFiles {
		if a.Name == "AGENTS.md" && a.Size > 0 {
			foundAgents = true
		}
	}
	if !foundAgents {
		t.Fatalf("AgentsFiles = %v, want AGENTS.md", m.AgentsFiles)
	}
}

func TestScanNonRepoReturnsEmpty(t *testing.T) {
	m := Scan(context.Background(), t.TempDir())
	if m.Module != "" || len(m.Languages) != 0 {
		t.Fatalf("non-repo scan should be empty, got %+v", m)
	}
}

func TestCommandsTableNeverInfersFromProse(t *testing.T) {
	root := t.TempDir()
	// A README that *mentions* commands must not become detected commands.
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("run: go test ./...\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := commands(root, justRecipes(root))
	if len(c.Build) != 0 || len(c.Test) != 0 {
		t.Fatalf("commands inferred from prose: %+v", c)
	}
}

func TestJustRecipesHeadersOnly(t *testing.T) {
	root := t.TempDir()
	just := "set shell := [\"bash\", \"-uc\"]\nbinary := \"belai\"\n# a comment: not a recipe\ndefault:\n    @just --list\nbuild:\n    go build ./...\ntest *ARGS:\n    go test ./... {{ARGS}}\n@check: fmt-check test\n[private]\nfmt-check:\n    gofmt -l .\n"
	if err := os.WriteFile(filepath.Join(root, "justfile"), []byte(just), 0o600); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(justRecipes(root), " ")
	if want := "default build test check fmt-check"; got != want {
		t.Fatalf("recipes = %q, want %q", got, want)
	}
	c := commands(root, justRecipes(root))
	if strings.Join(c.Test, ";") != "just check;just test" || strings.Join(c.Build, ";") != "just build" {
		t.Fatalf("commands = %+v", c)
	}
	if len(c.Lint) != 0 || len(c.Fmt) != 0 {
		t.Fatalf("a justfile without lint/fmt recipes must not advertise them: %+v", c)
	}
}

func TestParseStatusCapsAndCounts(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxChanged+5; i++ {
		fmt.Fprintf(&b, " M file%d.go\n", i)
	}
	b.WriteString("?? new.txt\n")
	rows, total := parseStatus(b.String())
	if total != maxChanged+6 {
		t.Fatalf("total = %d", total)
	}
	if len(rows) != maxChanged {
		t.Fatalf("rows = %d, want cap %d", len(rows), maxChanged)
	}
	if rows[0].Status != "M" || rows[0].Path != "file0.go" {
		t.Fatalf("row0 = %+v", rows[0])
	}
}

func TestRedactRemote(t *testing.T) {
	cases := map[string]string{
		"https://user:ghp_secret@github.com/o/r.git": "https://github.com/o/r.git",
		"https://github.com/o/r.git":                 "https://github.com/o/r.git",
		"git@github.com:o/r.git":                     "git@github.com:o/r.git",
	}
	for in, want := range cases {
		if got := redactRemote(in); got != want {
			t.Errorf("redactRemote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLanguagesCapsAtMaxFiles(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < maxFiles+5; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%04d.go", i)), []byte("package p\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var total int
	for _, l := range languages(context.Background(), root) {
		total += l.Files
	}
	if total != maxFiles {
		t.Fatalf("languages counted %d files, want cap %d", total, maxFiles)
	}
}

func TestLayoutCapsPerDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "many")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxFiles+5; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%04d.txt", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var got int
	for _, s := range layout(context.Background(), root) {
		if s.Name == "many" {
			got = s.Files
		}
	}
	if got != maxFiles {
		t.Fatalf("layout counted %d files for dir, want cap %d", got, maxFiles)
	}
}

func TestParseBranch(t *testing.T) {
	cases := map[string]string{
		"## main...origin/main [ahead 1]\n M a.go": "main",
		"## feature/x":               "feature/x",
		"## HEAD (no branch)\n?? b":  "",
		"## No commits yet on trunk": "trunk",
		" M a.go":                    "",
	}
	for in, want := range cases {
		if got := parseBranch(in); got != want {
			t.Fatalf("parseBranch(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseStatusSkipsTheBranchHeader(t *testing.T) {
	rows, total := parseStatus("## main...origin/main\n M a.go\n")
	if total != 1 || len(rows) != 1 || rows[0].Path != "a.go" {
		t.Fatalf("rows = %+v total = %d", rows, total)
	}
}

// Scan derives the suite table from the same marker files that produce
// Commands.Test, so the two never disagree.
func TestScanDetectsTestSuites(t *testing.T) {
	root := fixtureRepo(t)
	m := Scan(context.Background(), root)
	if len(m.TestSuites) == 0 {
		t.Fatalf("TestSuites empty for a Go module: commands=%+v", m.Commands)
	}
	var goSuite bool
	for _, s := range m.TestSuites {
		if s.Name == "go" && s.Framework == "go" && s.TestFilePattern == "*_test.go" {
			goSuite = true
		}
	}
	if !goSuite {
		t.Fatalf("no go suite in %+v", m.TestSuites)
	}
}

func TestScanTestSuitesNeverInferFromProse(t *testing.T) {
	root := fixtureRepo(t)
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("run: pytest and npm test and cargo test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, s := range Scan(context.Background(), root).TestSuites {
		switch s.Name {
		case "pytest", "cargo", "node":
			t.Fatalf("suite %q inferred from prose", s.Name)
		}
	}
}

func writeMarkers(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// package.json alone does not make `npm run lint` a lint command: the script
// has to be declared. Only its name is read.
func TestCommandsNpmLintNeedsALintScript(t *testing.T) {
	root := t.TempDir()
	writeMarkers(t, root, map[string]string{"package.json": `{"scripts":{"build":"tsc","test":"vitest run"}}`})
	c := commands(root, nil)
	if len(c.Lint) != 0 {
		t.Fatalf("lint advertised with no lint script: %v", c.Lint)
	}
	if strings.Join(c.Test, ";") != "npm test" || strings.Join(c.Build, ";") != "npm run build" {
		t.Fatalf("build and test unchanged: %+v", c)
	}

	writeMarkers(t, root, map[string]string{"package.json": `{"scripts":{"lint":"eslint ."}}`})
	if got := strings.Join(commands(root, nil).Lint, ";"); got != "npm run lint" {
		t.Fatalf("lint = %q", got)
	}
	writeMarkers(t, root, map[string]string{"yarn.lock": ""})
	if got := strings.Join(commands(root, nil).Lint, ";"); got != "yarn run lint" {
		t.Fatalf("lint with yarn.lock = %q", got)
	}
}

// Rule files the repository checked in name its linters; a language with no
// rule file gets none.
func TestCommandsLintFromRuleFiles(t *testing.T) {
	root := t.TempDir()
	writeMarkers(t, root, map[string]string{
		"go.mod": "module x\n", ".golangci.yml": "run: {}\n", "ruff.toml": "", "Cargo.toml": "", "clippy.toml": "", ".rubocop.yml": "",
	})
	got := strings.Join(commands(root, nil).Lint, ";")
	want := "go vet ./...;golangci-lint run;ruff check;cargo clippy;rubocop"
	if got != want {
		t.Fatalf("lint = %q, want %q", got, want)
	}
	bare := t.TempDir()
	writeMarkers(t, bare, map[string]string{"pyproject.toml": "", "Cargo.toml": ""})
	if l := commands(bare, nil).Lint; len(l) != 0 {
		t.Fatalf("a manifest alone is not a rule file: %v", l)
	}
}

func TestCommandsRubyJvmDotnetTests(t *testing.T) {
	root := t.TempDir()
	writeMarkers(t, root, map[string]string{"Gemfile": "", ".rspec": "", "Rakefile": "", "gradlew": "", "mvnw": "", "App.sln": ""})
	got := strings.Join(commands(root, nil).Test, ";")
	if want := "bundle exec rspec;./gradlew test;./mvnw test;dotnet test"; got != want {
		t.Fatalf("test = %q, want %q (rake test only when there is no .rspec)", got, want)
	}
	rake := t.TempDir()
	writeMarkers(t, rake, map[string]string{"Rakefile": ""})
	if got := strings.Join(commands(rake, nil).Test, ";"); got != "rake test" {
		t.Fatalf("test = %q", got)
	}
}
