// Package dirmigrate moves the retired Vulnetix state directories to their
// Vulnesis names once per host: ~/.vulnetix to ~/.vulnesis, the user cache
// directory's vulnetix to vulnesis, and a project's .vulnetix to .vulnesis.
//
// The tools read only the Vulnesis directories; there is no fallback to the
// old ones. This migration is the only code that still names them.
//
// A merge never loses data. When the destination already exists, each entry
// is moved across on its own; when a file exists on both sides the newer one
// (by modification time) stays at the live path and the older copy is kept
// under <destination>/.migration-conflicts/<timestamp>/.
//
// Each finished migration is recorded under a key with the tool version and
// date, so it never runs again on this host: in belai's settings file
// (~/.vulnesis/belai/settings.json, passed as the Store; "migrations" there is
// the config.Settings Migrations field) and in the host file
// ~/.vulnesis/config.json that the Vulnesis CLI keeps an identical package
// for. A record in either file means done, for both tools.
package dirmigrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	// OldDirName and DirName are the retired and current state directory names.
	OldDirName = ".vulnetix"
	DirName    = ".vulnesis"

	// HomeKey names the host-wide migration of ~/.vulnetix and the user
	// cache directory.
	HomeKey = "vulnetix-to-vulnesis-home"
	// projectKeyPrefix plus a project's absolute path names that project's
	// migration.
	projectKeyPrefix = "vulnetix-to-vulnesis-project:"

	// ConflictsDirName holds the older side of every file found in both trees.
	ConflictsDirName = ".migration-conflicts"

	// lockStale is how old a lock may be before another start takes it over.
	lockStale = 10 * time.Minute
)

