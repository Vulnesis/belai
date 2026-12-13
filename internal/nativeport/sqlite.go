package nativeport

import (
	"bytes"
	"context"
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
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/agentstore"
	"github.com/vulnesis/belai/internal/proc"
	"github.com/vulnesis/belai/internal/sanitize"
)

// A SQLite store moves as rows: each table's rows for the session, read with
// the read-only sqlite3 binary in its JSON mode, and written on the target in
// one transaction. A text primary key the target already holds is remapped
// (and every reference to it, including inside JSON columns), an integer
// autoincrement key is left to the target, and a shared row (opencode's
// project) is kept when the target has it.

// tableSpec says how one table's rows travel.
type tableSpec struct {
	name string
	// where selects the session's rows; :sid is the session id.
	where string
	// pk is the primary key column ("" none); pkInt marks an integer
	// autoincrement key, left out on insert.
	pk    string
	pkInt bool
	// keep: a row the target already holds is kept (INSERT OR IGNORE) and
	// never remapped.
	keep bool
	// refs maps a column onto the table whose key it holds.
	refs map[string]string
	// cwd columns are rebased onto the target directory; null columns are
	// cleared (links to rows that do not travel); jsonCols get remapped ids
	// and the rebased directory where they appear as whole JSON strings.
	cwd, null, jsonCols []string
	// optional: an older schema may lack the table.
	optional bool
}

type sqliteDialect struct {
	format string
	// stores are the database paths under home, the first existing one used.
	stores  []string
	version string
	tables  []tableSpec
	// v2 are the tables of a store opencode 2 keeps (nil: there is one kind).
	v2 []tableSpec
}

// at is the dialect with the tables db itself has.
func (d sqliteDialect) at(ctx context.Context, sqlite, db string) (sqliteDialect, error) {
	if d.v2 == nil {
		return d, nil
	}
	v2, err := agentstore.OpenCode2(ctx, sqlite, db)
	if err != nil {
		return d, errors.New("the harness's store could not be read")
	}
	if v2 {
		d.tables = d.v2
	}
	return d, nil
}

func init() {
	register(sqliteDialect{
		format:  "sqlite-goose",
		stores:  []string{".local/share/goose/sessions/sessions.db"},
		version: "SELECT CAST(max(version) AS TEXT) AS v FROM schema_version;",
		tables: []tableSpec{
			{name: "threads", where: "id = (SELECT thread_id FROM sessions WHERE id = :sid)", pk: "id", cwd: []string{"working_dir"}, optional: true},
			{name: "sessions", where: "id = :sid", pk: "id", refs: map[string]string{"thread_id": "threads"}, cwd: []string{"working_dir"}},
			{name: "messages", where: "session_id = :sid", pk: "id", pkInt: true, refs: map[string]string{"session_id": "sessions"}},
			{name: "thread_messages", where: "thread_id = (SELECT thread_id FROM sessions WHERE id = :sid)", pk: "id", pkInt: true,
				refs: map[string]string{"thread_id": "threads", "session_id": "sessions"}, optional: true},
		},
	})
	register(sqliteDialect{
		format:  "sqlite-opencode",
		stores:  []string{".local/share/opencode/opencode.db", ".opencode/opencode.db"},
		version: "SELECT count(*) || ':' || coalesce(max(id), '') AS v FROM migration;",
		tables: []tableSpec{
			{name: "project", where: "id = (SELECT project_id FROM session WHERE id = :sid)", pk: "id", keep: true, cwd: []string{"worktree"}},
			{name: "session", where: "id = :sid", pk: "id", refs: map[string]string{"project_id": "project"}, cwd: []string{"directory"},
				null: []string{"parent_id", "share_url", "workspace_id"}},
			{name: "message", where: "session_id = :sid", pk: "id", refs: map[string]string{"session_id": "session"}, jsonCols: []string{"data"}},
			{name: "part", where: "session_id = :sid", pk: "id", refs: map[string]string{"message_id": "message", "session_id": "session"}, jsonCols: []string{"data"}},
			{name: "todo", where: "session_id = :sid", refs: map[string]string{"session_id": "session"}, optional: true},
			{name: "session_message", where: "session_id = :sid", pk: "id", refs: map[string]string{"session_id": "session"}, jsonCols: []string{"data"}, optional: true},
		},
		v2: []tableSpec{
			{name: "project", where: "id = (SELECT project_id FROM session_v2 WHERE id = :sid)", pk: "id", keep: true, cwd: []string{"worktree"}},
			{name: "session_v2", where: "id = :sid", pk: "id", refs: map[string]string{"project_id": "project"}, cwd: []string{"directory"},
				null: []string{"parent_id", "share_url", "workspace_id", "fork_session_id", "fork_boundary"}},
			// The session's counter: without it the next message would reuse a
			// seq the session already holds.
			{name: "event_sequence", where: "aggregate_id = :sid", refs: map[string]string{"aggregate_id": "session_v2"}, null: []string{"owner_id"}},
			{name: "session_message", where: "session_id = :sid", pk: "id", refs: map[string]string{"session_id": "session_v2"}, jsonCols: []string{"data"}},
			{name: "session_part", where: "session_id = :sid", refs: map[string]string{"message_id": "session_message", "session_id": "session_v2"}, jsonCols: []string{"data"}},
		},
	})
}

