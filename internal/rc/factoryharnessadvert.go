package rc

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/harnessdetect"
	"github.com/vulnesis/belai/internal/harnessrun"
)

// harnessAdvert is the advert's harness part: the detected harnesses (the
// last kept detection until this daemon's first one), when they were
// detected, and whether this host runs harness sessions.
func harnessAdvert() ([]*nodev1.Harness, int64, bool) {
	g, _ := config.GlobalDir()
	list, at := harnessdetect.DefaultAdvert(g)
	return list, at, harnessrun.Supported
}

// a2aAnnounce reports whether the sessions this daemon starts open an A2A
// link, so they take announces and ack them: a2a.enabled in any offered
// directory's settings (the global settings when none is offered).
func a2aAnnounce(dirs []string) bool {
	if len(dirs) == 0 {
		dirs = []string{""}
	}
	for _, dir := range dirs {
		if eff, err := config.Resolve(dir, os.Getenv, config.Settings{}); err == nil && eff.Settings.A2AEnabled() {
			return true
		}
	}
	return false
}

// watchHarnesses keeps harnessdetect.Default current (every ten minutes and
// on SIGHUP) and calls changed after each change, so the advert follows.
func (d *Daemon) watchHarnesses(ctx context.Context, changed func()) {
	if !harnessrun.Supported {
		return
	}
	home, _ := os.UserHomeDir()
	kick := make(chan struct{}, 1)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP)
	defer signal.Stop(sig)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sig:
				select {
				case kick <- struct{}{}:
				default:
				}
			}
		}
	}()
	timing := ""
	if g, err := config.GlobalDir(); err == nil {
		timing = filepath.Join(g, "harness", "timing.jsonl")
	}
	harnessdetect.Watch(ctx, harnessdetect.Options{Home: home, Path: os.Getenv("PATH"), TimingFile: timing}, 10*time.Minute, kick,
		func(h []harnessdetect.Harness) {
			harnessdetect.Default.Set(h)
			if g, err := config.GlobalDir(); err == nil {
				_ = harnessdetect.Default.Save(harnessdetect.DetectFile(g))
			}
			if changed != nil {
				changed()
			}
		})
}
