package rc

import (
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/proc"
)

// Record is the running daemon's state file (~/.vulnesis/belai/rc/rc.json).
// The daemon rewrites it on every heartbeat; `belai rc --status`, `--stop`
// and the TUI's footer read it.
type Record struct {
	PID      int              `json:"pid"`
	Started  time.Time        `json:"started"`
	Beat     time.Time        `json:"beat"`
	HostID   string           `json:"host_id"`
	URL      string           `json:"url"`
	Max      int              `json:"max"`
	Dirs     []Dir            `json:"dirs"`
	Sessions []RunningSession `json:"sessions"`
	LogPath  string           `json:"log_path,omitempty"`
	// Online: the website accepted the last heartbeat.
	Online bool   `json:"online"`
	Error  string `json:"error,omitempty"`
	// Manage and ManageShell are --keleustes-manage and --keleustes-shell.
	Manage      string `json:"keleustes_manage,omitempty"`
	ManageShell bool   `json:"keleustes_shell,omitempty"`
	// ManageUpdates: Keleustes may update programs here (--keleustes-updates).
	ManageUpdates bool `json:"keleustes_updates,omitempty"`
}

// RunningSession is one session the daemon started.
type RunningSession struct {
	ID       string    `json:"id"`
	Dispatch string    `json:"dispatch"`
	Cwd      string    `json:"cwd"`
	PID      int       `json:"pid"`
	Started  time.Time `json:"started"`
}

// staleAfter: a record whose beat is older than this belongs to a daemon
// that died without cleaning up.
const staleAfter = 45 * time.Second

// Dir returns the rc state directory.
func StateDir() (string, error) {
	g, err := config.GlobalDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(g, "rc"), nil
}

func recordPath() (string, error) {
	d, err := StateDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(d, "rc.json")
	if testing.Testing() {
		guardTestRecord(p)
	}
	return p, nil
}

// guardTestRecord stops a test binary that resolved the developer's real
// daemon record (~/.vulnesis/belai/rc/rc.json, found through the account's
// home, not $HOME): a test that writes it has replaced a live daemon's
// state. Every package whose tests reach the daemon points BELAI_HOME and
// HOME at a scratch directory in its TestMain (internal/rc,
// cmd/belai).
func guardTestRecord(p string) {
	u, err := user.Current()
	if err != nil || u.HomeDir == "" {
		return
	}
	realDir := filepath.Join(u.HomeDir, ".vulnesis")
	if rel, err := filepath.Rel(realDir, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		panic("rc: a test resolved the real daemon record " + p + "; set BELAI_HOME and HOME in the package's TestMain")
	}
}

// ReadRecord returns the daemon record and whether that daemon is running.
func ReadRecord() (Record, bool) {
	p, err := recordPath()
	if err != nil {
		return Record{}, false
	}
	b, err := os.ReadFile(p) // nosec GOSEC-G304 -- the daemon record under the belai home dir
	if err != nil {
		return Record{}, false
	}
	var r Record
	if json.Unmarshal(b, &r) != nil {
		return Record{}, false
	}
	return r, r.PID > 0 && proc.Alive(r.PID) && time.Since(r.Beat) < staleAfter
}

func writeRecord(r Record) error {
	p, err := recordPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func removeRecord(pid int) {
	if r, _ := ReadRecord(); r.PID == pid {
		if p, err := recordPath(); err == nil {
			_ = os.Remove(p)
		}
	}
}

// Stop asks the running daemon to stop and waits up to d for it to exit.
func Stop(d time.Duration) (Record, error) {
	r, live := ReadRecord()
	if !live {
		return r, errors.New("belai rc is not running")
	}
	if err := proc.Terminate(r.PID); err != nil {
		return r, err
	}
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !proc.Alive(r.PID) {
			return r, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return r, errors.New("belai rc did not stop in time")
}
