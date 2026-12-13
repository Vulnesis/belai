package nativeport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/sanitize"
)

type jsonRaw = json.RawMessage

func init() {
	register(claudeDialect{})
	register(codexDialect{})
	register(piDialect{})
}

func sortedKeys(m map[string]jsonRaw) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// marshal encodes v without HTML escaping (harness text keeps its < and >).
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// rebaseField rebases the string field key of obj, reporting a change.
func rebaseField(obj map[string]jsonRaw, key, src, dst string) bool {
	raw, ok := obj[key]
	if !ok {
		return false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return false
	}
	n, changed := rebase(s, src, dst)
	if !changed {
		return false
	}
	b, err := marshal(n)
	if err != nil {
		return false
	}
	obj[key] = b
	return true
}

// rewriteLines applies fix to each JSON object line of a JSONL file; a line
// fix changes is re-encoded, every other line is kept byte for byte.
func rewriteLines(data []byte, fix func(map[string]jsonRaw) bool) []byte {
	var out bytes.Buffer
	out.Grow(len(data))
	for len(data) > 0 {
		line := data
		rest := []byte(nil)
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line, rest = data[:i+1], data[i+1:]
		}
		data = rest
		body := bytes.TrimRight(line, "\r\n")
		var obj map[string]jsonRaw
		if len(bytes.TrimSpace(body)) == 0 || json.Unmarshal(body, &obj) != nil || !fix(obj) {
			out.Write(line)
			continue
		}
		b, err := marshal(obj)
		if err != nil {
			out.Write(line)
			continue
		}
		out.Write(b)
		out.Write(line[len(body):])
	}
	return out.Bytes()
}

// checkSrc refuses an export whose source does not name a session.
func checkSrc(s Source) error {
	if !harness.NativeIDShape.MatchString(s.NativeID) {
		return errors.New("the native session id has the wrong shape")
	}
	if !filepath.IsAbs(s.Cwd) {
		return errors.New("the native session does not record the directory it ran in")
	}
	return nil
}

func onlyFile(p Payload) (File, error) {
	if len(p.Files) != 1 {
		return File{}, errors.New("the native bundle carries no transcript file")
	}
	return p.Files[0], nil
}

// ---- Claude Code ------------------------------------------------------------

type claudeDialect struct{}

func (claudeDialect) Format() string { return "jsonl-claude" }

func (claudeDialect) Export(_ context.Context, s Source, _ Options) (Payload, error) {
	if err := checkSrc(s); err != nil {
		return Payload{}, err
	}
	if filepath.Base(s.Path) != s.NativeID+".jsonl" {
		return Payload{}, errors.New("the Claude Code transcript is not named after its session")
	}
	data, err := readStore(s.Path)
	if err != nil {
		return Payload{}, err
	}
	return Payload{Format: "jsonl-claude", Harness: s.Harness, NativeID: s.NativeID, SrcCwd: s.Cwd,
		Title: sanitize.Line(s.Title, 120), Files: []File{newFile(s.NativeID+".jsonl", data)}}, nil
}

// ClaudeDir is where Claude Code keeps a directory's transcripts: the slug of
// its real path under ~/.claude/projects (the path harnesstail follows).
func ClaudeDir(home, cwd string) string {
	return filepath.Join(harness.ExpandHarness(home, "~/.claude/projects", os.Getenv), harness.CwdSlug(realDir(cwd)))
}

func (claudeDialect) Import(_ context.Context, p Payload, t Target, _ Options) (Result, error) {
	var extra []byte
	if len(p.Files) == 2 && p.Files[1].Name == SidecarsName {
		extra = p.Files[1].Data
		p.Files = p.Files[:1]
	}
	f, err := onlyFile(p)
	if err != nil {
		return Result{}, err
	}
	if f.Name != p.NativeID+".jsonl" {
		return Result{}, errors.New("the Claude Code transcript is not named after its session")
	}
	slug := ClaudeDir(t.Home, t.Cwd)
	path := filepath.Join(slug, f.Name)
	moved := func(data []byte) []byte {
		return rewriteLines(data, func(obj map[string]jsonRaw) bool { return rebaseField(obj, "cwd", p.SrcCwd, t.Cwd) })
	}
	var files []sidecar
	if extra != nil {
		if files, err = readSidecars(extra, p.NativeID, slug); err != nil {
			return Result{}, err
		}
		for i, s := range files {
			// Subagent transcripts record the directory too.
			if strings.HasPrefix(s.path, filepath.Join(slug, p.NativeID)+string(filepath.Separator)) && strings.HasSuffix(s.path, ".jsonl") {
				files[i].data = moved(s.data)
			}
		}
	}
	// The transcript is last: the session is listed once it is whole.
	if err := writeAll(append(files, sidecar{path, moved(f.Data)})); err != nil {
		return Result{}, err
	}
	return Result{NativeID: p.NativeID, Path: path}, nil
}

// ---- Codex ------------------------------------------------------------------

type codexDialect struct{}

func (codexDialect) Format() string { return "jsonl-codex" }

