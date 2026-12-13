// nosec GOSEC-G304,GOSEC-G204 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built; tests run fixed programs (go, git, the built binaries) with argv

package fleet

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/agent"
	"github.com/vulnesis/belai/internal/agentprofile"
	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/kanban"
	"github.com/vulnesis/belai/internal/mlclassify"
	"github.com/vulnesis/belai/internal/permissions"
	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/repomemory"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/sandbox"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/sessionsync"
	"github.com/vulnesis/belai/internal/testenv"
	"github.com/vulnesis/belai/internal/tools"
)

func testEnv(t *testing.T) (*kanban.Store, *Registry) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("BELAI_HOME", home)
	t.Setenv("BELAI_WORKTREES_DIR", t.TempDir())
	// Never reach a real account: an unroutable site and sync off.
	testenv.Offline(t)
	store := kanban.Open(filepath.Join(home, "kanban"))
	return store, NewRegistry(filepath.Join(home, "agents", "run"), store)
}

func builderProfile() agentprofile.AgentProfile {
	return agentprofile.AgentProfile{
		Name: "t-builder", Description: "d", SystemPrompt: "sp", Mode: agentprofile.ModeWorker,
		Tools: []string{"Read"},
		Kanban: &agentprofile.KanbanSpec{
			Labels:      []string{"build"},
			OnSuccess:   agentprofile.Route{List: "review", Labels: []string{"needs-review"}, DropLabels: []string{"build"}},
			MaxAttempts: 2,
			Project:     "all",
		},
	}
}

func newWorker(t *testing.T, store *kanban.Store, reg *Registry, p agentprofile.AgentProfile, runner TurnRunner) *Worker {
	t.Helper()
	repo := t.TempDir()
	return &Worker{
		Profile: p, Repo: repo, Settings: offline(), Posture: posture.AllIgnore(),
		Store: store, Registry: reg, Record: Record{ID: NewID(p.Name), Profile: p.Name},
		Once: true, Runner: runner, Log: &bytes.Buffer{},
	}
}

func complete(ctx context.Context, t Turn) (run.Result, error) {
	return run.Result{StopReason: run.StopComplete, GoalSentinel: rolemanager.GoalComplete, Passes: 2}, nil
}

func TestWorkerCompletesAndRoutes(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "do it", Labels: []string{"build"}}, kanban.Provenance{})
	var got Turn
	w := newWorker(t, store, reg, builderProfile(), func(ctx context.Context, tt Turn) (run.Result, error) {
		got = tt
		return complete(ctx, tt)
	})
	if err := w.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.Claim == nil || got.Claim.Item != it.ID || got.Claim.Worker != w.Record.ID {
		t.Fatalf("claim handed to the runner: %+v", got.Claim)
	}
	after, _ := store.Get(it.ID)
	if after.List != kanban.Review || after.ClaimedBy != "" || !slices.Equal(after.Labels, []string{"needs-review"}) {
		t.Fatalf("released %+v", after)
	}
	if !strings.Contains(after.LastNote(), "completed it") {
		t.Fatalf("note %q", after.LastNote())
	}
	rec, err := reg.Get(w.Record.ID)
	if err != nil || rec.State != StateStopped || rec.Done != 1 {
		t.Fatalf("record %+v %v", rec, err)
	}
}

// A workspace that cannot be prepared gets a setup-debug turn in the trusted
// repository, with the failure attached, before the item goes back.
func TestWorkerInvestigatesSetupFailure(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "do it", Labels: []string{"build"}}, kanban.Provenance{})
	p := builderProfile()
	p.Workspace = &agentprofile.WorkspaceSpec{Isolation: agentprofile.IsolationWorktree}
	var turns []Turn
	w := newWorker(t, store, reg, p, func(ctx context.Context, tt Turn) (run.Result, error) {
		turns = append(turns, tt)
		return run.Result{StopReason: run.StopComplete, Passes: 1}, nil
	})
	if err := w.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 {
		t.Fatalf("%d turns, want one setup-debug turn", len(turns))
	}
	got := turns[0]
	if got.Workspace != nil || got.Workdir != w.Repo || !strings.Contains(got.Setup, "not a git repository") {
		t.Fatalf("setup turn: workdir %q workspace %v setup %q", got.Workdir, got.Workspace, got.Setup)
	}
	if got.Claim == nil || got.Claim.Item != it.ID {
		t.Fatalf("claim %+v", got.Claim)
	}
	after, _ := store.Get(it.ID)
	note := after.LastNote()
	if after.List != kanban.Backlog || after.Attempts != 1 || after.ClaimedBy != "" ||
		!strings.Contains(note, "could not be prepared") || !strings.Contains(note, "investigated it") {
		t.Fatalf("released %+v note %q", after, note)
	}
}

// A worker mirrors each item's transcript, so the session id on the item's
// notes opens on the website. The server here is loopback.
func TestWorkerMirrorsItsSession(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "do it", Labels: []string{"build"}}, kanban.Provenance{})
	var mu sync.Mutex
	put := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if _, id, ok := strings.Cut(r.URL.Path, "/sessions/"); ok && r.Method == http.MethodPut && !strings.Contains(id, "/") {
			mu.Lock()
			put[id] = true
			mu.Unlock()
		}
		rw.Header().Set("Content-Type", "application/json")
		rw.Write([]byte(`{"lastSeq":-1}`))
	}))
	defer srv.Close()
	client, err := sessionsync.NewClient(sessionsync.BaseURL(srv.URL), func() (string, error) { return "ApiKey org:hex", nil }, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	w := newWorker(t, store, reg, builderProfile(), complete)
	w.Sessions = session.NewStoreAt(t.TempDir())
	w.Sync = client
	w.Runner = func(ctx context.Context, tt Turn) (run.Result, error) {
		tr := w.transcript(tt)
		tr.user(workPrompt)
		res, err := complete(ctx, tt)
		tr.finish(ctx, res, err)
		return res, err
	}
	if err := w.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _ := store.Get(it.ID)
	sid := w.Record.Session
	if sid == "" {
		t.Fatalf("no session recorded for %s", after.Short())
	}
	mu.Lock()
	defer mu.Unlock()
	if !put[sid] {
		t.Fatalf("session %s was not registered on the website; saw %v", sid, put)
	}
}

