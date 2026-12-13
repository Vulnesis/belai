package hostmgmt

// What each repository is built with, and the machine's firewall, cloud and
// harness wiring: a port of kls-scan's context module. Detection is by file
// name; the few files opened give up names and markers only.

import (
	"context"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/depwatch"
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/intconv"
	"github.com/vulnesis/belai/internal/lintdetect"
	"github.com/vulnesis/belai/internal/repomap"
	"gopkg.in/yaml.v3"
)

const (
	contextMaxFiles     = 2000
	contextBudget       = 5 * time.Second
	contextMaxDepth     = 8
	contextMaxLanguages = 12
	contextMaxEntries   = 200
	maxHookScript       = 64 * 1024
	maxHookTokens       = 40
	maxHarnessNames     = 200
	// hookDispatcherMark is in every dispatcher Keleustes writes.
	hookDispatcherMark = "# keleustes: hook dispatcher"
)

func lookupPair(t [][2]string, k string) string {
	for _, p := range t {
		if p[0] == k {
			return p[1]
		}
	}
	return ""
}

// readSmall is a regular file's text, "" when it is missing or over limit.
func readSmall(p string, limit int64) string {
	fi, err := os.Stat(p) // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > limit {
		return ""
	}
	b, err := os.ReadFile(p) // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
	if err != nil {
		return ""
	}
	return string(b)
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// contextFiles lists root breadth first, so the top of the tree is always
// seen. Nested repositories are left to their own report.
func contextFiles(root string) (paths []string, truncated bool) {
	deadline := time.Now().Add(contextBudget)
	type item struct {
		dir   string
		depth int
	}
	queue := []item{{root, 0}}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		ents, err := os.ReadDir(it.dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if len(paths) >= contextMaxFiles || time.Now().After(deadline) {
				sort.Strings(paths)
				return paths, true
			}
			p := filepath.Join(it.dir, e.Name())
			rel, err := filepath.Rel(root, p)
			if err != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			switch {
			case e.IsDir():
				if slices.Contains(contextSkipDirs, e.Name()) || it.depth+1 > contextMaxDepth {
					continue
				}
				if it.depth > 0 {
					if _, err := os.Stat(filepath.Join(p, ".git")); err == nil { // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
						continue
					}
				}
				if lookupPair(contextScanners, rel+"/") != "" {
					paths = append(paths, rel+"/")
				}
				queue = append(queue, item{p, it.depth + 1})
			case e.Type().IsRegular():
				paths = append(paths, rel)
			}
		}
	}
	sort.Strings(paths)
	return paths, false
}

func isYAML(p string) bool { return strings.HasSuffix(p, ".yml") || strings.HasSuffix(p, ".yaml") }

// yamlHead is the first 4 KiB of a YAML file of at most 64 KiB.
func yamlHead(p string) string {
	s := readSmall(p, 64*1024)
	return s[:min(len(s), 4096)]
}

func iacKind(i depwatch.Info) string {
	switch i.Ecosystem {
	case "terraform", "helm", "kubernetes":
		return i.Ecosystem
	case "docker":
		if i.Type == "compose.yaml" {
			return "compose"
		}
		return "dockerfile"
	}
	return ""
}

