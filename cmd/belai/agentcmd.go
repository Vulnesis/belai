package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/vulnesis/belai/internal/agentprofile"
	"github.com/vulnesis/belai/internal/calltrace"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/credentials"
	"github.com/vulnesis/belai/internal/fleet"
	"github.com/vulnesis/belai/internal/gitinfo"
	"github.com/vulnesis/belai/internal/headless"
	"github.com/vulnesis/belai/internal/httpclient"
	"github.com/vulnesis/belai/internal/kanban"
	"github.com/vulnesis/belai/internal/mcp"
	"github.com/vulnesis/belai/internal/notify"
	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/rc"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sandbox"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionctl"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/trustgate"
)

const agentUsage = `usage: belai agent <command> [flags] [args]

  list [-json]                   agent profiles, with their mode
  show NAME                      one profile as JSON
  validate FILE                  check a .json or .md profile
  import [-force] FILE           validate a .json or .md profile and save it
  import -from FORMAT [-name N] [-yes] [-force] PATH
                                 convert another harness's agent definition
                                 (claws, nemoclaw, hermes, mini-swe, auto);
                                 a preview unless -yes
  draft [-json] [-o FILE] PREMISE  draft a profile from a premise as markdown
                                 (every offer taken; -json: the offers and why)
  crews                          crews and their members
  crew import [-force] FILE | export NAME | delete NAME
                                 a crew as the JSON the library keeps
  files NAME                     the files an agent carries, and where each is found
  files add NAME FILE [-as PATH] attach a file to an agent (kept in the agent's
                                 own files and listed in its knowledge.paths)
  files rm NAME PATH             detach a file
  files adopt DIR [-dry-run]     attach each DIR/<agent>.md to the agent of that name
  memory NAME [-clear]           a worker's lessons
  knowledge [-index] [-json] [NAME]  the retrieval indexes: this project's
                                 .vulnesis output and NAME's listed documents;
                                 -index brings them up to date first
  run [flags] NAME | -prompt TEXT  run a worker in the foreground
      -prompt TEXT               a worker made from this prompt, no stored
                                 profile; with -tools T,T, -claim LIST[:LABEL],
                                 -to LIST, -publish MODE and -read-only
      -once                      work one item (or find none) and exit
      -item K-xxxxxx             work this item
      -trust-dir                 trust the repository first
      -provider P -model M       override the model
      -stay                      keep waiting for work instead of exiting
                                 once nothing is left to claim
      -stay-idle-max DURATION    with -stay, exit after this long with
                                 nothing to claim (default 6h, at most 24h)
      -drain                     exit once nothing is left to claim even
                                 with a cron schedule (not with -stay)
  start [flags] NAME | -crew C | -prompt TEXT
                                 start detached workers; prints their ids
      -replicas N                workers of NAME or of the prompt (default 1)
      -trust-dir, -provider, -model, -stay, -stay-idle-max, -drain as for run
      -crew C                    one supervised crew run over its scope:
        -dir PATH[:WEIGHT]       a directory in the scope (repeatable;
                                 default this repository); a running crew
                                 takes new directories into its scope
        -pool P/M                the provider pool, cycled when a target
                                 keeps failing (repeatable; -model is first)
        -member-model PROFILE=P/M  that member starts on its own model,
                                 ahead of the pool (repeatable)
        -switch-after N -final-retry SECS -effort E
  runs [-all] [-json]            crew runs: scope, workers, primary model
  control [-model P/M] [-effort E] [-drain] [-auto] ID|NAME|RUN
                                 change running workers from the next round
  supervise -run ID              a crew run's supervisor (started by start)
  ps [-all] [-json]              running workers (-all: recently stopped too)
  logs [-f] [-n N] ID            a worker's log
  pause ID|NAME                  finish the card in hand, then claim nothing
  resume ID|NAME                 take cards again
  stop ID|NAME|RUN | -all        stop workers or a crew run; their items go
                                 back to the board
  status                         workers and this project's board

A worker claims kanban items that match its profile, works each as a goal in
its own git worktree, and moves it on. When nothing is left to claim and no
teammate in its crew is working, it exits and frees its slot (unless -stay or
a cron schedule keeps it). See docs/fleet.md.
`

