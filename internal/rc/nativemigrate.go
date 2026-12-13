package rc

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/audit"
	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/harnessdetect"
	"github.com/vulnesis/belai/internal/nativeconv"
	"github.com/vulnesis/belai/internal/nativeport"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// Migration (native_adopt "migrate"): a stopped native session is read, turned
// into another harness's format under a new id, and continued there in the same
// directory. Dispatch.harness names the target, belai included; migrate_mode is
// "history" (the messages are carried over) or "summary" (a fresh session whose
// first prompt is a hand-over). The source is only read.

// featureNativeMigrate is advertised beside native_adopt.
const featureNativeMigrate = "native_migrate"

const targetBelai = "belai"

// handoffExcerpt is how much of a session the summary role reads, in bytes.
const handoffExcerpt = 100 << 10

// belaiGoesOn is the first prompt of a history migrated to belai without one:
// a belai session starts with a prompt.
const belaiGoesOn = "Say in a few lines where this work stands, then wait for my next message."

// migrateTarget checks the target before anything is read: its store format
// ("" for belai), or why it is refused.
func migrateTarget(fd *nodev1.Dispatch, source, model string) (format, why string) {
	target := fd.GetHarness()
	if target == source {
		return "", "that session is already in this harness; continue it instead"
	}
	if target == targetBelai {
		return "", ""
	}
	if why := checkHarness(HarnessStart{ID: target, Mode: fd.GetHarnessMode(), Keys: fd.GetHarnessKeys()}, model, harnessdetect.Default); why != "" {
		return "", why
	}
	if fd.GetOptions()["migrate_mode"] == "summary" {
		return "", "" // any harness that starts with a prompt will do
	}
	h, ok := harness.ByID(target)
	d, _ := harnessdetect.Default.Get(target)
	if !ok || h.Launch == nil || h.Launch.Transcript == nil || !nativeconv.Writable(h.Launch.Transcript.Dialect) || !d.Resume {
		return "", "belai cannot write this harness's sessions; use a summary handoff instead"
	}
	return h.Launch.Transcript.Dialect, ""
}

// migrateNative applies one migration. r.Cwd is the source's directory,
// already checked against the offered ones, and the source is not running.
func (d *Daemon) migrateNative(ctx context.Context, fd *nodev1.Dispatch, r sessionsync.Dispatch, e nativeEntry, grant *factorylink.Grant) (sid, why string, failed bool) {
	source, target, mode := e.pb.GetHarness(), fd.GetHarness(), fd.GetOptions()["migrate_mode"]
	format, why := migrateTarget(fd, source, r.Model)
	if why != "" {
		return "", why, false
	}
	// The adoption's own options are not the new session's: it refuses them.
	for _, k := range nativeAdoptKeys {
		delete(r.Options, k)
	}
	home := d.nativeRoots().Home
	opts := nativeport.Options{SQLite: sqlite3Bin()}
	p, conv, why := readNativeSession(ctx, e, source, opts)
	if why != "" {
		return "", why, false
	}
	from := source
	if h, ok := harness.ByID(source); ok {
		from = h.Name
	}
	if r.Title == "" {
		r.Title = CleanTitle(conv.Title)
	}
	start := func(resume string) (string, string) {
		// Reading and summarising take time: the host may have been stopped since.
		if c := d.factoryControl(); c.Stopped {
			return "", factorylink.StoppedReason(c)
		}
		if d.draining.Load() {
			return "", restartingReason
		}
		if target == targetBelai {
			r.Resume = resume
			return d.startGrant(r, grant)
		}
		return d.startHarness(r, HarnessStart{ID: target, Mode: fd.GetHarnessMode(), Resume: resume, Keys: fd.GetHarnessKeys()}, grant)
	}
	couldNot := func(why string) bool {
		return strings.HasPrefix(why, "could not start Belai") || strings.HasPrefix(why, "could not mint")
	}
	fact := func(outcome string, data map[string]string) {
		data["dispatch"], data["action"], data["kind"], data["from"], data["decision"] = "native_adopt", "migrate", sanitize.Ident(target, 64), source, mode
		data["digest"] = strings.Join(p.Sums(), " ")
		audit.Emit(audit.Fact{Kind: audit.HostDispatch, ActorKind: audit.ActorWeb, Actor: source, Outcome: outcome, Data: data})
	}

	if mode == "summary" {
		summary := ""
		if d.o.Summarise != nil {
			summary = d.o.Summarise(ctx, conv.Excerpt(handoffExcerpt))
		}
		by := "model"
		if summary == "" {
			by = "excerpt"
		}
		r.Prompt = conv.Handoff(from, summary, r.Prompt)
		fact("summarised", map[string]string{"status": by})
		sid, why = start("")
		return sid, why, couldNot(why)
	}

	msgs, dropped, err := conv.History(from)
	if err != nil {
		return "", sanitize.Line(err.Error(), 200), false
	}
	n := nativeconv.New{Title: conv.Title, Cwd: r.Cwd, Messages: msgs, Now: time.Now()}
	var id string
	var undo func(context.Context) error
	if target == targetBelai {
		if strings.TrimSpace(r.Prompt) == "" {
			r.Prompt = belaiGoesOn
		}
		id, undo, err = d.placeBelai(n)
	} else {
		id, undo, err = n.Place(ctx, format, home, opts)
	}
	if err != nil {
		return "", "could not write the session: " + sanitize.Line(err.Error(), 200), true
	}
	fact("converted", map[string]string{"count": strconv.Itoa(len(msgs)), "reason": strconv.Itoa(dropped) + " tool results left out to fit"})
	if sid, why = start(id); why != "" {
		if err := undo(context.WithoutCancel(ctx)); err != nil {
			d.logf("migrate: the copy %s in %s could not be removed: %v", id, target, err)
			why += "; the converted copy is still in " + target
		}
	}
	return sid, why, couldNot(why)
}

// readNativeSession exports the source session with its harness's dialect
// and reads it as a conversation. It returns the reason it could not.
func readNativeSession(ctx context.Context, e nativeEntry, source string, opts nativeport.Options) (nativeport.Payload, nativeconv.Conversation, string) {
	dialect, err := nativeport.For(string(e.format))
	if err != nil {
		return nativeport.Payload{}, nativeconv.Conversation{}, "belai does not convert this harness's sessions"
	}
	p, err := dialect.Export(ctx, nativeport.Source{Harness: source, NativeID: e.pb.GetNativeId(), Path: e.path, Cwd: e.pb.GetCwd(), Title: e.pb.GetTitle()}, opts)
	if err != nil {
		return nativeport.Payload{}, nativeconv.Conversation{}, "could not read the session: " + sanitize.Line(err.Error(), 200)
	}
	conv, err := nativeconv.Read(p)
	if err != nil {
		return nativeport.Payload{}, nativeconv.Conversation{}, sanitize.Line(err.Error(), 200)
	}
	return p, conv, ""
}

// placeBelai writes the session into belai's own store.
func (d *Daemon) placeBelai(n nativeconv.New) (string, func(context.Context) error, error) {
	store, err := d.sessionStore()
	if err != nil {
		return "", nil, err
	}
	key, err := session.KeyFor(n.Cwd)
	if err != nil {
		return "", nil, err
	}
	id, err := session.NewID()
	if err != nil {
		return "", nil, err
	}
	entries, err := n.Belai()
	if err != nil {
		return "", nil, err
	}
	if err := store.Import(key, id, entries); err != nil {
		return "", nil, err
	}
	return id, func(context.Context) error { return store.Remove(key, id) }, nil
}
