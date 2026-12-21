package main

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/rc"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/teleport"
	"github.com/vulnesis/belai/internal/trustgate"
)

// registeredAPI is the backend for a teleport the rc daemon runs: the daemon
// has already registered this host with its remote-control advert, and a
// second registration without it would withdraw the advert.
type registeredAPI struct{ teleport.API }

func (registeredAPI) PutHost(context.Context, string, sessionsync.Host) error { return nil }

// lineWriter hands each line written to it to say.
type lineWriter struct{ say func(string) }

func (w lineWriter) Write(p []byte) (int, error) {
	for _, l := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if l = strings.TrimPrefix(l, "teleport: "); l != "" {
			w.say(l)
		}
	}
	return len(p), nil
}

var _ io.Writer = lineWriter{}

// rcTeleportIn is the rc daemon's teleport for a teleport_in request
// (internal/rc/teleportin.go, docs/teleport.md "Into a host from the web"):
// `belai -teleport` in dir up to the point the terminal UI would open. The
// backend is not told the outcome here; the daemon reports the session it
// starts. dir is a directory the daemon offers, and it must also be one the
// user trusted, because the teleport makes a worktree in its repository and a
// replay edits files there.
func rcTeleportIn(api teleport.API, hostID string) func(ctx context.Context, dir, ref string, push bool, progress func(string)) (rc.TeleportedIn, error) {
	return func(ctx context.Context, dir, ref string, push bool, progress func(string)) (rc.TeleportedIn, error) {
		if st, err := trustgate.Check(dir); err != nil || !st.Trusted {
			return rc.TeleportedIn{}, errors.New("that directory is not trusted on this host")
		}
		store, err := session.NewStore()
		if err != nil {
			return rc.TeleportedIn{}, err
		}
		// The user's agreement to a teleport branch is the request's, or their own
		// teleport.push setting here; the origin host still decides by its own.
		if settings, serr := config.LoadMerged(dir); serr == nil && settings.TeleportPushPolicy() == config.TeleportPushAllow {
			push = true
		}
		res, err := teleport.Run(ctx, teleport.Options{
			Ref: ref, Push: push, Workdir: dir,
			API: registeredAPI{api}, HostID: hostID, Store: store,
			Trust:    func(dir string) error { return trustgate.Grant(dir, nil) },
			Progress: progress,
			DeferAck: true,
		})
		if err != nil {
			return rc.TeleportedIn{}, err
		}
		if res.Replay != nil {
			out := runTeleportReplay(ctx, res.Replay, "", "", lineWriter{progress})
			res.Notices = append(res.Notices, out.Summary)
		}
		return rc.TeleportedIn{Dir: res.Workdir, SessionID: res.SessionID, Notices: res.Notices, Ack: res.Ack, Refuse: res.Refuse}, nil
	}
}