func repoContext(root, hooksDir, hooksPath string) *nodev1.ReadinessRepoContext {
	files, truncated := contextFiles(root)
	c := &nodev1.ReadinessRepoContext{Files: intconv.U32(len(files)), Truncated: truncated}
	langs := map[string]uint32{}
	clouds, scanners := map[string]bool{}, map[[2]string]bool{}
	addIaC := func(kind, rel string) {
		if kind == "" || len(c.Iac) >= contextMaxEntries {
			return
		}
		for _, f := range c.Iac {
			if f.Path == rel && f.Kind == kind {
				return
			}
		}
		c.Iac = append(c.Iac, &nodev1.ReadinessIacFile{Kind: kind, Path: rel})
	}
	for _, rel := range files {
		base := path.Base(rel)
		full := filepath.Join(root, filepath.FromSlash(rel))
		if !strings.HasSuffix(rel, "/") {
			if l := lookupPair(contextLanguages, strings.ToLower(strings.TrimPrefix(path.Ext(base), "."))); l != "" {
				langs[l]++
			}
			// A CI definition is one by its path, whatever it holds.
			head := ""
			ciPath := strings.HasPrefix(rel, ".github/") || strings.HasPrefix(rel, ".gitea/") || strings.HasPrefix(rel, ".forgejo/")
			if isYAML(strings.ToLower(base)) && !ciPath {
				head = yamlHead(full)
			}
			if i, ok := depwatch.Detect(rel, head); ok {
				addIaC(iacKind(i), rel)
				if len(c.Manifests) < contextMaxEntries {
					c.Manifests = append(c.Manifests, &nodev1.ReadinessManifest{Path: rel, Type: i.Type, Ecosystem: i.Ecosystem, Lock: i.Lock})
				}
			}
			addIaC(lookupPair(contextIaC, base), rel)
			if strings.HasSuffix(base, ".bicep") {
				addIaC("bicep", rel)
			}
			if strings.Contains(head, "AWSTemplateFormatVersion") {
				addIaC("cloudformation", rel)
			}
			if cl := lookupPair(contextCloudFiles, base); cl != "" {
				clouds[cl] = true
			}
			if strings.HasSuffix(base, ".tf") {
				for _, cl := range terraformClouds(readSmall(full, 256*1024)) {
					clouds[cl] = true
				}
			}
		}
		for _, s := range contextScanners {
			if dir, ok := strings.CutSuffix(s[0], "/"); ok {
				if strings.HasPrefix(rel, s[0]) {
					scanners[[2]string{s[1], dir}] = true
				}
			} else if rel == s[0] {
				scanners[[2]string{s[1], rel}] = true
			}
		}
		if strings.HasPrefix(rel, ".github/workflows/") && strings.Contains(strings.ToLower(base), "codeql") {
			scanners[[2]string{"codeql", rel}] = true
		}
	}
	for n, f := range langs {
		c.Languages = append(c.Languages, &nodev1.ReadinessLanguage{Name: n, Files: f})
	}
	sort.Slice(c.Languages, func(i, j int) bool {
		a, b := c.Languages[i], c.Languages[j]
		return a.Files > b.Files || a.Files == b.Files && a.Name < b.Name
	})
	c.Languages = c.Languages[:min(len(c.Languages), contextMaxLanguages)]
	for _, f := range c.Iac {
		if cl := lookupPair(contextIaCClouds, f.Kind); cl != "" {
			clouds[cl] = true
		}
	}
	c.Clouds = sortedKeys(clouds)
	for _, d := range []string{".vulnesis", ".vulnetix"} {
		if fi, err := os.Stat(filepath.Join(root, d)); err == nil && fi.IsDir() { // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
			c.VulnesisConfig = true
			scanners[[2]string{"vulnesis", d}] = true
		}
	}
	for s := range scanners {
		c.Scanners = append(c.Scanners, &nodev1.ReadinessScannerConfig{Tool: s[0], Path: s[1]})
	}
	sort.Slice(c.Scanners, func(i, j int) bool {
		a, b := c.Scanners[i], c.Scanners[j]
		return a.Tool < b.Tool || a.Tool == b.Tool && a.Path < b.Path
	})
	c.Scanners = c.Scanners[:min(len(c.Scanners), contextMaxEntries)]
	c.PackageFirewall = markedConfigs(root, contextRepoRegistries, packageFirewallMarkers, 256*1024)
	for _, s := range repomap.TestSuites(root) {
		c.TestSuites = append(c.TestSuites, &nodev1.ReadinessTestSuite{Name: s.Name, Ecosystem: s.Ecosystem, Framework: s.Framework, Command: s.Command})
	}
	for _, l := range lintdetect.Detect(root) {
		c.Linters = append(c.Linters, &nodev1.ReadinessLinter{Name: l.Name, Tool: l.Tool, Ecosystem: l.Ecosystem, Marker: l.Marker, Command: l.Command})
	}
	c.Hooks = gitHooks(root, hooksDir, hooksPath)
	return c
}

