package rc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vulnesis/belai/internal/a2a"
	"github.com/vulnesis/belai/internal/audit"
	"github.com/vulnesis/belai/internal/avatar"
	"github.com/vulnesis/belai/internal/budget"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/factorylink"
	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/fleet"
	"github.com/vulnesis/belai/internal/libitem"
	"github.com/vulnesis/belai/internal/modes"
	"github.com/vulnesis/belai/internal/nativelive"
	"github.com/vulnesis/belai/internal/proc"
	"github.com/vulnesis/belai/internal/repomemory"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sanitize"
	"github.com/vulnesis/belai/internal/schedule"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionctl"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/teleport/changes"
)

// DefaultMax is how many sessions a daemon runs at once unless told otherwise.
const DefaultMax = 3

// DefaultIdle is how long a started session waits for a follow-up prompt
// before it ends on its own.
const DefaultIdle = 30 * time.Minute

// Options configure the daemon.
type Options struct { // nosec VNX-1043 -- options bag: every flag and dependency of belai rc, set by name by the CLI and tests
	// Exe is the belai binary each session runs as `belai rc-session`.
	Exe    string
	Client *sessionsync.Client
	// Factory, when set, is the Keleustes server the daemon serves instead of
	// the website (factory.go); Client is then unused and may be nil.
	Factory Factory
	HostID  string
	Host    sessionsync.Host
	Dirs    []Dir
	Max     int
	// MaxWorkers, when set, is the fleet worker cap for workers this daemon
	// starts and reports, in place of agents.max_workers (belai rc --max).
	MaxWorkers int
	// ReservedWorkers, when set, is how many of the worker cap only a
	// Software Factory dispatch may fill, in place of
	// agents.factory_reserved_workers (belai rc --factory-reserved-workers).
	ReservedWorkers *int
	Idle            time.Duration
	URL             string
	// Out receives one line per event (stderr, or the log when detached).
	Out     io.Writer
	LogPath string

	HeartbeatEvery time.Duration // 15s
	PollWait       time.Duration // 25s
	// Start replaces the child spawn in tests.
	Start func(c Child) (pid int, wait func() error, err error)
	// Inventory reads the host's worker profiles, crews and live workers
	// (LocalInventory unless a test replaces it).
	Inventory func() Inventory
	// Knowledge reads the knowledge catalogue for the offered directories
	// (localKnowledge unless a test replaces it).
	Knowledge func([]Dir) []sessionsync.RCKnowledge
	// Models says which providers this host can run a web session on
	// (LocalModels unless a test replaces it); a start request that names a
	// provider outside it is refused.
	Models func() *sessionsync.RCModels
	// StartWorkers runs `belai agent start` for a worker or crew request
	// (runAgentStart unless a test replaces it). It returns the command's
	// report, or an error whose text is the refusal reason.
	StartWorkers func(w WorkerStart) (string, error)
	// PauseWorker asks a live worker of this host to pause or resume
	// (setWorkerPaused unless a test replaces it). The error text is the
	// refusal reason.
	PauseWorker func(id string, pause bool) error
	// SteerWorker leaves a checked forge coordinator answer for a live worker
	// of this host (steerWorker unless a test replaces it). The error text is
	// the refusal reason.
	SteerWorker func(spec fleet.CoordSpec) error
	// CrewControl applies a website change to a crew run on this host (the
	// host's registry unless a test replaces it). It returns a report, or an
	// error whose text is the refusal reason.
	CrewControl func(c *sessionsync.RCCrewControl) (string, error)
	// Fleet opens this host's worker registry for a Keleustes budget_update
	// (fleet.OpenRegistry unless a test replaces it).
	Fleet func() (*fleet.Registry, error)
	// PlanLimits reads the provider plan windows the host status reports to
	// Keleustes (localPlanLimits unless a test replaces it).
	PlanLimits func() []budget.PlanLimit
	// IndexProject brings the project knowledge index of root, a directory this
	// daemon offers, up to date: it runs `belai agent knowledge -index -json` in
	// root (runProjectIndex unless a test replaces it), which classifies every
	// new chunk. It returns a short clause, or the reason it could not.
	IndexProject func(ctx context.Context, exe, root string) (string, error)
	// InitDraft drafts an instruction file for dir, a directory this daemon
	// offers, with one call of this host's model (Keleustes init_draft job).
	// Nothing is written. nil refuses the job.
	InitDraft func(ctx context.Context, dir, provider, model string, grant *factorylink.Grant) (InitDraft, string, error)
	// ReviewJob runs the rubric code review (docs/review.md) a Keleustes review
	// job asks for, in j.Dir, a directory this daemon offers, with the job's
	// grant as the review turn's provider keys. It never posts the review. It
	// returns the result, or a refusal reason. nil refuses the job.
	ReviewJob func(ctx context.Context, j ReviewJob, grant *factorylink.Grant) (*nodev1.ReviewResult, string, error)
	// ForgeSpool is the fleet registry directory whose <worker>.forge spools
	// the daemon files with the forge coordinator (the host's registry unless a
	// test replaces it); ForgeRelayEvery is how often it looks (5s).
	ForgeSpool      string
	ForgeRelayEvery time.Duration

	// Schedules is the host's stored schedules (internal/schedule). nil means
	// this daemon fires none and syncs none.
	Schedules *schedule.Store
	// ScheduleRemote is the website half of schedule sync (the sync client
	// unless a test replaces it).
	ScheduleRemote schedule.Remote
	// RedeemLogin exchanges the device code of an approved sign-in request for
	// the login and stores it (attention.go). nil means the daemon cannot store
	// one and tells the log what to run instead.
	RedeemLogin func(ctx context.Context, deviceCode string) error
	// CredentialExpiry says when the current login stops working, when it has
	// an expiry (a Bearer token login). nil, or false, means it never asks for
	// a new one. CredentialWarn is how long before the expiry it asks (30m) and
	// CredentialEvery how often it looks (1m).
	CredentialExpiry func() (time.Time, bool)
	CredentialWarn   time.Duration
	CredentialEvery  time.Duration
	// PolicyStops reads this host's workers that stopped recently on a config
	// fault (policy.go; the fleet registry unless a test replaces it). The
	// heartbeat asks the owner once per refused model.
	PolicyStops func() []PolicyStop

	// ScheduleEvery is how often stored schedules are checked and synced
	// (30s).
	ScheduleEvery time.Duration
	// Now is the scheduler's clock (time.Now unless a test replaces it).
	Now func() time.Time
	// Busy reports whether a worker of the profile is already live in the
	// directory's repository (the fleet registry unless a test replaces it).
	Busy func(profile, dir string) bool
	// RemotePrompts reports whether the website may send this host text for a
	// model to read: the user's own sync.remote_prompts (an avatar request needs
	// it; a profile install does not, being the user's own action). It reads the
	// global settings and fails closed unless a test replaces it.
	RemotePrompts func() bool
	// TeleportPush is this host's push policy for a teleport (config.TeleportPush*:
	// the user's teleport.push, read from the global settings each time); nil is ask.
	TeleportPush func() string
	// TeleportGit builds the git runners a teleport_code request reads and pushes
	// with; nil is the hardened default (changes.Hardened). Tests replace it.
	TeleportGit changes.Runners
	// TeleportIn continues a session of the account on this host for a
	// teleport_in request (teleportin.go): the whole of `belai -teleport` up to
	// the point a terminal would open, in dir, an offered directory. nil means
	// this host does not take the request and does not advertise the feature.
	TeleportIn func(ctx context.Context, dir, session string, push bool, progress func(string)) (TeleportedIn, error)
	// Distill writes the hand-over of a replay's changes with this host's model
	// (the teleport_distill role). nil, or a model that gives nothing usable, is the
	// harness's file list.
	Distill func(ctx context.Context, files []rolemanager.TeleportFile, skipped []string, patch string) rolemanager.Distilled
	// Summarise writes the hand-over of another harness's session from an
	// excerpt of it, with this host's model (the session_handoff role). nil or ""
	// hands over the excerpt itself.
	Summarise func(ctx context.Context, excerpt string) string
	// GH runs one `gh` invocation for a Keleustes github job (runGH unless a
	// test replaces it). The arguments are already checked (checkGHArgs).
	GH func(ctx context.Context, args []string, stdin string) (GHResult, error)
	// GHAuthenticated reports whether gh is signed in on this host
	// (factorylink.GHAuthenticated unless a test replaces it).
	GHAuthenticated func(ctx context.Context) bool
	// ForgeSignedIn reports whether the host's cli (gh, glab, tea) is signed
	// in to host, for a forge_push job (factorylink.ForgeSignedIn unless a test
	// replaces it): the same logins the advert lists.
	ForgeSignedIn func(ctx context.Context, cli, host string) bool
	// ModelJob runs one Keleustes model job: a single non-interactive call
	// of this host's provider plumbing for task, with grant's keys (nil for
	// none) feeding that call's provider resolution only. It returns the
	// output JSON, or a refusal reason (harness text), or an error. nil refuses
	// every model job.
	ModelJob func(ctx context.Context, task string, payload json.RawMessage, grant *factorylink.Grant) (json.RawMessage, string, error)
	// AdmitText runs a piece of remote text a model will read (a Keleustes
	// dispatch's answer note, a one-off worker's prompt) through this host's
	// security classifier and posture for cwd, as a prompt is admitted. It
	// returns the cleaned text, or an error when the text is refused or
	// cannot be checked. nil refuses every such text.
	AdmitText func(ctx context.Context, cwd, subject, text string) (string, error)
	// Sessions is the session store a Keleustes teleport job reads the
	// origin session from (session.NewStore unless a test replaces it).
	Sessions *session.Store
	// DrawAvatar draws a customised Pix with this host's main model for an
	// "avatar" request. It returns the SVG, or the reason it could not (harness
	// text). nil means this daemon has no model to draw with and refuses.
	DrawAvatar func(ctx context.Context, r avatar.Request) ([]byte, string)
	// Index indexes the documents of a freshly installed profile: it runs
	// `belai agent knowledge -index NAME` from a trusted directory this daemon
	// offers (runKnowledgeIndex unless a test replaces it). It returns a short
	// clause for the acknowledgement, or the reason it could not.
	Index func(ctx context.Context, exe, dir, profile string) (string, error)
	// SyncProfiles reports whether the host keeps the website's agent and crew
	// library current by itself: the user's own sync.profiles, read from the
	// global settings each check and failing closed unless a test replaces it.
	SyncProfiles func() bool
	// SyncItem reports whether the host keeps the website's library of one kind of
	// item (skill, prompt, ...) current by itself and takes backup and install
	// requests for it: the user's own sync.<kinds>, read from the global settings
	// each time and failing closed unless a test replaces it.
	SyncItem func(kind libitem.Kind) bool
	// LibraryRemote is the server half of that sync (the sync client unless a
	// test replaces it).
	LibraryRemote LibraryRemote
	// LibrarySyncEvery is how often profiles, crews and items are checked (30s).
	LibrarySyncEvery time.Duration

	// Controls lets web sessions change their own controls (--web-controls,
	// internal/sessionctl); GuardrailsOff also lets them turn guardrails off
	// (--web-allow-guardrails-off). Both reach a session as fixed argv.
	Controls      bool
	GuardrailsOff bool
	// ProjectSettings advertises each offered directory's project preferences
	// and takes "project_prefs" requests (--web-project-settings).
	ProjectSettings bool
	// Shell lets web sessions run a shell line on this host (--web-shell); it
	// reaches a session as fixed argv.
	Shell bool
	// Prefs reads the offered directories' preferences (localPrefs unless a
	// test replaces it).
	Prefs func([]Dir) map[string]DirPrefs
	// Workspace prepares the directory a start request that names a branch or
	// a workspace runs in (prepareWorkspace unless a test replaces it).
	Workspace Workspacer

	// NoClone turns the clone capability off for this daemon (belai rc
	// -no-clone), whatever agents.clone says.
	NoClone bool
	// CloneEnabled reports whether the user's agents.clone is on (the global
	// settings, read at each advertisement, failing closed unless a test
	// replaces it).
	CloneEnabled func() bool
	// Clone clones or reuses a repository a worker or crew request names and
	// returns its checkout, trusted for the directory (cloneRepo unless a test
	// replaces it). The error text is the refusal reason.
	Clone Cloner

	// HostManage, when set, runs Keleustes host management beside the factory
	// link (hostmgmt.go). Manage and ManageShell are --keleustes-manage and
	// --keleustes-shell, recorded in rc.json; nothing else changes them.
	HostManage HostManager
	// HarnessDetect runs third-party harness detection in factory mode
	// (harnesses.md); off in tests, which must not probe real binaries.
	HarnessDetect bool
	// NativeSessions lists the host's native harness sessions for Keleustes
	// and takes native adoption dispatches (factorynative.go); off in tests,
	// which must not read the real home. NativeRoots overrides the home and
	// /proc it reads.
	NativeSessions bool
	NativeRoots    nativelive.Roots
	Manage         string
	ManageShell    bool
	// ManageUpdates is whether Keleustes may update programs here.
	ManageUpdates bool
}

