// Package clipboard copies text to the system clipboard, falling back to the
// OSC 52 terminal escape sequence when no native clipboard is reachable
// (headless hosts, SSH sessions, containers).
package clipboard

import (
	"testing"

	"github.com/atotto/clipboard"
	"github.com/muesli/termenv"
)

// The two ways to copy. A test binary gets neither: it would overwrite what the
// developer had copied, and wl-copy stays running after the test has ended.
var (
	writeNative = clipboard.WriteAll
	writeOSC52  = termenv.Copy
)

func init() {
	if testing.Testing() {
		writeNative = func(string) error { return nil }
		writeOSC52 = func(string) {}
	}
}

// Copy writes text to the system clipboard, falling back to the OSC 52
// terminal escape sequence. It returns the method used ("native" or "osc52")
// so callers can tell the user how the copy happened. termenv.Copy is
// best-effort and has no error return; OSC 52 is emitted unconditionally when
// the native clipboard is unreachable.
func Copy(s string) (method string, err error) {
	if err := writeNative(s); err == nil {
		return "native", nil
	}
	writeOSC52(s)
	return "osc52", nil
}
