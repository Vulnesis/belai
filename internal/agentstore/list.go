package agentstore

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/harness"
	"github.com/vulnesis/belai/internal/proc"
	"github.com/vulnesis/belai/internal/sanitize"
)

// ListSessions enumerates the sessions other agents keep on this host, newest
// first, with a title, a turn count and a size each (native session adoption,
// docs/harness-sessions.md). Like the search tools it reads only the static
// registry's stores, read-only; a project-relative store (aider's history) is
// looked for in each of q.Dirs. A store whose format belai does not parse
// (VS Code, the generic ones) is still listed, with no title or turns.
//
// Titles are other models' and people's text: cleaned to one line of at most
// MaxTitle runes here, and untrusted wherever they go.
//
// Each store's summary is kept between calls and brought up to date from
// where it stopped (a JSONL transcript only grows), so listing every two
// minutes reads only what was appended.

// MaxTitle bounds Source.Title in runes.
const MaxTitle = 120

// Bounds on a listing.
const (
	defaultListLimit = 2000
	maxListLine      = 16 << 20
	maxDocBytes      = 32 << 20
)

var errDocTooLarge = errors.New("agentstore: document too large")

// ListQuery is one ListSessions request.
type ListQuery struct {
	// Since drops sessions last changed before it (zero keeps all).
	Since time.Time
	// Limit caps the result (0 = 2000), newest kept.
	Limit int
	// Agents are registry names; empty lists every agent with sessions.
	Agents []string
	// Dirs are the project directories a project-relative store is looked
	// for in.
	Dirs []string
}

// harnessIDs maps registry agent names onto harness registry ids
// (internal/harness). An agent missing here is not a third-party harness.
var harnessIDs = map[string]string{
	"claude-code":    "claude-code",
	"codex":          "codex",
	"pi":             "pi",
	"goose":          "goose",
	"opencode":       "opencode",
	"copilot-vscode": "github-copilot",
	"copilot-cli":    "github-copilot",
	"antigravity":    "antigravity-cli",
	"gemini":         "gemini-cli",
	"aider":          "aider",
}

// HarnessID is the harness registry id of a registry agent ("" for belai
// and the memory-only entries).
func HarnessID(agent string) string { return harnessIDs[agent] }

// Parsed reports whether belai reads f's sessions (titles, turns, a tail).
// VS Code's and the generic stores are listed only.
func Parsed(f Format) bool {
	switch f {
	case FormatJSONLClaude, FormatJSONLCodex, FormatJSONLPi, FormatSQLiteGoose, FormatSQLiteOpenCode,
		FormatJSONGemini, FormatMarkdownAider:
		return true
	}
	return false
}

// listCache is one store's summary as of its size and mtime. For a JSONL
// file off is where the next scan starts; for a database the sources are
// its whole listing.
type listCache struct {
	size    int64
	mtime   time.Time
	off     int64
	src     Source
	srcs    []Source
	firstOK bool
	named   bool
	custom  bool
}