// Record is what the global config keeps for one finished migration.
type Record struct {
	Version   string `json:"version"`
	Date      string `json:"date"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Conflicts string `json:"conflicts,omitempty"`
}

// Result says what one Merge did.
type Result struct {
	Moved     int    // entries moved from the old tree
	Conflicts int    // files present on both sides
	Kept      string // where the older copies went, when Conflicts > 0
}

// ProjectKey is the migration key for a project root.
func ProjectKey(root string) string { return projectKeyPrefix + root }

// Merge moves src into dst without overwriting newer data, then removes src.
// A missing src is a no-op. When dst does not exist src is renamed in one
// step. now stamps the conflicts directory.
func Merge(src, dst string, now time.Time) (Result, error) {
	var res Result
	si, err := os.Lstat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	if !si.IsDir() {
		return res, fmt.Errorf("%s is not a directory", src)
	}
	if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return res, err
		}
		if err := move(src, dst); err != nil {
			return res, err
		}
		res.Moved = 1
		return res, nil
	} else if err != nil {
		return res, err
	}
	conflicts := filepath.Join(dst, ConflictsDirName, now.UTC().Format("20060102T150405Z"))
	if err := mergeDir(src, dst, conflicts, "", &res); err != nil {
		return res, err
	}
	if res.Conflicts > 0 {
		res.Kept = conflicts
	}
	// Everything left in src is empty directories.
	if err := os.RemoveAll(src); err != nil {
		return res, err
	}
	return res, nil
}

func mergeDir(src, dst, conflicts, rel string, res *Result) error {
	entries, err := os.ReadDir(filepath.Join(src, rel))
	if err != nil {
		return err
	}
	for _, e := range entries {
		r := filepath.Join(rel, e.Name())
		s, d := filepath.Join(src, r), filepath.Join(dst, r)
		si, err := os.Lstat(s)
		if err != nil {
			return err
		}
		di, err := os.Lstat(d)
		if errors.Is(err, fs.ErrNotExist) {
			if err := move(s, d); err != nil {
				return err
			}
			res.Moved++
			continue
		}
		if err != nil {
			return err
		}
		if si.IsDir() && di.IsDir() {
			if err := mergeDir(src, dst, conflicts, r, res); err != nil {
				return err
			}
			continue
		}
		// Both sides hold this path. The newer stays live; the older is kept.
		res.Conflicts++
		keep := filepath.Join(conflicts, r)
		if err := os.MkdirAll(filepath.Dir(keep), 0o700); err != nil {
			return err
		}
		if si.ModTime().After(di.ModTime()) {
			if err := move(d, keep); err != nil {
				return err
			}
			if err := move(s, d); err != nil {
				return err
			}
		} else if err := move(s, keep); err != nil {
			return err
		}
		res.Moved++
	}
	return nil
}

// move renames, copying then removing when the rename crosses filesystems.
func move(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil {
		return nil
	}
	var le *os.LinkError
	if !errors.As(err, &le) || !errors.Is(le.Err, syscall.EXDEV) {
		return err
	}
	if err := copyTree(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

// copyTree copies src to dst, keeping symlinks, modes and modification
// times. Both trees are opened as os.Root, so a symlink swapped in while the
// copy runs cannot redirect a read or write outside them.
func copyTree(src, dst string) error {
	sr, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer sr.Close()
	top, err := sr.Stat(".")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, top.Mode().Perm()); err != nil {
		return err
	}
	dr, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer dr.Close()
	return fs.WalkDir(sr.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		info, err := sr.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := sr.Readlink(p)
			if err != nil {
				return err
			}
			return dr.Symlink(link, p)
		case info.IsDir():
			return dr.MkdirAll(p, info.Mode().Perm())
		}
		in, err := sr.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := dr.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		return dr.Chtimes(p, info.ModTime(), info.ModTime())
	})
}

// Store reads and records migrations in a JSON config file, leaving every
// other key in the file as it was.
type Store struct{ Path string }

// Done reports whether key is recorded.
func (s Store) Done(key string) bool {
	m, err := s.read()
	if err != nil {
		return false
	}
	_, ok := m[key]
	return ok
}

// Record writes key's record.
func (s Store) Record(key string, r Record) error {
	raw, err := s.readRaw()
	if err != nil {
		return err
	}
	m := map[string]Record{}
	if v, ok := raw["migrations"]; ok {
		_ = json.Unmarshal(v, &m)
	}
	m[key] = r
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	raw["migrations"] = b
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	tmp := s.Path + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.Path)
}

func (s Store) read() (map[string]Record, error) {
	raw, err := s.readRaw()
	if err != nil {
		return nil, err
	}
	m := map[string]Record{}
	if v, ok := raw["migrations"]; ok {
		if err := json.Unmarshal(v, &m); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (s Store) readRaw() (map[string]json.RawMessage, error) {
	raw := map[string]json.RawMessage{}
	b, err := os.ReadFile(s.Path) // nosec GOSEC-G304 -- files inside the legacy belai home being migrated
	if errors.Is(err, fs.ErrNotExist) {
		return raw, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(b)) == "" {
		return raw, nil
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", s.Path, err)
	}
	return raw, nil
}

// Options drive Run. Empty fields take the user's real directories.
type Options struct {
	Version  string    // the running tool's version, recorded with each migration
	Home     string    // home directory
	CacheDir string    // os.UserCacheDir()
	Projects []string  // project roots whose .vulnetix moves to .vulnesis
	Store    Store     // the tool's own record; default the host file
	Now      time.Time // default time.Now()
}

// Run performs every migration not yet recorded and returns one line per
// thing it moved, for the caller to show. A failed migration is not
// recorded, so the next start tries again.
func Run(o Options) ([]string, error) {
	// A test binary never touches the real home: on 2026-12-06 tests that
	// reached a start migrated a developer's ~/.vulnetix while the released
	// tools still read it. Tests pass Home explicitly.
	if o.Home == "" && testing.Testing() {
		return nil, nil
	}
	if o.Home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		o.Home = h
	}
	if o.CacheDir == "" {
		o.CacheDir, _ = os.UserCacheDir()
	}
	// The host file is shared by the CLI and belai. A migration recorded there
	// by either tool is done for both, so a .vulnetix that a still-running
	// older tool recreates is never merged over the moved data.
	host := Store{Path: filepath.Join(o.Home, DirName, "config.json")}
	if o.Store.Path == "" {
		o.Store = host
	}
	done := func(key string) bool { return o.Store.Done(key) || host.Done(key) }
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if foreignHome(o.Home) {
		return nil, nil
	}

	type job struct {
		key, from, to string
	}
	var jobs []job
	if !done(HomeKey) {
		jobs = append(jobs, job{HomeKey, filepath.Join(o.Home, OldDirName), filepath.Join(o.Home, DirName)})
	}
	seen := map[string]bool{filepath.Clean(o.Home): true}
	for _, p := range o.Projects {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil || seen[abs] {
			continue
		}
		seen[abs] = true
		key := ProjectKey(abs)
		if done(key) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(abs, OldDirName)); err != nil {
			continue // nothing to move, and nothing worth recording
		}
		jobs = append(jobs, job{key, filepath.Join(abs, OldDirName), filepath.Join(abs, DirName)})
	}
	if len(jobs) == 0 {
		return nil, nil
	}

	unlock, ok := lock(filepath.Join(o.Home, DirName+".migrate.lock"), o.Now)
	if !ok {
		return nil, nil // another start is migrating; it records the result
	}
	defer unlock()

	var notes []string
	var errs []error
	for _, j := range jobs {
		res, err := Merge(j.from, j.to, o.Now)
		if err == nil && j.key == HomeKey && o.CacheDir != "" {
			var cres Result
			cres, err = Merge(filepath.Join(o.CacheDir, "vulnetix"), filepath.Join(o.CacheDir, "vulnesis"), o.Now)
			if cres.Moved > 0 {
				notes = append(notes, fmt.Sprintf("moved %s to %s", filepath.Join(o.CacheDir, "vulnetix"), filepath.Join(o.CacheDir, "vulnesis")))
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("migrate %s to %s: %w", j.from, j.to, err))
			continue
		}
		if res.Moved > 0 {
			n := fmt.Sprintf("moved %s to %s", j.from, j.to)
			if res.Conflicts > 0 {
				n += fmt.Sprintf(" (%d file(s) existed in both; the older copies are in %s)", res.Conflicts, res.Kept)
			}
			if j.key != HomeKey {
				n += "; commit the rename if the directory is tracked"
			}
			notes = append(notes, n)
		}
		rec := Record{Version: o.Version, Date: o.Now.UTC().Format(time.RFC3339), From: j.from, To: j.to, Conflicts: res.Kept}
		if err := o.Store.Record(j.key, rec); err != nil {
			errs = append(errs, fmt.Errorf("record migration %s: %w", j.key, err))
		}
		if host.Path != o.Store.Path {
			if err := host.Record(j.key, rec); err != nil {
				errs = append(errs, fmt.Errorf("record migration %s: %w", j.key, err))
			}
		}
	}
	sort.Strings(notes)
	return notes, errors.Join(errs...)
}

// lock takes an exclusive lock file, or reports that a live one is held.
func lock(path string, now time.Time) (func(), bool) {
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	for range 2 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // nosec GOSEC-G304 -- state file under a belai-owned directory
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(path) }, true
		}
		fi, serr := os.Stat(path) // nosec GOSEC-G304 -- files inside the legacy belai home being migrated
		if serr != nil || now.Sub(fi.ModTime()) < lockStale {
			return nil, false
		}
		_ = os.Remove(path) // a crashed start left it behind
	}
	return nil, false
}

// ProjectRoots returns the directories whose .vulnetix a start should move:
// the working directory and, when it is inside a git work tree, that tree's
// root.
func ProjectRoots(wd string) []string {
	if wd == "" {
		return nil
	}
	roots := []string{wd}
	for d := wd; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			if d != wd {
				roots = append(roots, d)
			}
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return roots
}