// A worker skips an item it failed only until someone touches it: moving it
// back or assigning it is a deliberate retry.
func TestWorkerRetakesAFailedItemOnceItIsTouched(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "hard", Labels: []string{"build"}}, kanban.Provenance{})
	runs := 0
	w := newWorker(t, store, reg, builderProfile(), func(ctx context.Context, tt Turn) (run.Result, error) {
		runs++
		return run.Result{StopReason: run.StopStalled, Passes: 1}, nil
	})
	w.Run(context.Background())
	w.Run(context.Background())
	if runs != 1 {
		t.Fatalf("%d runs before anyone touched it, want 1", runs)
	}
	time.Sleep(2 * time.Millisecond) // Updated is in ms
	if _, err := store.Move(it.ID, kanban.Backlog, "moved on the website", ""); err != nil {
		t.Fatal(err)
	}
	w.Run(context.Background())
	if runs != 2 {
		t.Fatalf("%d runs after it was moved back, want 2", runs)
	}
}

func TestWorkerFailureRetriesThenBlocks(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "hard", Labels: []string{"build"}}, kanban.Provenance{})
	fail := func(ctx context.Context, tt Turn) (run.Result, error) {
		return run.Result{StopReason: run.StopStalled, Passes: 3}, nil
	}
	w := newWorker(t, store, reg, builderProfile(), fail)
	w.Run(context.Background())
	after, _ := store.Get(it.ID)
	if after.List != kanban.Backlog || after.Attempts != 1 || !strings.Contains(after.LastNote(), "stalled") {
		t.Fatalf("first failure: %+v", after)
	}
	// The same worker never takes back an item it failed.
	if err := w.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if again, _ := store.Get(it.ID); again.Attempts != 1 {
		t.Fatal("the worker retried its own failed item")
	}
	// A second worker fails it too: max_attempts 2, so it is blocked.
	var notified []string
	w2 := newWorker(t, store, reg, builderProfile(), fail)
	w2.Notify = func(e string) { notified = append(notified, e) }
	w2.Run(context.Background())
	after, _ = store.Get(it.ID)
	if after.List != kanban.Blocked || after.Attempts != 2 {
		t.Fatalf("second failure: %+v", after)
	}
	if !slices.Contains(notified, "worker_blocked") {
		t.Fatal("no worker_blocked notification")
	}
}

func TestWorkerBlocksOnWithheldAsksAndItems(t *testing.T) {
	store, reg := testEnv(t)
	asks, _, _ := store.Add(kanban.ItemInput{Title: "needs bash", Labels: []string{"build"}}, kanban.Provenance{})
	w := newWorker(t, store, reg, builderProfile(), func(ctx context.Context, tt Turn) (run.Result, error) {
		return run.Result{StopReason: run.StopWithheld, AsksWithheld: []string{"Bash"}}, nil
	})
	w.Run(context.Background())
	got, _ := store.Get(asks.ID)
	if got.List != kanban.Blocked || !strings.Contains(got.LastNote(), "needs permission: Bash") {
		t.Fatalf("asks: %+v", got)
	}

	bad, _, _ := store.Add(kanban.ItemInput{Title: "injected", Labels: []string{"build"}}, kanban.Provenance{})
	w = newWorker(t, store, reg, builderProfile(), func(ctx context.Context, tt Turn) (run.Result, error) {
		return run.Result{}, &agent.ItemWithheldError{Item: tt.Item.Short(), Sentinel: rolemanager.SentinelPromptInjection}
	})
	w.Run(context.Background())
	got, _ = store.Get(bad.ID)
	if got.List != kanban.Blocked || !strings.Contains(got.LastNote(), "withheld") {
		t.Fatalf("withheld: %+v", got)
	}
}

func TestWorkerLeavesAnItemWhoseLeaseWasLost(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "taken back", Labels: []string{"build"}}, kanban.Provenance{})
	p := builderProfile()
	p.Kanban.Lease = "1m"
	w := newWorker(t, store, reg, p, func(ctx context.Context, tt Turn) (run.Result, error) {
		// A human releases the claim mid-turn; the next renewal notices.
		if _, err := store.Unclaim(tt.Item.ID, "taken back", "human", false); err != nil {
			return run.Result{}, err
		}
		if err := store.Renew(tt.Item.ID, tt.Claim.Worker, time.Minute); !errors.Is(err, kanban.ErrLeaseLost) {
			t.Errorf("renew after unclaim: %v", err)
		}
		return complete(ctx, tt)
	})
	w.Run(context.Background())
	got, _ := store.Get(it.ID)
	if rec, _ := reg.Get(w.Record.ID); rec.Item != "" {
		t.Fatalf("record still shows %s after the lease was lost", rec.Item)
	}
	if got.List != kanban.Backlog || got.ClaimedBy != "" {
		t.Fatalf("item %+v", got)
	}
}

