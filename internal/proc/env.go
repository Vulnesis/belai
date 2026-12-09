package proc

import (
	"maps"
	"os"
	"slices"
	"strings"
)

// ScrubbedEnv returns a minimal environment with provider credentials and
// Belai config stripped so subprocess output cannot accidentally exfiltrate
// them to a model.
func ScrubbedEnv() []string {
	return ScrubEnvOf(os.Environ())
}

// ScrubEnvOf is ScrubbedEnv over an explicit environment.
func ScrubEnvOf(env []string) []string {
	return ScrubEnvKeeping(env, nil)
}

// ScrubEnvKeeping is ScrubEnvOf, except that a variable whose name is in keep
// (matched exactly) survives even when its name looks like a credential. It is
// for the names the secrets vault grants this machine's commands: those were
// handed to the command on purpose, so an AWS_SESSION_TOKEN the vault grants
// is not dropped for ending in _TOKEN.
func ScrubEnvKeeping(env []string, keep []string) []string {
	var out []string
	for _, e := range env {
		key, _, _ := strings.Cut(e, "=")
		if sensitiveName(key) && !inList(key, keep) {
			continue
		}
		out = append(out, e)
	}
	return WithRetiredNames(out)
}

func sensitiveName(key string) bool {
	upper := strings.ToUpper(key)
	return strings.HasPrefix(upper, "OPENAI_") || strings.HasPrefix(upper, "ANTHROPIC_") ||
		strings.HasPrefix(upper, "CLOUDFLARE_") || strings.HasPrefix(upper, "BELAI_") ||
		strings.HasSuffix(upper, "_API_KEY") || strings.HasSuffix(upper, "_TOKEN") ||
		strings.HasSuffix(upper, "_SECRET")
}

func inList(key string, list []string) bool {
	for _, k := range list {
		if k == key {
			return true
		}
	}
	return false
}

// gitLocator reports whether key is one of the ambient variables that point
// git at another repository (a wrapper, worktree or hook the process was
// started from).
func gitLocator(key string) bool {
	switch key {
	case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_INDEX_FILE", "GIT_NAMESPACE":
		return true
	}

	return false
}

// WithoutGitEnv drops ambient variables that point git at another repository
// (a wrapper, worktree or hook the process was started from), so a git command
// operates on the directory it is run in.
func WithoutGitEnv(env []string) []string {
	var out []string
	for _, e := range env {
		key, _, _ := strings.Cut(e, "=")
		if gitLocator(key) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// UnsetGitEnv removes the ambient git locator variables from the process
// environment. It is for tests that spawn git: a sandbox or worktree helper
// exports them, and a git subprocess that inherits one operates on that
// foreign repository instead of the test's own fixture directory.
func UnsetGitEnv() {
	for _, e := range os.Environ() {
		if key, _, ok := strings.Cut(e, "="); ok && gitLocator(key) {
			os.Unsetenv(key)
		}
	}
}

const (
	envPrefix        = "VULNESIS_"
	retiredEnvPrefix = "VULNETIX_"
)

// WithRetiredNames repeats each VULNESIS_ variable in env under its VULNETIX_
// name, replacing any value that name already had. Belai reads only VULNESIS_,
// but a child may be a Vulnesis CLI older than v0.2.0, which reads only the
// retired names. It goes when v0.2.0 is the oldest CLI Belai runs. Call it
// after scrubbing: it copies whatever is in env.
func WithRetiredNames(env []string) []string {
	mirrored := map[string]string{}
	for _, e := range env {
		if rest, ok := strings.CutPrefix(e, envPrefix); ok {
			if name, value, ok := strings.Cut(rest, "="); ok {
				mirrored[name] = value // the last assignment wins, as in exec
			}
		}
	}
	if len(mirrored) == 0 {
		return env
	}
	out := make([]string, 0, len(env)+len(mirrored))
	for _, e := range env {
		if rest, ok := strings.CutPrefix(e, retiredEnvPrefix); ok {
			name, _, _ := strings.Cut(rest, "=")
			if _, ok := mirrored[name]; ok {
				continue
			}
		}
		out = append(out, e)
	}
	for _, name := range slices.Sorted(maps.Keys(mirrored)) {
		out = append(out, retiredEnvPrefix+name+"="+mirrored[name])
	}
	return out
}
