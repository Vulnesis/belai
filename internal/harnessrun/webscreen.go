package harnessrun

import (
	"context"
	"errors"
	"io"
	"math"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/intconv"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// The website's terminal view (docs/remote-control.md, "The terminal on the
// web"). Keleustes holds a stream open; the website has none, so the same
// frames go as HTTPS posts: the replay when a viewer attaches, then output
// gathered into at most two posts a second, and nothing while nobody
// watches. Each answer says whether someone is watching and at what size,
// which this stream turns into the pause and resize frames serveScreen
// already takes. With no viewer it asks every few seconds and sends no
// terminal bytes.

// ScreenPoster posts one frame to the website (sessionsync.Client).
type ScreenPoster interface {
	PostScreen(ctx context.Context, hostID, sessionID string, f sessionsync.ScreenFrame) (sessionsync.ScreenState, error)
}

const (
	// webScreenFlush is the gap between posts while a viewer watches.
	webScreenFlush = 500 * time.Millisecond
	// webScreenIdle is the gap between viewer checks while nobody does.
	webScreenIdle = 5 * time.Second
	// webScreenPending bounds the output waiting for the next post; past it
	// the stream fails and the next open resyncs the viewer from the replay.
	webScreenPending = 1 << 20
)

// WebScreen opens the website's form of the screen stream for one session.
func WebScreen(p ScreenPoster, hostID, sessionID string) ScreenOpener {
	return func(ctx context.Context) (ScreenStream, error) {
		ctx, cancel := context.WithCancel(ctx)
		w := &webScreen{p: p, host: hostID, sid: sessionID, ctx: ctx, cancel: cancel,
			downs: make(chan *nodev1.ScreenDown, 8), kick: make(chan struct{}, 1), flush: webScreenFlush, idle: webScreenIdle}
		go w.pump()
		return w, nil
	}
}

type webScreen struct {
	p         ScreenPoster
	host, sid string
	ctx       context.Context
	cancel    context.CancelFunc
	downs     chan *nodev1.ScreenDown
	kick      chan struct{}
	flush     time.Duration
	idle      time.Duration

	mu sync.Mutex
	// open, when set, is a replay frame not yet posted; out is the output
	// after it (or after what was posted), starting at off.
	open *sessionsync.ScreenFrame
	out  []byte
	off  int64
	exit *sessionsync.ScreenFrame
	err  error
	// viewer and the size are the website's last answer.
	viewer     bool
	cols, rows int
}

func (w *webScreen) Send(up *nodev1.ScreenUp) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	off := int64(min(up.GetOffset(), math.MaxInt64)) // nosec G115 -- clamped to int64
	switch b := up.GetBody().(type) {
	case *nodev1.ScreenUp_Open:
		w.open = &sessionsync.ScreenFrame{Offset: off, Open: true, Cols: int(b.Open.GetSize().GetCols()),
			Rows: int(b.Open.GetSize().GetRows()), Data: append([]byte(nil), b.Open.GetReplay()...)}
		w.out, w.off = nil, off+int64(len(b.Open.GetReplay()))
	case *nodev1.ScreenUp_Output:
		if len(w.out) == 0 {
			w.off = off
		}
		if len(w.out)+len(b.Output) > webScreenPending {
			w.err = errors.New("the terminal view fell behind")
			return w.err
		}
		w.out = append(w.out, b.Output...)
	case *nodev1.ScreenUp_Exit:
		w.exit = &sessionsync.ScreenFrame{Offset: off, Exit: true, Code: int(b.Exit.GetCode()), Signal: b.Exit.GetSignal()}
		select {
		case w.kick <- struct{}{}:
		default:
		}
	}
	return nil
}

func (w *webScreen) Recv() (*nodev1.ScreenDown, error) {
	select {
	case <-w.ctx.Done():
		return nil, io.EOF
	case d := <-w.downs:
		return d, nil
	}
}

func (w *webScreen) CloseSend() error {
	// The exit frame, if one waits, still goes: it is what ends the view.
	w.mu.Lock()
	exit := w.exit
	w.exit = nil
	w.mu.Unlock()
	if exit != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(w.ctx), 10*time.Second)
		_, _ = w.p.PostScreen(ctx, w.host, w.sid, *exit)
		cancel()
	}
	w.cancel()
	return nil
}

// next takes what the next post carries: the replay first, then output in
// frames of at most MaxScreenChunk, then the exit. ok is false for nothing.
func (w *webScreen) next() (f sessionsync.ScreenFrame, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.open != nil:
		f, w.open = *w.open, nil
		return f, true
	case len(w.out) > 0:
		n := min(len(w.out), MaxScreenChunk)
		f = sessionsync.ScreenFrame{Offset: w.off, Data: append([]byte(nil), w.out[:n]...)}
		w.out, w.off = w.out[n:], w.off+int64(n)
		return f, true
	case w.exit != nil:
		f, w.exit = *w.exit, nil
		return f, true
	}
	return f, false
}

func (w *webScreen) fail(err error) {
	w.mu.Lock()
	if w.err == nil {
		w.err = err
	}
	w.mu.Unlock()
	w.cancel()
}

// took applies the website's answer: a viewer arriving or leaving becomes a
// pause frame, a new size a resize frame.
func (w *webScreen) took(st sessionsync.ScreenState) {
	w.mu.Lock()
	viewer, sized := st.Viewer != w.viewer, st.Cols > 0 && st.Rows > 0 && (st.Cols != w.cols || st.Rows != w.rows)
	w.viewer = st.Viewer
	if sized {
		w.cols, w.rows = st.Cols, st.Rows
	}
	if !st.Viewer {
		// Nobody watches: what waited is dropped, and the next viewer gets
		// the replay.
		w.open, w.out = nil, nil
	}
	w.mu.Unlock()
	if sized {
		w.down(&nodev1.ScreenDown{Body: &nodev1.ScreenDown_Resize{Resize: &nodev1.ScreenSize{Cols: intconv.U32(st.Cols), Rows: intconv.U32(st.Rows)}}})
	}
	if viewer {
		w.down(&nodev1.ScreenDown{Body: &nodev1.ScreenDown_Pause{Pause: !st.Viewer}})
	}
}

func (w *webScreen) down(d *nodev1.ScreenDown) {
	select {
	case w.downs <- d:
	case <-w.ctx.Done():
	}
}

func (w *webScreen) pump() {
	for {
		w.mu.Lock()
		wait := w.idle
		if w.viewer {
			wait = w.flush
		}
		w.mu.Unlock()
		select {
		case <-w.ctx.Done():
			return
		case <-w.kick:
		case <-time.After(wait):
		}
		w.mu.Lock()
		viewer := w.viewer
		w.mu.Unlock()
		sent := false
		for viewer {
			f, ok := w.next()
			if !ok {
				break
			}
			st, err := w.p.PostScreen(w.ctx, w.host, w.sid, f)
			if err != nil {
				w.fail(err)
				return
			}
			sent = true
			w.took(st)
			viewer = st.Viewer
		}
		if sent {
			continue
		}
		// Nothing to send: ask whether someone watches. An exit is told
		// even to an empty room, so the page shows the session ended.
		f := sessionsync.ScreenFrame{}
		w.mu.Lock()
		if w.exit != nil {
			f, w.exit = *w.exit, nil
		}
		w.mu.Unlock()
		st, err := w.p.PostScreen(w.ctx, w.host, w.sid, f)
		if err != nil {
			if errors.Is(err, sessionsync.ErrNotFound) {
				// An older website: no terminal view there.
				w.fail(err)
				return
			}
			continue
		}
		w.took(st)
	}
}
