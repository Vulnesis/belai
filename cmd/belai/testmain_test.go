package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/vulnesis/belai/internal/brand"
	"github.com/vulnesis/belai/internal/gittest"
	"github.com/vulnesis/belai/internal/sandbox"
	"github.com/vulnesis/belai/internal/testenv"
)

// TestMain keeps every test in this package off the developer's live
// account. `belai kanban …` pushes what it changed on exit, with the real
// Vulnetix CLI credential from $HOME whatever BELAI_HOME says, and sync is on
// by default: without this, each go test run added its fixture items
// ("Check the branch", "Survey tests") to the developer's own board. A closed
// loopback port is an allowed origin that never answers. sessionsync also
// refuses any non-loopback origin from a test binary, as a second line.
//
// It also points BELAI_HOME and HOME at a scratch directory, as internal/rc
// does: the rc and connect tests start daemon code that writes rc.json and
// the node files, which must never land in the developer's
// ~/.vulnetix/belai (rc.recordPath panics in a test binary that resolves it).
func TestMain(m *testing.M) {
	// The binary is also the Landlock helper for the commands its tests sandbox.
	sandbox.HelperMain()
	home, err := os.MkdirTemp("", "belai-cmd-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cmd/belai tests: scratch home:", err)
		os.Exit(1)
	}
	os.Setenv("BELAI_HOME", filepath.Join(home, "belai"))
	os.Setenv("HOME", home)
	os.Setenv("VULNETIX_WEB_URL", testenv.OfflineWebURL)
	// These tests exercise the CLI's outside-the-sandbox path; the marker
	// leaks in when `go test` itself runs inside a Belai sandbox.
	os.Unsetenv(sandbox.EnvMarker)
	// A Belai sandbox exports GIT_DIR, GIT_WORK_TREE and GIT_CONFIG_* aimed at
	// its own git metadata (read-only to these tests); the fixture
	// repositories the CLI tests build must resolve to their own .git.
	gittest.IsolateProcess()
	// These tests assert Vulnetix URLs. Vulnesis is the default brand
	// (internal/brand covers it); pin Vulnetix before anything reads the brand.
	os.Setenv("VULNETIX_BRAND", "vulnetix")
	brand.Set(brand.Vulnetix)
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
