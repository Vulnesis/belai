package vulnetixcli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/proc"
)

// oftenNeeded are variables that setups with private sources rely on. A run of
// the CLI gets them only when vulnetix.pass_env names them.
var oftenNeeded = []string{"SSH_AUTH_SOCK", "GIT_SSH_COMMAND", "GITHUB_TOKEN", "GH_TOKEN", "NPM_TOKEN"}

// notPassed names the variables of oftenNeeded, and the tokens of Cargo
// registries, that are set in env and that a run of the CLI does not get.
func notPassed(env, keep []string) []string {
	passed := proc.CLIEnv(env, keep...)
	var out, cargo []string
	for _, e := range env {
		name, value, _ := strings.Cut(e, "=")
		if value == "" || slices.Contains(passed, e) {
			continue
		}
		if slices.Contains(oftenNeeded, name) {
			out = append(out, name)
		} else if strings.HasPrefix(name, "CARGO_REGISTRIES_") && strings.HasSuffix(name, "_TOKEN") {
			cargo = append(cargo, name)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return slices.Index(oftenNeeded, a) - slices.Index(oftenNeeded, b) })
	slices.Sort(cargo)

	return append(out, cargo...)
}

// notPassedFile holds the names the user has been told about on this machine.
const notPassedFile = "vulnetix-not-passed.json"

var notPassedMu sync.Mutex

// NotPassedNotice is the line for the user about variables that are set and that
// the CLI does not get: their names, never their values. It is empty unless one of
// them is new to this machine, so the user reads it once.
func NotPassedNotice() string {
	names := notPassed(os.Environ(), config.PassEnv())
	if len(names) == 0 {
		return ""
	}
	notPassedMu.Lock()
	defer notPassedMu.Unlock()
	if !rememberNames(names) {
		return ""
	}
	path, err := config.GlobalSettingsPath()
	if err != nil {
		path = "your global settings.json"
	}

	return fmt.Sprintf("Not passed to the Vulnesis CLI: %s. To pass them, list them in vulnetix.pass_env in %s.", strings.Join(names, ", "), path)
}

// rememberNames adds names to the ones the user has been told about and reports
// whether any was new. When they cannot be kept, nothing is said: a line that
// comes back every time is read by nobody.
func rememberNames(names []string) bool {
	dir, err := config.GlobalDir()
	if err != nil {
		return false
	}
	path := filepath.Join(dir, notPassedFile)
	var told []string
	if data, err := os.ReadFile(path); err == nil { // nosec GOSEC-G304 -- a fixed file in Belai's own state directory
		_ = json.Unmarshal(data, &told)
	}
	before := len(told)
	for _, n := range names {
		if !slices.Contains(told, n) {
			told = append(told, n)
		}
	}
	if len(told) == before {
		return false
	}
	data, err := json.Marshal(told)

	return err == nil && config.WriteGlobalFileAtomic(path, data) == nil
}