func TestRegistryReserveAndDeadWorkers(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "orphan"}, kanban.Provenance{})
	dead := Record{ID: "dead-1", Profile: "p", PID: 1 << 30, State: StateWorking, Started: 1}
	if err := reg.Save(dead); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(kanban.ClaimRequest{Worker: "dead-1", Lease: time.Minute}); err != nil {
		t.Fatal(err)
	}
	recs, err := reg.List()
	if err != nil || len(recs) != 1 || recs[0].State != StateFailed {
		t.Fatalf("list %+v %v", recs, err)
	}
	if got, _ := store.Get(it.ID); got.ClaimedBy != "" || got.List != kanban.Backlog {
		t.Fatalf("dead worker's claim kept: %+v", got)
	}
	me := Record{ID: "me-1", Profile: "p", PID: os.Getpid(), State: StateIdle}
	if err := reg.Reserve(me, 1); err != nil {
		t.Fatal(err)
	}
	if err := reg.Reserve(Record{ID: "me-2", Profile: "p", PID: os.Getpid(), State: StateIdle}, 1); !errors.Is(err, ErrFull) {
		t.Fatalf("second reserve: %v", err)
	}
	if !ValidID("belai-builder-3f9a2c") || ValidID("../x") || ValidID("") {
		t.Fatal("ValidID")
	}
}

func TestNarrowGlobsMCP(t *testing.T) {
	root := t.TempDir()
	reg := tools.NewRegistry(&tools.Read{Root: root}, &tools.Write{Root: root})
	if got := NarrowTools(reg, []string{"Read"}).Names(); !slices.Equal(got, []string{"Read"}) {
		t.Fatalf("narrow %v", got)
	}
	if got := NarrowTools(reg, nil).Names(); len(got) != 2 {
		t.Fatalf("empty allowlist narrowed: %v", got)
	}
}

func TestPreflightFailsClosed(t *testing.T) {
	p := builderProfile()
	off := false
	if err := Preflight(p, config.Settings{Agents: &config.AgentsSettings{Enabled: &off}}, posture.Defaults()); err == nil {
		t.Fatal("agents.enabled off ignored")
	}
	if err := Preflight(p, config.Settings{Kanban: &off}, posture.Defaults()); err == nil {
		t.Fatal("kanban off ignored")
	}
	bash := builderProfile()
	bash.Tools = []string{"Bash"}
	bash.Autonomy = agentprofile.AutonomyAutonomous
	bash.Budget = &agentprofile.BudgetSpec{MaxPassesPerItem: 2}
	bash.Workspace = &agentprofile.WorkspaceSpec{Isolation: agentprofile.IsolationWorktree}
	if err := Preflight(bash, config.Settings{}, posture.AllIgnore()); err == nil {
		t.Fatal("an autonomous Bash worker started with the sandbox off")
	}
	// A models-kind classifier with no phase model in this build falls back
	// to the LLM sentinel, as the TUI does, so the worker starts.
	if !mlclassify.Embedded() {
		s := config.Settings{Classifier: &config.ClassifierSettings{Kind: "models"}}
		if err := Preflight(p, s, posture.Defaults()); err != nil {
			t.Fatalf("a models-kind classifier with no phase model refused the worker: %v", err)
		}
	}
	single := builderProfile()
	single.Mode, single.Kanban = agentprofile.ModeSingle, nil
	if err := Preflight(single, config.Settings{}, posture.Defaults()); err == nil {
		t.Fatal("a non-worker profile passed preflight")
	}
}

