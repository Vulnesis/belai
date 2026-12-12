// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package harnessdetect

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vulnesis/belai/internal/harness"
)

// A saved detection preloads into a catalog that has none, cleaned to its
// advertised shape, with no launch profile; one that has a list keeps it.
func TestSavePreloadAdvert(t *testing.T) {
	dir := t.TempDir()
	path := DetectFile(dir)
	l, _ := harness.ByID("claude-code")
	src := &Catalog{}
	src.Set([]Harness{
		{ID: "claude-code", Name: "spoofed", Version: "2.3.1\x1b[31m red", State: StateLaunch, A2A: true, A2AVia: harness.A2AViaMCP, ProbedAt: 42, Launch: l.Launch},
		{ID: "not-a-registry-id", State: StateLaunch},
		{ID: "claude-code", State: "bogus"},
	})
	if err := src.Save(path); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v %v", fi, err)
	}
	if fi, _ := os.Stat(filepath.Dir(path)); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode())
	}
	c := &Catalog{}
	if !c.Preload(path) {
		t.Fatal("not preloaded")
	}
	got := c.All()
	if len(got) != 1 || got[0].Name != l.Name || got[0].Launch != nil || got[0].A2AVia != harness.A2AViaMCP {
		t.Fatalf("%+v", got)
	}
	if v := got[0].Version; containsESC(v) {
		t.Fatalf("version not sanitised: %q", v)
	}
	if c.ProbedAt() != src.ProbedAt() || c.ProbedAt() == 0 {
		t.Fatalf("probed at %d, saved %d", c.ProbedAt(), src.ProbedAt())
	}
	if c.Preload(path) {
		t.Fatal("preloaded twice")
	}
	// A catalog that detected keeps its own list.
	d := &Catalog{}
	d.Set(nil)
	if d.Preload(path) || len(d.All()) != 0 {
		t.Fatal("a detection was overwritten")
	}
	// A missing or corrupt file loads nothing.
	if (&Catalog{}).Preload(filepath.Join(dir, "none.json")) {
		t.Fatal("loaded a missing file")
	}
	_ = os.WriteFile(path, []byte("{nope"), 0o600)
	if (&Catalog{}).Preload(path) {
		t.Fatal("loaded junk")
	}
}

func containsESC(s string) bool {
	for _, r := range s {
		if r == 0x1b {
			return true
		}
	}
	return false
}

// The advert carries how each harness reaches A2A and the registry's grant
// names, never a value.
func TestAdvertCarriesA2AVia(t *testing.T) {
	a := Advert([]Harness{{ID: "pi", State: StateLaunch, A2A: true, A2AVia: harness.A2AViaCLI,
		Caveats: []harness.Caveat{{Code: "a2a_cli", Note: "pi has no MCP"}}}})
	if len(a) != 1 || !a[0].A2A || a[0].A2AVia != "cli" || a[0].Caveats[0].Code != "a2a_cli" {
		t.Fatalf("%+v", a)
	}
}