// codexName is a rollout file name: its date dates the directory.
var codexName = regexp.MustCompile(`^rollout-(\d{4})-(\d{2})-(\d{2})T[0-9-]+-([A-Za-z0-9_-]{1,64})\.jsonl$`)

func (codexDialect) Export(_ context.Context, s Source, _ Options) (Payload, error) {
	if err := checkSrc(s); err != nil {
		return Payload{}, err
	}
	name := filepath.Base(s.Path)
	if m := codexName.FindStringSubmatch(name); m == nil || m[4] != s.NativeID {
		return Payload{}, errors.New("the Codex rollout is not named after its session")
	}
	data, err := readStore(s.Path)
	if err != nil {
		return Payload{}, err
	}
	return Payload{Format: "jsonl-codex", Harness: s.Harness, NativeID: s.NativeID, SrcCwd: s.Cwd,
		Title: sanitize.Line(s.Title, 120), Files: []File{newFile(name, data)}}, nil
}

// codexNow is the session index's clock (tests).
var codexNow = time.Now

func (codexDialect) Import(_ context.Context, p Payload, t Target, _ Options) (Result, error) {
	f, err := onlyFile(p)
	if err != nil {
		return Result{}, err
	}
	m := codexName.FindStringSubmatch(f.Name)
	if m == nil || m[4] != p.NativeID {
		return Result{}, errors.New("the Codex rollout is not named after its session")
	}
	data := rewriteLines(f.Data, func(obj map[string]jsonRaw) bool {
		var typ string
		_ = json.Unmarshal(obj["type"], &typ)
		if typ != "session_meta" && typ != "turn_context" {
			return false
		}
		var payload map[string]jsonRaw
		if json.Unmarshal(obj["payload"], &payload) != nil || !rebaseField(payload, "cwd", p.SrcCwd, t.Cwd) {
			return false
		}
		b, err := marshal(payload)
		if err != nil {
			return false
		}
		obj["payload"] = b
		return true
	})
	path := filepath.Join(harness.ExpandHarness(t.Home, "~/.codex/sessions", os.Getenv), m[1], m[2], m[3], f.Name)
	if err := writeNew(path, data); err != nil {
		return Result{}, err
	}
	// Codex lists and names sessions from its index: one line, appended.
	title := sanitize.Line(p.Title, 120)
	if title == "" {
		title = "teleported session"
	}
	line, err := marshal(map[string]string{"id": p.NativeID, "thread_name": title, "updated_at": codexNow().UTC().Format(time.RFC3339Nano)})
	if err == nil {
		idx := harness.ExpandHarness(t.Home, "~/.codex/session_index.jsonl", os.Getenv)
		if fh, err := os.OpenFile(idx, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil { // nosec GOSEC-G304 -- state file under a belai-owned directory
			_, _ = fh.Write(append(line, '\n'))
			_ = fh.Close()
		}
	}
	return Result{NativeID: p.NativeID, Path: path}, nil
}

// ---- pi ---------------------------------------------------------------------

type piDialect struct{}

func (piDialect) Format() string { return "jsonl-pi" }

// piName is a pi session file name: its start time, "_", its id.
var piName = regexp.MustCompile(`^[0-9A-Za-z.:-]{1,40}_([A-Za-z0-9_-]{1,64})\.jsonl$`)

// PiDir is pi's session directory for cwd: "--" + the path without its
// leading separator, separators and colons as "-", + "--".
func PiDir(home, cwd string) string {
	slug := strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(strings.TrimLeft(cwd, "/\\"))
	return filepath.Join(home, ".pi", "agent", "sessions", "--"+slug+"--")
}

func (piDialect) Export(_ context.Context, s Source, _ Options) (Payload, error) {
	if err := checkSrc(s); err != nil {
		return Payload{}, err
	}
	name := filepath.Base(s.Path)
	if m := piName.FindStringSubmatch(name); m == nil || m[1] != s.NativeID {
		return Payload{}, errors.New("the pi session file is not named after its session")
	}
	data, err := readStore(s.Path)
	if err != nil {
		return Payload{}, err
	}
	return Payload{Format: "jsonl-pi", Harness: s.Harness, NativeID: s.NativeID, SrcCwd: s.Cwd,
		Title: sanitize.Line(s.Title, 120), Files: []File{newFile(name, data)}}, nil
}

func (piDialect) Import(_ context.Context, p Payload, t Target, _ Options) (Result, error) {
	f, err := onlyFile(p)
	if err != nil {
		return Result{}, err
	}
	if m := piName.FindStringSubmatch(f.Name); m == nil || m[1] != p.NativeID {
		return Result{}, fmt.Errorf("the pi session file is not named after its session")
	}
	data := rewriteLines(f.Data, func(obj map[string]jsonRaw) bool { return rebaseField(obj, "cwd", p.SrcCwd, t.Cwd) })
	path := filepath.Join(PiDir(t.Home, realDir(t.Cwd)), f.Name)
	if err := writeNew(path, data); err != nil {
		return Result{}, err
	}
	return Result{NativeID: p.NativeID, Path: path}, nil
}