// WorkerStart is one validated worker or crew start.
type WorkerStart struct {
	Exe, Cwd string
	// Profile or Crew; exactly one is set.
	Profile, Crew string
	// Provider and Model are the request's model for these workers; empty
	// means the host's own default (belai agent start -provider -model).
	Provider, Model string
	// MaxWorkers overrides agents.max_workers for this start when set.
	MaxWorkers int
	// ReservedWorkers overrides agents.factory_reserved_workers for this
	// start when set (belai agent start -factory-reserved-workers).
	ReservedWorkers *int
	// Drain makes the workers exit once nothing is left to claim, whatever
	// cron schedule their profile carries (a stored schedule fires them).
	Drain bool
	// Stay keeps the workers waiting for work instead of exiting once nothing
	// is left to claim (belai agent start -stay); StayIdleMax bounds that wait
	// (-stay-idle-max), zero meaning the default. Stay is ignored with Drain.
	Stay        bool
	StayIdleMax time.Duration
	// Fill starts only the replicas a crew lacks in the directory.
	Fill bool
	// Controls and GuardrailsOff are the daemon's own --web-controls and
	// --web-allow-guardrails-off, passed on so the workers take session controls.
	Controls, GuardrailsOff bool
	// Trigger is the request's cleaned trigger as compact JSON; "" when the
	// request carried none.
	Trigger string
	// AskOff is the request's ask: false (belai agent start -ask-off): a call
	// that would ask is allowed instead of blocking the item.
	AskOff bool
	// Budget is the request's cleaned worker budget as compact JSON; "" when
	// it carried none. It travels in the environment like Trigger.
	Budget string
	// MemberModels starts crew members on their own model: member profile to
	// "provider/model", each checked (checkMemberModels).
	MemberModels map[string]string
	// Grant is a Keleustes vault grant for a worker start (WP-F), passed to
	// `belai agent start` on an inherited pipe and from it to each worker.
	Grant *factorylink.Grant
	// Adhoc, in place of Profile, is a one-off worker with no stored profile
	// (Keleustes Dispatch.adhoc), already checked and its prompt admitted.
	Adhoc *sessionsync.AdhocSpec
}

