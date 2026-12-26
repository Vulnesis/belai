package vulnetixcli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/proc"
)

// ScanMinimum is the oldest CLI release Belai scans with on its own.
var ScanMinimum = Version{Minor: 6, Patch: 4}

// VersionError says that the CLI is older than ScanMinimum, is missing, or does
// not tell its version. Its text is composed here and names the command to run.
type VersionError struct {
	// Have is the installed version, empty when it could not be read.
	Have string
	// Missing is set when there is no CLI to ask.
	Missing bool
	// Command updates or installs the CLI.
	Command string
}

func (e *VersionError) Error() string {
	state := "the installed version could not be read"
	switch {
	case e.Missing:
		state = "it is not installed"
	case e.Have != "":
		state = "installed: " + e.Have
	}

	return fmt.Sprintf("the Vulnesis CLI needs %d.%d.%d or newer (%s): run `%s`", ScanMinimum.Major, ScanMinimum.Minor, ScanMinimum.Patch, state, e.Command)
}

// releaseLine is the whole of what `vulnesis --version` prints.
var releaseLine = regexp.MustCompile(`^v?\d{1,6}\.\d{1,6}\.\d{1,6}(-[0-9A-Za-z.-]{1,64})?$`)

// readVersions remembers what a program file reported until the file changes.
var readVersions sync.Map // versionKey to Version

type versionKey struct {
	path string
	size int64
	mod  time.Time
}

// CheckScanVersion returns a VersionError unless the CLI at path is ScanMinimum
// or newer. An empty path means the one on PATH.
func CheckScanVersion(ctx context.Context, path string) error {
	if path == "" {
		path = Binary
	}
	path, err := exec.LookPath(path)
	if err != nil {
		return missingCLI()
	}
	fi, err := os.Stat(path)
	if err != nil {
		return missingCLI()
	}
	key := versionKey{path, fi.Size(), fi.ModTime()}
	var have Version
	if v, ok := readVersions.Load(key); ok {
		have = v.(Version)
	} else if have, ok = readVersion(ctx, path); ok {
		readVersions.Store(key, have)
	} else {
		return &VersionError{Command: UpdateCommand(path)}
	}
	if have.Compare(ScanMinimum) < 0 {
		return &VersionError{Have: strings.TrimPrefix(have.String(), "v"), Command: UpdateCommand(path)}
	}

	return nil
}

func missingCLI() error {
	cmd := ManualInstallHint
	if p, ok := PlanInstall("", nil); ok {
		cmd = p.Commands()
	}

	return &VersionError{Missing: true, Command: cmd}
}

// UpdateCommand is what the user types to update the CLI at path.
func UpdateCommand(path string) string {
	switch m, _ := DetectInstall(path, nil); m {
	case InstallBrew:
		return "brew upgrade " + Binary
	case InstallScoop:
		return "scoop update " + Binary
	default:
		return Binary + " update"
	}
}

func readVersion(ctx context.Context, path string) (Version, bool) {
	ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version") // nosec GOSEC-G204 -- asks the detected vulnesis CLI for its version with a fixed argument
	// Asked outside any project, so the answer is the same everywhere.
	cmd.Dir = filepath.VolumeName(path) + string(filepath.Separator)
	cmd.Env = proc.CLIEnv(os.Environ())
	cmd.WaitDelay = time.Second
	proc.SetProcessGroup(cmd)
	out := &cappedWriter{max: 256}
	cmd.Stdout = out
	if cmd.Run() != nil {
		return Version{}, false
	}
	line := strings.TrimSpace(out.String())
	if !releaseLine.MatchString(line) {
		return Version{}, false
	}

	return ParseVersion(line)
}