// terraformClouds are the clouds of a file's provider blocks and sources.
func terraformClouds(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		name := ""
		if rest, ok := strings.CutPrefix(l, "provider"); ok {
			name, _, _ = strings.Cut(strings.TrimLeft(strings.TrimSpace(rest), `"`), `"`)
		} else if rest, ok := strings.CutPrefix(l, "source"); ok {
			if v, ok := strings.CutPrefix(strings.TrimSpace(rest), "="); ok {
				name = path.Base(strings.Trim(strings.TrimSpace(v), `"`))
			}
		}
		if cl := lookupPair(contextTFProviders, name); cl != "" {
			out = append(out, cl)
		}
	}
	return out
}

// markedConfigs names the configs under base that hold one of the markers.
func markedConfigs(base string, files [][2]string, markers []string, limit int64) []string {
	found := map[string]bool{}
	for _, f := range files {
		t := readSmall(filepath.Join(base, filepath.FromSlash(f[0])), limit)
		if slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(t, m) }) {
			found[f[1]] = true
		}
	}
	return sortedKeys(found)
}

func machineContext(home string) *nodev1.ReadinessMachineContext {
	if home == "" {
		return nil
	}
	clouds := map[string]bool{}
	for _, f := range contextCloudConfig {
		if _, err := os.Stat(filepath.Join(home, filepath.FromSlash(f[0]))); err == nil { // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
			clouds[f[1]] = true
		}
	}
	c := &nodev1.ReadinessMachineContext{
		PackageFirewall: markedConfigs(home, contextUserRegistries, packageFirewallMarkers, 256*1024),
		AiFirewall:      markedConfigs(home, contextAIClients, aiFirewallMarkers, 512*1024),
		Clouds:          sortedKeys(clouds),
	}
	for _, h := range harness.All() {
		agents, skills := h.Dirs["agent"], h.Dirs["skill"]
		if len(agents.User)+len(agents.Project)+len(skills.User)+len(skills.Project) == 0 || !h.Installed(home) {
			continue
		}
		c.Harnesses = append(c.Harnesses, &nodev1.ReadinessHarness{
			Id:     h.ID,
			Agents: harnessNames(home, agents.User, false),
			Skills: harnessNames(home, skills.User, true),
		})
	}
	return c
}

// harnessNames are the account's agents (a Markdown file each) or skills (a
// folder with a SKILL.md each) in dirs.
func harnessNames(home string, dirs []string, skills bool) []string {
	names := map[string]bool{}
	for _, d := range dirs {
		dir := harness.Expand(home, d)
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if skills {
				if fi, err := os.Stat(filepath.Join(dir, e.Name(), "SKILL.md")); err == nil && fi.Mode().IsRegular() { // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
					names[e.Name()] = true
				}
			} else if n, ok := strings.CutSuffix(e.Name(), ".md"); ok {
				names[n] = true
			}
		}
	}
	out := sortedKeys(names)
	return out[:min(len(out), maxHarnessNames)]
}

// ---- git hooks ----------------------------------------------------------------

// hooksLocation is git's resolved hooks directory and core.hooksPath.
func hooksLocation(ctx context.Context, git, dir string) (string, string) {
	s, ok := readinessGit(ctx, git, dir, "rev-parse", "--git-path", "hooks")
	hooks := strings.TrimSpace(s)
	if !ok || hooks == "" {
		return "", ""
	}
	if !filepath.IsAbs(hooks) {
		hooks = filepath.Join(dir, hooks)
	}
	p, _ := readinessGit(ctx, git, dir, "config", "--get", "core.hooksPath")
	return hooks, strings.TrimSpace(p)
}

