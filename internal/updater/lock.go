package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// ErrBusy: another Vulnesis program is updating.
var ErrBusy = errors.New("another Vulnesis program is updating; try again later")

var errLocked = errors.New("locked")

// lockPath is the lock Keleustes and kls-broker take too. Not from XDG_*: a
// service and a desktop session must agree on it.
func lockPath() (string, error) {
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(d) {
			return filepath.Join(d, "Vulnesis", "update.lock"), nil
		}
	} else if d := os.Getenv("HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, ".cache", "vulnesis", "update.lock"), nil
	}
	return "", errors.New("no home directory for the update lock")
}

// Lock takes the per-user update lock, waiting up to wait. The system drops it
// if the process dies.
func Lock(ctx context.Context, wait time.Duration) (release func(), err error) {
	p, err := lockPath()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o644) // nosec GOSEC-G304 -- the updater's own lock and staged binary paths
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err := tryLock(f)
		if err == nil {
			return func() { _ = f.Close() }, nil // closing the file releases the lock; nothing was written to it
		}
		if !errors.Is(err, errLocked) {
			_ = f.Close()
			return nil, err
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, ErrBusy
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
