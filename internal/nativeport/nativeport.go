// Package nativeport moves a third-party harness's native session from one
// host to another (native session adoption, docs/harness-sessions.md): Export
// reads the session from the harness's own store on the origin, Import writes
// it into the same harness's store on the target, with the directory the
// session ran in rebased onto an offered directory there, so the harness's
// own resume picks it up.
//
// One Dialect per store format:
//
//   - jsonl-claude: the transcript file, each line's cwd rewritten, placed in
//     ~/.claude/projects/<slug of the target directory>/ (the slug harnesstail
//     follows, harness.CwdSlug of the real path).
//   - jsonl-codex: the rollout file, session_meta's (and turn_context's) cwd
//     rewritten, placed in its dated ~/.codex/sessions/YYYY/MM/DD/ directory,
//     with a line appended to ~/.codex/session_index.jsonl.
//   - jsonl-pi: the session file, its cwd rewritten, placed in pi's slug
//     directory.
//   - sqlite-goose, sqlite-opencode: the session's rows as JSON, imported in
//     one BEGIN IMMEDIATE transaction through the sqlite3 binary (as
//     agentstore reads them; no cgo), ids that clash remapped, the store's
//     schema version pinned (a mismatch is refused) and a locked database
//     refused rather than waited on.
//
// VS Code's chat sessions, the generic stores, Gemini's chat files and aider's
// history are not teleportable; Teleportable says why.
//
// A Payload arriving from another host is untrusted: names are checked
// against each dialect's own file name shape, every file against its SHA-256,
// and every value is written as data (never spliced into a path or a SQL
// statement as text).
package nativeport

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/sanitize"
)

// MaxPayloadBytes bounds the bytes one payload carries (the files, or the
// rows' JSON). Keleustes takes a 256 MiB bundle at most.
const MaxPayloadBytes = 256 << 20

// Payload is an exported native session.
type Payload struct {
	Format   string `json:"format"`
	Harness  string `json:"harness"`
	NativeID string `json:"nativeId"`
	// SrcCwd is the directory the session ran in on the origin.
	SrcCwd string `json:"srcCwd"`
	// Title is the session's listed title (untrusted, one line).
	Title string `json:"title,omitempty"`
	// SchemaVersion is the store's schema version (SQLite dialects).
	SchemaVersion string  `json:"schemaVersion,omitempty"`
	Files         []File  `json:"files,omitempty"`
	Tables        []Table `json:"tables,omitempty"`
}

// File is one store file, by its base name.
type File struct {
	Name   string `json:"name"`
	Data   []byte `json:"data"`
	SHA256 string `json:"sha256"`
}

// Table is a table's rows for the session: column to JSON value.
type Table struct {
	Name string               `json:"name"`
	Rows []map[string]jsonRaw `json:"rows"`
}

// Source is the session to export.
type Source struct {
	Harness, NativeID string
	// Path is the store: the session's file, or the shared database.
	Path  string
	Cwd   string
	Title string
}

// Target is where an import goes: the user's home and an offered directory.
type Target struct {
	Home, Cwd string
}

// Options carry what a dialect needs from the host.
type Options struct {
	// SQLite is the sqlite3 binary (the SQLite dialects).
	SQLite string
	// LookPath finds a harness's own program, for a delete it does itself
	// (exec.LookPath when nil).
	LookPath func(string) (string, error)
}

// Result is an imported session.
type Result struct {
	// NativeID is the id to resume: the payload's, or a remapped one when it
	// clashed with a session the target already had.
	NativeID string
	// Path is the store written.
	Path string
	// Remapped ids, for the audit.
	Remapped int
}

// Dialect exports and imports one store format.
type Dialect interface {
	Format() string
	Export(ctx context.Context, s Source, o Options) (Payload, error)
	Import(ctx context.Context, p Payload, t Target, o Options) (Result, error)
}

// Refusals.
var (
	// ErrExists is a session the target already holds with other content.
	ErrExists = errors.New("the target already holds that native session with other content")
	// ErrLocked is a store another process holds a write lock on.
	ErrLocked = errors.New("the harness's store is locked by a running process; close the harness and retry")
	// ErrSchema is a store whose schema differs from the origin's.
	ErrSchema = errors.New("the harness's store on this host has another schema version than the origin's; update the harness on both hosts to the same version")
)

var dialects = map[string]Dialect{}

func register(d Dialect) { dialects[d.Format()] = d }

// notTeleportable says why a format does not travel.
var notTeleportable = map[string]string{
	"json-vscode":  "VS Code keeps its chat sessions in the editor's own workspace storage, which belai does not move",
	"json-generic": "belai does not know this store's format",
	"json-gemini":  "Gemini CLI files its chats under a hash of the project path and rewrites them whole; belai does not move them yet",
	"md-aider":     "aider's history lives in the project directory and travels with the code",
}

// Teleportable reports whether a store format can be teleported, and why not.
func Teleportable(format string) (bool, string) {
	if _, ok := dialects[format]; ok {
		return true, ""
	}
	if why, ok := notTeleportable[format]; ok {
		return false, why
	}
	return false, "belai does not know how to move this store"
}