type hookSet struct{ out *nodev1.ReadinessGitHooks }

func (h hookSet) find(event, source string) *nodev1.ReadinessHook {
	for _, x := range h.out.Hooks {
		if x.Event == event && x.Source == source {
			return x
		}
	}
	return nil
}

func (h hookSet) push(event, source string, tokens []string) {
	x := h.find(event, source)
	if x == nil {
		x = &nodev1.ReadinessHook{Event: event, Source: source}
		h.out.Hooks = append(h.out.Hooks, x)
	}
	added := 0
	for _, t := range tokens {
		if added < maxHookTokens && !slices.Contains(x.Tokens, t) {
			x.Tokens = append(x.Tokens, t)
			added++
		}
	}
}

func gitHooks(root, hooksDir, hooksPath string) *nodev1.ReadinessGitHooks {
	h := hookSet{&nodev1.ReadinessGitHooks{HooksPath: hooksPath}}
	managers := map[string]bool{}
	for _, f := range lefthookFiles {
		if fi, err := os.Stat(filepath.Join(root, f)); err != nil || !fi.Mode().IsRegular() { // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
			continue
		}
		managers["lefthook"] = true
		for _, p := range []string{f, "lefthook-local.yml", "lefthook-local.yaml"} {
			h.lefthook(loadYAML(filepath.Join(root, p)))
		}
		break
	}
	if v, ok := loadYAML(filepath.Join(root, ".pre-commit-config.yaml")).(map[string]any); ok {
		managers["pre-commit"] = true
		h.preCommit(v)
	}
	husky := filepath.Join(root, ".husky")
	if fi, err := os.Stat(husky); err == nil && fi.IsDir() { // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
		managers["husky"] = true
		for _, e := range gitHookEvents {
			if t := readSmall(filepath.Join(husky, e), maxHookScript); t != "" {
				h.push(e, "husky", hookTokens(t))
			}
		}
	}
	var pkg struct {
		Hooks map[string]any `json:"simple-git-hooks"`
	}
	if json.Unmarshal([]byte(readSmall(filepath.Join(root, "package.json"), 1024*1024)), &pkg) == nil && pkg.Hooks != nil {
		managers["simple-git-hooks"] = true
		for e, v := range pkg.Hooks {
			if cmd, ok := v.(string); ok && slices.Contains(gitHookEvents, e) {
				h.push(e, "simple-git-hooks", append(ciCommands(cmd), hookMarks(cmd)...))
			}
		}
	}
	// Active scripts. A manager's own shims are described by its config.
	if hooksDir != "" && !slices.Contains(strings.Split(filepath.ToSlash(hooksDir), "/"), ".husky") {
		for _, e := range gitHookEvents {
			p := filepath.Join(hooksDir, e)
			text := readSmall(p, maxHookScript)
			if text == "" || !isExecutable(p) {
				continue
			}
			source := hookShimOwner(text)
			if source != "git" {
				managers[source] = true
				if h.find(e, source) != nil {
					continue
				}
			}
			tokens := hookTokens(text)
			if strings.Contains(text, hookDispatcherMark) {
				tokens = append(tokens, dispatchedTokens(p+".d")...)
			}
			h.push(e, source, tokens)
		}
	}
	h.out.Managers = sortedKeys(managers)
	sort.Slice(h.out.Hooks, func(i, j int) bool {
		a, b := h.out.Hooks[i], h.out.Hooks[j]
		return a.Event < b.Event || a.Event == b.Event && a.Source < b.Source
	})
	return h.out
}

func loadYAML(p string) any {
	t := readSmall(p, 256*1024)
	var v any
	if t == "" || yaml.Unmarshal([]byte(t), &v) != nil {
		return nil
	}
	return v
}

