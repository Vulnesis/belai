package harnessrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/vulnesis/belai/internal/audit"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/harnesstail"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// FollowMode is the mode a follow session registers with (SessionUpsert.mode):
// with every Accepts flag off it marks the session read-only for Keleustes.
const FollowMode = "follow"

// FollowConfig is one read-only follow of a live native session (native
// adoption "follow"): the session another process runs is mirrored from its
// native store, history first, then each new record. There is no terminal,
// nothing is typed and no inbox is read, so the mirror takes no input.
type FollowConfig struct {
	SessionID, DispatchID string
	Harness               harness.Harness
	Version               string
	Cwd, Home             string
	// NativeID and Path are the listed session and its store on this host;
	// the path must stay inside the harness's own store.
	NativeID, Path string
	HostID         string
	Mirror         Mirror
	SQLite         string
	// Alive reports whether the followed session's process still runs; nil
	// follows until a stop or ctx ends.
	Alive func() bool
	// Stopped is the factory kill switch.
	Stopped func() (bool, string)
	Audit   func(audit.Fact)
	// Dir and Ledger as in Config.
	Dir, Ledger string
	Poll        time.Duration
	Log         io.Writer
}

// Follow mirrors the session until its process ends, a stop arrives, the kill
// switch turns on or ctx ends.
func Follow(ctx context.Context, fc FollowConfig) error {
	c := Config{SessionID: fc.SessionID, DispatchID: fc.DispatchID, Harness: fc.Harness, Version: fc.Version, Cwd: fc.Cwd,
		Home: fc.Home, Mode: FollowMode, HostID: fc.HostID, Mirror: fc.Mirror, SQLite: fc.SQLite, Stopped: fc.Stopped,
		Audit: fc.Audit, Dir: fc.Dir, Ledger: fc.Ledger, Poll: fc.Poll}
	if fc.Log != nil {
		c.Log = fc.Log
	}
	c.defaults()
	s := &Session{c: c, l: fc.Harness.Launch, started: time.Now(), native: fc.NativeID, located: make(chan struct{})}
	if s.l == nil || s.l.Transcript == nil {
		return s.refuse(ctx, "belai reads no transcript of this harness, so it cannot follow one")
	}
	if !harness.NativeIDShape.MatchString(fc.NativeID) {
		return s.refuse(ctx, "the native session id has the wrong shape")
	}
	if stopped, why := c.Stopped(); stopped {
		return s.refuse(ctx, "factory stopped: "+why)
	}
	src, err := harnesstail.SourceAt(*s.l.Transcript, fc.Home, fc.Cwd, fc.NativeID, fc.Path)
	if err != nil {
		return s.refuse(ctx, "the native session's store is not where this harness keeps its sessions")
	}
	if err := s.openLedger(); err != nil {
		return err
	}
	defer s.ledger.Close()
	if c.Dir != "" {
		defer os.RemoveAll(c.Dir)
	}
	s.nativeSrc.Store(true)
	s.decided()
	if _, _, err := c.Mirror.PutSessionControls(ctx, c.SessionID, s.meta()); err != nil {
		fmt.Fprintln(c.Log, "rc-harness: register:", err)
	}
	s.own("system", "harness_follow", fmt.Sprintf("following a running %s session (read-only: nothing is typed into it)", fc.Harness.Name),
		map[string]any{"harness": fc.Harness.ID, "nativeId": fc.NativeID, "dialect": src.Dialect, "mode": FollowMode})
	s.audit("follow", "", map[string]string{"profile": fc.Harness.ID})

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.flushLoop(runCtx)
	go s.heartbeat(runCtx)
	reason := make(chan string, 1)
	go func() {
		t := time.NewTicker(c.Poll)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
				if stopped, _ := c.Stopped(); stopped {
					reason <- "factory stopped"
					return
				}
				if fc.Alive != nil && !fc.Alive() {
					// One more poll so the last records are read.
					time.Sleep(2 * c.Poll)
					reason <- "the followed session ended"
					return
				}
			}
		}
	}()
	// The inbox is read for one thing: the owner's stop. Nothing else is
	// taken, since a follow types nothing into the session it mirrors.
	go s.followInbox(runCtx, reason)
	done := make(chan error, 1)
	go func() {
		done <- harnesstail.Follow(runCtx, src, 0, c.SQLite, min(c.Poll, 300*time.Millisecond), func(e harnesstail.Event) {
			s.native_(e)
		})
	}()
	why := "stopped"
	select {
	case why = <-reason:
	case err := <-done:
		if err != nil {
			why = "the native store could not be read: " + err.Error()
		}
	case <-ctx.Done():
	}
	cancel()
	return s.endFollow(why)
}

// followInbox refuses every prompt, answer and command but a stop, which
// ends the follow (not the followed session) with "stopped by the owner".
func (s *Session) followInbox(ctx context.Context, reason chan<- string) {
	const readOnly = "a followed session is read-only: it takes stop only"
	for ctx.Err() == nil {
		in, err := s.c.Mirror.InboxBatchA2A(ctx, s.c.HostID, s.c.SessionID, 20*time.Second, -1)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		for _, p := range in.Prompts {
			s.ack(p.ID, sessionsync.AckRefused, readOnly, "")
		}
		for _, a := range in.Answers {
			_ = s.c.Mirror.AckAnswer(ctx, a.ID, sessionsync.AckRefused, readOnly, "")
		}
		for _, c := range in.Commands {
			if c.Signal != sessionsync.SignalStop {
				_ = s.c.Mirror.AckCommand(ctx, c.ID, sessionsync.AckRefused, readOnly, nil)
				s.audit("command_refused", readOnly, map[string]string{"id": c.ID})
				continue
			}
			_ = s.c.Mirror.AckCommand(ctx, c.ID, sessionsync.AckAccepted, "", nil)
			s.own("system", "harness_control", "stop", map[string]any{"commandId": c.ID})
			select {
			case reason <- "stopped by the owner":
			default:
			}
			return
		}
	}
}

// endFollow closes a follow's mirror.
func (s *Session) endFollow(reason string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.own("system", "harness_end", "follow ended: "+reason, map[string]any{"reason": reason, "mode": FollowMode})
	s.audit("stopped", reason, nil)
	s.flush(ctx)
	if s.c.Mirror == nil {
		return errors.New("no mirror")
	}
	return s.c.Mirror.EndWith(ctx, s.c.SessionID, sessionsync.EndInfo{Reason: reason})
}