// For returns the dialect of a format, or the reason there is none.
func For(format string) (Dialect, error) {
	if d, ok := dialects[format]; ok {
		return d, nil
	}
	_, why := Teleportable(format)
	return nil, errors.New(why)
}

// Check verifies a payload from another host before it is imported: a
// known format, an id of the native shape, each file's name a base name and
// its bytes their SHA-256, and the whole within MaxPayloadBytes.
func (p Payload) Check() error {
	if _, ok := dialects[p.Format]; !ok {
		return fmt.Errorf("the native bundle's format %q is not one belai imports", sanitize.Ident(p.Format, 40))
	}
	if !harness.NativeIDShape.MatchString(p.NativeID) {
		return errors.New("the native bundle's session id has the wrong shape")
	}
	if !filepath.IsAbs(p.SrcCwd) {
		return errors.New("the native bundle does not name the directory it ran in")
	}
	total := 0
	for _, f := range p.Files {
		if f.Name == "" || f.Name != filepath.Base(f.Name) || strings.HasPrefix(f.Name, ".") || strings.ContainsAny(f.Name, "\\\x00") {
			return errors.New("the native bundle names a file outside its store")
		}
		if sum := sha256.Sum256(f.Data); !strings.EqualFold(hex.EncodeToString(sum[:]), f.SHA256) {
			return fmt.Errorf("the native bundle's file %s does not match its SHA-256", sanitize.Line(f.Name, 80))
		}
		total += len(f.Data)
	}
	for _, t := range p.Tables {
		for _, r := range t.Rows {
			for _, v := range r {
				total += len(v)
			}
		}
	}
	if total > MaxPayloadBytes {
		return errors.New("the native bundle is larger than a teleport takes")
	}
	return nil
}

// Part is one thing a payload carries as its upload header names it
// (NativeBundleMeta.files): a store file with its SHA-256 and size, or
// "rows" with the sum of a SQLite payload's rows.
type Part struct {
	Name   string
	SHA256 string
	Size   int64
}

// Parts are the payload's files, then "rows" when it carries tables.
func (p Payload) Parts() []Part {
	var out []Part
	for _, f := range p.Files {
		out = append(out, Part{Name: f.Name, SHA256: f.SHA256, Size: int64(len(f.Data))})
	}
	if r := p.rowsSum(); r != "" {
		out = append(out, Part{Name: "rows", SHA256: r})
	}
	return out
}

// Sums are the SHA-256 of every file the payload carries ("name:sum"), for
// the audit; a SQLite payload is summed over its rows.
func (p Payload) Sums() []string {
	var out []string
	for _, f := range p.Files {
		out = append(out, sanitize.Ident(f.Name, 120)+":"+f.SHA256)
	}
	if r := p.rowsSum(); r != "" {
		out = append(out, "rows:"+r)
	}
	return out
}

// rowsSum is the SHA-256 over a SQLite payload's tables and rows ("" with
// none).
func (p Payload) rowsSum() string {
	if len(p.Tables) > 0 {
		h := sha256.New()
		for _, t := range p.Tables {
			h.Write([]byte(t.Name))
			for _, r := range t.Rows {
				for _, k := range sortedKeys(r) {
					h.Write([]byte(k))
					h.Write(r[k])
				}
			}
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	return ""
}

// newFile is a payload file with its sum.
func newFile(name string, data []byte) File {
	sum := sha256.Sum256(data)
	return File{Name: name, Data: data, SHA256: hex.EncodeToString(sum[:])}
}

// readStore reads a store file for export: a regular file within the cap.
func readStore(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("the session's store is not a regular file")
	}
	if fi.Size() > MaxPayloadBytes {
		return nil, errors.New("the session is larger than a teleport takes")
	}
	return os.ReadFile(path) // nosec GOSEC-G304 -- a harness session file discovered in that harness's own data dir
}

// writeNew writes data at path, atomically, 0600, its directories 0700. A
// file already there with the same bytes is accepted (a repeated import);
// with other bytes it is ErrExists.
func writeNew(path string, data []byte) error {
	if old, err := os.ReadFile(path); err == nil { // nosec GOSEC-G304 -- a harness session file discovered in that harness's own data dir
		if string(old) == string(data) {
			return nil
		}
		return ErrExists
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".belai-import-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Link, not rename: a file that appeared meanwhile is never replaced.
	if err := os.Link(name, path); err != nil {
		if os.IsExist(err) {
			return ErrExists
		}
		return err
	}
	return nil
}

// realDir is a directory's real path (the form harnesses name stores after).
func realDir(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// rebase moves p from under src to under dst: src itself becomes dst, a path
// below src keeps its tail, anything else is left alone.
func rebase(p, src, dst string) (string, bool) {
	if p == "" || src == "" {
		return p, false
	}
	cp, cs := filepath.Clean(p), filepath.Clean(src)
	if cp == cs {
		return dst, true
	}
	if rest, ok := strings.CutPrefix(cp, cs+string(filepath.Separator)); ok {
		return filepath.Join(dst, rest), true
	}
	return p, false
}

// suffix is a short random tail for a remapped id.
func suffix() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
