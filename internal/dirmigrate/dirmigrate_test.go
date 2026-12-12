// nosec GOSEC-G304 -- test paths are under t.TempDir, testdata, this repository or a fixture home the test built

package dirmigrate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, body string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s still exists (err=%v)", path, err)
	}
}

var (
	old   = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	newer = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	now   = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
)

func TestMergeRenamesWhenDestinationMissing(t *testing.T) {
	d := t.TempDir()
	src, dst := filepath.Join(d, OldDirName), filepath.Join(d, DirName)
	write(t, filepath.Join(src, "credentials.json"), "creds", old)
	res, err := Merge(src, dst, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Moved != 1 || res.Conflicts != 0 {
		t.Fatalf("res = %+v", res)
	}
	if got := read(t, filepath.Join(dst, "credentials.json")); got != "creds" {
		t.Fatalf("got %q", got)
	}
	gone(t, src)
}

func TestMergeMissingSourceIsNoop(t *testing.T) {
	d := t.TempDir()
	res, err := Merge(filepath.Join(d, OldDirName), filepath.Join(d, DirName), now)
	if err != nil || res.Moved != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	gone(t, filepath.Join(d, DirName))
}

// The rule the user asked for: an existing ~/.vulnesis never loses newer data.
func TestMergeNeverClobbersNewerDestination(t *testing.T) {
	d := t.TempDir()
	src, dst := filepath.Join(d, OldDirName), filepath.Join(d, DirName)
	write(t, filepath.Join(src, "belai", "projects.json"), "old-src", old)
	write(t, filepath.Join(dst, "belai", "projects.json"), "new-dst", newer)

	res, err := Merge(src, dst, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dst, "belai", "projects.json")); got != "new-dst" {
		t.Fatalf("live copy = %q, want the newer destination", got)
	}
	if res.Conflicts != 1 || res.Kept == "" {
		t.Fatalf("res = %+v", res)
	}
	if got := read(t, filepath.Join(res.Kept, "belai", "projects.json")); got != "old-src" {
		t.Fatalf("kept copy = %q", got)
	}
	gone(t, src)
}

func TestMergeNewerSourceWinsAndOlderDestinationIsKept(t *testing.T) {
	d := t.TempDir()
	src, dst := filepath.Join(d, OldDirName), filepath.Join(d, DirName)
	write(t, filepath.Join(src, "belai", "settings.json"), "new-src", newer)
	write(t, filepath.Join(dst, "belai", "settings.json"), "old-dst", old)

	res, err := Merge(src, dst, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dst, "belai", "settings.json")); got != "new-src" {
		t.Fatalf("live copy = %q, want the newer source", got)
	}
	if got := read(t, filepath.Join(res.Kept, "belai", "settings.json")); got != "old-dst" {
		t.Fatalf("kept copy = %q", got)
	}
}

func TestMergeKeepsEntriesOnlyOneSideHas(t *testing.T) {
	d := t.TempDir()
	src, dst := filepath.Join(d, OldDirName), filepath.Join(d, DirName)
	write(t, filepath.Join(src, "memory.yaml"), "mem", old)
	write(t, filepath.Join(src, "belai", "sessions", "a.jsonl"), "a", old)
	write(t, filepath.Join(dst, "belai", "cache", "probe.json"), "probe", newer)

	res, err := Merge(src, dst, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Conflicts != 0 || res.Kept != "" {
		t.Fatalf("res = %+v", res)
	}
	for path, want := range map[string]string{
		"memory.yaml":            "mem",
		"belai/sessions/a.jsonl": "a",
		"belai/cache/probe.json": "probe",
	} {
		if got := read(t, filepath.Join(dst, path)); got != want {
			t.Fatalf("%s = %q, want %q", path, got, want)
		}
	}
	gone(t, filepath.Join(dst, ConflictsDirName))
	gone(t, src)
}

func TestRunRecordsAndNeverRunsAgain(t *testing.T) {
	home := t.TempDir()
	cache := t.TempDir()
	proj := t.TempDir()
	write(t, filepath.Join(home, OldDirName, "credentials.json"), "creds", old)
	write(t, filepath.Join(cache, "vulnetix", "sast", "x"), "x", old)
	write(t, filepath.Join(proj, OldDirName, "sbom.cdx.json"), "{}", old)

	o := Options{Version: "v0.1.0-rc.1", Home: home, CacheDir: cache, Projects: []string{proj}, Now: now}
	notes, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 3 {
		t.Fatalf("notes = %q", notes)
	}
	read(t, filepath.Join(home, DirName, "credentials.json"))
	read(t, filepath.Join(cache, "vulnesis", "sast", "x"))
	read(t, filepath.Join(proj, DirName, "sbom.cdx.json"))
	gone(t, filepath.Join(home, DirName+".migrate.lock"))

	var cfg struct {
		Migrations map[string]Record `json:"migrations"`
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(home, DirName, "config.json"))), &cfg); err != nil {
		t.Fatal(err)
	}
	h := cfg.Migrations[HomeKey]
	if h.Version != "v0.1.0-rc.1" || h.Date != "2026-12-06T12:00:00Z" {
		t.Fatalf("home record = %+v", h)
	}
	if _, ok := cfg.Migrations[ProjectKey(proj)]; !ok {
		t.Fatalf("project not recorded: %v", cfg.Migrations)
	}

	// A .vulnetix that reappears is left alone: the key says it is done.
	write(t, filepath.Join(home, OldDirName, "late"), "late", newer)
	write(t, filepath.Join(proj, OldDirName, "late"), "late", newer)
	notes, err = Run(o)
	if err != nil || len(notes) != 0 {
		t.Fatalf("second run notes=%q err=%v", notes, err)
	}
	read(t, filepath.Join(home, OldDirName, "late"))
	read(t, filepath.Join(proj, OldDirName, "late"))
}

