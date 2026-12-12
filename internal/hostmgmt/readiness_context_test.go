// nosec GOSEC-G204 -- tests run fixed programs (go, git, the built binaries) with argv

package hostmgmt

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func hookOf(h *nodev1.ReadinessGitHooks, event, source string) []string {
	if x := (hookSet{h}).find(event, source); x != nil {
		return x.Tokens
	}
	return nil
}

func TestRepoContextReadsWhatARepositoryIsBuiltWith(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":                       "module x\n",
		"main.go":                      "package main\n",
		"web/package-lock.json":        "{}",
		"node_modules/x/package.json":  "{}",
		"infra/main.tf":                "provider \"aws\" {}\n",
		"deploy/app.yaml":              "apiVersion: v1\nkind: Pod\n",
		"Dockerfile":                   "FROM x\n",
		".github/workflows/codeql.yml": "jobs:\n  a:\n    services:\n      db:\n    image: x\n",
		".npmrc":                       "registry=https://packages.vulnes.is/npm/\n",
		".gitleaks.toml":               "",
		".vulnesis/vex/a.json":         "{}",
		"nested/repo/.git/HEAD":        "x",
		"nested/repo/Cargo.toml":       "",
	})
	c := repoContext(root, "", "")
	manifests := map[string]string{}
	for _, m := range c.Manifests {
		manifests[m.Path] = m.Ecosystem
	}
	for p, eco := range map[string]string{"go.mod": "golang", "web/package-lock.json": "npm", ".github/workflows/codeql.yml": "github-actions"} {
		if manifests[p] != eco {
			t.Errorf("%s is %q, want %q", p, manifests[p], eco)
		}
	}
	for _, p := range []string{"node_modules/x/package.json", "nested/repo/Cargo.toml"} {
		if _, ok := manifests[p]; ok {
			t.Errorf("%s was read", p)
		}
	}
	var iac, scanners []string
	for _, f := range c.Iac {
		iac = append(iac, f.Kind)
	}
	for _, s := range c.Scanners {
		scanners = append(scanners, s.Tool)
	}
	slices.Sort(iac)
	if !slices.Equal(iac, []string{"dockerfile", "kubernetes", "terraform"}) {
		t.Errorf("iac %v", iac)
	}
	if !slices.Equal(scanners, []string{"codeql", "gitleaks", "vulnesis"}) {
		t.Errorf("scanners %v", scanners)
	}
	if !c.VulnesisConfig || !slices.Equal(c.PackageFirewall, []string{"npm"}) || !slices.Contains(c.Clouds, "aws") {
		t.Errorf("config %v firewall %v clouds %v", c.VulnesisConfig, c.PackageFirewall, c.Clouds)
	}
	if len(c.TestSuites) == 0 || c.TestSuites[0].Name != "go" {
		t.Errorf("suites %v", c.TestSuites)
	}
}

// A hook Keleustes installed must be seen, or it is recommended again.
func TestGitHooksSeeManagersAndInstalledHooks(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	if out, err := exec.Command(git, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	writeTree(t, root, map[string]string{
		"lefthook.yml":            "pre-push:\n  commands:\n    a:\n      run: cargo audit\n",
		"lefthook-local.yml":      "pre-push:\n  commands:\n    b:\n      run: sh x/keleustes-vex-pre-push.sh {1}\n",
		".pre-commit-config.yaml": "repos:\n  - repo: local\n    hooks:\n      - id: gitleaks\n        stages: [commit, push]\n",
		"package.json":            `{"simple-git-hooks":{"commit-msg":"npx commitlint"}}`,
	})
	hooks, hooksPath := hooksLocation(context.Background(), git, root)
	if hooks != filepath.Join(root, ".git", "hooks") || hooksPath != "" {
		t.Fatalf("hooks at %q, path %q", hooks, hooksPath)
	}
	for rel, body := range map[string]string{
		"post-merge": "#!/bin/sh\n" + hookDispatcherMark + "\n",
		"post-merge.d/50-keleustes-sca-post-merge": "#!/bin/sh\n/usr/bin/vulnesis sca\n",
	} {
		p := filepath.Join(hooks, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := gitHooks(root, hooks, hooksPath)
	if !slices.Equal(h.Managers, []string{"lefthook", "pre-commit", "simple-git-hooks"}) {
		t.Errorf("managers %v", h.Managers)
	}
	for _, w := range [][3]string{
		{"pre-push", "lefthook", "cargo audit"},
		{"pre-push", "lefthook", "keleustes-vex-pre-push"},
		{"pre-commit", "pre-commit", "gitleaks"},
		{"pre-push", "pre-commit", "gitleaks"},
		{"commit-msg", "simple-git-hooks", "npx commitlint"},
		{"post-merge", "git", "keleustes-sca-post-merge"},
		{"post-merge", "git", "vulnesis"},
	} {
		if !slices.Contains(hookOf(h, w[0], w[1]), w[2]) {
			t.Errorf("%s from %s: no %q in %v", w[0], w[1], w[2], hookOf(h, w[0], w[1]))
		}
	}
}

func TestMachineContextKeepsNamesOnly(t *testing.T) {
	home := t.TempDir()
	writeTree(t, home, map[string]string{
		".claude/agents/deps-go.md":     "secret text",
		".claude/skills/ops/SKILL.md":   "secret text",
		".claude/skills/empty/notes.md": "",
		".claude/settings.json":         `{"u":"https://guardrails.vulnes.is/x"}`,
		".aws/config":                   "[profile secret]",
	})
	c := machineContext(home)
	if !slices.Equal(c.AiFirewall, []string{"claude"}) || !slices.Equal(c.Clouds, []string{"aws"}) {
		t.Errorf("firewall %v clouds %v", c.AiFirewall, c.Clouds)
	}
	if len(c.Harnesses) != 1 || c.Harnesses[0].Id != "claude-code" ||
		!slices.Equal(c.Harnesses[0].Agents, []string{"deps-go"}) || !slices.Equal(c.Harnesses[0].Skills, []string{"ops"}) {
		t.Errorf("harnesses %v", c.Harnesses)
	}
}
