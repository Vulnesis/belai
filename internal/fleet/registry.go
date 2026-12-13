// Package fleet runs Belai worker agents that take their work from the
// global kanban board (docs/fleet.md). A worker is its own `belai agent run`
// process: it claims an item under the board's lock, works it as a goal in an
// isolated git worktree, and releases it to the next list, for the next agent
// or a human. The registry lets the CLI and the TUI list, watch and stop the
// workers on this machine.
//
// The harness makes every claim and every release. Item text reaches the
// model only as a classified attachment; the notes the harness writes back
// are its own facts, never model text.
package fleet

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/kanban"
	"github.com/vulnesis/belai/internal/proc"
)

// State is a worker's lifecycle state.
type State string

// Worker states.
const (
	StateStarting State = "starting"
	StateIdle     State = "idle"
	StateWorking  State = "working"
	StateStopping State = "stopping"
	StateStopped  State = "stopped"
	StateFailed   State = "failed"
	// StatePaused is a worker that finished the card it held and claims
	// nothing until it is resumed. The process keeps running.
	StatePaused State = "paused"
)

// Live reports whether the state is one a running process holds.
func (s State) Live() bool {
	return s == StateStarting || s == StateIdle || s == StateWorking || s == StateStopping || s == StatePaused
}

// Record is one worker's entry in the registry: harness facts only.
type Record struct {
	ID          string `json:"id"`
	Profile     string `json:"profile"`
	ProfileHash string `json:"profile_hash,omitempty"`
	Crew        string `json:"crew,omitempty"`
	PID         int    `json:"pid"`
	Repo        string `json:"repo"`
	Project     string `json:"project,omitempty"`
	State       State  `json:"state"`
	// Item is the short id of the item held; Branch its branch.
	Item   string `json:"item,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Session is the transcript session of the current or last item.
	Session  string `json:"session,omitempty"`
	Done     int    `json:"done"`
	Failed   int    `json:"failed"`
	Tokens   int    `json:"tokens,omitempty"`
	Started  int64  `json:"started"`
	Beat     int64  `json:"heartbeat"`
	Stopped  int64  `json:"stopped,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Log      string `json:"log,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	// Run is the crew run this worker belongs to (crewrun.go).
	Run string `json:"run,omitempty"`
	// Provider, Model and Effort are what the next turn runs on: the start's,
	// or the control room's or a fallback's since.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	// PoolIndex is the pool target the worker is on; PoolExhausted is set
	// when every target failed since its last success, at PoolExhaustedAt in
	// the run's PoolEpoch. LastSuccess is its newest card finished without a
	// provider outage.
	PoolIndex       int   `json:"pool_index,omitempty"`
	PoolExhausted   bool  `json:"pool_exhausted,omitempty"`
	PoolExhaustedAt int64 `json:"pool_exhausted_at,omitempty"`
	PoolEpoch       int   `json:"pool_epoch,omitempty"`
	LastSuccess     int64 `json:"last_success,omitempty"`
	// Sleeping is a worker waiting out the crew's sleep before the final
	// retry.
	Sleeping bool `json:"sleeping,omitempty"`
	// Outages counts the items in a row the provider sent back unworked;
	// OutageUntil is when the worker claims again (unix ms).
	Outages     int   `json:"outages,omitempty"`
	OutageUntil int64 `json:"outage_until,omitempty"`
	// LastFault is the code of the last failure (faults.go), LastFaultAt when.
	LastFault   string `json:"last_fault,omitempty"`
	LastFaultAt int64  `json:"last_fault_at,omitempty"`
	// Draining is a worker asked to finish its card and leave.
	Draining bool `json:"draining,omitempty"`
	// TokensLive is the item in hand's token count so far.
	TokensLive int `json:"tokens_live,omitempty"`
	// CostMicroUSD is the estimated cost of every item's model calls, and
	// CostLive the item in hand's so far, in millionths of a dollar. Zero when
	// the model has no known price.
	CostMicroUSD int64 `json:"cost_micro_usd,omitempty"`
	CostLive     int64 `json:"cost_live,omitempty"`
}

// Registry is the directory of worker records.
type Registry struct {
	dir   string
	store *kanban.Store // releases a dead worker's claims; may be nil
	now   func() time.Time
}