func TestRunKeepsOtherConfigKeys(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, DirName, "config.json"), `{"other":{"a":1}}`, old)
	if _, err := Run(Options{Version: "v1", Home: home, CacheDir: t.TempDir(), Now: now}); err != nil {
		t.Fatal(err)
	}
	got := read(t, filepath.Join(home, DirName, "config.json"))
	if !strings.Contains(got, `"other"`) || !strings.Contains(got, HomeKey) {
		t.Fatalf("config = %s", got)
	}
}

func TestRunSkipsWhileAnotherStartHoldsTheLock(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, OldDirName, "x"), "x", old)
	write(t, filepath.Join(home, DirName+".migrate.lock"), "1", now)
	notes, err := Run(Options{Version: "v1", Home: home, CacheDir: t.TempDir(), Now: now})
	if err != nil || len(notes) != 0 {
		t.Fatalf("notes=%q err=%v", notes, err)
	}
	read(t, filepath.Join(home, OldDirName, "x"))
	if (Store{Path: filepath.Join(home, DirName, "config.json")}).Done(HomeKey) {
		t.Fatal("recorded a migration it did not run")
	}
}

func TestRunTakesOverAStaleLock(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, OldDirName, "x"), "x", old)
	write(t, filepath.Join(home, DirName+".migrate.lock"), "1", now.Add(-time.Hour))
	if _, err := Run(Options{Version: "v1", Home: home, CacheDir: t.TempDir(), Now: now}); err != nil {
		t.Fatal(err)
	}
	read(t, filepath.Join(home, DirName, "x"))
}

func TestProjectRootsFindsTheWorkTree(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	got := ProjectRoots(sub)
	if len(got) != 2 || got[0] != sub || got[1] != repo {
		t.Fatalf("roots = %q", got)
	}
	if got := ProjectRoots(repo); len(got) != 1 {
		t.Fatalf("roots at the root = %q", got)
	}
}

// The 2026-12-06 incident: one tool migrated, an older tool still running
// recreated a small ~/.vulnetix, and the other tool, finding no record in its
// own store, merged that skeleton over the moved data. The host file is
// shared, so the second tool must see the first tool's record and leave the
// skeleton alone.
func TestSecondToolDoesNotMergeASkeletonOverMovedData(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, OldDirName, "belai", "memory", "a.jsonl"), "full history", old)
	if _, err := Run(Options{Version: "cli", Home: home, CacheDir: t.TempDir(), Now: now}); err != nil {
		t.Fatal(err)
	}
	// An older belai, still on the old path, writes a fresh small file.
	write(t, filepath.Join(home, OldDirName, "belai", "memory", "a.jsonl"), "x", now)

	own := Store{Path: filepath.Join(home, DirName, "belai", "settings.json")}
	notes, err := Run(Options{Version: "belai", Home: home, CacheDir: t.TempDir(), Store: own, Now: now.Add(time.Hour)})
	if err != nil || len(notes) != 0 {
		t.Fatalf("notes=%q err=%v", notes, err)
	}
	if got := read(t, filepath.Join(home, DirName, "belai", "memory", "a.jsonl")); got != "full history" {
		t.Fatalf("live = %q: the skeleton was merged over the moved data", got)
	}
	gone(t, filepath.Join(home, DirName, ConflictsDirName))
}

func TestOwnStoreAlsoRecordsInTheHostFile(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, OldDirName, "x"), "x", old)
	own := Store{Path: filepath.Join(home, DirName, "belai", "settings.json")}
	if _, err := Run(Options{Version: "belai", Home: home, CacheDir: t.TempDir(), Store: own, Now: now}); err != nil {
		t.Fatal(err)
	}
	if !own.Done(HomeKey) || !(Store{Path: filepath.Join(home, DirName, "config.json")}).Done(HomeKey) {
		t.Fatal("the record is not in both the tool's store and the host file")
	}
}

// A test binary must never migrate the real home.
func TestRunWithoutHomeIsANoopUnderTest(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, OldDirName, "x"), "x", old)
	t.Setenv("HOME", home)
	notes, err := Run(Options{Version: "v1"})
	if err != nil || len(notes) != 0 {
		t.Fatalf("notes=%q err=%v", notes, err)
	}
	read(t, filepath.Join(home, OldDirName, "x"))
	gone(t, filepath.Join(home, DirName))
}