// runAgentCLI implements `belai agent …` and returns the exit code.
func runAgentCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "-help" || args[0] == "help" || args[0] == "--help" {
		fmt.Fprint(stderr, agentUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	cmd, rest := args[0], args[1:]
	code, err := agentCommand(ctx, cmd, rest, stdin, stdout, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "belai:", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

func agentCommand(ctx context.Context, cmd string, rest []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) { // nosec VNX-1048 -- subcommand dispatcher for belai agent: one case per verb, each delegating to its own function
	fs := flag.NewFlagSet("agent "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	switch cmd {
	case "list":
		if err := fs.Parse(rest); err != nil {
			return 2, nil
		}
		profiles, err := agentprofile.List()
		if err != nil {
			return 1, err
		}
		if *asJSON {
			return 0, jsonOut(stdout, profiles)
		}
		tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tMODE\tDESCRIPTION")
		for _, p := range profiles {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Name, p.Mode, truncate(p.Description, 70))
		}
		return 0, tw.Flush()

	case "show":
		if err := parseInterleaved(fs, rest); err != nil || fs.NArg() != 1 {
			return 2, errors.New("usage: belai agent show NAME")
		}
		p, err := agentprofile.Load(fs.Arg(0))
		if err != nil {
			return 1, err
		}
		return 0, jsonOut(stdout, p)

	case "validate", "import":
		force := fs.Bool("force", false, "replace an existing profile of the same name")
		from := fs.String("from", "", "the format of a definition written for another harness: claws, nemoclaw, hermes, mini-swe or auto")
		importName := fs.String("name", "", "with -from: the profile name to use instead of the one in the source")
		yes := fs.Bool("yes", false, "with -from: save the profile and install its skills (without it the import is a preview)")
		if err := parseInterleaved(fs, rest); err != nil || fs.NArg() != 1 {
			return 2, fmt.Errorf("usage: belai agent %s [-from FORMAT] FILE", cmd)
		}
		if *from != "" {
			return agentImportForeign(cmd == "validate", *from, fs.Arg(0), *importName, *yes, *force, stdout, stderr)
		}
		data, err := os.ReadFile(fs.Arg(0)) // nosec GOSEC-G304 -- a file the user named on the belai command line
		if err != nil {
			return 1, err
		}
		p, err := agentprofile.ParseFile(fs.Arg(0), data)
		if err != nil {
			return 1, fmt.Errorf("%s: %w", fs.Arg(0), err)
		}
		for _, w := range p.FactWarnings() {
			fmt.Fprintf(stderr, "%s: warning: %s\n", fs.Arg(0), w)
		}
		if cmd == "validate" {
			fmt.Fprintf(stdout, "%s: valid %s profile %q\n", fs.Arg(0), p.Mode, p.Name)
			return 0, nil
		}
		if _, err := agentprofile.Load(p.Name); err == nil && !*force {
			return 1, fmt.Errorf("a profile named %q exists; pass -force to replace it", p.Name)
		}
		path, err := agentprofile.Save(p)
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(stdout, "saved %s\n", path)
		return 0, nil

	case "draft":
		return agentDraft(ctx, fs, rest, stdout, stderr, asJSON)

	case "crews":
		if err := fs.Parse(rest); err != nil {
			return 2, nil
		}
		crews := agentprofile.ListCrews()
		if *asJSON {
			return 0, jsonOut(stdout, crews)
		}
		for _, c := range crews {
			var members []string
			for _, m := range c.Members {
				members = append(members, fmt.Sprintf("%s ×%d", m.Profile, m.Count()))
			}
			fmt.Fprintf(stdout, "%s  %s\n    %s\n", c.Name, c.Description, strings.Join(members, ", "))
		}
		return 0, nil

	case "knowledge":
		return agentKnowledge(ctx, fs, rest, stdout, stderr, asJSON)

	case "files":
		return agentFiles(ctx, fs, rest, stdout, asJSON)

	case "crew":
		return agentCrew(fs, rest, stdout)

	case "memory":
		clear := fs.Bool("clear", false, "delete the lessons")
		if err := parseInterleaved(fs, rest); err != nil || fs.NArg() != 1 {
			return 2, errors.New("usage: belai agent memory NAME [-clear]")
		}
		if *clear {
			return 0, fleet.ClearMemory(fs.Arg(0))
		}
		text := fleet.ReadMemory(fs.Arg(0))
		if text == "" {
			fmt.Fprintln(stdout, "no lessons yet")
			return 0, nil
		}
		fmt.Fprint(stdout, cleanLog(text))
		return 0, nil

	case "run":
		return agentRun(ctx, fs, rest, stdout, stderr)
	case "supervise":
		return agentSupervise(ctx, fs, rest, stdout)
	case "control":
		return agentControl(fs, rest, stdout)
	case "runs":
		all := fs.Bool("all", false, "include ended crew runs")
		if err := fs.Parse(rest); err != nil {
			return 2, nil
		}
		return agentRuns(stdout, *all, *asJSON)
	case "start":
		return agentStart(ctx, fs, rest, stdout, stderr)
	case "ps":
		all := fs.Bool("all", false, "include stopped workers")
		if err := fs.Parse(rest); err != nil {
			return 2, nil
		}
		return agentPS(stdout, *all, *asJSON)
	case "logs":
		follow := fs.Bool("f", false, "follow")
		lines := fs.Int("n", 40, "lines from the end")
		if err := parseInterleaved(fs, rest); err != nil || fs.NArg() != 1 {
			return 2, errors.New("usage: belai agent logs [-f] [-n N] ID")
		}
		return agentLogs(ctx, fs.Arg(0), *lines, *follow, stdout)
	case "stop":
		all := fs.Bool("all", false, "stop every worker")
		if err := parseInterleaved(fs, rest); err != nil || (fs.NArg() != 1 && !*all) {
			return 2, errors.New("usage: belai agent stop ID|NAME|RUN | -all")
		}
		if strings.HasPrefix(fs.Arg(0), "run-") {
			return agentStopRun(fs.Arg(0), stdout)
		}
		return agentStop(fs.Arg(0), *all, stdout)
	case "pause", "resume":
		if err := parseInterleaved(fs, rest); err != nil || fs.NArg() != 1 {
			return 2, errors.New("usage: belai agent " + cmd + " ID|NAME")
		}
		return agentPause(fs.Arg(0), cmd == "pause", stdout)
	case "status":
		if err := fs.Parse(rest); err != nil {
			return 2, nil
		}
		if code, err := agentPS(stdout, false, false); err != nil {
			return code, err
		}
		wd, _ := os.Getwd()
		store, err := kanban.OpenDefault()
		if err != nil {
			return 1, err
		}
		name, key := kanban.ProjectFor(wd)
		counts, err := store.Counts(key)
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(stdout, "\nboard (%s): backlog %d · review %d · in_progress %d · blocked %d · done %d\n",
			name, counts[kanban.Backlog], counts[kanban.Review], counts[kanban.InProgress], counts[kanban.Blocked], counts[kanban.Done])
		return 0, nil
	}
	fmt.Fprint(stderr, agentUsage)
	return 2, nil
}

// repoRoot is the repository a worker started in dir belongs to.
func repoRoot(dir string) string {
	if info, ok := gitinfo.Detect(dir); ok && info.Root != "" {
		return info.Root
	}
	return dir
}

// trustRepo fails closed on an untrusted repository unless -trust-dir.
func trustRepo(repo string, grant bool) error {
	st, err := trustgate.Check(repo)
	if err != nil {
		return fmt.Errorf("check trust for %s: %w", repo, err)
	}
	if st.Trusted {
		return nil
	}
	if !grant {
		return fmt.Errorf("%s is not a trusted workspace: run `belai` there once to review and trust it, or pass -trust-dir", repo)
	}
	return trustgate.Grant(repo, nil)
}

// repoPolicy is the settings and posture a worker in repo runs under: the
// repository root's, never a worktree's.
func repoPolicy(repo string) (config.Settings, posture.Policy, error) {
	return fleet.RepoPolicy(repo)
}

func agentRun(ctx context.Context, fs *flag.FlagSet, rest []string, stdout, stderr io.Writer) (int, error) { // nosec VNX-1048 -- flag wiring for belai agent run: declares and validates every worker flag, then hands off to fleet.Worker
	once := fs.Bool("once", false, "work one item (or find none) and exit")
	item := fs.String("item", "", "work this item")
	trust := fs.Bool("trust-dir", false, "trust the repository first")
	providerName := fs.String("provider", "", "provider override")
	model := fs.String("model", "", "model override")
	id := fs.String("id", "", "worker id (set by `agent start`)")
	crew := fs.String("crew", "", "the crew this worker belongs to (set by `agent start`)")
	runID := fs.String("run", "", "the crew run this worker belongs to (set by the crew supervisor)")
	effort := fs.String("effort", "", "effort override (set by the crew supervisor)")
	detached := fs.Bool("detached", false, "started by `agent start`")
	stay := fs.Bool("stay", false, "keep waiting for work instead of exiting once nothing is left to claim")
	stayIdle := fs.Duration("stay-idle-max", 0, "with -stay, exit after this long with nothing to claim (default 6h, at most 24h)")
	drain := fs.Bool("drain", false, "exit once nothing is left to claim even when the profile has a cron schedule")
	maxWorkers := fs.Int("max-workers", 0, "worker cap to reserve under in place of agents.max_workers (set by `agent start`)")
	webControls := fs.Bool("web-controls", false, "take session controls from the website (set by `agent start`)")
	allowOff := fs.Bool("web-allow-guardrails-off", false, "with -web-controls, guardrails may be turned off from the website (set by `agent start`)")
	askOff := fs.Bool("ask-off", false, "a call that would ask is allowed instead of blocking the item (set by `agent start -ask-off`)")
	adhoc := addAdhocFlags(fs)
	const runUsage = "usage: belai agent run [-once] [-item K-xxxxxx] [-stay | -drain] NAME | -prompt TEXT [-tools T,T] [-claim LIST[:LABEL]] [-to LIST] [-publish MODE] [-read-only]"
	if err := parseInterleaved(fs, rest); err != nil {
		return 2, errors.New(runUsage)
	}
	adhocProfile, err := adhoc.profile()
	if err != nil {
		return 2, err
	}
	if (fs.NArg() == 1) == (adhocProfile != nil) {
		return 2, errors.New(runUsage)
	}
	if *stay && *drain {
		return 2, errors.New("-stay and -drain contradict each other")
	}
	if err := checkStayIdle(*stayIdle, *stay); err != nil {
		return 2, err
	}
	wd, _ := os.Getwd()
	repo := repoRoot(wd)
	if err := trustRepo(repo, *trust); err != nil {
		return 1, err
	}
	settings, pol, err := repoPolicy(repo)
	if err != nil {
		return 1, err
	}
	var profile agentprofile.AgentProfile
	if adhocProfile != nil {
		profile = *adhocProfile
	} else if profile, err = agentprofile.Load(fs.Arg(0)); err != nil {
		return 1, err
	}
	if err := fleet.Preflight(profile, settings, pol); err != nil {
		return 1, err
	}
	if *askOff {
		if err := fleet.PreflightAskOff(profile, settings, pol); err != nil {
			return 1, err
		}
	}
	if err := fleet.CheckRepo(profile, repo); err != nil {
		return 1, err
	}
	if err := run.PreloadClassifier(run.ResolveSecurityClassifier(settings.Classifier)); err != nil {
		return 1, fmt.Errorf("load embedded classifier: %w", err)
	}
	resolver, err := newResolver(repo)
	if err != nil {
		return 1, err
	}
	// The vault grant the starting `agent start` passed on (WP-F): its keys
	// answer this worker's provider and MCP lookups while it lives; the
	// worker never puts them in a tool's environment. Names only in the log.
	if g, gerr := readSessionGrant(); gerr != nil {
		return 1, gerr
	} else if g != nil {
		fmt.Fprintf(stderr, "worker: keys from %s: %s\n", g, strings.Join(g.Apply(resolver), ", "))
	}
	wantProvider, wantModel := workerModel(*providerName, *model, settings, config.LoadState)
	cfg, err := run.ResolveWithSource(wantModel, wantProvider, os.Getenv, resolver)
	if err != nil {
		return 1, err
	}
	if *model == "" && *providerName == "" {
		if cfg, err = run.ApplyProfileOverride(cfg, run.ProfileOverride{Provider: profile.Provider, Model: profile.Model, Effort: profile.Effort}, settings.Classifier, resolver); err != nil {
			return 1, err
		}
	}
	if cfg, err = withClassifier(cfg, settings, resolver); err != nil {
		return 1, err
	}
	if *effort != "" {
		cfg.Effort = *effort
	}
	store, err := kanban.OpenDefault()
	if err != nil {
		return 1, err
	}
	reg, err := fleet.OpenRegistry(store)
	if err != nil {
		return 1, err
	}
	sessions, err := session.NewStore()
	if err != nil {
		return 1, err
	}
	workerID := *id
	if workerID == "" {
		workerID = fleet.NewID(profile.Name)
	}
	if !fleet.ValidID(workerID) {
		return 2, fmt.Errorf("invalid worker id %q", workerID)
	}

	// MCP servers start only for a profile that names their tools: an MCP
	// tool runs outside the worker's worktree.
	var mcpMgr *mcp.Manager
	for _, t := range profile.Tools {
		if strings.HasPrefix(t, "mcp__") {
			mcpMgr = mcp.StartAsync(ctx, effectiveMCP(settings, repo), withBuiltinMCP(mcp.Options{
				Workdir: repo, HTTPClient: httpclient.Default(),
				VulnetixAuth: func() (string, error) { return credentials.VulnetixAuthHeader(repo) },
				Sandbox:      func() sandbox.Policy { return sandbox.FromSettings(settings.Sandbox, []string{repo}, pol) },
			}, settings, repo))
			defer mcpMgr.Close()
			break
		}
	}
	stopTelemetry := startTelemetry(settings, repo)
	defer stopTelemetry()
	defer recordUsage(workerID, settings, nil)()

	// A host joined to Keleustes mirrors the worker there, and only there
	// (docs/keleustes.md#sessions); otherwise to the website when sync is on.
	factory, sync := workerFactory(), headless.SyncClient(settings, repo)
	if factory != nil {
		sync = nil
		defer factory.close()
	}
	logw := stdout
	w := &fleet.Worker{
		Profile: profile, Repo: repo, Settings: settings, Posture: pol,
		Cfg: cfg, Client: httpclient.Default(), Store: store, Registry: reg, MCP: mcpMgr,
		Sessions: sessions, Sync: sync, Factory: factory.sync(), RemotePrompts: settings.SyncRemotePromptsEnabled(),
		Record: fleet.Record{ID: workerID, Profile: profile.Name, Crew: *crew, Run: *runID, Detached: *detached, Log: logPath(reg, workerID, *detached)},
		Once:   *once, Item: *item, Stay: *stay, StayIdleMax: *stayIdle, Drain: *drain, MaxWorkers: workerCap(settings, *maxWorkers), Log: logw,
		Notify: workerNotifier(settings, profile.Name, *detached),
		// A push handed to the forge coordinator is filed by belai rc, so only
		// while one runs on this host.
		Coordinator: func() bool { _, live := rc.ReadRecord(); return live },
	}
	// The model, effort, guardrails and caveman of the next turn: from the
	// control room and the crew's provider pool always, from the website only
	// with -web-controls. A model is resolved when the control arrives, the way
	// a remote session resolves one (rccmd.go).
	w.Controls = fleet.NewWorkerControls(settings, cfg, rcControlEnv(cfg, *allowOff), func(st sessionctl.State) (run.Config, error) {
		nc, err := run.ResolveWithSource(st.Model, st.Provider, os.Getenv, resolver)
		if err != nil {
			return run.Config{}, err
		}
		return withClassifier(nc, settings, resolver)
	})
	w.WebControls = *webControls
	w.AskOff = *askOff
	// The factory's budgets and retries for a dispatched worker arrive in the
	// environment (rc.BudgetEnv), cleaned again here.
	w.Limits = fleet.LimitsFromEnv()
	// A worker belai rc started for a dispatch inherits the trigger through
	// the environment (rc.TriggerEnv on `agent start`, then each spawn). It is
	// cleaned again here; tools and hooks see the cleaned form.
	var trig string
	w.Provenance, trig = rc.Provenance(os.Getenv(calltrace.EnvTrigger))
	applyTriggerEnv(trig)
	if *runID != "" {
		// A worker of a crew run restarts the run's supervisor if it dies.
		if exe, err := os.Executable(); err == nil {
			w.AdoptSupervisor = reg.StartSupervisor(exe)
		}
		w.CrewNotify = workerNotifier(settings, *crew, *detached)
	}
	if err := w.Run(ctx); err != nil {
		return 1, err
	}
	return 0, nil
}

func logPath(reg *fleet.Registry, id string, detached bool) string {
	if !detached {
		return ""
	}
	return filepath.Join(reg.LogDir(), id+".log")
}

// workerNotifier sends worker notifications when the user turned them on,
// never through a terminal escape a detached process would write to its log.
func workerNotifier(s config.Settings, profile string, detached bool) func(string) {
	n := s.Notifications
	if n == nil || n.Enabled == nil || !*n.Enabled {
		return nil
	}
	env := notify.SystemEnv()
	backend := env.Resolve(n.Backend)
	if detached {
		backend = env.ResolveDetached(n.Backend)
	}
	if backend == "" {
		return nil
	}
	nt := notify.New(backend, env, os.Stderr)
	wanted := n.Events
	if wanted == nil {
		wanted = append(append([]string{}, notify.DefaultEvents...), notify.EventWorkerBlocked, notify.EventWorkerFailed,
			notify.EventCrewSleeping, notify.EventCrewStopped)
	}
	return func(event string) {
		for _, e := range wanted {
			if e == event {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = nt.Send(ctx, event, profile)
				cancel()
				return
			}
		}
	}
}

// workerCap is the worker cap for one start. An override (belai rc --max)
// replaces the user's agents.max_workers, but a repository that lowered the
// cap still holds it down: a project layer may only tighten.
func workerCap(settings config.Settings, override int) int {
	merged := settings.MaxWorkers()
	if override <= 0 {
		return merged
	}
	user := config.DefaultMaxWorkers
	if g, err := config.LoadGlobal(); err == nil {
		user = g.MaxWorkers()
	}
	if merged < user {
		return min(override, merged)
	}
	return override
}

// factoryReserved is the reserved worker count for one start: the
// -factory-reserved-workers belai rc passed, or the user's
// agents.factory_reserved_workers. A repository cannot set it. It is clamped
// under the cap where the cap is known (startCap, fleet.SharedCap).
func factoryReserved(flagValue int) int {
	if flagValue >= 0 {
		return flagValue
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return 0
	}
	return g.FactoryReservedWorkersSetting()
}

// startCap is the worker cap one start checks against: workerCap, less the
// slots agents.factory_reserved_workers keeps for the Software Factory unless
// the start is a factory dispatch (its trigger names a workflow run).
func startCap(settings config.Settings, override, reserved int, factory bool) int {
	limit := workerCap(settings, override)
	if factory {
		return limit
	}
	return fleet.SharedCap(limit, reserved)
}

func agentStart(ctx context.Context, fs *flag.FlagSet, rest []string, stdout, stderr io.Writer) (int, error) {
	crewName := fs.String("crew", "", "start every member of a crew")
	replicas := fs.Int("replicas", 1, "workers of the profile")
	trust := fs.Bool("trust-dir", false, "trust the repository first")
	providerName := fs.String("provider", "", "provider override")
	model := fs.String("model", "", "model override")
	maxWorkers := fs.Int("max-workers", 0, "worker cap for this start in place of agents.max_workers (set by `belai rc --max`)")
	reservedFlag := fs.Int("factory-reserved-workers", -1, "slots of the worker cap only a Software Factory start may fill, in place of agents.factory_reserved_workers (set by `belai rc --factory-reserved-workers`)")
	stay := fs.Bool("stay", false, "keep the workers waiting for work instead of exiting once nothing is left to claim")
	stayIdle := fs.Duration("stay-idle-max", 0, "with -stay, workers (and a crew run) give up after this long with nothing to claim (default 6h, at most 24h)")
	drain := fs.Bool("drain", false, "workers exit once nothing is left to claim even when their profile has a cron schedule (set by `belai rc` for a stored schedule)")
	fill := fs.Bool("fill", false, "with -crew, confirm a crew already running over this directory instead of refusing (its supervisor keeps it full)")
	webControls := fs.Bool("web-controls", false, "the website may change the workers' model, effort, guardrails and caveman (set by `belai rc --web-controls`)")
	allowOff := fs.Bool("web-allow-guardrails-off", false, "with -web-controls, the website may also turn guardrails off")
	askOff := fs.Bool("ask-off", false, "the workers' calls that would ask are allowed instead of blocking the item (set by `belai rc` for a dispatch with ask: false)")
	var dirs, pool, memberModels listFlag
	fs.Var(&dirs, "dir", "with -crew, a directory in the crew's scope, PATH or PATH:WEIGHT (repeatable; default this repository)")
	fs.Var(&pool, "pool", "with -crew, a provider/model in the crew's pool, which workers cycle when one keeps failing (repeatable)")
	fs.Var(&memberModels, "member-model", "with -crew, PROFILE=PROVIDER/MODEL: that member starts on its own model, ahead of the pool (repeatable)")
	effort := fs.String("effort", "", "with -crew, the workers' effort")
	switchAfter := fs.Int("switch-after", 0, "with -crew, outages in a row before a worker moves to the next target in the pool (default 3)")
	finalRetry := fs.Int("final-retry", 0, "with -crew, seconds the crew sleeps once the whole pool failed, before its final retry (default 900)")
	adhoc := addAdhocFlags(fs)
	const startUsage = "usage: belai agent start NAME [-replicas N] | -crew CREW [-dir PATH[:WEIGHT]]... [-pool P/M]... [-member-model PROFILE=P/M]... [-fill] | -prompt TEXT [-replicas N] [-tools T,T] [-claim LIST[:LABEL]] [-to LIST] [-publish MODE] [-read-only]"
	if err := parseInterleaved(fs, rest); err != nil {
		return 2, errors.New(startUsage)
	}
	adhocProfile, err := adhoc.profile()
	if err != nil {
		return 2, err
	}
	forms := 0
	for _, given := range []bool{fs.NArg() == 1, *crewName != "", adhocProfile != nil} {
		if given {
			forms++
		}
	}
	if forms != 1 || (adhocProfile != nil && fs.NArg() != 0) {
		return 2, errors.New(startUsage)
	}
	if *stay && *drain {
		return 2, errors.New("-stay and -drain contradict each other")
	}
	if err := checkStayIdle(*stayIdle, *stay); err != nil {
		return 2, err
	}
	if *fill && *crewName == "" {
		return 2, errors.New("-fill needs -crew")
	}
	if *crewName == "" && (len(dirs) > 0 || len(pool) > 0 || len(memberModels) > 0 || *effort != "" || *switchAfter != 0 || *finalRetry != 0) {
		return 2, errors.New("-dir, -pool, -member-model, -effort, -switch-after and -final-retry need -crew")
	}
	// belai rc passes a dispatch's trigger in the environment; a workflow
	// trigger is a Software Factory start, which may fill the reserved slots.
	factory := sessionsync.FactoryTrigger(os.Getenv(calltrace.EnvTrigger))
	reserved := factoryReserved(*reservedFlag)
	if *crewName != "" {
		// A crew is one run over its scope, supervised: the same settings the
		// control room edits while it runs.
		return startCrewRun(crewLaunch{crew: *crewName, dirs: dirs, trust: *trust, provider: *providerName, model: *model,
			effort: *effort, pool: pool, memberModels: memberModels, switchAfter: *switchAfter, finalRetry: *finalRetry, maxWorkers: *maxWorkers,
			reserved: reserved, factory: factory,
			stay: *stay, stayIdle: *stayIdle, fill: *fill, webCtl: *webControls, askOff: *askOff, stdout: stdout, waitForWorkers: 8 * time.Second})
	}
	wd, _ := os.Getwd()
	repo := repoRoot(wd)
	if err := trustRepo(repo, *trust); err != nil {
		return 1, err
	}
	settings, pol, err := repoPolicy(repo)
	if err != nil {
		return 1, err
	}
	if *replicas < 1 || *replicas > agentprofile.MaxReplicas {
		return 2, fmt.Errorf("-replicas runs 1 to %d", agentprofile.MaxReplicas)
	}
	name, err := startProfile(fs.Arg(0), adhocProfile, repo, *askOff, settings, pol)
	if err != nil {
		return 1, err
	}
	store, err := kanban.OpenDefault()
	if err != nil {
		return 1, err
	}
	reg, err := fleet.OpenRegistry(store)
	if err != nil {
		return 1, err
	}
	max := startCap(settings, *maxWorkers, reserved, factory)
	// Each worker reserves its own slot; it must do so under the cap this
	// start was checked against, or an rc --max start fails in every child
	// and a start outside the reserved slots could take one in its child.
	spawnMax := 0
	if *maxWorkers > 0 || max != workerCap(settings, *maxWorkers) {
		spawnMax = max
	}
	exe, err := os.Executable()
	if err != nil {
		return 1, err
	}
	// A Keleustes vault grant from the rc daemon (WP-F) goes on to each worker
	// over its own pipe, encoded once here and never kept.
	grant, err := readSessionGrant()
	if err != nil {
		return 1, err
	}
	var grantDoc []byte
	if grant != nil {
		grantDoc = grant.Encode()
		defer clear(grantDoc)
		grant.Drop()
	}
	var started []string
	// The worker cap and the spawns are one step under the start lock, so two
	// starts fired together cannot both take the last slot.
	if err := reg.WithCrewStart("", repo, false, func() error {
		live, _ := reg.Live()
		if len(live)+*replicas > max {
			if held := workerCap(settings, *maxWorkers) - max; held > 0 {
				return fmt.Errorf("starting %d would run %d workers; the worker cap is %d (agents.max_workers, or --max-workers) less %d reserved for the Software Factory (agents.factory_reserved_workers)", *replicas, len(live)+*replicas, max+held, held)
			}
			return fmt.Errorf("starting %d would run %d workers; the worker cap is %d (agents.max_workers, or --max-workers)", *replicas, len(live)+*replicas, max)
		}
		for range *replicas {
			so := fleet.SpawnOptions{Exe: exe, Repo: repo, Profile: name, Provider: *providerName, Model: *model, Stay: *stay, StayIdleMax: *stayIdle, Drain: *drain, MaxWorkers: spawnMax,
				WebControls: *webControls, GuardrailsOff: *webControls && *allowOff, AskOff: *askOff}
			so.Grant = grantDoc
			if adhocProfile != nil {
				so.Prompt, so.Tools, so.Claim, so.To, so.Publish, so.ReadOnly = *adhoc.prompt, splitList(*adhoc.tools), *adhoc.claim, *adhoc.to, *adhoc.publish, *adhoc.readOnly
			}
			id, err := reg.Spawn(so)
			if err != nil {
				return err
			}
			started = append(started, id)
		}
		return nil
	}); err != nil {
		return 1, err
	}
	if failed := reportStarted(reg, started, stdout); failed > 0 {
		return 1, fmt.Errorf("%d of %d workers failed to start", failed, len(started))
	}
	return 0, nil
}

// startProfile loads the named profile (or takes the ad hoc one) for
// `belai agent start` and runs the preflight checks a worker would fail on.
// It returns the name the workers are spawned with.
func startProfile(name string, adhocProfile *agentprofile.AgentProfile, repo string, askOff bool, settings config.Settings, pol posture.Policy) (string, error) {
	var p agentprofile.AgentProfile
	if adhocProfile != nil {
		name, p = adhocProfile.Name, *adhocProfile
	} else {
		var err error
		if p, err = agentprofile.Load(name); err != nil {
			return "", err
		}
	}
	if err := fleet.Preflight(p, settings, pol); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	if askOff {
		if err := fleet.PreflightAskOff(p, settings, pol); err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
	}
	if err := fleet.CheckRepo(p, repo); err != nil {
		return "", err
	}
	return name, nil
}

// reportStarted waits briefly for each started worker to register, so a
// worker that fails its own start is reported here rather than discovered
// later, prints each one's state and returns how many failed.
func reportStarted(reg *fleet.Registry, started []string, stdout io.Writer) (failed int) {
	reg.WaitStarted(started, 8*time.Second)
	for _, id := range started {
		rec, err := reg.Get(id)
		switch {
		case err != nil:
			fmt.Fprintf(stdout, "%s  not registered yet; see `belai agent logs %s`\n", id, id)
		case !rec.State.Live():
			failed++
			fmt.Fprintf(stdout, "%s  %s: %s\n", id, rec.State, rec.Reason)
		default:
			fmt.Fprintf(stdout, "%s  %s\n", id, rec.State)
		}
	}
	return failed
}

func agentPS(stdout io.Writer, all, asJSON bool) (int, error) {
	store, _ := kanban.OpenDefault()
	reg, err := fleet.OpenRegistry(store)
	if err != nil {
		return 1, err
	}
	recs, err := reg.List()
	if err != nil {
		return 1, err
	}
	reg.Prune(7 * 24 * time.Hour)
	var shown []fleet.Record
	for _, r := range recs {
		if all || r.State.Live() {
			shown = append(shown, r)
		}
	}
	if asJSON {
		return 0, jsonOut(stdout, shown)
	}
	if len(shown) == 0 {
		fmt.Fprintln(stdout, "no workers running")
		return 0, nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tPROFILE\tSTATE\tITEM\tDONE\tFAILED\tBEAT\tREPO")
	now := time.Now()
	for _, r := range shown {
		beat := "-"
		if r.Beat > 0 {
			beat = now.Sub(time.UnixMilli(r.Beat)).Round(time.Second).String()
		}
		item := r.Item
		if item == "" {
			item = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%s\t%s\n", r.ID, r.Profile, r.State, item, r.Done, r.Failed, beat, r.Repo)
	}
	return 0, tw.Flush()
}

func agentStop(ref string, all bool, stdout io.Writer) (int, error) {
	store, _ := kanban.OpenDefault()
	reg, err := fleet.OpenRegistry(store)
	if err != nil {
		return 1, err
	}
	var recs []fleet.Record
	if all {
		recs, err = reg.Live()
	} else {
		recs, err = reg.Resolve(ref)
	}
	if err != nil {
		return 1, err
	}
	if len(recs) == 0 {
		fmt.Fprintln(stdout, "no workers running")
	}
	// Every worker stops at once, each with time to commit and push its work in
	// progress: a machine being stopped or relaunched waits for all of them, so
	// one at a time would multiply the wait by the number of workers.
	errs := make([]error, len(recs))
	var wg sync.WaitGroup
	for i, r := range recs {
		wg.Go(func() { errs[i] = reg.Stop(r, agentStopGrace) })
	}
	wg.Wait()
	for i, r := range recs {
		if errs[i] != nil {
			return 1, errs[i]
		}
		fmt.Fprintf(stdout, "%s stopped\n", r.ID)
	}
	return 0, nil
}

// agentStopGrace is how long a stopped worker has to commit, push its work in
// progress and hand its card back before it is killed.
const agentStopGrace = 45 * time.Second

func agentLogs(ctx context.Context, ref string, lines int, follow bool, stdout io.Writer) (int, error) {
	store, _ := kanban.OpenDefault()
	reg, err := fleet.OpenRegistry(store)
	if err != nil {
		return 1, err
	}
	recs, err := reg.Resolve(ref)
	if err != nil {
		return 1, err
	}
	rec := recs[0]
	path := filepath.Join(reg.LogDir(), rec.ID+".log")
	f, err := os.Open(path) // nosec GOSEC-G304 -- a file the user named on the belai command line
	if err != nil {
		return 1, fmt.Errorf("no log for %s (a foreground worker logs to its terminal)", rec.ID)
	}
	defer f.Close()
	var tail []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20) // nosec GOSEC-G407 -- a read or scanner buffer, not a cipher IV or nonce
	for sc.Scan() {
		tail = append(tail, sc.Text())
		if len(tail) > lines {
			tail = tail[1:]
		}
	}
	for _, l := range tail {
		fmt.Fprintln(stdout, cleanLog(l))
	}
	if !follow {
		return 0, nil
	}
	r := bufio.NewReader(f)
	for ctx.Err() == nil {
		line, err := r.ReadString('\n')
		if line != "" {
			fmt.Fprint(stdout, cleanLog(line))
		}
		if err == io.EOF {
			if cur, gerr := reg.Get(rec.ID); gerr == nil && !cur.State.Live() {
				return 0, nil
			}
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if err != nil {
			return 1, err
		}
	}
	return 0, nil
}

// cleanLog strips escape sequences and control and bidi runes, so a log line
// can never drive the reader's terminal.
func cleanLog(s string) string {
	s = ansi.Strip(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
		case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func jsonOut(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// workerModel picks the provider and model a worker runs on when no flag
// names them: the settings file, then the saved TUI selection (state.json) —
// the same order the TUI uses — so a worker runs on the model the user chose,
// not on whichever provider happens to have a key in the environment. A
// profile's own provider/model still overrides this afterwards.
func workerModel(flagProvider, flagModel string, s config.Settings, loadState func() (config.State, error)) (provider, model string) {
	if flagProvider != "" || flagModel != "" {
		return flagProvider, flagModel
	}
	return config.SelectedModel(s, loadState)
}

// agentPause asks the workers a ref names to pause or resume. A paused worker
// finishes the card it holds and claims nothing until resumed.
func agentPause(ref string, pause bool, stdout io.Writer) (int, error) {
	store, _ := kanban.OpenDefault()
	reg, err := fleet.OpenRegistry(store)
	if err != nil {
		return 1, err
	}
	recs, err := reg.Resolve(ref)
	if err != nil {
		return 1, err
	}
	n := 0
	for _, r := range recs {
		if !r.State.Live() {
			continue
		}
		if err := reg.SetPaused(r.ID, pause); err != nil {
			return 1, err
		}
		if pause {
			fmt.Fprintf(stdout, "%s will pause after its current card\n", r.ID)
		} else {
			fmt.Fprintf(stdout, "%s resumed\n", r.ID)
		}
		n++
	}
	if n == 0 {
		fmt.Fprintln(stdout, "no workers running")
	}
	return 0, nil
}