// Child is one session to start.
type Child struct {
	Exe, Cwd, Dispatch, SessionID, Mode, Prompt, LogPath string
	// Dirs are the extra workspace directories (/add-dir), each already
	// checked against the directories the host offers.
	Dirs []string
	// Provider, Model and Effort are the request's override; empty means the
	// host's own default (or its routing table).
	Provider, Model, Effort string
	// Profile is the agent profile a web session is engaged with (agent mode
	// only); empty runs the default agent.
	Profile string
	// GitSync is the request's switch for the git sync before turns; nil
	// leaves it to git.sync in the host's settings.
	GitSync *bool
	// Ask is the request's switch for permission asks; nil leaves the host's
	// ask_permission default. Never set for a pix-assistant session.
	Ask  *bool
	Idle time.Duration
	// Controls and GuardrailsOff are the daemon's own flags, passed on.
	Controls, GuardrailsOff bool
	// Shell is the daemon's --web-shell, passed on.
	Shell bool
	// Trigger is the request's cleaned trigger as compact JSON; "" when the
	// request carried none.
	Trigger string
	// Options are a Keleustes dispatch's session settings (tests, commits),
	// passed as -factory-option and applied within the session's gates.
	Options map[string]string
	// Resume is a session of this host (same project) the new session
	// continues, and Fork the entry it continues from; both checked by the
	// daemon (checkResume) and again by the child. AnswersPath is the 0600
	// file holding the session's admitted answers (-answers), or "".
	Resume, Fork, AnswersPath string
	// AttachmentsPath is the 0600 file holding the first prompt's admitted
	// attachments (-attachments, row 53), or "".
	AttachmentsPath string
	// Title is a Keleustes dispatch's session name, passed in TitleEnv.
	Title string
	// Grant is a Keleustes vault grant for this session alone, or nil. It
	// reaches the child on an inherited pipe (startChild), never in argv or the
	// environment; its String shows no value.
	Grant *factorylink.Grant
}

// Daemon is a running `belai rc`.
type Daemon struct { // nosec VNX-1043 -- daemon runtime: sessions, slots, locks and link state the daemon's goroutines share
	o Options

	mu       sync.Mutex
	sessions map[string]*child
	online   bool
	lastErr  string
	catalog  string            // Inventory.catalogueHash of the last advertisement
	schedErr map[string]string // per sync step, the last failure logged ("" when it works)
	started  time.Time
	wg       sync.WaitGroup
	// worktreesChanged says a start used a worktree since the last
	// advertisement, so the next heartbeat advertises the directories again.
	worktreesChanged bool
	// avatarSlot holds one token while an avatar is being drawn.
	avatarSlot chan struct{}
	// codeSlot holds a token for each teleport_code request being answered.
	codeSlot chan struct{}
	// inSlot holds a token for each teleport_in request being answered.
	inSlot chan struct{}
	// libsync is the automatic sync's memory of what it has settled (autosync.go).
	libsync *libSyncState
	// scanSlot holds a token while a library scan runs; importMu serialises the
	// library imports a website selection fans out (scan.go).
	scanSlot chan struct{}
	importMu sync.Mutex
	// jobSlot holds a token for each Keleustes job running (factoryjobs.go).
	jobSlot chan struct{}
	// control is the Keleustes factory's control state as the link last said.
	control factorylink.Control
	// draining is set while a host rc_restart or component_relaunch drains
	// (hostmgmt.go).
	draining atomic.Bool
	// inHand counts the Keleustes dispatches and jobs being worked on or
	// reported, and scheduled starts under way. A dispatch or job is counted
	// before it checks draining, so a drain either sees it or turns it away.
	inHand atomic.Int32
	// readvert asks the Keleustes link to advertise again (a reindex changed
	// the knowledge catalogue); see readvertCh.
	readvert chan struct{}
	// dirsMu guards o.Dirs, which a clone request extends while the daemon
	// runs (offerDir); every reader takes a snapshot through dirs().
	dirsMu sync.RWMutex
	// cloneSlot holds a token while a clone request is adopting, cloning or
	// preparing a worktree; advertisedClone is the canClone of the last
	// advertisement (under mu).
	cloneSlot       chan struct{}
	advertisedClone bool
	// adopt picks the checkout and the directory for a clone request
	// (adopt.go); tests replace its engine options.
	adopt *adopter
	// requests are the host requests made and not yet settled (attention.go),
	// by the website's id, under mu.
	requests map[string]*hostRequest
	// factoryAsks are attention requests filed with Keleustes, by id.
	factoryAsks map[string]*factoryAsk
	// policyAsked holds the subjects of the policy requests already made
	// (policy.go), under mu.
	policyAsked map[string]bool
	// native is the native session list (factorynative.go), made on first
	// use under mu.
	native *nativeIndex
}

type child struct {
	RunningSession
}