// OpenRegistry opens the registry under the global state directory.
func OpenRegistry(store *kanban.Store) (*Registry, error) {
	dir, err := config.AgentsDir()
	if err != nil {
		return nil, err
	}
	return NewRegistry(filepath.Join(dir, "run"), store), nil
}

// NewRegistry opens a registry at dir.
func NewRegistry(dir string, store *kanban.Store) *Registry {
	return &Registry{dir: dir, store: store, now: time.Now}
}

// Dir is the registry directory.
func (r *Registry) Dir() string { return r.dir }

// LogDir is the directory worker logs go to.
func (r *Registry) LogDir() string { return filepath.Join(filepath.Dir(r.dir), "logs") }

var idUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// NewID returns a fresh worker id: the profile name made safe, and a random
// suffix ("belai-builder-3f9a2c").
func NewID(profile string) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	base := strings.Trim(idUnsafe.ReplaceAllString(strings.ToLower(profile), "-"), "-")
	if base == "" {
		base = "worker"
	}
	if len(base) > 40 {
		base = base[:40]
	}
	return base + "-" + hex.EncodeToString(b[:])
}

var idShape = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// ValidID reports whether id has a worker id's shape, so an id from the
// command line can never name a path outside the registry.
func ValidID(id string) bool { return idShape.MatchString(id) }

func (r *Registry) path(id string) string { return filepath.Join(r.dir, id+".json") }

// pausePath is the marker that asks a worker to pause. It is an empty file
// beside the worker's record, so it carries no text and cannot be forged into
// anything but a yes or a no. List reads only ".json" files and ignores it.
func (r *Registry) pausePath(id string) string { return filepath.Join(r.dir, id+".pause") }

