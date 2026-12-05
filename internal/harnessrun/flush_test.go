package harnessrun

import (
	"context"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/sessionsync"
)

// A long native history (a follow or a resume replays it all) goes up in
// chunks Keleustes accepts (at most 1000 entries per append), in order.
func TestFlushSendsTheBacklogInChunks(t *testing.T) {
	m := newMirror()
	m.refuse = 1000
	s := &Session{c: Config{SessionID: "s", Mirror: m}}
	for i := 0; i < 2600; i++ {
		s.pending = append(s.pending, sessionsync.Entry{Seq: int64(i), Type: "message"})
	}
	s.flush(context.Background())
	if len(s.pending) != 0 || len(m.entries) != 2600 {
		t.Fatalf("pending %d, mirrored %d", len(s.pending), len(m.entries))
	}
	for i, e := range m.entries {
		if e.Seq != int64(i) {
			t.Fatalf("entry %d has seq %d", i, e.Seq)
		}
	}
	for _, n := range m.calls {
		if n > flushBatch {
			t.Fatalf("a call carried %d entries", n)
		}
	}
}

// Large entries split by size, and one oversized entry still goes alone.
func TestFlushChunkBoundsBytes(t *testing.T) {
	big := strings.Repeat("x", 3<<20)
	b := []sessionsync.Entry{{Content: big}, {Content: big}, {Content: big}, {Content: "y"}}
	if n := flushChunk(b); n != 2 {
		t.Fatalf("chunk %d, want 2", n)
	}
	if n := flushChunk([]sessionsync.Entry{{Content: strings.Repeat("x", 9<<20)}, {}}); n != 1 {
		t.Fatalf("an oversized entry goes alone, got %d", n)
	}
	if n := flushChunk(nil); n != 0 {
		t.Fatalf("empty: %d", n)
	}
}