// New validates options and builds a daemon.
func New(o Options) (*Daemon, error) {
	if (o.Client == nil && o.Factory == nil) || o.HostID == "" {
		return nil, errors.New("rc: a sync client (or a Keleustes server) and a host id are required")
	}
	if o.Max <= 0 {
		o.Max = DefaultMax
	}
	if o.Idle <= 0 {
		o.Idle = DefaultIdle
	}
	if o.HeartbeatEvery <= 0 {
		o.HeartbeatEvery = 15 * time.Second
	}
	if o.PollWait <= 0 {
		o.PollWait = 25 * time.Second
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.CredentialWarn <= 0 {
		o.CredentialWarn = DefaultCredentialWarn
	}
	if o.CredentialEvery <= 0 {
		o.CredentialEvery = DefaultCredentialEvery
	}
	if o.Start == nil {
		o.Start = startChild
	}
	if o.GH == nil {
		o.GH = runGH
	}
	if o.GHAuthenticated == nil {
		o.GHAuthenticated = factorylink.GHAuthenticated
	}
	if o.ForgeSignedIn == nil {
		o.ForgeSignedIn = factorylink.ForgeSignedIn
	}
	if o.Inventory == nil {
		o.Inventory = LocalInventory
	}
	if o.Models == nil {
		o.Models = LocalModels
	}
	if o.Knowledge == nil {
		o.Knowledge = localKnowledge
	}
	if o.Workspace == nil {
		o.Workspace = prepareWorkspace
	}
	// The closures below read the offered directories when they run, so a
	// directory a clone request adds is covered too; d is set before New returns.
	var d *Daemon
	{
		// The knowledge catalogue covers the offered directories, which only
		// the daemon knows.
		read, cat := o.Inventory, o.Knowledge
		o.Inventory = func() Inventory {
			inv := read()
			inv.Knowledge = cat(d.dirs())
			return inv
		}
	}
	if o.ProjectSettings {
		if o.Prefs == nil {
			o.Prefs = localPrefs
		}
		read, prefs := o.Inventory, o.Prefs
		o.Inventory = func() Inventory {
			inv := read()
			inv.Prefs = prefs(d.dirs())
			return inv
		}
	}
	if o.MaxWorkers > 0 {
		read := o.Inventory
		o.Inventory = func() Inventory {
			inv := read()
			inv.MaxWorkers = o.MaxWorkers
			return inv
		}
	}
	if o.ReservedWorkers != nil {
		read, n := o.Inventory, max(*o.ReservedWorkers, 0)
		o.Inventory = func() Inventory {
			inv := read()
			inv.ReservedWorkers = n
			return inv
		}
	}
	if o.PauseWorker == nil {
		o.PauseWorker = setWorkerPaused
	}
	if o.Fleet == nil {
		o.Fleet = func() (*fleet.Registry, error) { return fleet.OpenRegistry(nil) }
	}
	if o.PlanLimits == nil {
		o.PlanLimits = localPlanLimits
	}
	if o.IndexProject == nil {
		o.IndexProject = runProjectIndex
	}
	if o.PolicyStops == nil {
		o.PolicyStops = localPolicyStops
	}
	if o.CrewControl == nil {
		controls := o.Controls
		o.CrewControl = func(c *sessionsync.RCCrewControl) (string, error) {
			reg, err := fleet.OpenRegistry(nil)
			if err != nil {
				return "", err
			}
			return applyCrewControl(crewControlEnv{Registry: reg, Controls: controls, Dirs: d.dirs(),
				CheckDir: fleet.CheckScopeDir, Grace: 45 * time.Second}, c)
		}
	}
	if o.SteerWorker == nil {
		o.SteerWorker = steerWorker
	}
	if o.ForgeRelayEvery <= 0 {
		o.ForgeRelayEvery = DefaultForgeRelayEvery
	}
	if o.StartWorkers == nil {
		o.StartWorkers = runAgentStart
	}
	if o.ScheduleEvery <= 0 {
		o.ScheduleEvery = DefaultScheduleEvery
	}
	if o.ScheduleRemote == nil && o.Client != nil {
		o.ScheduleRemote = o.Client
	}
	if o.Busy == nil {
		o.Busy = localBusy
	}
	if o.RemotePrompts == nil {
		o.RemotePrompts = remotePromptsOn
	}
	if o.Index == nil {
		o.Index = runKnowledgeIndex
	}
	if o.SyncProfiles == nil {
		o.SyncProfiles = syncProfilesOn
	}
	if o.SyncItem == nil {
		o.SyncItem = syncItemOn
	}
	if o.LibraryRemote == nil && o.Client != nil {
		o.LibraryRemote = o.Client
	}
	if o.LibrarySyncEvery <= 0 {
		o.LibrarySyncEvery = DefaultLibrarySyncEvery
	}
	if o.CloneEnabled == nil {
		o.CloneEnabled = cloneSettingOn
	}
	if o.Clone == nil {
		o.Clone = cloneRepo
	}
	d = &Daemon{o: o, sessions: map[string]*child{}, started: time.Now(), avatarSlot: make(chan struct{}, 1), jobSlot: make(chan struct{}, maxFactoryJobs),
		codeSlot: make(chan struct{}, 2), inSlot: make(chan struct{}, 2), scanSlot: make(chan struct{}, 1), cloneSlot: make(chan struct{}, 1),
		libsync: &libSyncState{records: map[string]syncRecord{}}}
	d.adopt = newAdopter(o.Clone)
	return d, nil
}

// dirs is a snapshot of the offered directories. offerDir never changes a
// slice it has handed out, so the snapshot stays valid without the lock.
func (d *Daemon) dirs() []Dir {
	d.dirsMu.RLock()
	defer d.dirsMu.RUnlock()
	return d.o.Dirs
}

// offerDir adds a directory to the offer (a clone request's checkout) and has
// the next heartbeat advertise it, so the website sees its remote. It reports
// whether the directory was new.
func (d *Daemon) offerDir(dir Dir) bool {
	d.dirsMu.Lock()
	for _, x := range d.o.Dirs {
		if x.Path == dir.Path {
			d.dirsMu.Unlock()
			return false
		}
	}
	d.o.Dirs = append(slices.Clip(d.o.Dirs), dir)
	d.dirsMu.Unlock()
	d.mu.Lock()
	d.worktreesChanged = true
	d.mu.Unlock()
	return true
}

func (d *Daemon) logf(format string, args ...any) {
	fmt.Fprintf(d.o.Out, "%s %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

// Run serves until ctx ends, then stops every session it started and tells
// the website the host is offline.
func (d *Daemon) Run(ctx context.Context) error {
	if r, live := ReadRecord(); live && r.PID != os.Getpid() {
		return fmt.Errorf("belai rc is already running (pid %d); stop it with `belai rc --stop`", r.PID)
	}
	d.writeRecord()
	defer removeRecord(os.Getpid())
	if d.o.Factory != nil {
		return d.runFactory(ctx)
	}

	// The daemon's own audit stream: the host's remote-control sessions and
	// the requests it served (docs/audit.md). Best effort.
	if dir, err := config.GlobalDir(); err == nil {
		defer sessionsync.StartAudit(context.Background(), d.o.Client, d.o.HostID, d.o.Host, dir).Close(5 * time.Second)
		// The shared memory (repo notes, fleet lessons) replicates while the
		// daemon runs, so a Pix Sandbox's memory survives the machine
		// (docs/a2a.md#repo-memory). The A2A blackout does not stop it.
		sessionsync.NewMemoryReplicator(d.o.Client, d.o.HostID, repomemory.Root(dir)).Start(ctx)
	}

	// The third-party agents on this host: detected now and every ten
	// minutes, and advertised again when the list changes.
	go d.watchHarnesses(ctx, func() {
		d.mu.Lock()
		d.worktreesChanged = true
		d.mu.Unlock()
	})
	inv := d.o.Inventory()
	d.register(ctx, inv)
	audit.Emit(audit.Fact{Kind: audit.HostRCOnline, ActorKind: audit.ActorHarness,
		Data: map[string]string{"version": d.o.Host.BelaiVersion}})
	d.logf("remote control on · %d director%s offered · up to %d sessions", len(d.dirs()), plural(len(d.dirs()), "y", "ies"), d.o.Max)
	if d.o.MaxWorkers > 0 {
		d.logf("up to %d fleet workers (overrides agents.max_workers)", d.o.MaxWorkers)
	}
	if n := config.ReservedUnder(inv.ReservedWorkers, inv.MaxWorkers); n > 0 {
		d.logf("%d of %d fleet worker slots reserved for the Software Factory", n, inv.MaxWorkers)
	}
	d.logf("start sessions at %s", d.o.URL)

	// In the wait group shutdown waits on: the heartbeat rewrites rc.json, and
	// one still running after Run returned wrote a record into the next
	// daemon's BELAI_HOME (TestRelayFilesWithKeleustes, CI run 45363758380).
	d.wg.Add(2)
	go func() { defer d.wg.Done(); d.heartbeat(ctx) }()
	go func() { defer d.wg.Done(); d.watchCredential(ctx) }()
	// Workers run in their own sessions, so an ended one is adopted by the
	// nearest subreaper; without this that is PID 1, which in a container may
	// never reap and so fills the process table.
	go proc.ReapOrphans(ctx, 10*time.Second, d.logf)
	if d.o.Schedules != nil {
		d.wg.Add(1)
		go d.scheduler(ctx)
	}
	d.wg.Add(1)
	go d.librarySync(ctx)
	d.wg.Add(1)
	go d.forgeRelay(ctx)
	d.poll(ctx)

	d.shutdown()
	return nil
}

// register advertises the host and its worker catalogue, retrying until it
// succeeds or ctx ends.
func (d *Daemon) register(ctx context.Context, inv Inventory) {
	h := d.o.Host
	// PixAssistant is not reported: it was the retired Pix chat drawer's flag
	// and the website no longer needs it to offer this host to Pix Call (see
	// sessionsync.RCInfo.PixAssistant).
	h.RC = &sessionsync.RCInfo{MaxSessions: d.o.Max, MaxWorkers: inv.MaxWorkers, ReservedWorkers: config.ReservedUnder(inv.ReservedWorkers, inv.MaxWorkers),
		Profiles: inv.Profiles, Crews: inv.Crews, Agents: inv.Agents, Items: inv.Items, Commands: inv.Commands, Models: inv.Models, Knowledge: inv.Knowledge,
		Controls: d.o.Controls, GuardrailsOff: d.o.Controls && d.o.GuardrailsOff, ProjectSettings: d.o.ProjectSettings,
		Features: []string{sessionsync.FeatureWorktree, sessionsync.FeatureCheckout,
			sessionsync.FeatureActions, sessionsync.FeatureSignal, sessionsync.FeatureShellStop,
			sessionsync.FeatureResume, sessionsync.FeatureFork, sessionsync.FeatureTitle, sessionsync.FeatureAdhoc,
			sessionsync.FeatureAttachments, sessionsync.FeatureHarness, sessionsync.FeatureScreen},
		Harnesses: webHarnesses()}
	if d.o.TeleportIn != nil {
		h.RC.Features = append(h.RC.Features, sessionsync.FeatureTeleportIn)
	}
	canClone := d.canClone()
	h.RC.CanClone = canClone
	if d.o.Controls {
		for _, c := range sessionctl.Controls {
			h.RC.ControlCatalogue = append(h.RC.ControlCatalogue, sessionsync.RCControl{
				ID: c.ID, Command: c.Command, Usage: c.Usage, Keys: c.Keys, Values: c.Values, Kind: c.Kind,
			})
		}
	}
	if h.RC.Commands == nil {
		h.RC.Commands = []sessionsync.RCCommand{}
	}
	if h.RC.Items == nil {
		h.RC.Items = []sessionsync.RCItem{}
	}
	if h.RC.Profiles == nil {
		h.RC.Profiles = []sessionsync.RCProfile{}
	}
	if h.RC.Crews == nil {
		h.RC.Crews = []sessionsync.RCCrew{}
	}
	d.mu.Lock()
	d.catalog = inv.catalogueHash()
	d.worktreesChanged = false
	d.advertisedClone = canClone
	d.mu.Unlock()
	for _, dir := range d.dirs() {
		rd := dirGit(sessionsync.RCDir{Path: dir.Path, Name: dir.Name, Source: dir.Source})
		rd.Worktrees = dirWorktrees(ctx, dir.Path)
		if p, ok := inv.Prefs[dir.Path]; ok {
			rd.Prefs, rd.Effective = p.Prefs, p.Effective
		}
		h.RC.Dirs = append(h.RC.Dirs, rd)
	}
	backoff := time.Second
	for {
		err := d.o.Client.PutHost(ctx, d.o.HostID, h)
		d.setOnline(err)
		if err == nil || ctx.Err() != nil {
			return
		}
		d.logf("register: %v (retrying in %s)", err, backoff)
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = min(2*backoff, time.Minute)
	}
}

func (d *Daemon) heartbeat(ctx context.Context) {
	t := time.NewTicker(d.o.HeartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		inv := d.o.Inventory()
		canClone := d.canClone()
		d.mu.Lock()
		changed := inv.catalogueHash() != d.catalog || d.worktreesChanged || canClone != d.advertisedClone
		d.mu.Unlock()
		if changed {
			// A profile or crew was added, edited or removed, or a start used a
			// worktree: advertise again.
			d.register(ctx, inv)
		}
		hb, err := d.o.Client.RCHeartbeatState(ctx, d.o.HostID, d.running(), inv.Workers, inv.Runs)
		if err == nil && len(hb.Attention) > 0 {
			d.settleRequests(ctx, hb.Attention)
		}
		if err == nil {
			d.askPolicyStops(ctx)
		}
		if err == nil && hb.A2ABlackout != nil {
			// The organisation's A2A blackout, for every relay on this host.
			if dir, derr := a2a.DefaultDir(); derr == nil {
				_, _ = a2a.SetBlackout(dir, *hb.A2ABlackout, time.Now())
			}
		}
		if errors.Is(err, sessionsync.ErrNotFound) {
			// The server lost the host (or never had it): advertise again.
			d.register(ctx, inv)
			err = nil
		}
		if err != nil && ctx.Err() == nil {
			d.logf("heartbeat: %v", err)
		}
		d.setOnline(err)
		d.writeRecord()
	}
}

func (d *Daemon) poll(ctx context.Context) {
	var backoff time.Duration
	for ctx.Err() == nil {
		reqs, err := d.o.Client.Dispatches(ctx, d.o.HostID, d.o.PollWait)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			backoff = min(max(2*backoff, 2*time.Second), time.Minute)
			d.logf("poll: %v (retrying in %s)", err, backoff)
			if !sleepCtx(ctx, backoff) {
				return
			}
			continue
		}
		backoff = 0
		for _, r := range reqs {
			d.handle(ctx, r)
		}
	}
}

// handle applies one request. Every field is untrusted.
func (d *Daemon) handle(ctx context.Context, r sessionsync.Dispatch) { // nosec VNX-1048 -- dispatch-kind switch: one case per website request kind, each delegating to its own handler
	// Every request is acknowledged through here, so the audit log holds each
	// one with its kind and outcome. The kind is reduced to a known word: the
	// request is the website's, and only the word the host recognised is kept.
	ack := func(ctx context.Context, id, status, sid, reason string) {
		kind := "unknown"
		switch r.Kind {
		case "start", "stop", "worker", "crew", "pause", "resume", "profile_backup", "profile_install", "crew_backup", "crew_install", "avatar",
			"item_backup", "item_install", "provider_keys_install", "provider_keys_remove", "mcp_secrets_install", "mcp_secrets_remove", "library_sync", "library_scan", "library_import",
			"project_prefs", "teleport_backup", "teleport_code", "teleport_in", "steer", "crew_control":
			kind = r.Kind
		}
		audit.Emit(audit.Fact{Kind: audit.HostDispatch, ActorKind: audit.ActorWeb,
			Data: map[string]string{"dispatch": kind, "status": status}})
		d.ack(ctx, id, status, sid, reason)
	}
	// Fields of one kind are refused on another, whoever sent the request.
	if why := checkWebHarness(r); why != "" {
		d.logf("refused %s: %s", sanitizeName(r.Kind), why)
		ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
		return
	}
	if why := checkStartExtras(r); why != "" {
		d.logf("refused %s: %s", sanitizeName(r.Kind), why)
		ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
		return
	}
	switch r.Kind {
	case "start":
		var sid, reason string
		if r.Harness != "" {
			sid, reason = d.startWebHarness(r)
		} else {
			sid, reason = d.start(r)
		}
		if reason != "" {
			d.logf("refused session in %s: %s", r.Cwd, reason)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", reason)
			return
		}
		ack(ctx, r.ID, sessionsync.DispatchStarted, sid, "")
	case "stop":
		if d.stop(r.SessionID) {
			d.logf("stopping session %s", short(r.SessionID))
			ack(ctx, r.ID, sessionsync.DispatchStopped, r.SessionID, "")
			return
		}
		ack(ctx, r.ID, sessionsync.DispatchRefused, "", "that session is not running under belai rc on this host")
	case "worker", "crew":
		if r.Clone != nil && (r.Cwd == "" || d.canClone()) {
			// The request names its repository: the host adopts a checkout of
			// it (r.Cwd is only a hint) and picks the directory for the
			// designated branch, cloning when it has none (adopt.go). That can
			// take minutes: it runs beside the poll loop, one at a time, and the
			// request is answered when it is done. A host that does not clone
			// runs a request with a cwd there, as before.
			d.wg.Add(1)
			go func() {
				defer d.wg.Done()
				d.cloneThenStart(ctx, r, ack)
			}()
			return
		}
		report, reason := d.startWorkers(r)
		if reason != "" {
			d.logf("refused %s %s%s in %s: %s", r.Kind, r.Profile, r.Crew, r.Cwd, reason)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", reason)
			return
		}
		d.logf("started %s %s%s in %s", r.Kind, r.Profile, r.Crew, r.Cwd)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "pause", "resume":
		if !fleet.ValidID(r.Worker) {
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", "that is not a worker id")
			return
		}
		if err := d.o.PauseWorker(r.Worker, r.Kind == "pause"); err != nil {
			d.logf("refused %s %s: %v", r.Kind, r.Worker, err)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", clip(err.Error()))
			return
		}
		d.logf("%s %s", r.Kind, r.Worker)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", r.Worker+" "+r.Kind+"d")
	case "crew_control":
		report, err := d.o.CrewControl(r.Control)
		if err != nil {
			d.logf("refused crew_control: %v", err)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", clip(err.Error()))
			return
		}
		d.logf("crew_control: %s", report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", clip(report))
	case "steer":
		// The forge coordinator's answer to a request a worker filed: checked
		// field by field here and again by the worker, which takes it only for
		// the item it holds and a request it filed.
		spec := fleet.CoordSpec{Worker: r.Worker, Item: r.Item, Request: r.Request, Event: r.Event, PR: r.PR, PRURL: r.PRURL, Until: r.Until, Reason: r.Reason}
		if err := spec.Validate(); err != nil {
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", clip(err.Error()))
			return
		}
		if err := d.o.SteerWorker(spec); err != nil {
			d.logf("refused steer %s: %v", r.Worker, err)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", clip(err.Error()))
			return
		}
		d.logf("steer %s: coordinator %s (request %s)", r.Worker, spec.Event, spec.Request)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", r.Worker+" told "+spec.Event)
	case "avatar":
		// Answered in the background, so a slow model never holds the queue.
		d.startAvatar(ctx, r, ack)
	case "profile_backup", "profile_install":
		var report, why string
		if r.Kind == "profile_backup" {
			report, why = d.backupProfile(ctx, r)
		} else {
			report, why = d.installProfile(ctx, r)
		}
		if why != "" {
			d.logf("refused %s %s%s: %s", r.Kind, short(r.Library), sanitizeName(r.Profile), why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("%s: %s", r.Kind, report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "crew_backup", "crew_install":
		var report, why string
		if r.Kind == "crew_backup" {
			report, why = d.backupCrew(ctx, r)
		} else {
			report, why = d.installCrew(ctx, r)
		}
		if why != "" {
			d.logf("refused %s %s%s: %s", r.Kind, short(r.Library), sanitizeName(r.Crew), why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("%s: %s", r.Kind, report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "teleport_backup":
		// Backs up the session's profile, the crews that list it and their
		// members, so the host that continues the session can install them.
		report, why := d.backupForTeleport(ctx, r)
		if why != "" {
			d.logf("refused teleport_backup %s: %s", sanitizeName(strings.Join(r.Profiles, ",")), why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("teleport_backup: %s", report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "teleport_code":
		// Answered in the background, so a model's hand-over never holds the queue.
		d.startTeleportCode(ctx, r, ack)
	case "teleport_in":
		// Answered in the background: the origin host may take minutes.
		d.startTeleportIn(ctx, r, ack)
	case "item_backup", "item_install":
		var report, why string
		if r.Kind == "item_backup" {
			report, why = d.backupItem(ctx, r)
		} else {
			report, why = d.installItem(ctx, r)
		}
		if why != "" {
			d.logf("refused %s %s %s: %s", r.Kind, sanitizeName(r.ItemKind), sanitizeName(r.Name), why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("%s: %s", r.Kind, report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "library_scan":
		// Answered in the background: a scan walks directories for up to 25 seconds.
		d.startLibraryScan(ctx, r, ack)
	case "library_import":
		// Answered in the background, one import at a time.
		d.startLibraryImport(ctx, r, ack)
	case "library_sync":
		// Counts go in the acknowledgement; no item name or document does.
		report, why := d.librarySyncNow(ctx)
		if why != "" {
			d.logf("refused library_sync: %s", why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("library_sync: %s", report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "provider_keys_install":
		// Slugs go in the log and the acknowledgement; a key never does.
		report, why := d.installProviderKeys(ctx, r)
		if why != "" {
			d.logf("refused provider_keys_install: %s", why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("provider_keys_install: %s", report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "provider_keys_remove":
		// Slugs only, as for an install; nothing is fetched.
		report, why := d.removeProviderKeys(r)
		if why != "" {
			d.logf("refused provider_keys_remove: %s", why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("provider_keys_remove: %s", report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "mcp_secrets_install":
		// Key names go in the log and the acknowledgement; a secret never does.
		report, why := d.installMCPSecrets(ctx, r)
		if why != "" {
			d.logf("refused mcp_secrets_install: %s", why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("mcp_secrets_install: %s", report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "mcp_secrets_remove":
		// Names only; nothing is fetched.
		report, why := d.removeMCPSecrets(r)
		if why != "" {
			d.logf("refused mcp_secrets_remove: %s", why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("mcp_secrets_remove: %s", report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
	case "project_prefs":
		// Key names and counts go in the log and the acknowledgement; values
		// are fixed words, booleans and numbers checked by the host.
		report, why := d.setProjectPrefs(r)
		if why != "" {
			d.logf("refused project_prefs in %s: %s", r.Cwd, why)
			ack(ctx, r.ID, sessionsync.DispatchRefused, "", why)
			return
		}
		d.logf("project_prefs: %s", report)
		ack(ctx, r.ID, sessionsync.DispatchStarted, "", report)
		// Advertise the new values now rather than at the next heartbeat.
		d.register(ctx, d.o.Inventory())
	default:
		ack(ctx, r.ID, sessionsync.DispatchRefused, "", "this Belai does not understand that request; update Belai on the host")
	}
}

// sanitizeName reduces a profile name from a request to a short identifier for
// the log.
func sanitizeName(s string) string { return sanitize.Ident(s, 64) }

func (d *Daemon) ack(ctx context.Context, id, status, sid, reason string) {
	if err := d.o.Client.AckDispatch(ctx, id, status, sid, reason); err != nil && ctx.Err() == nil {
		d.logf("ack %s: %v", short(id), err)
	}
}

// start validates a start request and spawns its session. It returns the
// new session id, or the reason it refused.
func (d *Daemon) start(r sessionsync.Dispatch) (string, string) { return d.startGrant(r, nil) }

// admitStartInputs admits a start request's answers (Keleustes notes, note
// by note) and its first prompt's attachments (row 53, as a local `@` one
// is). It returns the reason it refused, if any. A pix-assistant session
// takes neither.
func (d *Daemon) admitStartInputs(r sessionsync.Dispatch, cwd string, pix bool) (answers []byte, atts []run.Attachment, why string) {
	if r.Answers != "" {
		if pix {
			return nil, nil, "a pix-assistant session takes no answers"
		}
		actx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		b, why := d.checkAnswers(actx, cwd, r.Answers)
		cancel()
		if why != "" {
			return nil, nil, why
		}
		answers = b
	}
	if len(r.Attachments) > 0 {
		if pix {
			return nil, nil, "a pix-assistant session takes no attachments"
		}
		actx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		a, err := AdmitAttachments(actx, r.Attachments, d.admitIn(cwd))
		cancel()
		if err != nil {
			auditAttachments("", "attachments_refused", r.Attachments, err.Error())
			return nil, nil, "an attachment was refused: " + clip(err.Error())
		}
		atts = a
	}
	return answers, atts, ""
}

// fetchStartRefs reads a website start's attachments from the website, or
// says why they are refused.
func (d *Daemon) fetchStartRefs(r sessionsync.Dispatch, pix bool) ([]sessionsync.RemoteAttachment, string) {
	switch {
	case pix:
		return nil, "a pix-assistant session takes no attachments"
	case d.o.Client == nil:
		return nil, "this host cannot fetch attachments"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	raw, err := FetchAttachmentRefs(ctx, d.o.Client, d.o.HostID, r.Refs)
	if err != nil {
		return nil, "an attachment was refused: " + clip(err.Error())
	}
	return raw, ""
}

// startWorkspace moves a session that names a branch or a workspace into a
// worktree of cwd's repository (workspace.go). It returns the directory the
// session runs in, or the reason it could not.
func (d *Daemon) startWorkspace(cwd string, r sessionsync.Dispatch) (dir, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), workspaceTimeout)
	dir, err := d.o.Workspace(ctx, cwd, r.Branch, r.Workspace)
	cancel()
	if err != nil {
		return "", clip(err.Error())
	}
	if dir != cwd {
		d.mu.Lock()
		d.worktreesChanged = true
		d.mu.Unlock()
	}
	return dir, ""
}

// startGrant is start with a Keleustes vault grant for the session (nil for
// none), handed to the child on its own pipe.
func (d *Daemon) startGrant(r sessionsync.Dispatch, grant *factorylink.Grant) (string, string) {
	return d.startIn(r, grant, "")
}

// startIn is startGrant for a session that runs in dir, a directory the
// harness itself made inside the repository of the offered directory r.Cwd
// (a teleport's worktree, teleportin.go). "" runs in r.Cwd. The request is
// never the source of dir.
func (d *Daemon) startIn(r sessionsync.Dispatch, grant *factorylink.Grant, dir string) (string, string) {
	cwd, ok := Allowed(d.dirs(), r.Cwd)
	if !ok {
		return "", "this host does not offer that directory"
	}
	if dir != "" {
		cwd = dir
	}
	pix := IsPixMode(r.Mode)
	switch r.Mode {
	case "", "agent", "plan", "goal", "code", string(modes.ModePixAssistant):
	default:
		return "", "unknown mode " + fmt.Sprintf("%q", r.Mode)
	}
	dirs, ok := AllowedExtra(d.dirs(), cwd, r.Dirs)
	if !ok {
		return "", "this host does not offer one of those directories"
	}
	prompt := sessionsync.CleanPrompt(r.Prompt)
	if prompt == "" {
		return "", "the prompt was empty after cleaning"
	}
	if why := checkGrantOverride(r.Provider, r.Model, r.Effort, d.o.Models, grant); why != "" {
		return "", why
	}
	if why := d.checkAgentProfile(r.Profile, r.Mode); why != "" {
		return "", why
	}
	// Keleustes-only fields (factorysession.go): a resume names a session this
	// host holds for cwd's project, and answers are admitted note by note.
	if why := d.checkResume(r, cwd); why != "" {
		return "", why
	}
	// A website start names its attachments by hash: fetch and check the
	// bytes, which then take the admission a Keleustes attachment takes.
	if len(r.Refs) > 0 && len(r.Attachments) == 0 {
		raw, why := d.fetchStartRefs(r, pix)
		if why != "" {
			return "", why
		}
		r.Attachments = raw
	}
	answers, atts, why := d.admitStartInputs(r, cwd, pix)
	if why != "" {
		return "", why
	}
	options := gateIgnored(r.Options, cwd, r.ID)
	d.mu.Lock()
	if len(d.sessions) >= d.o.Max {
		n := len(d.sessions)
		d.mu.Unlock()
		return "", fmt.Sprintf("this host is already running %d of %d sessions", n, d.o.Max)
	}
	d.mu.Unlock()
	// A branch or a workspace moves the session into a worktree of the
	// directory's repository (workspace.go). A pix-assistant session reads
	// the directory as offered and ignores both.
	if !pix && (r.Branch != "" || r.Workspace != "") {
		dir, why := d.startWorkspace(cwd, r)
		if why != "" {
			return "", why
		}
		cwd = dir
	}

	sid, err := session.NewID()
	if err != nil {
		return "", "could not mint a session id"
	}
	c := Child{
		Exe: d.o.Exe, Cwd: cwd, Dirs: dirs, Dispatch: r.ID, SessionID: sid, Mode: r.Mode, Prompt: prompt,
		Provider: r.Provider, Model: r.Model, Effort: r.Effort, Profile: r.Profile, GitSync: r.GitSync,
		Ask: r.Ask, Idle: d.o.Idle, LogPath: d.sessionLog(sid),
		Controls: d.o.Controls, GuardrailsOff: d.o.Controls && d.o.GuardrailsOff,
		Shell: d.o.Shell, Trigger: encodeTrigger(r.Trigger),
		Options: options,
		Grant:   grant,
		Resume:  r.Resume, Fork: r.Fork,
		Title: r.Title,
	}
	if answers != nil {
		c.AnswersPath = d.answersPath(sid)
		if err := writeAnswers(c.AnswersPath, answers); err != nil {
			return "", "could not start Belai: the answers could not be written"
		}
		audit.Emit(audit.Fact{Kind: audit.HostDispatch, ActorKind: audit.ActorWeb, SessionID: sid, Outcome: "answers",
			Data: map[string]string{"dispatch": "session", "status": "answers", "digest": answersDigest(answers)}})
	}
	if atts != nil {
		c.AttachmentsPath = d.attachmentsPath(sid)
		if err := WriteAttachmentsFile(c.AttachmentsPath, atts); err != nil {
			if c.AnswersPath != "" {
				_ = os.Remove(c.AnswersPath)
			}
			return "", "could not start Belai: the attachments could not be written"
		}
		auditAttachments(sid, "attachments", r.Attachments, "")
	}
	if pix {
		// An advisory session: the persona by its built-in name, git sync
		// off, a short idle, and none of the host's web opt-ins (controls,
		// guardrails off, shell lines) or the request's ask switch, whatever
		// the request or the host says.
		c.Profile, _ = PixPersonaName(r.Profile)
		off := false
		c.GitSync, c.Idle = &off, PixIdle
		c.Controls, c.GuardrailsOff, c.Shell, c.Ask = false, false, false, nil
		c.Grant = nil
	}
	pid, wait, err := d.o.Start(c)
	if err != nil {
		if c.AnswersPath != "" {
			_ = os.Remove(c.AnswersPath)
		}
		if c.AttachmentsPath != "" {
			_ = os.Remove(c.AttachmentsPath)
		}
		return "", "could not start Belai: " + err.Error()
	}
	d.mu.Lock()
	d.sessions[sid] = &child{RunningSession{ID: sid, Dispatch: r.ID, Cwd: cwd, PID: pid, Started: time.Now()}}
	d.mu.Unlock()
	d.writeRecord()
	d.logf("started session %s in %s (pid %d)", short(sid), cwd, pid)
	if r.Resume != "" {
		auditResume(r, sid)
	}

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		err := wait()
		if c.AnswersPath != "" {
			_ = os.Remove(c.AnswersPath)
		}
		if c.AttachmentsPath != "" {
			_ = os.Remove(c.AttachmentsPath)
		}
		d.mu.Lock()
		delete(d.sessions, sid)
		d.mu.Unlock()
		d.writeRecord()
		if err != nil {
			d.logf("session %s ended: %v (log: %s)", short(sid), err, c.LogPath)
		} else {
			d.logf("session %s ended", short(sid))
		}
	}()
	return sid, ""
}

func (d *Daemon) stop(sid string) bool {
	d.mu.Lock()
	c, ok := d.sessions[strings.ToLower(sid)]
	d.mu.Unlock()
	if !ok {
		return false
	}
	_ = proc.Terminate(c.PID)
	return true
}

// shutdown stops every session and marks the host offline.
func (d *Daemon) shutdown() {
	d.mu.Lock()
	var pids []int
	for _, c := range d.sessions {
		pids = append(pids, c.PID)
	}
	d.mu.Unlock()
	if len(pids) > 0 {
		d.logf("stopping %d session%s", len(pids), plural(len(pids), "", "s"))
	}
	for _, pid := range pids {
		_ = proc.Terminate(pid)
	}
	done := make(chan struct{})
	go func() { d.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		for _, pid := range pids {
			_ = proc.Kill(pid)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if d.o.Client != nil {
		if err := d.o.Client.RCOffline(ctx, d.o.HostID); err != nil {
			d.logf("offline: %v", err)
		}
	}
	audit.Emit(audit.Fact{Kind: audit.HostRCOffline, ActorKind: audit.ActorHarness,
		Data: map[string]string{"reason": "stopped"}})
	d.logf("remote control off")
}

func (d *Daemon) running() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sessions)
}

func (d *Daemon) setOnline(err error) {
	d.mu.Lock()
	d.online = err == nil
	d.lastErr = ""
	if err != nil {
		d.lastErr = err.Error()
	}
	d.mu.Unlock()
}

func (d *Daemon) writeRecord() {
	d.mu.Lock()
	r := Record{
		PID: os.Getpid(), Started: d.started, Beat: time.Now(), HostID: d.o.HostID, URL: d.o.URL,
		Max: d.o.Max, Dirs: d.dirs(), LogPath: d.o.LogPath, Online: d.online, Error: d.lastErr,
		Manage: d.o.Manage, ManageShell: d.o.ManageShell, ManageUpdates: d.o.ManageUpdates,
	}
	for _, c := range d.sessions {
		r.Sessions = append(r.Sessions, c.RunningSession)
	}
	d.mu.Unlock()
	sort.Slice(r.Sessions, func(i, j int) bool { return r.Sessions[i].Started.Before(r.Sessions[j].Started) })
	_ = writeRecord(r)
}

func (d *Daemon) sessionLog(sid string) string {
	dir, err := StateDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "sessions", sid+".log")
}

// childArgs is the fixed argv of one `belai rc-session`. The prompt is not in
// it (it goes over stdin), and every value is one the daemon already checked.
func childArgs(c Child) []string {
	args := []string{"rc-session", "-dispatch", c.Dispatch, "-session-id", c.SessionID, "-idle", c.Idle.String()}
	if c.Mode != "" {
		args = append(args, "-mode", c.Mode)
	}
	for _, f := range [][2]string{{"-provider", c.Provider}, {"-model", c.Model}, {"-effort", c.Effort}} {
		if f[1] != "" {
			args = append(args, f[0], f[1])
		}
	}
	if c.Profile != "" {
		args = append(args, "-profile", c.Profile)
	}
	for _, dir := range c.Dirs {
		args = append(args, "-add-dir", dir)
	}
	if c.GitSync != nil {
		args = append(args, "-git-sync", map[bool]string{true: "on", false: "off"}[*c.GitSync])
	}
	if c.Ask != nil {
		args = append(args, "-ask", map[bool]string{true: "on", false: "off"}[*c.Ask])
	}
	if c.Controls {
		args = append(args, "-controls")
		if c.GuardrailsOff {
			args = append(args, "-allow-guardrails-off")
		}
	}
	if c.Shell {
		args = append(args, "-shell")
	}
	keys := make([]string, 0, len(c.Options))
	for k := range c.Options {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-factory-option", k+"="+c.Options[k])
	}
	if c.Resume != "" {
		args = append(args, "-resume", c.Resume)
		if c.Fork != "" {
			args = append(args, "-fork", c.Fork)
		}
	}
	if c.AnswersPath != "" {
		args = append(args, "-answers", c.AnswersPath)
	}
	if c.AttachmentsPath != "" {
		args = append(args, "-attachments", c.AttachmentsPath)
	}
	return args
}

// startChild runs `belai rc-session` in the session's directory, in its own
// process group so a stop reaches its tools too. The prompt goes over stdin,
// never argv, so it stays out of the process list.
func startChild(c Child) (int, func() error, error) {
	cmd := exec.Command(c.Exe, childArgs(c)...) // nosec GOSEC-G204 -- re-executes this belai binary with a fixed subcommand argv
	cmd.Dir = c.Cwd
	cmd.Env = withTitle(TriggerEnv(withoutGrantFD(os.Environ()), c.Trigger), c.Title)
	cmd.Stdin = strings.NewReader(c.Prompt)
	// A vault grant goes over its own pipe: the child reads it from the
	// descriptor GrantFDEnv names (a number, not a secret) and the parent
	// writes it once and closes its end. It is never in argv, the
	// environment or a file.
	var grantR, grantW *os.File
	if c.Grant != nil {
		r, w, err := os.Pipe()
		if err != nil {
			return 0, nil, err
		}
		grantR, grantW = r, w
		cmd.ExtraFiles = []*os.File{grantR}
		cmd.Env = append(cmd.Env, factorylink.GrantFDEnv+"=3")
	}
	var logFile *os.File
	if c.LogPath != "" {
		if err := os.MkdirAll(filepath.Dir(c.LogPath), 0o700); err == nil {
			if f, err := os.OpenFile(c.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				logFile = f
				cmd.Stdout, cmd.Stderr = f, f
			}
		}
	}
	proc.SetProcessGroup(cmd)
	// exec.Command, not CommandContext: the session outlives the dispatch and
	// a stop signals its group through proc.Terminate/Kill. Start refuses a
	// non-nil Cancel on a command CommandContext did not make.
	cmd.Cancel = nil
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		if grantR != nil {
			_ = grantR.Close()
			_ = grantW.Close()
		}
		return 0, nil, err
	}
	if grantR != nil {
		_ = grantR.Close()
		// Encoded now, before the caller drops the grant; written in the
		// background so a child slow to read never holds the daemon.
		go writeGrant(grantW, c.Grant.Encode())
	}
	return cmd.Process.Pid, func() error {
		err := cmd.Wait()
		if logFile != nil {
			_ = logFile.Close()
		}
		return err
	}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// writeGrant writes an encoded grant to the child's pipe and closes it. The
// bytes are cleared once written, so the daemon keeps no copy.
func writeGrant(w *os.File, b []byte) {
	_, _ = w.Write(b)
	clear(b)
	_ = w.Close()
}

// withoutGrantFD drops any GrantFDEnv the daemon inherited, so a child is
// only ever pointed at a descriptor this daemon opened for it.
func withoutGrantFD(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, factorylink.GrantFDEnv+"=") {
			out = append(out, kv)
		}
	}
	return out
}