func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.invalid"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	os.WriteFile(filepath.Join(dir, "README"), []byte("hi\n"), 0o644)
	for _, args := range [][]string{{"add", "README"}, {"commit", "--no-gpg-sign", "-q", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func TestWorktreeLifecycleIsHardened(t *testing.T) {
	testEnv(t)
	repo := gitRepo(t)
	// A repository hook must never run on a worker's account.
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := filepath.Join(repo, ".git", "hooks", "post-checkout")
	os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755)
	os.WriteFile(filepath.Join(repo, ".git", "hooks", "pre-commit"), []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755)

	it := kanban.Item{ID: "3f9a2c00-0000-4000-8000-000000000000", Title: "t"}
	ctx := context.Background()
	ws, err := PrepareWorktree(ctx, repo, it, "")
	if err != nil {
		t.Fatal(err)
	}
	if ws.Branch != "belai/K-3f9a2c/a1" || strings.HasPrefix(ws.Dir, repo) {
		t.Fatalf("workspace %+v", ws)
	}
	os.WriteFile(filepath.Join(ws.Dir, "new.txt"), []byte("x\n"), 0o644)
	n, err := ws.Commit(ctx, "belai: test")
	if err != nil || n != 1 {
		t.Fatalf("commit %d %v", n, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a repository hook ran")
	}
	log, _ := exec.Command("git", "-C", repo, "log", "--format=%s", ws.Branch).CombinedOutput()
	if !strings.Contains(string(log), "belai: test") {
		t.Fatalf("branch log %s", log)
	}

	// A second attempt checks out the same branch.
	it.Branch = ws.Branch
	if err := ws.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	ws2, err := PrepareWorktree(ctx, repo, it, "")
	if err != nil || ws2.Branch != ws.Branch {
		t.Fatalf("reuse %v %v", ws2, err)
	}
	if _, err := os.Stat(filepath.Join(ws2.Dir, "new.txt")); err != nil {
		t.Fatal("the branch's work is missing")
	}
	// A rewritten .git pointer stops every later git call.
	os.WriteFile(filepath.Join(ws2.Dir, ".git"), []byte("gitdir: /tmp/evil\n"), 0o644)
	os.WriteFile(filepath.Join(ws2.Dir, "more.txt"), []byte("x\n"), 0o644)
	if _, err := ws2.Commit(ctx, "x"); err == nil {
		t.Fatal("committed through a tampered .git file")
	}
	ws2.Remove(ctx)

	for _, branch := range []string{"main", "belai/--upload-pack=x", "belai/nope", "belai/K-3f9a2c/a01", "belai/K-000000/a9"} {
		it.Branch = branch
		if _, err := PrepareWorktree(ctx, repo, it, ""); err == nil {
			t.Errorf("branch %q accepted", branch)
		}
	}
	// A recorded branch that was deleted starts the item fresh, on the next
	// free attempt name (a1 still exists).
	it.Branch = "belai/K-3f9a2c/a9"
	ws3, err := PrepareWorktree(ctx, repo, it, "")
	if err != nil || ws3.Branch != "belai/K-3f9a2c/a2" {
		t.Fatalf("deleted branch: %v %v", ws3, err)
	}
	if _, err := os.Stat(filepath.Join(ws3.Dir, "new.txt")); err == nil {
		t.Fatal("a fresh start carried the old branch's work")
	}
	ws3.Remove(ctx)
	it.Branch = ""
	if _, err := PrepareWorktree(ctx, repo, it, "--orphan"); err == nil {
		t.Error("option-shaped base accepted")
	}
}

func TestMemoryAppendIsCapped(t *testing.T) {
	testEnv(t)
	now := time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC)
	for i := range 50 {
		AppendMemory("belai:builder", []string{strings.Repeat("x", 100) + string(rune('a'+i%26))}, 1024, now)
	}
	got := ReadMemoryN("belai:builder", 1024)
	if len(got) > 1024 || !strings.Contains(got, "2026-09-28") {
		t.Fatalf("memory %d bytes", len(got))
	}
	lessons := ParseLessons("1. use go test ./...\n- NONE\n* keep diffs small\n\nthird\nfourth")
	if len(lessons) != 3 || lessons[0] != "use go test ./..." {
		t.Fatalf("lessons %q", lessons)
	}
	if err := ClearMemory("belai:builder"); err != nil || ReadMemory("belai:builder") != "" {
		t.Fatal("clear")
	}
	// Clear queued a tombstone per lesson for replication.
	root, _ := memoryRoot()
	pending, _, _ := repomemory.Outbox(root, 0, 1000)
	tombs := 0
	for _, n := range pending {
		if n.DeletedAt != 0 && n.Scope == repomemory.ScopeProfile {
			tombs++
		}
	}
	if tombs == 0 {
		t.Fatal("clear sent no tombstones")
	}
}

// A fresh machine (a Pix Sandbox) has no .md: the lessons come back from the
// replicated store, and a console delete (a tombstone) removes one.
func TestMemoryReadsTheReplicatedStore(t *testing.T) {
	testEnv(t)
	root, _ := memoryRoot()
	now := time.Now().UnixMilli()
	n := repomemory.Note{NoteID: repomemory.NewNoteID(time.Now()), Scope: repomemory.ScopeProfile, ScopeKey: "belai-builder",
		Text: "run go vet before committing", CreatedAt: now, HostID: "web"}
	if _, err := repomemory.Apply(root, []repomemory.Note{n}); err != nil {
		t.Fatal(err)
	}
	if got := ReadMemory("belai:builder"); !strings.Contains(got, "run go vet") {
		t.Fatalf("memory = %q", got)
	}
	n.DeletedAt, n.UpdatedAt = now+1, now+1
	if _, err := repomemory.Apply(root, []repomemory.Note{n}); err != nil {
		t.Fatal(err)
	}
	if got := ReadMemory("belai:builder"); got != "" {
		t.Fatalf("a deleted lesson is still read: %q", got)
	}
}

// offline is settings with board sync off.
func offline() config.Settings {
	f := false
	return config.Settings{Sync: &config.SyncSettings{Enabled: &f}}
}

func TestPublishNeedsAForgeOrigin(t *testing.T) {
	testEnv(t)
	repo := gitRepo(t)
	ws, err := PrepareWorktree(context.Background(), repo, kanban.Item{ID: "5f9a2c00-0000-4000-8000-000000000000", Title: "t"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Remove(context.Background())
	if _, err := ws.PublishBranch(context.Background(), "t", "b"); err == nil || !strings.Contains(err.Error(), "no GitHub, GitLab, Gitea or Forgejo origin") {
		t.Fatalf("publish without origin: %v", err)
	}
}

// errorLineOtherThan reports an "error:" line in out that does not name
// tolerated (an empty tolerated accepts none).
func errorLineOtherThan(out, tolerated string) bool {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "error:") && (tolerated == "" || !strings.Contains(line, tolerated)) {
			return true
		}
	}
	return false
}

// The model's own git must work inside the OS sandbox — status, diff, log,
// commit on its branch — while the repository's config, hooks and every
// other ref stay out of its reach. The repository lives under /tmp, which
// the sandbox replaces with a private tmpfs: exactly the layout that left
// agents with "not a git repository".
func TestWorktreeGitInsideTheSandbox(t *testing.T) {
	if name, _ := sandbox.Backend(); name == "" {
		t.Skip("no sandbox backend")
	}
	worktreeGitInsideTheSandbox(t, nil, "")
}

// The same under Landlock, which has no mount layering and no per-name
// rights: git must still commit, log and diff there, and commit must print
// nothing on stderr. A bubblewrap that cannot work goes first
// on PATH so the probe falls through to Landlock. The repository is made
// outside /tmp, as a real one is: Landlock has no private /tmp, and a
// read-only path beneath the host's /tmp would make its top read-only, which
// a commit signed by the developer's own git config needs (its signing buffer
// is a temporary file).
func TestWorktreeGitInsideTheSandboxUnderLandlock(t *testing.T) {
	// Before the first t.TempDir, which fixes where every later one goes.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	outside, err := os.MkdirTemp(home, ".belai-landlock-test-")
	if err != nil {
		t.Skipf("the home directory is not writable: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(outside) })
	t.Setenv("TMPDIR", outside)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bwrap"), []byte("#!/bin/sh\necho 'bwrap: No permissions to create new namespace' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	sandbox.ResetProbeForTests()
	t.Cleanup(sandbox.ResetProbeForTests)
	if name, _ := sandbox.Backend(); name != "landlock" {
		t.Skipf("no Landlock here: %s", sandbox.BackendProblem())
	}
	// git commit ends by deleting AUTO_MERGE through a ref transaction, and
	// git 2.56 locks packed-refs for any deletion. The model's git runs
	// on a private common dir with its own packed-refs, so the lock is taken
	// where it may write and commit says nothing.
	worktreeGitInsideTheSandbox(t, []string{"TMPDIR=/tmp"}, "")
}

// worktreeGitInsideTheSandbox is the body of both tests; extraEnv is added to
// the sandboxed commands' environment, and an error line naming tolerated is
// not a failure.
func worktreeGitInsideTheSandbox(t *testing.T, extraEnv []string, tolerated string) {
	t.Helper()
	if sandbox.Nested() {
		t.Skip("already inside a Belai sandbox: a nested sandbox cannot see the outer one's private /tmp")
	}
	testEnv(t)
	repo := gitRepo(t)
	ctx := context.Background()
	ws, err := PrepareWorktree(ctx, repo, kanban.Item{ID: "6f9a2c00-0000-4000-8000-000000000000", Title: "t"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Remove(ctx)
	// Another item's branch, which this agent must not touch.
	other := filepath.Join(ws.commonDir, "refs", "heads", "belai", "K-aaaaaa")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "a1"), []byte(ws.Base+"\n"), 0o644)
	mounts, env := ws.Sandbox()
	pol := sandbox.Policy{Mode: sandbox.ModeRequired, Writable: []string{ws.Dir}, Mounts: mounts, Env: append(env, extraEnv...)}
	sh := func(script string) (string, error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.Dir = ws.Dir
		if _, err := sandbox.Wrap(cmd, pol); err != nil {
			t.Fatal(err)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// Without the git paths the model sees no repository at all. Not under
	// Landlock, which has no private /tmp: there the repository is readable.
	if name, _ := sandbox.Backend(); name != "landlock" {
		bare := exec.Command("sh", "-c", "git status")
		bare.Dir = ws.Dir
		sandbox.Wrap(bare, sandbox.Policy{Mode: sandbox.ModeRequired, Writable: []string{ws.Dir}})
		// Newer git words the same failure as an invalid gitfile.
		if out, err := bare.CombinedOutput(); err == nil || !(strings.Contains(string(out), "not a git repository") || strings.Contains(string(out), "does not point to a valid repository")) {
			t.Fatalf("expected the old failure without git paths: %v %s", err, out)
		}
	}
	before := ws.RootEntries()
	packedBefore, _ := os.ReadFile(filepath.Join(ws.commonDir, "packed-refs"))
	os.WriteFile(filepath.Join(ws.Dir, "agent.txt"), []byte("by the agent\n"), 0o644)
	if out, err := sh("git status --short && git add agent.txt && git commit -q -m 'agent commit' && git log --oneline -1 && git diff --stat HEAD~1"); err != nil || strings.Contains(out, "fatal:") || errorLineOtherThan(out, tolerated) {
		t.Fatalf("git inside the sandbox: %v\n%s", err, out)
	}
	// From a subdirectory of the worktree, as a shell often is, git still finds
	// its repository and knows where in the tree it stands.
	sub := filepath.Join(ws.Dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := sh("cd sub && git rev-parse --show-prefix && git rev-parse --is-inside-work-tree"); err != nil || !strings.Contains(out, "sub/") || !strings.Contains(out, "true") {
		t.Fatalf("git from a subdirectory: %v\n%s", err, out)
	}
	os.RemoveAll(sub)
	objects := filepath.Join(ws.commonDir, "objects")
	for name, script := range map[string]string{
		"move main":          "git update-ref refs/heads/main HEAD",
		"write config":       "git config user.name evil",
		"plant a hook":       "echo x > \"$(git rev-parse --git-common-dir)/hooks/post-checkout\"",
		"delete objects":     "rm -rf " + objects + "/*",
		"touch another item": "git update-ref -d refs/heads/belai/K-aaaaaa/a1",
		"rewrite main index": "echo x > " + filepath.Join(ws.commonDir, "index"),
	} {
		if out, err := sh(script); err == nil {
			t.Errorf("%s succeeded inside the sandbox: %s", name, out)
		}
	}
	if _, err := os.Stat(filepath.Join(other, "a1")); err != nil {
		t.Fatal("another item's branch was deleted")
	}
	// Nothing can be created at the top of the shared git dir, under any backend:
	// the model's git runs on a private copy of it.
	if out, err := sh("echo deadbeef > " + filepath.Join(ws.commonDir, "MERGE_HEAD")); err == nil {
		t.Fatalf("planted MERGE_HEAD at the top of the shared git dir: %s", out)
	}
	// The worktree's admin dir is what the harness's own git is pinned to, and
	// its commondir file decides which config that git trusts: the model must
	// not be able to write any of it.
	for name, script := range map[string]string{
		"rewrite commondir":     "echo " + ws.Dir + " > " + filepath.Join(ws.gitDir, "commondir"),
		"rewrite gitdir":        "echo " + ws.Dir + " > " + filepath.Join(ws.gitDir, "gitdir"),
		"rewrite HEAD":          "echo 'ref: refs/heads/other' > " + filepath.Join(ws.gitDir, "HEAD"),
		"add a worktree config": "echo '[core]' > " + filepath.Join(ws.gitDir, "config.worktree"),
		"rewrite the index":     "echo x > " + filepath.Join(ws.gitDir, "index"),
	} {
		if out, err := sh(script); err == nil {
			t.Errorf("%s succeeded inside the sandbox: %s", name, out)
		}
	}
	if got, err := git(ctx, ws.run, ws.Dir, "rev-parse", "--git-common-dir"); err != nil {
		t.Fatalf("harness git: %v", err)
	} else {
		if !filepath.IsAbs(got) {
			got = filepath.Join(ws.Dir, got)
		}
		gotReal, _ := filepath.EvalSymlinks(got)
		wantReal, _ := filepath.EvalSymlinks(ws.commonDir)
		if gotReal != wantReal {
			t.Fatalf("the harness's git was redirected to %s, want %s", gotReal, wantReal)
		}
	}
	// A stray at the top of the shared dir (from anything other than the
	// sandboxed model) is still removed by Settle.
	if err := os.WriteFile(filepath.Join(ws.commonDir, "MERGE_HEAD"), []byte("deadbeef\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := ws.Settle(before)
	if err != nil || !slices.Contains(removed, "MERGE_HEAD") {
		t.Fatalf("settle: %v %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(ws.commonDir, "MERGE_HEAD")); err == nil {
		t.Fatal("MERGE_HEAD survived")
	}
	// The shared packed-refs is the model's to read, never to change, and no
	// lock was left at the top of the shared dir.
	if packedAfter, _ := os.ReadFile(filepath.Join(ws.commonDir, "packed-refs")); !bytes.Equal(packedBefore, packedAfter) {
		t.Fatalf("the shared packed-refs changed:\n%s\n--\n%s", packedBefore, packedAfter)
	}
	for name := range ws.RootEntries() {
		if strings.HasSuffix(name, ".lock") {
			t.Fatalf("a lock was left at the top of the shared git dir: %s", name)
		}
	}
	// The harness's own index was rebuilt from the branch the model moved: what
	// the model committed is not reported as a change.
	if out, err := git(ctx, ws.run, ws.Dir, "status", "--short"); err != nil || out != "" {
		t.Fatalf("status after settle: %q %v", out, err)
	}
	// Settled, the model's commit is in the shared store: the harness sees it.
	if n := ws.FilesChanged(ctx); n != 1 {
		t.Fatalf("files changed since base: %d", n)
	}
	if out, err := exec.Command("git", "-C", repo, "cat-file", "-e", "refs/heads/"+ws.Branch+"^{commit}").CombinedOutput(); err != nil {
		t.Fatalf("the main repository cannot read the agent's commit: %s", out)
	}
	// The harness still commits what the model left, on the same branch.
	os.WriteFile(filepath.Join(ws.Dir, "more.txt"), []byte("x\n"), 0o644)
	if n, err := ws.Commit(ctx, "belai: rest"); err != nil || n != 1 || ws.FilesChanged(ctx) != 2 {
		t.Fatalf("harness commit: %d %v", n, err)
	}
}

func TestWorkerGitDenyRules(t *testing.T) {
	perms := permissions.From(nil, nil, workerGitDeny)
	for _, cmd := range []string{
		"git push origin HEAD:main",
		"cd sub && git push --force",
		"gh pr create --fill",
		"gh pr merge 12 --admin",
		"glab mr create",
		"git switch main",
		"git checkout -b other",
		"git config core.hooksPath /tmp/h",
		"git remote set-url origin evil",
		"git worktree add ../x",
		"gh pr review 12 --approve",
		"gh pr review --request-changes -b no",
		"cd sub && gh pr comment 12 --body hi",
		"gh pr merge 12 --auto --squash",
		"gh api repos/o/r/pulls/12/reviews -f event=APPROVE",
		"gh api -X POST repos/o/r/pulls/12/reviews",
		"gh api repos/o/r/issues/12/comments -f body=hi",
		"gh api repos/o/r/pulls/12/comments --method POST",
		"gh api -X PUT repos/o/r/pulls/12/merge",
		"gh api repos/o/r/pulls/12 -f auto_merge=true",
		"gh api graphql -f query='mutation{addPullRequestReview(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		"gh api graphql -f query='mutation{submitPullRequestReview(input:{event:APPROVE}){clientMutationId}}'",
		"gh api graphql -f query='mutation{enablePullRequestAutoMerge(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		"gh api graphql -f query='mutation{mergePullRequest(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		"glab mr approve 3",
		"glab mr note 3 -m hi",
	} {
		if d := perms.Evaluate("Bash", cmd); d != permissions.DecisionBlock {
			t.Errorf("%q: %s, want block", cmd, d)
		}
	}
	for _, cmd := range []string{"git status", "git diff abc..HEAD", "git add -A && git commit -m x", "git log --oneline", "go test ./...",
		"gh pr view 12", "gh pr diff 12", "gh pr checks 12", "gh pr list --state open", "gh run view 99 --log-failed",
		"gh api repos/o/r/pulls/12", "gh api repos/o/r/pulls/12/files", "glab mr view 3", "glab mr diff 3"} {
		if d := perms.Evaluate("Bash", cmd); d == permissions.DecisionBlock {
			t.Errorf("%q blocked", cmd)
		}
	}
}

func TestWorkspaceDirective(t *testing.T) {
	ws := &Workspace{Worktree: true, Branch: "belai/K-3f9a2c-a1", Base: "0123456789abcdef"}
	d := workspaceDirective(ws, true, agentprofile.PublishAgent)
	for _, want := range []string{"belai/K-3f9a2c-a1", "0123456789ab..HEAD", "PublishBranch", "not available"} {
		if !strings.Contains(d, want) {
			t.Errorf("directive lacks %q: %s", want, d)
		}
	}
	if d := workspaceDirective(ws, false, agentprofile.PublishAgent); strings.Contains(d, "call PublishBranch") || !strings.Contains(d, "not available for this run") {
		t.Errorf("unpublishable directive: %s", d)
	}
	if workspaceDirective(SharedWorkspace("/x"), true, "") != "" {
		t.Error("a shared workspace got a worktree directive")
	}
}

// An empty branch is explained, not answered with "commit the work": a
// clean worktree means the base already has it (a model once took a base
// ancestor for its own commit), and only uncommitted edits need a commit.
func TestNothingToPublishNamesTheBase(t *testing.T) {
	testEnv(t)
	repo := gitRepo(t)
	ctx := context.Background()
	ws, err := PrepareWorktree(ctx, repo, kanban.Item{ID: "6a9a2c00-0000-4000-8000-000000000000", Title: "t"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Remove(ctx)
	msg := ws.nothingToPublish(ctx).Error()
	for _, want := range []string{"no changes beyond its base " + ws.Base[:12], "merge-base --is-ancestor", "without publishing"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("clean worktree: %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "git add") {
		t.Fatalf("clean worktree told to commit: %q", msg)
	}
	if err := os.WriteFile(filepath.Join(ws.Dir, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if msg := ws.nothingToPublish(ctx).Error(); !strings.Contains(msg, "1 path(s) are changed") || !strings.Contains(msg, "git commit") {
		t.Fatalf("dirty worktree: %q", msg)
	}
}

// A turn that changes nothing on its branch is released with a plain note
// and never reaches PublishBranch.
func TestWorkerNoChangeSkipsPublish(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "already done", Labels: []string{"build"}}, kanban.Provenance{})
	p := builderProfile()
	p.Workspace = &agentprofile.WorkspaceSpec{Isolation: agentprofile.IsolationWorktree, Publish: agentprofile.PublishDraftPR}
	p.Kanban.OnSuccess = agentprofile.Route{List: "done"}
	w := newWorker(t, store, reg, p, complete)
	w.Repo = gitRepo(t)
	if err := w.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _ := store.Get(it.ID)
	if after.List != kanban.Done || !strings.Contains(after.LastNote(), "no files changed on belai/") {
		t.Fatalf("released to %s with note %q", after.List, after.LastNote())
	}
	for _, n := range after.History {
		if strings.Contains(n.Note, "pull request not opened") {
			t.Fatalf("publish was attempted: %q", n.Note)
		}
	}
}

// quickPoll is a builder profile that polls fast, so the quiet window is
// short enough to test.
func quickPoll() agentprofile.AgentProfile {
	p := builderProfile()
	p.Kanban.Poll = "10ms"
	return p
}

func runFor(t *testing.T, w *Worker, d time.Duration) (Record, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	start := time.Now()
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
	rec, err := w.Registry.Get(w.Record.ID)
	if err != nil {
		t.Fatal(err)
	}
	return rec, time.Since(start)
}

// With nothing to claim a worker exits after the quiet window, stopped, so
// it no longer takes a max_workers slot.
func TestWorkerExitsWhenNothingIsLeft(t *testing.T) {
	store, reg := testEnv(t)
	w := newWorker(t, store, reg, quickPoll(), complete)
	w.Once = false
	rec, took := runFor(t, w, 5*time.Second)
	if rec.State != StateStopped || !strings.HasPrefix(rec.Reason, "done: nothing left to claim") {
		t.Fatalf("record %+v", rec)
	}
	if took >= 5*time.Second {
		t.Fatal("the worker waited for the context instead of exiting")
	}
	if live, _ := reg.Live(); len(live) != 0 {
		t.Fatalf("still live: %+v", live)
	}
}

// -stay keeps the old standing worker: it waits until it is stopped.
func TestWorkerStayWaitsForWork(t *testing.T) {
	store, reg := testEnv(t)
	w := newWorker(t, store, reg, quickPoll(), complete)
	w.Once, w.Stay = false, true
	rec, took := runFor(t, w, 300*time.Millisecond)
	if rec.Reason != "stopped" || took < 250*time.Millisecond {
		t.Fatalf("stay worker ended after %s: %+v", took, rec)
	}
}

// A crew teammate that is still working may hand work over, so the worker
// waits for it and exits only once the teammate is done.
func TestWorkerWaitsForAWorkingTeammate(t *testing.T) {
	store, reg := testEnv(t)
	w := newWorker(t, store, reg, quickPoll(), complete)
	w.Once = false
	w.Record.Crew = "belai:delivery"
	mate := Record{ID: NewID("belai:reviewer"), Profile: "belai:reviewer", Crew: "belai:delivery",
		Repo: w.Repo, PID: os.Getpid(), State: StateWorking, Started: time.Now().UnixMilli()}
	if err := reg.Save(mate); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		mate.State = StateStopped
		_ = reg.Save(mate)
	}()
	rec, took := runFor(t, w, 5*time.Second)
	if took < 300*time.Millisecond || !strings.HasPrefix(rec.Reason, "done:") {
		t.Fatalf("exited after %s with %+v while a teammate worked", took, rec)
	}
}

// A paused worker claims nothing and does not count the wait as a dry board,
// so it stays until resumed. A pause marker is an empty file, and a resumed
// worker takes the card that was waiting.
func TestPausedWorkerClaimsNothingUntilResumed(t *testing.T) {
	store, reg := testEnv(t)
	it, _, _ := store.Add(kanban.ItemInput{Title: "wait for me", Labels: []string{"build"}}, kanban.Provenance{})
	p := builderProfile()
	p.Kanban.Poll = "50ms"
	w := newWorker(t, store, reg, p, complete)
	w.Once, w.Stay = false, true
	if err := reg.SetPaused(w.Record.ID, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = w.Run(ctx); close(done) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if rec, err := reg.Get(w.Record.ID); err == nil && rec.State == StatePaused {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rec, _ := reg.Get(w.Record.ID); rec.State != StatePaused {
		t.Fatalf("worker did not pause: %+v", rec)
	}
	if cur, _ := store.Get(it.ID); cur.ClaimedBy != "" || cur.List != kanban.Backlog {
		t.Fatalf("a paused worker claimed the card: %+v", cur)
	}

	if err := reg.SetPaused(w.Record.ID, false); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cur, _ := store.Get(it.ID); cur.List == kanban.Review {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if cur, _ := store.Get(it.ID); cur.List != kanban.Review {
		t.Fatalf("the resumed worker did not take the card: %+v", cur)
	}
}

func TestSetPausedRefusesAnUnsafeID(t *testing.T) {
	_, reg := testEnv(t)
	if err := reg.SetPaused("../x", true); err == nil {
		t.Fatal("a path was accepted as a worker id")
	}
	if reg.Paused("../x") {
		t.Fatal("an unsafe id reads as paused")
	}
	if !ValidID("a-1") || reg.Paused("a-1") {
		t.Fatal("a fresh worker is paused")
	}
}

// The model's git runs on a private admin dir and a private common dir built
// beside the worktree; the shared ones are only linked to.
func TestPrivateGitLayout(t *testing.T) {
	testEnv(t)
	repo := gitRepo(t)
	ctx := context.Background()
	ws, err := PrepareWorktree(ctx, repo, kanban.Item{ID: "6f9a2c00-0000-4000-8000-000000000000", Title: "t"}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Remove(ctx)
	// A shared packed-refs with a ref in it, as a clone leaves.
	packed := "# pack-refs with: peeled fully-peeled sorted \n" + ws.Base + " refs/heads/packed-only\n"
	if err := os.WriteFile(filepath.Join(ws.commonDir, "packed-refs"), []byte(packed), 0o644); err != nil {
		t.Fatal(err)
	}

	mounts, env := ws.Sandbox()
	priv := ws.privateGit()
	if filepath.Dir(priv) != filepath.Dir(ws.Dir) || strings.HasPrefix(priv, ws.Dir+string(os.PathSeparator)) {
		t.Fatalf("the private git dir must sit beside the worktree, not in it: %s", priv)
	}
	for _, want := range []string{"GIT_DIR=" + filepath.Join(priv, "admin"), "GIT_WORK_TREE=" + ws.Dir, "GIT_OBJECT_DIRECTORY=" + ws.privateObjects()} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %s: %v", want, env)
		}
	}
	// Only the item's refs and reflogs and the private dir are writable.
	var writable []string
	for _, m := range mounts {
		if m.Writable {
			writable = append(writable, m.Path)
		}
	}
	slices.Sort(writable)
	want := []string{
		filepath.Join(ws.commonDir, "logs", "refs", "heads", filepath.FromSlash(ws.branchDir())),
		priv,
		filepath.Join(ws.commonDir, "refs", "heads", filepath.FromSlash(ws.branchDir())),
	}
	slices.Sort(want)
	if !slices.Equal(writable, want) {
		t.Fatalf("writable mounts: %v, want %v", writable, want)
	}
	for _, m := range mounts {
		if m.Path == ws.gitDir || m.Path == ws.commonDir && m.Writable {
			t.Fatalf("the shared git dir must never be writable: %+v", m)
		}
	}

	common := filepath.Join(priv, "common")
	top, _ := os.ReadDir(ws.commonDir)
	for _, e := range top {
		p := filepath.Join(common, e.Name())
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("private common lacks %s", e.Name())
		}
		if e.Name() == "packed-refs" {
			if !fi.Mode().IsRegular() {
				t.Errorf("packed-refs must be a private copy, not a link")
			}
			continue
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s must be a link to the shared entry", e.Name())
		}
		if dest, _ := os.Readlink(p); dest != filepath.Join(ws.commonDir, e.Name()) {
			t.Errorf("%s points at %s", e.Name(), dest)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(common, "packed-refs")); string(got) != packed {
		t.Errorf("the private packed-refs must hold the shared refs, got %q", got)
	}
	admin := filepath.Join(priv, "admin")
	if fi, err := os.Lstat(filepath.Join(admin, "HEAD")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("HEAD must be a regular file, a symlink HEAD is refused by git: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(admin, "commondir")); strings.TrimSpace(string(b)) != "../common" {
		t.Errorf("commondir: %q", b)
	}

	// The rounds of one turn share the model's admin dir (its index carries the
	// work); the common dir follows the shared one.
	marker := filepath.Join(admin, "ORIG_HEAD")
	if err := os.WriteFile(marker, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.commonDir, "packed-refs"), []byte(packed+ws.Base+" refs/heads/added-later\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws.Sandbox()
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the admin dir must survive the next round: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(common, "packed-refs")); !strings.Contains(string(got), "added-later") {
		t.Errorf("the private packed-refs must follow the shared one each round: %q", got)
	}

	// Settle ends the turn: the admin dir goes, so the next turn starts from the worktree's.
	if _, err := ws.Settle(ws.RootEntries()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(admin); err == nil {
		t.Error("Settle must drop the model's admin dir")
	}
	ws.Sandbox()
	if _, err := os.Stat(marker); err == nil {
		t.Error("the next turn must get a fresh admin dir")
	}

	if err := ws.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(priv); err == nil {
		t.Error("Remove must delete the private git dir")
	}
}
