package rc

import (
	"context"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/audit"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// A teleport_in request: a person on the website asked this host to continue
// a session of their account here (docs/teleport.md "Into a host from the
// web"). It is `belai -teleport` with no terminal: the same request to the
// backend, the same transcript checks, repository match, worktree, profile
// install and code replay, and then a session of this daemon that continues
// what the teleport wrote, in place of the terminal UI.
//
// Everything in the request is untrusted. The directory must be one this host
// offers, the session id is only a shape here (the backend decides whether
// the account has it, and the host reads its lines as another host's text),
// and the prompt is cleaned like any start prompt.

// TeleportedIn is a teleport that has written its session on this host and
// waits to hear what continues it.
type TeleportedIn struct {
	// Dir is where the session runs: the offered directory, or a worktree the
	// teleport made inside its repository.
	Dir string
	// SessionID is the session the teleport wrote. The session this daemon
	// starts continues it under its own id.
	SessionID string
	// Notices are one-line facts for the person who asked.
	Notices []string
	// Ack records the teleport as completed with the session that runs, and
	// Refuse closes it and removes what it created.
	Ack    func(ctx context.Context, sessionID string) error
	Refuse func(ctx context.Context, why string)
}

// teleportInTimeout bounds one teleport_in: the origin host's answer, the
// transcript, and a code replay with up to three model passes.
const teleportInTimeout = 12 * time.Minute

// maxTeleportInReport is how much of the notices rides back on the answer.
const maxTeleportInReport = 480

// checkTeleportIn says why a teleport_in request cannot be taken, or "". It
// returns the offered directory and the cleaned prompt.
func (d *Daemon) checkTeleportIn(r sessionsync.Dispatch) (cwd, prompt, why string) {
	if d.o.TeleportIn == nil {
		return "", "", "this host does not take a teleport from the website"
	}
	if !session.ValidID(r.TeleportSession) {
		return "", "", "a teleport names a session id"
	}
	cwd, ok := Allowed(d.dirs(), r.Cwd)
	if !ok {
		return "", "", "this host does not offer that directory"
	}
	if prompt = sessionsync.CleanPrompt(r.Prompt); prompt == "" {
		return "", "", "the prompt was empty after cleaning"
	}
	d.mu.Lock()
	n := len(d.sessions)
	d.mu.Unlock()
	if n >= d.o.Max {
		return "", "", "this host is already running its limit of sessions"
	}
	return cwd, prompt, ""
}

// startTeleportIn answers a teleport_in request in the background, so a slow
// origin host never holds the request queue.
func (d *Daemon) startTeleportIn(ctx context.Context, r sessionsync.Dispatch, ack func(ctx context.Context, id, status, sid, reason string)) {
	cwd, prompt, why := d.checkTeleportIn(r)
	if why != "" {
		d.logf("refused teleport_in: %s", why)
		ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
		return
	}
	select {
	case d.inSlot <- struct{}{}:
	default:
		ack(ctx, r.ID, sessionsync.DispatchRefused, "", "this host is already taking two teleports; try again in a minute")
		return
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		sid, report, why := d.webTeleportIn(ctx, r, cwd, prompt)
		<-d.inSlot
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		outcome := "started"
		if why != "" {
			outcome = "refused"
		}
		audit.Emit(audit.Fact{Kind: audit.HostTeleport, ActorKind: audit.ActorWeb, SessionID: sid, Outcome: outcome,
			Data: map[string]string{"from": r.TeleportSession, "via": "web"}})
		if why != "" {
			d.logf("refused teleport_in of %s: %s", short(r.TeleportSession), why)
			ack(actx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("teleport_in: session %s continues %s", short(sid), short(r.TeleportSession))
		ack(actx, r.ID, sessionsync.DispatchStarted, sid, report)
	}()
}

// webTeleportIn runs the teleport and starts the session that continues it. It
// returns that session's id and the notices as one line, or why not.
func (d *Daemon) webTeleportIn(ctx context.Context, r sessionsync.Dispatch, cwd, prompt string) (sid, report, why string) {
	tctx, cancel := context.WithTimeout(ctx, teleportInTimeout)
	defer cancel()
	say := func(s string) { d.logf("teleport_in %s: %s", short(r.TeleportSession), sanitize.Line(s, 240)) }
	t, err := d.o.TeleportIn(tctx, cwd, r.TeleportSession, r.Push, say)
	if err != nil {
		return "", "", clip(err.Error())
	}
	refuse := func(why string) (string, string, string) {
		if t.Refuse != nil {
			t.Refuse(ctx, why)
		}
		return "", "", why
	}
	if !session.ValidID(t.SessionID) || t.Dir == "" {
		return refuse("the teleport wrote no session")
	}
	dir := t.Dir
	if dir == cwd {
		dir = ""
	} else {
		d.mu.Lock()
		d.worktreesChanged = true
		d.mu.Unlock()
	}
	// The continued session is an ordinary start that resumes what the
	// teleport wrote, so it takes every check a resume takes.
	sid, why = d.startIn(sessionsync.Dispatch{ID: r.ID, Kind: "start", Cwd: r.Cwd, Prompt: prompt, Resume: t.SessionID, Ask: r.Ask}, nil, dir)
	if why != "" {
		return refuse(why)
	}
	if t.Ack != nil {
		if err := t.Ack(ctx, sid); err != nil {
			// The session runs; only the backend's record of where it came
			// from is missing, which the person is told.
			t.Notices = append(t.Notices, "the backend did not record the teleport: "+clip(err.Error()))
		}
	}
	return sid, teleportInReport(t.Notices), ""
}

// teleportInReport is the notices as one bounded line.
func teleportInReport(notices []string) string {
	var parts []string
	for _, n := range notices {
		if n = sanitize.Line(n, 240); n != "" {
			parts = append(parts, n)
		}
	}
	s := strings.Join(parts, "; ")
	if len(s) > maxTeleportInReport {
		s = strings.ToValidUTF8(s[:maxTeleportInReport], "") + "…"
	}
	return s
}