// SetPaused asks the worker to pause or resume. A paused worker finishes the
// card it holds, then claims nothing until resumed; it never interrupts a
// turn, so no half-made change is left behind.
func (r *Registry) SetPaused(id string, paused bool) error {
	if !ValidID(id) {
		return fmt.Errorf("fleet: %q is not a worker id", id)
	}
	if !paused {
		if err := os.Remove(r.pausePath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(r.pausePath(id), nil, 0o600)
}

// Paused reports whether a pause was asked of the worker.
func (r *Registry) Paused(id string) bool {
	if !ValidID(id) {
		return false
	}
	_, err := os.Stat(r.pausePath(id)) // nosec GOSEC-G304 -- fleet files under the belai home dir, ids checked by ValidID
	return err == nil
}

// Save writes a record atomically.
func (r *Registry) Save(rec Record) error {
	if !ValidID(rec.ID) {
		return fmt.Errorf("fleet: invalid worker id %q", rec.ID)
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(r.dir, ".rec-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, r.path(rec.ID))
}

// Get reads one record.
func (r *Registry) Get(id string) (Record, error) {
	if !ValidID(id) {
		return Record{}, fmt.Errorf("fleet: invalid worker id %q", id)
	}
	data, err := os.ReadFile(r.path(id)) // nosec GOSEC-G304 -- fleet files under the belai home dir, ids checked by ValidID
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, fmt.Errorf("no worker %q", id)
	}
	if err != nil {
		return Record{}, err
	}
	var rec Record
	return rec, json.Unmarshal(data, &rec)
}

// Remove deletes a record.
func (r *Registry) Remove(id string) error {
	if !ValidID(id) {
		return fmt.Errorf("fleet: invalid worker id %q", id)
	}
	_ = os.Remove(r.pausePath(id))
	_ = os.Remove(r.coordPath(id))
	_ = os.Remove(r.controlPath(id))
	_ = os.Remove(r.ackPath(id))
	err := os.Remove(r.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// List returns every record, newest first. A record that claims to be live
// but whose process is gone is marked failed, and its claims are released so
// another worker can take the items.
func (r *Registry) List() ([]Record, error) {
	entries, err := os.ReadDir(r.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		rec, err := r.Get(strings.TrimSuffix(name, ".json"))
		if err != nil {
			continue
		}
		if rec.State.Live() && !proc.Alive(rec.PID) {
			rec = r.markDead(rec)
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started > out[j].Started })
	return out, nil
}

func (r *Registry) markDead(rec Record) Record {
	rec.State, rec.Reason, rec.Stopped = StateFailed, "the worker process exited without stopping", r.now().UnixMilli()
	if r.store != nil {
		_, _ = r.store.UnclaimWorker(rec.ID, "released: agent "+rec.Profile+" stopped without releasing it")
	}
	rec.Item = ""
	_ = r.Save(rec)
	return rec
}

// Live returns the records of running workers.
func (r *Registry) Live() ([]Record, error) {
	all, err := r.List()
	var out []Record
	for _, rec := range all {
		if rec.State.Live() {
			out = append(out, rec)
		}
	}
	return out, err
}

// ErrCrewRunning is returned when a crew that runs once per repository
// already has live workers in that repository.
var ErrCrewRunning = errors.New("fleet: this crew is already working on this repository")

// CrewLive returns the live workers of a crew in a repository.
func (r *Registry) CrewLive(crew, repo string) []Record {
	if crew == "" {
		return nil
	}
	live, _ := r.Live()
	var out []Record
	for _, rec := range live {
		if rec.Crew == crew && rec.Repo == repo {
			out = append(out, rec)
		}
	}
	return out
}

// CheckCrewFree refuses a start of a crew while one of its workers is live
// in the repository. Callers use it for crews marked one per repository.
func (r *Registry) CheckCrewFree(crew, repo string) error {
	if live := r.CrewLive(crew, repo); len(live) > 0 {
		return fmt.Errorf("%w (%s, worker %s)", ErrCrewRunning, crew, live[0].ID)
	}
	return nil
}

// WithCrewStart runs fn, which spawns a crew's workers, holding a lock that
// only crew starts take, so the one-per-repository check and the spawns are
// one step: two starts fired together cannot both pass the check. Spawn saves
// a starting record before it returns, so the second start sees the first's
// workers. onePerRepo false skips the check but still serialises the start.
func (r *Registry) WithCrewStart(crew, repo string, onePerRepo bool, fn func() error) error {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	release, err := config.AcquireFileLock(filepath.Join(r.dir, ".crewstart"))
	if err != nil {
		return err
	}
	defer release()
	if onePerRepo {
		if err := r.CheckCrewFree(crew, repo); err != nil {
			return err
		}
	}
	return fn()
}

// ErrFull is returned when the machine already runs agents.max_workers.
var ErrFull = errors.New("fleet: the maximum number of workers is already running (agents.max_workers)")

// Reserve registers a new worker if a slot is free under max, holding the
// registry lock so two starts cannot both take the last slot.
func (r *Registry) Reserve(rec Record, max int) error {
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	release, err := config.AcquireFileLock(filepath.Join(r.dir, ".lock"))
	if err != nil {
		return err
	}
	defer release()
	if existing, err := r.Get(rec.ID); err == nil && existing.State.Live() && proc.Alive(existing.PID) && existing.PID != rec.PID {
		return fmt.Errorf("fleet: worker %s is already running", rec.ID)
	}
	live, err := r.Live()
	if err != nil {
		return err
	}
	n := 0
	for _, l := range live {
		if l.ID != rec.ID {
			n++
		}
	}
	if n >= max {
		return ErrFull
	}
	return r.Save(rec)
}

// Resolve maps a worker id, an id prefix or a profile name to the live
// records it names.
func (r *Registry) Resolve(ref string) ([]Record, error) {
	all, err := r.List()
	if err != nil {
		return nil, err
	}
	var exact, byProfile, byPrefix []Record
	for _, rec := range all {
		switch {
		case rec.ID == ref:
			exact = append(exact, rec)
		case rec.Profile == ref && rec.State.Live():
			byProfile = append(byProfile, rec)
		case strings.HasPrefix(rec.ID, ref) && rec.State.Live():
			byPrefix = append(byPrefix, rec)
		}
	}
	switch {
	case len(exact) > 0:
		return exact, nil
	case len(byProfile) > 0:
		return byProfile, nil
	case len(byPrefix) > 0:
		return byPrefix, nil
	}
	return nil, fmt.Errorf("no worker matches %q", ref)
}

// Stop asks a worker to stop and waits up to grace for it to exit, then
// kills it. Its claims are released either way.
func (r *Registry) Stop(rec Record, grace time.Duration) error {
	if rec.State.Live() && proc.Alive(rec.PID) {
		rec.State = StateStopping
		_ = r.Save(rec)
		_ = proc.Terminate(rec.PID)
		deadline := r.now().Add(grace)
		for proc.Alive(rec.PID) && r.now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		if proc.Alive(rec.PID) {
			_ = proc.Kill(rec.PID)
		}
	}
	// A clean stop wrote its own record; reread so a stopped record is not
	// overwritten with a stale one.
	if cur, err := r.Get(rec.ID); err == nil {
		rec = cur
	}
	if rec.State.Live() {
		rec.State, rec.Reason, rec.Stopped = StateStopped, "stopped", r.now().UnixMilli()
		rec.Item = ""
		if err := r.Save(rec); err != nil {
			return err
		}
	}
	if r.store != nil {
		_, _ = r.store.UnclaimWorker(rec.ID, "released: agent "+rec.Profile+" was stopped")
	}
	return nil
}

// Prune removes records of workers that ended more than age ago.
func (r *Registry) Prune(age time.Duration) {
	all, _ := r.List()
	cut := r.now().Add(-age).UnixMilli()
	for _, rec := range all {
		if !rec.State.Live() && rec.Stopped > 0 && rec.Stopped < cut {
			_ = r.Remove(rec.ID)
		}
	}
}

// SpawnOptions starts one detached worker.
type SpawnOptions struct {
	// Exe is the belai binary; Repo the trusted repository it runs in.
	Exe, Repo string
	Profile   string
	Crew      string
	// Run is the crew run the worker belongs to.
	Run string
	// Provider and Model override the profile's model; Effort its effort.
	Provider, Model, Effort string
	// Stay keeps the worker waiting for work instead of exiting once the
	// board has nothing left for it.
	Stay bool
	// StayIdleMax is the idle cap passed with Stay (-stay-idle-max); zero
	// leaves the default.
	StayIdleMax time.Duration
	// Drain exits once nothing is left to claim even when the profile has a
	// cron schedule (a stored schedule fires the worker itself).
	Drain bool
	// MaxWorkers, when positive, is the worker cap the start was checked
	// against (belai rc --max); the worker reserves its slot under the same
	// cap instead of falling back to agents.max_workers.
	MaxWorkers int
	// WebControls lets the website change the worker's model, effort,
	// guardrails and caveman (belai rc --web-controls); GuardrailsOff also lets
	// it turn guardrails off (--web-allow-guardrails-off).
	WebControls, GuardrailsOff bool
	// AskOff resolves the worker's asks to allow (-ask-off): the dispatch
	// that started it said ask: false.
	AskOff bool
	// Prompt starts a worker with no stored profile (belai agent run -prompt):
	// Tools, Claim, To, Publish and ReadOnly describe it, and Profile is the name
	// made from the prompt, which only names the worker. The prompt is visible in
	// the process list.
	Prompt, Claim, To, Publish string
	Tools                      []string
	ReadOnly                   bool
	// Grant is an encoded Keleustes vault grant for this worker (WP-F),
	// written once to an inherited pipe and never kept. Nil passes none.
	Grant []byte
}

// Spawn starts a detached `belai agent run` worker and returns its id. The
// worker registers itself; WaitStarted reports whether it did.
func (r *Registry) Spawn(o SpawnOptions) (string, error) {
	id := NewID(o.Profile)
	args := spawnArgs(id, o)
	if err := os.MkdirAll(r.LogDir(), 0o700); err != nil {
		return "", err
	}
	logFile, err := os.OpenFile(filepath.Join(r.LogDir(), id+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // nosec GOSEC-G304 -- log and state files in belai's own state dirs
	if err != nil {
		return "", err
	}
	defer logFile.Close()
	cmd := exec.Command(o.Exe, args...) // nosec GOSEC-G204 GOSEC-G702 -- re-executes this belai binary with a fixed subcommand argv
	cmd.Dir = o.Repo
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// A vault grant goes over its own pipe (fd 3), never argv or the
	// environment; the variable names only the descriptor number.
	var grantW *os.File
	if len(o.Grant) > 0 {
		gr, gw, err := os.Pipe()
		if err != nil {
			return "", err
		}
		defer gr.Close()
		grantW = gw
		cmd.ExtraFiles = []*os.File{gr}
		cmd.Env = append(os.Environ(), GrantFDEnv+"=3")
	}
	pid, err := proc.DetachPID(cmd)
	if err != nil {
		if grantW != nil {
			_ = grantW.Close()
		}
		return "", fmt.Errorf("start %s: %w", o.Profile, err)
	}
	if grantW != nil {
		data := slices.Clone(o.Grant)
		go func() {
			_, _ = grantW.Write(data)
			clear(data)
			_ = grantW.Close()
		}()
	}
	// A starting record with the child's pid, so a worker that dies before
	// it registers is swept to failed by List and still shows, with its
	// log, in ps and on the website, instead of vanishing. The worker's own
	// Reserve replaces it (same id, same pid); under the registry lock, and
	// only while no record exists, so it never overwrites a worker that
	// registered first.
	_ = os.MkdirAll(r.dir, 0o700)
	if release, err := config.AcquireFileLock(filepath.Join(r.dir, ".lock")); err == nil {
		if _, err := r.Get(id); err != nil {
			_ = r.Save(Record{ID: id, Profile: o.Profile, Crew: o.Crew, Run: o.Run, PID: pid, Repo: o.Repo,
				State: StateStarting, Started: r.now().UnixMilli(), Log: logFile.Name(), Detached: true})
		}
		release()
	}
	return id, nil
}

// WaitStarted waits up to d for each worker to leave the starting state and
// returns the records it found (a missing id has no record yet).
func (r *Registry) WaitStarted(ids []string, d time.Duration) map[string]Record {
	deadline := r.now().Add(d)
	out := map[string]Record{}
	for r.now().Before(deadline) {
		for _, id := range ids {
			if rec, err := r.Get(id); err == nil && rec.State != StateStarting {
				out[id] = rec
			}
		}
		if len(out) == len(ids) {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	return out
}

// spawnArgs is the fixed argv of one detached `belai agent run`.
func spawnArgs(id string, o SpawnOptions) []string {
	args := []string{"agent", "run", "-id", id, "-detached"}
	if o.Crew != "" {
		args = append(args, "-crew", o.Crew)
	}
	if o.Run != "" {
		args = append(args, "-run", o.Run)
	}
	if o.Effort != "" {
		args = append(args, "-effort", o.Effort)
	}
	if o.Provider != "" {
		args = append(args, "-provider", o.Provider)
	}
	if o.Model != "" {
		args = append(args, "-model", o.Model)
	}
	if o.Stay {
		args = append(args, "-stay")
		if o.StayIdleMax > 0 {
			args = append(args, "-stay-idle-max", StayIdleCap(o.StayIdleMax).String())
		}
	}
	if o.Drain {
		args = append(args, "-drain")
	}
	if o.WebControls {
		args = append(args, "-web-controls")
		if o.GuardrailsOff {
			args = append(args, "-web-allow-guardrails-off")
		}
	}
	if o.MaxWorkers > 0 {
		args = append(args, "-max-workers", strconv.Itoa(o.MaxWorkers))
	}
	if o.AskOff {
		args = append(args, "-ask-off")
	}
	if o.Prompt != "" {
		// The = form, so a prompt that starts with a dash is not read as a flag.
		args = append(args, "-prompt="+o.Prompt)
		if len(o.Tools) > 0 {
			args = append(args, "-tools="+strings.Join(o.Tools, ","))
		}
		if o.Claim != "" {
			args = append(args, "-claim="+o.Claim)
		}
		if o.To != "" {
			args = append(args, "-to="+o.To)
		}
		if o.Publish != "" {
			args = append(args, "-publish="+o.Publish)
		}
		if o.ReadOnly {
			args = append(args, "-read-only")
		}
	} else {
		args = append(args, o.Profile)
	}
	return args
}

// GrantFDEnv is factorylink.GrantFDEnv (fleet cannot import factorylink): the
// variable that names a worker's inherited grant descriptor.
const GrantFDEnv = "BELAI_KELEUSTES_GRANT_FD"
