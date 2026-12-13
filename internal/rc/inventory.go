package rc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/agentprofile"
	"github.com/vulnesis/belai/internal/commandlib"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/fleet"
	"github.com/vulnesis/belai/internal/libitem"
	"github.com/vulnesis/belai/internal/libstore"
	"github.com/vulnesis/belai/internal/profiles"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// Inventory is what the daemon tells the website about this host's fleet:
// the worker profiles and crews it can start, its worker cap, and the
// workers running now. Harness facts only; no prompt or profile text.
type Inventory struct { // nosec VNX-1043 -- data shape: the fleet inventory the daemon advertises, one field per advertised list
	MaxWorkers int
	// ReservedWorkers is agents.factory_reserved_workers as set; the daemon
	// clamps it under MaxWorkers when it advertises it.
	ReservedWorkers int
	Profiles        []sessionsync.RCProfile
	Crews           []sessionsync.RCCrew
	// Agents are the agent profiles a web session may be started with.
	Agents  []sessionsync.RCAgent
	Workers []sessionsync.RCWorker
	// Runs are the host's crew runs: live ones, then those that ended in
	// the last RecentWorkers.
	Runs []sessionsync.RCCrewRun
	// Items are the library items this host holds, for the kinds whose sync
	// switch is on: kind, name and hash, never a document.
	Items []sessionsync.RCItem
	// Commands are the custom slash commands in the global commands directory, for
	// the web's command picker: name, description and argument hint, never a
	// template. Empty while sync.commands is off.
	Commands []sessionsync.RCCommand
	// Models is what a web-started session can run on (models.go).
	Models *sessionsync.RCModels
	// Knowledge is the catalogue of this host's knowledge indexes: document
	// facts only (knowledge.go).
	Knowledge []sessionsync.RCKnowledge
	// Plugins are the installed plugins: names and commits only
	// (factorylibrary.go localPlugins), for the Keleustes advert.
	Plugins []InvPlugin
	// Prefs are the offered directories' project preferences, by path, read
	// only with --web-project-settings (prefs.go).
	Prefs map[string]DirPrefs
}

// Caps on what one host reports; the server applies the same caps.
const (
	maxInvProfiles = 64
	maxInvCrews    = 64
	maxInvWorkers  = 64
)

