package harnessrun

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/sessionsync"
)

type fakePoster struct {
	mu     sync.Mutex
	frames []sessionsync.ScreenFrame
	state  sessionsync.ScreenState
}

func (p *fakePoster) PostScreen(_ context.Context, _, _ string, f sessionsync.ScreenFrame) (sessionsync.ScreenState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frames = append(p.frames, f)
	return p.state, nil
}

func (p *fakePoster) set(st sessionsync.ScreenState) {
	p.mu.Lock()
	p.state = st
	p.mu.Unlock()
}

func (p *fakePoster) sent() []sessionsync.ScreenFrame {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]sessionsync.ScreenFrame(nil), p.frames...)
}

func openWebScreen(t *testing.T, p *fakePoster) *webScreen {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := &webScreen{p: p, host: "h", sid: "s", ctx: ctx, cancel: cancel,
		downs: make(chan *nodev1.ScreenDown, 8), kick: make(chan struct{}, 1), flush: 5 * time.Millisecond, idle: 5 * time.Millisecond}
	go w.pump()
	return w
}

func recvDown(t *testing.T, w *webScreen) *nodev1.ScreenDown {
	t.Helper()
	got := make(chan *nodev1.ScreenDown, 1)
	go func() {
		d, _ := w.Recv()
		got <- d
	}()
	select {
	case d := <-got:
		return d
	case <-time.After(2 * time.Second):
		t.Fatal("no frame from the website's answer")
		return nil
	}
}

func waitScreen(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out: " + what)
}

// With nobody watching, no terminal byte leaves the host: only empty
// frames that ask for the viewer state.
func TestWebScreenSendsNothingWithoutAViewer(t *testing.T) {
	p := &fakePoster{}
	w := openWebScreen(t, p)
	_ = w.Send(&nodev1.ScreenUp{Body: &nodev1.ScreenUp_Open{Open: &nodev1.ScreenOpen{Replay: []byte("secret replay")}}})
	waitScreen(t, "a viewer check", func() bool { return len(p.sent()) >= 3 })
	for _, f := range p.sent() {
		if len(f.Data) > 0 || f.Open {
			t.Fatalf("sent terminal bytes with no viewer: %+v", f)
		}
	}
}

func TestWebScreenStreamsToAViewer(t *testing.T) {
	p := &fakePoster{}
	w := openWebScreen(t, p)
	p.set(sessionsync.ScreenState{Viewer: true, Cols: 100, Rows: 30})
	// The viewer's size and arrival come down as resize and pause(false).
	if d := recvDown(t, w); d.GetResize().GetCols() != 100 || d.GetResize().GetRows() != 30 {
		t.Fatalf("want a resize, got %v", d)
	}
	if d := recvDown(t, w); d.GetBody() == nil || d.GetPause() {
		t.Fatalf("want pause=false, got %v", d)
	}
	// serveScreen answers with the replay, then output follows.
	big := bytes.Repeat([]byte("x"), MaxScreenChunk+10)
	_ = w.Send(&nodev1.ScreenUp{Offset: 100, Body: &nodev1.ScreenUp_Open{Open: &nodev1.ScreenOpen{
		Size: &nodev1.ScreenSize{Cols: 100, Rows: 30}, Replay: []byte("replay")}}})
	_ = w.Send(&nodev1.ScreenUp{Offset: 106, Body: &nodev1.ScreenUp_Output{Output: []byte("ab")}})
	_ = w.Send(&nodev1.ScreenUp{Offset: 108, Body: &nodev1.ScreenUp_Output{Output: big}})
	data := func() []sessionsync.ScreenFrame {
		var out []sessionsync.ScreenFrame
		for _, f := range p.sent() {
			if f.Open || len(f.Data) > 0 {
				out = append(out, f)
			}
		}
		return out
	}
	waitScreen(t, "the replay and the output", func() bool { return len(data()) >= 3 })
	got := data()
	if !got[0].Open || got[0].Offset != 100 || string(got[0].Data) != "replay" || got[0].Cols != 100 {
		t.Fatalf("open frame: %+v", got[0])
	}
	// Output is gathered: one post carries both writes, up to the chunk cap,
	// and offsets run on without a gap.
	if got[1].Offset != 106 || len(got[1].Data) != MaxScreenChunk || string(got[1].Data[:2]) != "ab" {
		t.Fatalf("first output frame: offset %d, %d bytes", got[1].Offset, len(got[1].Data))
	}
	if got[2].Offset != 106+int64(MaxScreenChunk) || len(got[2].Data) != 12 {
		t.Fatalf("second output frame: offset %d, %d bytes", got[2].Offset, len(got[2].Data))
	}
	// The viewer leaves: pause(true) comes down.
	p.set(sessionsync.ScreenState{Viewer: false})
	if d := recvDown(t, w); !d.GetPause() {
		t.Fatalf("want pause=true, got %v", d)
	}
}

func TestWebScreenTellsTheExit(t *testing.T) {
	p := &fakePoster{}
	w := openWebScreen(t, p)
	_ = w.Send(&nodev1.ScreenUp{Offset: 9, Body: &nodev1.ScreenUp_Exit{Exit: &nodev1.ScreenExit{Code: 3, Signal: "TERM"}}})
	_ = w.CloseSend()
	waitScreen(t, "the exit frame", func() bool {
		for _, f := range p.sent() {
			if f.Exit && f.Code == 3 && f.Signal == "TERM" && f.Offset == 9 {
				return true
			}
		}
		return false
	})
}

func TestWebScreenFailsWhenItFallsBehind(t *testing.T) {
	p := &fakePoster{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &webScreen{p: p, ctx: ctx, cancel: cancel, downs: make(chan *nodev1.ScreenDown, 8), kick: make(chan struct{}, 1)}
	chunk := bytes.Repeat([]byte("x"), 512<<10)
	if err := w.Send(&nodev1.ScreenUp{Body: &nodev1.ScreenUp_Output{Output: chunk}}); err != nil {
		t.Fatal(err)
	}
	if err := w.Send(&nodev1.ScreenUp{Body: &nodev1.ScreenUp_Output{Output: chunk}}); err != nil {
		t.Fatal(err)
	}
	if err := w.Send(&nodev1.ScreenUp{Body: &nodev1.ScreenUp_Output{Output: []byte("y")}}); err == nil {
		t.Fatal("took more than the pending bound")
	}
}