func (h hookSet) lefthook(v any) {
	doc, _ := v.(map[string]any)
	for _, event := range gitHookEvents {
		cfg, ok := doc[event]
		if !ok {
			continue
		}
		var tokens []string
		add := func(c any) {
			if m, ok := c.(map[string]any); ok {
				if run, ok := m["run"].(string); ok {
					tokens = append(append(tokens, ciCommands(run)...), hookMarks(run)...)
				}
			}
		}
		m, _ := cfg.(map[string]any)
		for _, key := range []string{"commands", "scripts", "jobs"} {
			switch x := m[key].(type) {
			case map[string]any:
				names := make([]string, 0, len(x))
				for n := range x {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, n := range names {
					add(x[n])
				}
			case []any:
				for _, c := range x {
					add(c)
				}
			}
		}
		h.push(event, "lefthook", tokens)
	}
}

func yamlStrings(v any) []string {
	l, _ := v.([]any)
	var out []string
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (h hookSet) preCommit(v map[string]any) {
	stageEvent := map[string]string{"commit": "pre-commit", "push": "pre-push", "merge-commit": "pre-merge-commit"}
	defaults := yamlStrings(v["default_stages"])
	repos, _ := v["repos"].([]any)
	for _, r := range repos {
		rm, _ := r.(map[string]any)
		hooks, _ := rm["hooks"].([]any)
		for _, x := range hooks {
			xm, _ := x.(map[string]any)
			id, ok := xm["id"].(string)
			if !ok {
				continue
			}
			tokens := []string{id}
			if entry, ok := xm["entry"].(string); ok {
				tokens = append(append(tokens, ciCommands(entry)...), hookMarks(entry)...)
			}
			stages := yamlStrings(xm["stages"])
			if len(stages) == 0 {
				stages = defaults
			}
			if len(stages) == 0 {
				stages = []string{"pre-commit"}
			}
			for _, s := range stages {
				if e := stageEvent[s]; e != "" {
					s = e
				}
				h.push(s, "pre-commit", tokens)
			}
		}
	}
}

// dispatchedTokens are the programs and Keleustes hooks of every executable
// in a dispatcher's directory.
func dispatchedTokens(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents[:min(len(ents), 32)] {
		p := filepath.Join(dir, e.Name())
		if isExecutable(p) {
			out = append(append(out, hookMarks(e.Name())...), hookTokens(readSmall(p, maxHookScript))...)
		}
	}
	return out
}

// hookTokens are a script's programs and the Keleustes hooks it names.
func hookTokens(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		out = append(out, ciCommands(l)...)
	}
	return append(out, hookMarks(text)...)
}

// hookMarks are the Keleustes hook names ("keleustes-<rule>") in text, which
// tell Keleustes its hook is installed.
func hookMarks(text string) []string {
	const prefix = "keleustes-"
	var out []string
	for {
		_, after, ok := strings.Cut(text, prefix)
		if !ok {
			return out
		}
		n := 0
		for n < len(after) && (after[n] >= 'a' && after[n] <= 'z' || after[n] >= '0' && after[n] <= '9' || after[n] == '-') {
			n++
		}
		if name := strings.TrimRight(after[:n], "-"); name != "" && !slices.Contains(out, prefix+name) {
			out = append(out, prefix+name)
		}
		text = after
	}
}

func hookShimOwner(text string) string {
	t := text[:min(len(text), 2048)]
	switch {
	case strings.Contains(t, "lefthook"):
		return "lefthook"
	case strings.Contains(t, "pre-commit.com"), strings.Contains(t, "pre_commit"), strings.Contains(t, "pre-commit run"):
		return "pre-commit"
	case strings.Contains(t, "husky"):
		return "husky"
	case strings.Contains(t, "simple-git-hooks"):
		return "simple-git-hooks"
	}
	return "git"
}

func isExecutable(p string) bool {
	fi, err := os.Stat(p) // nosec GOSEC-G304 -- fixed file names under the user's home or the project root
	return err == nil && fi.Mode().IsRegular() && (runtime.GOOS == "windows" || fi.Mode().Perm()&0o111 != 0)
}
