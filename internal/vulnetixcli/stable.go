package vulnetixcli

import (
	"os"
	"path/filepath"
	"strings"
)

// StableExe is the path to keep for a binary that outlives an upgrade. On
// Linux a Homebrew binary resolves into Cellar/<formula>/<version>/, which
// stays the old version after `brew upgrade` and is deleted by `brew cleanup`.
// The formula's opt/<formula> link follows upgrades, so it is used when it
// leads to the same file now. Ask at start: after an upgrade the link leads to
// the new version and no longer matches.
func StableExe(exe string) string {
	parts := strings.Split(filepath.ToSlash(exe), "/")
	for i, p := range parts {
		// Cellar/<formula>/<version>/<path in the keg>
		if p != "Cellar" || len(parts) < i+4 {
			continue
		}
		opt := strings.Join(append(append(append([]string{}, parts[:i]...), "opt", parts[i+1]), parts[i+3:]...), "/")
		opt = filepath.FromSlash(opt)
		a, errA := os.Stat(opt) // nosec GOSEC-G304 -- the resolved vulnesis CLI binary and this executable
		b, errB := os.Stat(exe) // nosec GOSEC-G304 -- the resolved vulnesis CLI binary and this executable
		if errA == nil && errB == nil && os.SameFile(a, b) {
			return opt
		}
		return exe
	}
	return exe
}