// ListSessions lists the sessions of the registry's agents.
func (r *Registry) ListSessions(ctx context.Context, q ListQuery) ([]Source, error) {
	r.probeOnce()
	limit := q.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	var out []Source
	seen := map[string]bool{}
	for _, a := range knownAgents {
		if HarnessID(a.Name) == "" || (len(q.Agents) > 0 && !slices.Contains(q.Agents, a.Name)) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, s := range r.listAgent(ctx, a, q.Dirs) {
			if !q.Since.IsZero() && s.ModTime.Before(q.Since) {
				continue
			}
			k := s.Agent + "\x00" + s.Path + "\x00" + s.SessionID
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ModTime.After(out[j].ModTime) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// listPaths expands an agent's session patterns; a project-relative one is
// expanded in each of dirs.
func (r *Registry) listPaths(a Agent, dirs []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(ps []string) {
		for _, p := range ps {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	for _, p := range a.Sessions {
		if p == "~" || strings.HasPrefix(p, "~/") || filepath.IsAbs(p) {
			got, _ := expandGlob(p, r.home, r.workdir)
			add(got)
			continue
		}
		for _, d := range dirs {
			got, _ := expandGlob(p, r.home, d)
			add(got)
		}
	}
	sort.Strings(out)
	return out
}

// listAgent lists one agent's sessions.
func (r *Registry) listAgent(ctx context.Context, a Agent, dirs []string) []Source {
	paths := r.listPaths(a, dirs)
	var out []Source
	for _, p := range paths {
		if ctx.Err() != nil {
			break
		}
		switch a.Format {
		case FormatSQLiteGoose, FormatSQLiteOpenCode:
			if r.sqlite3Path() == "" {
				return nil
			}
			out = append(out, r.listDB(ctx, a, p)...)
		case FormatJSONLClaude, FormatJSONLCodex, FormatJSONLPi:
			if s, ok := r.listJSONL(a, p); ok {
				out = append(out, s)
			}
		case FormatJSONGemini, FormatMarkdownAider:
			if s, ok := r.listDoc(a, p, dirs); ok {
				out = append(out, s)
			}
		default:
			out = append(out, r.listOpaque(a, p)...)
		}
	}
	if a.Format == FormatJSONLCodex {
		names := codexThreadNames(r.home)
		for i := range out {
			if n := names[out[i].SessionID]; n != "" {
				out[i].Title = n
			}
		}
	}
	return out
}

// cached returns the store's summary when the file is unchanged, the stale
// one to continue from otherwise, and the file's current size and mtime.
func (r *Registry) cached(path string) (c *listCache, fresh bool, size int64, mtime time.Time, err error) {
	fi, err := os.Stat(path) // nosec GOSEC-G304 -- a harness session store discovered in that harness's own data dir
	if err != nil {
		return nil, false, 0, time.Time{}, err
	}
	size, mtime = fi.Size(), fi.ModTime()
	if wal, err := os.Stat(path + "-wal"); err == nil && wal.ModTime().After(mtime) { // nosec GOSEC-G304 -- a harness session store discovered in that harness's own data dir
		mtime = wal.ModTime()
	}
	r.listMu.Lock()
	defer r.listMu.Unlock()
	c = r.listed[path]
	return c, c != nil && c.size == size && c.mtime.Equal(mtime), size, mtime, nil
}

func (r *Registry) store(path string, c *listCache) {
	r.listMu.Lock()
	defer r.listMu.Unlock()
	if r.listed == nil {
		r.listed = map[string]*listCache{}
	}
	r.listed[path] = c
}

// titleLine is a first user line fit for a title: not a harness's own
// wrapper (a command tag, an environment block, an instructions preamble).
func titleLine(text string) (string, bool) {
	t := strings.TrimSpace(text)
	switch {
	case t == "", strings.HasPrefix(t, "<"), strings.HasPrefix(t, "# AGENTS.md"), strings.HasPrefix(t, "Caveat:"):
		return "", false
	}
	return sanitize.Line(t, MaxTitle), true
}

// listJSONL summarises one transcript file, continuing from the cached
// offset when the file only grew.
func (r *Registry) listJSONL(a Agent, path string) (Source, bool) {
	c, fresh, size, mtime, err := r.cached(path)
	if err != nil {
		return Source{}, false
	}
	if fresh {
		return c.src, true
	}
	if c == nil || size < c.size {
		c = &listCache{src: Source{Agent: a.Name, Format: a.Format, Path: path}}
	} else {
		cp := *c
		c = &cp
	}
	format := a.Format
	off, err := scanLinesFrom(path, c.off, func(line []byte) {
		rec, ok := PickLine(format, line)
		if !ok {
			return
		}
		if c.src.SessionID == "" && rec.SessionID != "" {
			c.src.SessionID = rec.SessionID
		}
		if c.src.Project == "" && rec.Cwd != "" {
			c.src.Project = rec.Cwd
		}
		if format == FormatJSONLClaude && strings.TrimSpace(rec.Text) != "" {
			// A name the person gave stays over one Claude Code generated.
			switch rec.NativeType {
			case "custom-title":
				c.src.Title, c.named, c.custom = sanitize.Line(rec.Text, MaxTitle), true, true
			case "ai-title", "summary":
				if !c.custom {
					c.src.Title, c.named = sanitize.Line(rec.Text, MaxTitle), true
				}
			}
		}
		t, ok := rec.Turn()
		if !ok || (t.Role != "user" && t.Role != "assistant") || strings.TrimSpace(t.Text) == "" {
			return
		}
		c.src.Turns++
		if t.Role == "user" && !c.firstOK && !c.named {
			if title, ok := titleLine(t.Text); ok {
				c.src.Title, c.firstOK = title, true
			}
		}
	})
	if err != nil {
		return Source{}, false
	}
	if format == FormatJSONLClaude && c.src.SessionID == "" {
		c.src.SessionID = strings.TrimSuffix(filepath.Base(path), ".jsonl")
	}
	c.off, c.size, c.mtime = off, size, mtime
	c.src.Size, c.src.ModTime = size, mtime
	r.store(path, c)
	return c.src, c.src.SessionID != ""
}

// scanLinesFrom calls fn for each complete line from off and returns the
// offset after the last complete line (a torn last line is read next time).
// A line longer than maxListLine is skipped.
func scanLinesFrom(path string, off int64, fn func([]byte)) (int64, error) {
	f, err := os.Open(path) // nosec GOSEC-G304 -- a harness session store discovered in that harness's own data dir
	if err != nil {
		return off, err
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return off, err
	}
	br := bufio.NewReaderSize(f, 64<<10)
	var long []byte
	skipping := false
	pos := off
	for {
		chunk, err := br.ReadSlice('\n')
		pos += int64(len(chunk))
		if errors.Is(err, bufio.ErrBufferFull) {
			if !skipping {
				long = append(long, chunk...)
				if len(long) > maxListLine {
					long, skipping = nil, true
				}
			}
			continue
		}
		if err != nil {
			// A torn last line: it is read again, whole, next time.
			return off, nil
		}
		off = pos
		if skipping {
			skipping = false
			continue
		}
		line := chunk
		if len(long) > 0 {
			line = append(long, chunk...)
			long = nil
		}
		if t := bytes.TrimSpace(line); len(t) > 0 {
			fn(t)
		}
	}
}

// listDoc summarises a Gemini chat file or an aider history.
func (r *Registry) listDoc(a Agent, path string, dirs []string) (Source, bool) {
	c, fresh, size, mtime, err := r.cached(path)
	if err != nil {
		return Source{}, false
	}
	if fresh {
		return c.src, true
	}
	id, recs, err := docRecords(a.Format, path)
	if err != nil || id == "" {
		return Source{}, false
	}
	src := Source{Agent: a.Name, Format: a.Format, Path: path, SessionID: id, Size: size, ModTime: mtime}
	switch a.Format {
	case FormatMarkdownAider:
		src.Project = filepath.Dir(path)
		// One history holds every session of the project: the title is the
		// last session's first prompt.
		for i := len(recs) - 1; i >= 0; i-- {
			if recs[i].NativeType == "session" {
				recs = recs[i:]
				break
			}
		}
	case FormatJSONGemini:
		src.Project = geminiProject(path, dirs)
	}
	for _, t := range docTurns(recs) {
		src.Turns++
		if t.Role == "user" && src.Title == "" {
			src.Title, _ = titleLine(t.Text)
		}
	}
	r.store(path, &listCache{size: size, mtime: mtime, src: src})
	return src, true
}

// geminiProject is the offered directory whose sha256 names a Gemini chat
// file's project directory, or "".
func geminiProject(path string, dirs []string) string {
	base := filepath.Base(filepath.Dir(filepath.Dir(path)))
	for _, d := range dirs {
		if sha256Hex(d) == base {
			return d
		}
	}
	return ""
}

// listOpaque lists a store belai does not parse: one session per file, its
// id the file's own (the VS Code document's sessionId when it has one).
func (r *Registry) listOpaque(a Agent, path string) []Source {
	adapter := r.adapterFor(a)
	if adapter == nil {
		return nil
	}
	srcs, err := adapter.Sources(path)
	if err != nil {
		return nil
	}
	for i := range srcs {
		srcs[i].Agent, srcs[i].Format = a.Name, a.Format
		if srcs[i].SessionID == "" {
			srcs[i].SessionID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
		if fi, err := os.Stat(path); err == nil { // nosec GOSEC-G304 -- a harness session store discovered in that harness's own data dir
			srcs[i].Size = fi.Size()
		}
	}
	return srcs
}

// listDB lists a goose or opencode database's sessions with their counts,
// in one read-only query per database.
func (r *Registry) listDB(ctx context.Context, a Agent, path string) []Source {
	c, fresh, size, mtime, err := r.cached(path)
	if err != nil {
		return nil
	}
	if fresh {
		return c.srcs
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var q string
	switch a.Format {
	case FormatSQLiteGoose:
		q = "SELECT s.id AS id, s.name AS name, s.working_dir AS dir, s.updated_at AS updated, " +
			"(SELECT count(*) FROM messages m WHERE m.session_id = s.id AND m.role IN ('user','assistant')) AS turns, " +
			"(SELECT coalesce(sum(length(m.content_json)), 0) FROM messages m WHERE m.session_id = s.id) AS size, " +
			"(SELECT m.content_json FROM messages m WHERE m.session_id = s.id AND m.role = 'user' ORDER BY m.id LIMIT 1) AS first " +
			"FROM sessions s ORDER BY s.updated_at DESC LIMIT 5000;"
	case FormatSQLiteOpenCode:
		q = "SELECT s.id AS id, s.title AS name, s.directory AS dir, s.time_updated AS updated, " +
			"(SELECT count(*) FROM message m WHERE m.session_id = s.id) AS turns, " +
			"(SELECT coalesce(sum(length(p.data)), 0) FROM part p WHERE p.session_id = s.id) AS size " +
			"FROM session s WHERE s.parent_id IS NULL ORDER BY s.time_updated DESC LIMIT 5000;"
		if v2, err := OpenCode2(cctx, r.sqlite3Path(), path); err != nil {
			return nil
		} else if v2 {
			q = opencode2List
		}
	default:
		return nil
	}
	rows, err := SQLiteJSON(cctx, r.sqlite3Path(), path, q)
	if err != nil {
		return nil
	}
	var out []Source
	for _, row := range rows {
		id := jsonString(row["id"])
		if id == "" {
			continue
		}
		s := Source{Agent: a.Name, Format: a.Format, Path: path, SessionID: id, Project: jsonString(row["dir"]),
			Turns: int(jsonInt(row["turns"])), Size: jsonInt(row["size"]), ModTime: dbTime(row["updated"], mtime)}
		if name := strings.TrimSpace(jsonString(row["name"])); name != "" {
			s.Title = sanitize.Line(name, MaxTitle)
		} else if first := jsonString(row["first"]); first != "" {
			s.Title, _ = titleLine(gooseContentText(first))
		}
		out = append(out, s)
	}
	r.store(path, &listCache{size: size, mtime: mtime, srcs: out})
	return out
}

// SQLiteJSON runs a read-only query with the sqlite3 binary in its JSON
// output mode and returns the rows (numbers kept exact). No rows is an empty
// result, not an error.
func SQLiteJSON(ctx context.Context, sqlite, db, query string) ([]map[string]json.RawMessage, error) {
	if sqlite == "" {
		return nil, errors.New("agentstore: sqlite3 is not on PATH")
	}
	ec := exec.CommandContext(ctx, sqlite, "-readonly", "-json", db, query) // nosec GOSEC-G204 -- sqlite3 run read-only with argv; values in the query are hex literals
	ec.Env = proc.ScrubbedEnv()
	out, err := ec.Output()
	if err != nil {
		return nil, err
	}
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return nil, nil
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func jsonInt(raw json.RawMessage) int64 {
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return 0
	}
	if i, err := n.Int64(); err == nil {
		return i
	}
	f, _ := n.Float64()
	return int64(f)
}

// dbTime reads a stored time: a Unix number (s or ms) or SQLite's
// "YYYY-MM-DD HH:MM:SS" text (UTC). def when neither.
func dbTime(raw json.RawMessage, def time.Time) time.Time {
	if n := jsonInt(raw); n > 0 {
		return numberTime(n)
	}
	if t, ok := textTime(jsonString(raw)); ok {
		return t
	}
	return def
}

// textTime reads a time SQLite stored as text (UTC when it names no zone).
func textTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339Nano, "2006-01-02 15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// codexThreadNames reads Codex's session index (~/.codex/session_index.jsonl):
// each session's latest thread name, the harness's own title.
func codexThreadNames(home string) map[string]string {
	out := map[string]string{}
	path := harness.ExpandHarness(home, "~/.codex/session_index.jsonl", os.Getenv)
	fi, err := os.Stat(path) // nosec GOSEC-G304 -- a harness session store discovered in that harness's own data dir
	if err != nil || fi.Size() > maxDocBytes {
		return out
	}
	_, _ = scanLinesFrom(path, 0, func(line []byte) {
		var rec struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(line, &rec) == nil && rec.ID != "" && strings.TrimSpace(rec.Name) != "" {
			out[rec.ID] = sanitize.Line(rec.Name, MaxTitle)
		}
	})
	return out
}