// catalogueHash identifies the profiles, crews and cap, so the daemon
// re-advertises only when they change.
func (i Inventory) catalogueHash() string {
	b, _ := json.Marshal(struct {
		M int
		R int
		P []sessionsync.RCProfile
		C []sessionsync.RCCrew
		A []sessionsync.RCAgent
		I []sessionsync.RCItem
		X []sessionsync.RCCommand
		D *sessionsync.RCModels
		K []sessionsync.RCKnowledge
		G []InvPlugin
		F map[string]DirPrefs
	}{i.MaxWorkers, config.ReservedUnder(i.ReservedWorkers, i.MaxWorkers), i.Profiles, i.Crews, i.Agents, i.Items, i.Commands, i.Models, i.Knowledge, i.Plugins, i.Prefs})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// LocalInventory reads this machine's worker profiles, crews and fleet
// registry. A part it cannot read is left empty rather than failing.
func LocalInventory() Inventory {
	var inv Inventory
	// The hash of a profile or crew travels only while sync.profiles is on, as an item's does.
	hashes := false
	var held map[string]libHashEntry
	if s, err := config.LoadGlobal(); err == nil {
		inv.MaxWorkers = s.MaxWorkers()
		inv.ReservedWorkers = s.FactoryReservedWorkersSetting()
		hashes = s.SyncProfilesEnabled()
		if hashes {
			held = readLibraryHashes()
		}
	} else {
		inv.MaxWorkers = config.DefaultMaxWorkers
	}
	if ps, err := agentprofile.List(); err == nil {
		for _, p := range ps {
			if p.Mode != agentprofile.ModeWorker || p.Kanban == nil || len(inv.Profiles) >= maxInvProfiles {
				continue
			}
			sum := profileSummary(p)
			// Tested first: with sync.profiles off nothing is rendered or hashed.
			if hashes {
				if md, ok := profileDocument(p); ok {
					sum.SHA256 = hashFor(held, p.ID, hashOf(md))
				}
			}
			inv.Profiles = append(inv.Profiles, sum)
		}
	}
	sort.Slice(inv.Profiles, func(a, b int) bool { return inv.Profiles[a].Name < inv.Profiles[b].Name })
	for _, c := range agentprofile.ListCrews() {
		if len(inv.Crews) >= maxInvCrews {
			break
		}
		rc := sessionsync.RCCrew{ID: c.ID, Name: c.Name, Description: c.Description, Builtin: c.Builtin, Members: []sessionsync.RCMember{}}
		for _, m := range c.Members {
			rc.Members = append(rc.Members, sessionsync.RCMember{Profile: m.Profile, Replicas: m.Count()})
		}
		if hashes {
			if js, ok := crewDocument(c); ok {
				rc.SHA256 = hashOf(js)
			}
		}
		inv.Crews = append(inv.Crews, rc)
	}
	inv.Agents = SessionAgents()
	inv.Items = localInventoryItems()
	inv.Commands = localInventoryCommands()
	inv.Plugins = localPlugins()
	inv.Models = LocalModels()
	inv.Workers = localWorkers()
	inv.Runs = localRuns()
	return inv
}

// localInventoryItems lists the library items this host holds for the kinds whose
// sync switch is on, at most sessionsync.MaxRCItems of them.
func localInventoryItems() []sessionsync.RCItem {
	s, err := config.LoadGlobal()
	if err != nil {
		return nil
	}
	var kinds []libitem.Kind
	for _, k := range libstore.Kinds() {
		if s.SyncItemEnabled(string(k)) {
			kinds = append(kinds, k)
		}
	}
	var out []sessionsync.RCItem
	for _, it := range localLibraryItems(kinds) {
		if len(out) >= sessionsync.MaxRCItems {
			break
		}
		out = append(out, sessionsync.RCItem{Kind: it.kind, Name: it.name, SHA256: it.hash()})
	}
	return out
}

// localInventoryCommands lists the custom slash commands the web may invoke on
// this host: the global commands directory, while sync.commands is on. The
// project layer is not advertised; a session in that project resolves it when
// the command is invoked.
func localInventoryCommands() []sessionsync.RCCommand {
	s, err := config.LoadGlobal()
	if err != nil || !s.SyncItemEnabled("command") {
		return nil
	}
	var out []sessionsync.RCCommand
	for _, c := range commandlib.LoadGlobal().Commands {
		if len(out) >= sessionsync.MaxRCCommands {
			break
		}
		out = append(out, sessionsync.RCCommand{Name: c.Name, Description: c.Description, ArgumentHint: c.ArgumentHint})
	}
	return out
}

// maxInvAgents bounds the agent profiles one host advertises.
const maxInvAgents = 64

// SessionAgents lists the agent profiles a web session can be started with:
// the flat profiles the TUI's picker offers (built-ins first, then the user's)
// and the single-mode agent definitions it does not already shadow. A worker,
// loop, monitor or scheduled definition runs on its own and is not a choice for
// a session someone talks to. Names only; the host checks the name again when
// the request arrives.
func SessionAgents() []sessionsync.RCAgent {
	look := map[string]string{}
	var defs []agentprofile.AgentProfile
	if ps, err := agentprofile.List(); err == nil {
		for _, p := range ps {
			look[p.Name] = p.DisplayName
			if p.Mode == agentprofile.ModeSingle || p.Mode == "" {
				defs = append(defs, p)
			}
		}
	}
	var out []sessionsync.RCAgent
	seen := map[string]bool{}
	add := func(name string, builtin bool) {
		if name == "" || seen[name] || len(out) >= maxInvAgents || !ValidAgentName(name) {
			return
		}
		seen[name] = true
		out = append(out, sessionsync.RCAgent{Name: name, Builtin: builtin, DisplayName: look[name]})
	}
	if flat, err := profiles.List(); err == nil {
		sort.Slice(flat, func(a, b int) bool {
			if flat[a].Builtin != flat[b].Builtin {
				return flat[a].Builtin
			}
			return flat[a].Name < flat[b].Name
		})
		for _, p := range flat {
			add(p.Name, p.Builtin)
		}
	}
	for _, p := range defs {
		add(p.Name, p.Builtin)
	}
	return out
}

// ValidAgentName reports whether name can be an agent profile name in a start
// request: it starts with a letter or digit, so it can never read as a flag.
func ValidAgentName(name string) bool { return workerName.MatchString(name) }

// RecentWorkers is how long a stopped or failed worker stays on the
// website after it ends, so its exit reason and last log lines can be read.
const RecentWorkers = 15 * time.Minute

func localWorkers() []sessionsync.RCWorker {
	reg, err := fleet.OpenRegistry(nil)
	if err != nil {
		return []sessionsync.RCWorker{}
	}
	all, err := reg.List()
	if err != nil {
		return []sessionsync.RCWorker{}
	}
	return reportWorkers(all, reg.LogDir(), time.Now())
}

// reportWorkers picks and shapes the workers a heartbeat carries: every live
// one, then those that ended within RecentWorkers, newest first, up to
// maxInvWorkers. Each gets the tail of its own log (read from logDir by id,
// never from a path in the record) within RCWorkerLogBudget overall.
func reportWorkers(all []fleet.Record, logDir string, now time.Time) []sessionsync.RCWorker {
	var live, ended []fleet.Record
	for _, r := range all {
		switch {
		case r.State.Live():
			live = append(live, r)
		case r.Stopped > 0 && now.Sub(time.UnixMilli(r.Stopped)) <= RecentWorkers:
			ended = append(ended, r)
		}
	}
	sort.SliceStable(ended, func(i, j int) bool { return ended[i].Stopped > ended[j].Stopped })
	out := []sessionsync.RCWorker{}
	budget := sessionsync.RCWorkerLogBudget
	for _, r := range append(live, ended...) {
		if len(out) >= maxInvWorkers {
			break
		}
		w := sessionsync.RCWorker{
			ID: r.ID, Profile: r.Profile, Crew: r.Crew, Run: r.Run, State: string(r.State),
			Item: r.Item, Project: r.Project, Session: r.Session, Started: r.Started,
			Beat: r.Beat, Stopped: r.Stopped, Reason: sessionsync.CleanLogLine(r.Reason),
			Done: r.Done, Failed: r.Failed, Branch: r.Branch,
			Tokens: r.Tokens, CostMicroUSD: r.CostMicroUSD, CostLive: r.CostLive,
		}
		if fleet.ValidID(r.ID) {
			for _, l := range logTail(filepath.Join(logDir, r.ID+".log"), sessionsync.RCWorkerLogLines) {
				if budget -= len(l); budget < 0 {
					break
				}
				w.Log = append(w.Log, l)
			}
		}
		out = append(out, w)
	}
	return out
}

func localRuns() []sessionsync.RCCrewRun {
	reg, err := fleet.OpenRegistry(nil)
	if err != nil {
		return []sessionsync.RCCrewRun{}
	}
	runs, err := reg.ListRuns()
	if err != nil {
		return []sessionsync.RCCrewRun{}
	}
	return reportRuns(runs, time.Now())
}

// reportRuns picks and shapes the crew runs a heartbeat carries: every live
// one, then those that ended within RecentWorkers, up to MaxRCRuns. Settings
// and state only; the reason is cleaned like a log line.
func reportRuns(runs []fleet.CrewRun, now time.Time) []sessionsync.RCCrewRun {
	out := []sessionsync.RCCrewRun{}
	for _, r := range runs {
		if len(out) >= sessionsync.MaxRCRuns {
			break
		}
		if !r.State.Live() && (r.Stopped == 0 || now.Sub(time.UnixMilli(r.Stopped)) > RecentWorkers) {
			continue
		}
		cr := sessionsync.RCCrewRun{
			ID: r.ID, Crew: r.Crew, State: string(r.State), Reason: sessionsync.CleanLogLine(r.Reason),
			Scope: []sessionsync.RCScopeDir{}, Members: []sessionsync.RCMember{},
			SwitchAfter: r.SwitchAfter, FinalRetrySecs: r.FinalRetrySecs, Effort: r.Effort, MaxWorkers: r.MaxWorkers,
			Stay: r.Stay, WebControls: r.WebControls, PoolPhase: r.PoolPhase, SleepUntil: r.SleepUntil,
			PoolEpoch: r.PoolEpoch, LastSuccess: r.LastSuccess, Restarts: r.Restarts,
			Started: r.Started, Stopped: r.Stopped, Beat: r.Beat, Seq: r.Seq, UpdatedBy: r.UpdatedBy,
		}
		for _, d := range r.Scope {
			cr.Scope = append(cr.Scope, sessionsync.RCScopeDir{Path: d.Path, Weight: d.Weight, Paused: d.Paused})
		}
		for _, m := range r.Members {
			cr.Members = append(cr.Members, sessionsync.RCMember{Profile: m.Profile, Replicas: m.Count()})
		}
		for _, t := range r.Pool {
			cr.Pool = append(cr.Pool, sessionsync.RCTarget{Provider: t.Provider, Model: t.Model})
		}
		out = append(out, cr)
	}
	return out
}

// logTailRead bounds how much of a log file is read for its tail.
const logTailRead = 32 << 10

// logTail returns the last n non-empty lines of the file at path, cleaned
// with sessionsync.CleanLogLine. A missing or unreadable file has none.
func logTail(path string, n int) []string {
	f, err := os.Open(path) // nosec GOSEC-G304 -- log files under the belai home dir
	if err != nil {
		return nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > logTailRead {
		if _, err := f.Seek(fi.Size()-logTailRead, io.SeekStart); err != nil {
			return nil
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, logTailRead))
	if err != nil {
		return nil
	}
	var lines []string
	for _, l := range strings.Split(string(data), "\n") {
		if l = sessionsync.CleanLogLine(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func profileSummary(p agentprofile.AgentProfile) sessionsync.RCProfile {
	k := p.Kanban
	lists := slices.Clone(k.Lists)
	if len(lists) == 0 {
		lists = []string{"backlog"}
	}
	out := sessionsync.RCProfile{
		Name: p.Name, Builtin: p.Builtin, Lists: lists, Labels: nonNil(k.Labels), AssignedOnly: k.AssignedOnly,
		OnSuccess: route(k.OnSuccess), OnFailure: route(k.OnFailure),
		HandoffTo: nonNil(k.HandoffTo), HandoffLabels: nonNil(k.HandoffLabels),
		MaxAttempts: k.MaxAttempts, Lease: p.LeaseDuration().String(),
		MaxContinuations: k.MaxContinuations, MaxIterations: p.MaxIterations,
		ID: p.ID, DisplayName: p.DisplayName, Palette: slices.Clone(p.Palette), AvatarID: p.AvatarID,
	}
	if b := p.Budget; b != nil {
		out.MaxWall, out.MaxPasses, out.MaxCostUSD = b.MaxWallPerItem, b.MaxPassesPerItem, b.MaxCostUSDPerItem
	}
	return out
}

func route(r agentprofile.Route) sessionsync.RCRoute {
	return sessionsync.RCRoute{List: r.List, Labels: nonNil(r.Labels), DropLabels: nonNil(r.DropLabels)}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return slices.Clone(s)
}