func (d sqliteDialect) Format() string { return d.format }

// quoteLiteral writes a text value as a SQL literal that no content can break out of.
func quoteLiteral(s string) string { return "CAST(X'" + hex.EncodeToString([]byte(s)) + "' AS TEXT)" }

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func (t tableSpec) query(sid string) string {
	return "SELECT * FROM " + quoteIdent(t.name) + " WHERE " + strings.ReplaceAll(t.where, ":sid", quoteLiteral(sid)) + ";" // nosec GOSEC-G202 -- sqlite3 script built here: values are hex literals and identifiers are quoted
}

func run(ctx context.Context, sqlite string, stdin string, args ...string) ([]byte, error) {
	ec := exec.CommandContext(ctx, sqlite, args...) // nosec GOSEC-G204 -- sqlite3 with argv; values in the script are hex literals and identifiers are quoted
	ec.Env = proc.ScrubbedEnv()
	ec.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	ec.Stderr = &stderr
	out, err := ec.Output()
	if err != nil {
		msg := stderr.String()
		if strings.Contains(msg, "locked") || strings.Contains(msg, "busy") {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("sqlite3: %s", sanitize.Line(msg, 200))
	}
	return out, nil
}

func (d sqliteDialect) schemaVersion(ctx context.Context, sqlite, db string) (string, error) {
	rows, err := agentstore.SQLiteJSON(ctx, sqlite, db, d.version)
	if err != nil || len(rows) != 1 {
		return "", errors.New("the harness's store has no schema version belai reads")
	}
	var v string
	if json.Unmarshal(rows[0]["v"], &v) != nil || v == "" {
		return "", errors.New("the harness's store has no schema version belai reads")
	}
	return v, nil
}

func tables(ctx context.Context, sqlite, db string) (map[string]bool, error) {
	rows, err := agentstore.SQLiteJSON(ctx, sqlite, db, "SELECT name FROM sqlite_master WHERE type = 'table';")
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range rows {
		var n string
		_ = json.Unmarshal(r["name"], &n)
		out[n] = true
	}
	return out, nil
}

func columns(ctx context.Context, sqlite, db, table string) (map[string]bool, error) {
	rows, err := agentstore.SQLiteJSON(ctx, sqlite, db, "PRAGMA table_info("+quoteIdent(table)+");")
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range rows {
		var n string
		_ = json.Unmarshal(r["name"], &n)
		out[n] = true
	}
	return out, nil
}

func (d sqliteDialect) Export(ctx context.Context, s Source, o Options) (Payload, error) {
	if err := checkSrc(s); err != nil {
		return Payload{}, err
	}
	if o.SQLite == "" {
		return Payload{}, errors.New("sqlite3 is not on PATH on this host")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	d, err := d.at(ctx, o.SQLite, s.Path)
	if err != nil {
		return Payload{}, err
	}
	ver, err := d.schemaVersion(ctx, o.SQLite, s.Path)
	if err != nil {
		return Payload{}, err
	}
	have, err := tables(ctx, o.SQLite, s.Path)
	if err != nil {
		return Payload{}, err
	}
	p := Payload{Format: d.format, Harness: s.Harness, NativeID: s.NativeID, SrcCwd: s.Cwd,
		Title: sanitize.Line(s.Title, 120), SchemaVersion: ver}
	total := 0
	for _, t := range d.tables {
		if !have[t.name] {
			if t.optional {
				continue
			}
			return Payload{}, fmt.Errorf("the harness's store has no %s table", t.name)
		}
		rows, err := agentstore.SQLiteJSON(ctx, o.SQLite, s.Path, t.query(s.NativeID))
		if err != nil {
			return Payload{}, err
		}
		if t.name == d.tables[sessionTable(d)].name && len(rows) != 1 {
			return Payload{}, errors.New("that native session is not in the harness's store")
		}
		for _, r := range rows {
			for _, v := range r {
				total += len(v)
			}
		}
		if total > MaxPayloadBytes {
			return Payload{}, errors.New("the session is larger than a teleport takes")
		}
		p.Tables = append(p.Tables, Table{Name: t.name, Rows: rows})
	}
	return p, nil
}

// sessionTable is the index of the table whose key is the session id.
func sessionTable(d sqliteDialect) int {
	for i, t := range d.tables {
		if t.where == "id = :sid" {
			return i
		}
	}
	return 0
}

func (d sqliteDialect) spec(name string) (tableSpec, bool) {
	for _, t := range d.tables {
		if t.name == name {
			return t, true
		}
	}
	return tableSpec{}, false
}

// targetDB is the target's store: the first that exists. A harness that
// never ran on the target has none, and belai does not create its schema.
func (d sqliteDialect) targetDB(home string) (string, error) {
	for _, s := range d.stores {
		p := filepath.Join(home, s)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() { // nosec GOSEC-G304 -- a harness session database discovered in that harness's own data dir
			return p, nil
		}
	}
	return "", errors.New("the harness has no store on this host yet; run it once in the target directory first")
}

// numberShape is a JSON number sqlite3 wrote.
var numberShape = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)

// sqlValue writes one JSON value as a SQL literal.
func sqlValue(raw jsonRaw) (string, error) {
	t := bytes.TrimSpace(raw)
	switch {
	case len(t) == 0 || string(t) == "null":
		return "NULL", nil
	case t[0] == '"':
		var s string
		if err := json.Unmarshal(t, &s); err != nil {
			return "", err
		}
		return quoteLiteral(s), nil
	case string(t) == "true":
		return "1", nil
	case string(t) == "false":
		return "0", nil
	case numberShape.Match(t):
		return string(t), nil
	}
	return "", errors.New("the native bundle holds a value belai does not write")
}

func jsonStr(s string) string {
	b, _ := marshal(s)
	return string(b)
}

func (d sqliteDialect) Import(ctx context.Context, p Payload, t Target, o Options) (Result, error) {
	if o.SQLite == "" {
		return Result{}, errors.New("sqlite3 is not on PATH on this host")
	}
	db, err := d.targetDB(t.Home)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if d, err = d.at(ctx, o.SQLite, db); err != nil {
		return Result{}, err
	}
	ver, err := d.schemaVersion(ctx, o.SQLite, db)
	if err != nil {
		return Result{}, err
	}
	if ver != p.SchemaVersion {
		return Result{}, ErrSchema
	}
	have, err := tables(ctx, o.SQLite, db)
	if err != nil {
		return Result{}, err
	}
	// Every table and column the payload carries must exist here, and only
	// tables this dialect moves are written.
	for _, tb := range p.Tables {
		spec, ok := d.spec(tb.Name)
		if !ok {
			return Result{}, fmt.Errorf("the native bundle carries a table belai does not import (%s)", sanitize.Ident(tb.Name, 40))
		}
		if !have[spec.name] {
			return Result{}, ErrSchema
		}
		cols, err := columns(ctx, o.SQLite, db, spec.name)
		if err != nil {
			return Result{}, err
		}
		for _, r := range tb.Rows {
			for c := range r {
				if !cols[c] {
					return Result{}, ErrSchema
				}
			}
		}
	}
	// Remap the text keys the target already holds.
	remap := map[string]map[string]string{}
	all := map[string]string{}
	for _, tb := range p.Tables {
		spec, _ := d.spec(tb.Name)
		if spec.pk == "" || spec.pkInt || spec.keep {
			continue
		}
		var ids []string
		for _, r := range tb.Rows {
			var id string
			if json.Unmarshal(r[spec.pk], &id) == nil && id != "" {
				ids = append(ids, id)
			}
		}
		taken, err := existing(ctx, o.SQLite, db, spec, ids)
		if err != nil {
			return Result{}, err
		}
		m := map[string]string{}
		for _, id := range ids {
			if taken[id] {
				n := id + "-" + suffix()
				if len(n) > 64 {
					n = id[:64-7] + "-" + suffix()
				}
				m[id], all[id] = n, n
			}
		}
		remap[spec.name] = m
	}
	sessionID := p.NativeID
	if n, ok := remap[d.tables[sessionTable(d)].name][p.NativeID]; ok {
		sessionID = n
	}
	var script strings.Builder
	script.WriteString(".bail on\nPRAGMA foreign_keys = ON;\nBEGIN IMMEDIATE;\n")
	rows := 0
	for _, tb := range p.Tables {
		spec, _ := d.spec(tb.Name)
		for _, r := range tb.Rows {
			stmt, err := d.insert(spec, r, remap, all, p.SrcCwd, t.Cwd)
			if err != nil {
				return Result{}, err
			}
			script.WriteString(stmt)
			rows++
		}
	}
	script.WriteString("COMMIT;\n")
	if _, err := run(ctx, o.SQLite, script.String(), db); err != nil {
		return Result{}, err
	}
	return Result{NativeID: sessionID, Path: db, Remapped: len(all)}, nil
}

// existing are the ids of ids the target's table already holds.
func existing(ctx context.Context, sqlite, db string, spec tableSpec, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for len(ids) > 0 {
		n := min(len(ids), 400)
		var lits []string
		for _, id := range ids[:n] {
			lits = append(lits, quoteLiteral(id))
		}
		ids = ids[n:]
		q := "SELECT " + quoteIdent(spec.pk) + " AS id FROM " + quoteIdent(spec.name) + " WHERE " + quoteIdent(spec.pk) + " IN (" + strings.Join(lits, ",") + ");" // nosec GOSEC-G202 -- sqlite3 script built here: values are hex literals and identifiers are quoted
		rows, err := agentstore.SQLiteJSON(ctx, sqlite, db, q)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			var id string
			if json.Unmarshal(r["id"], &id) == nil {
				out[id] = true
			}
		}
	}
	return out, nil
}

