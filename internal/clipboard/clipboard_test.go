package clipboard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCopy(t *testing.T) {
	native, osc52 := writeNative, writeOSC52
	t.Cleanup(func() { writeNative, writeOSC52 = native, osc52 })

	var got []string
	var fail error
	writeNative = func(s string) error { got = append(got, "native "+s); return fail }
	writeOSC52 = func(s string) { got = append(got, "osc52 "+s) }

	if method, err := Copy("a"); method != "native" || err != nil || len(got) != 1 {
		t.Errorf("with a clipboard: %q %v %q", method, err, got)
	}
	fail = errors.New("no clipboard")
	if method, err := Copy("b"); method != "osc52" || err != nil || len(got) != 3 || got[2] != "osc52 b" {
		t.Errorf("without one: %q %v %q", method, err, got)
	}
}

// A test that copies must not reach the developer's clipboard.
func TestCopyStartsNoProgramInATest(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	for _, name := range []string{"wl-copy", "xclip", "xsel", "pbcopy"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n: > '"+ran+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	if _, err := Copy("secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("a clipboard program ran")
	}
}
