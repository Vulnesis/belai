// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package vulnetixcli

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func keg(t *testing.T, prefix, version string) string {
	t.Helper()
	bin := filepath.Join(prefix, "Cellar", "belai", version, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(bin, "belai")
	if err := os.WriteFile(exe, []byte(version), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func link(t *testing.T, prefix, version string) {
	t.Helper()
	opt := filepath.Join(prefix, "opt", "belai")
	if err := os.MkdirAll(filepath.Dir(opt), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(opt)
	if err := os.Symlink(filepath.Join(prefix, "Cellar", "belai", version), opt); err != nil {
		t.Fatal(err)
	}
}

func TestStableExeFollowsAHomebrewUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Homebrew is not on Windows")
	}
	prefix := t.TempDir()
	old := keg(t, prefix, "0.5.1")
	link(t, prefix, "0.5.1")
	got := StableExe(old)
	if want := filepath.Join(prefix, "opt", "belai", "bin", "belai"); got != want {
		t.Fatalf("StableExe = %s, want %s", got, want)
	}
	// The upgrade, then the cleanup.
	keg(t, prefix, "0.5.2")
	link(t, prefix, "0.5.2")
	if err := os.RemoveAll(filepath.Join(prefix, "Cellar", "belai", "0.5.1")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(got); err != nil || string(b) != "0.5.2" {
		t.Fatalf("after the upgrade %s holds %q, %v", got, b, err)
	}
}

func TestStableExeLeavesOtherPathsAlone(t *testing.T) {
	prefix := t.TempDir()
	// An old keg the link no longer leads to, and one with no link.
	if runtime.GOOS != "windows" {
		old := keg(t, prefix, "0.5.1")
		keg(t, prefix, "0.5.2")
		if got := StableExe(old); got != old {
			t.Errorf("no link: %s", got)
		}
		link(t, prefix, "0.5.2")
		if got := StableExe(old); got != old {
			t.Errorf("link to another version: %s", got)
		}
	}
	for _, p := range []string{"/usr/local/bin/belai", "/x/Cellar/belai", ""} {
		if got := StableExe(p); got != p {
			t.Errorf("StableExe(%q) = %q", p, got)
		}
	}
}