// insert writes one row as an INSERT statement.
func (d sqliteDialect) insert(spec tableSpec, row map[string]jsonRaw, remap map[string]map[string]string, all map[string]string, src, dst string) (string, error) {
	cols := make([]string, 0, len(row))
	for c := range row {
		if c == spec.pk && spec.pkInt {
			continue
		}
		cols = append(cols, c)
	}
	sort.Strings(cols)
	// The ids remapped, longest first, for the JSON columns.
	olds := make([]string, 0, len(all))
	for o := range all {
		olds = append(olds, o)
	}
	sort.Slice(olds, func(i, j int) bool { return len(olds[i]) > len(olds[j]) })
	vals := make([]string, 0, len(cols))
	for _, c := range cols {
		raw := row[c]
		var s string
		isStr := json.Unmarshal(raw, &s) == nil
		switch {
		case slices.Contains(spec.null, c):
			vals = append(vals, "NULL")
			continue
		case c == spec.pk && isStr:
			if n, ok := remap[spec.name][s]; ok {
				s = n
			}
			vals = append(vals, quoteLiteral(s))
			continue
		case spec.refs[c] != "" && isStr:
			if n, ok := remap[spec.refs[c]][s]; ok {
				s = n
			}
			vals = append(vals, quoteLiteral(s))
			continue
		case slices.Contains(spec.cwd, c) && isStr:
			n, _ := rebase(s, src, dst)
			vals = append(vals, quoteLiteral(n))
			continue
		case slices.Contains(spec.jsonCols, c) && isStr:
			for _, o := range olds {
				s = strings.ReplaceAll(s, jsonStr(o), jsonStr(all[o]))
			}
			s = strings.ReplaceAll(s, jsonStr(src), jsonStr(dst))
			vals = append(vals, quoteLiteral(s))
			continue
		}
		v, err := sqlValue(raw)
		if err != nil {
			return "", err
		}
		vals = append(vals, v)
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quoteIdent(c)
	}
	verb := "INSERT"
	if spec.keep {
		verb = "INSERT OR IGNORE"
	}
	return verb + " INTO " + quoteIdent(spec.name) + " (" + strings.Join(quoted, ", ") + ") VALUES (" + strings.Join(vals, ", ") + ");\n", nil // nosec GOSEC-G202 -- sqlite3 script: values are hex literals and identifiers are quoted
}
