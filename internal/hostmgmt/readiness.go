package hostmgmt

// Readiness (Keleustes docs/readiness.md): what this machine can do for the
// factory — its git repositories, the tools their CI names, forge CLI
// sign-in, author identity and signing — reported on Host.Readiness.
//
// belai is the lowest-priority reporter. It starts with a heartbeat and
// walks nothing until Keleustes says belai owns the machine (no Keleustes,
// satellite or kls-broker reports for it). With Keleustes on the same
// machine it stays to heartbeats. The machine key is computed exactly as
// kls-scan computes it, so both land on the same machine record.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"gopkg.in/yaml.v3"
)

// ReadinessTransport is the Host.Readiness RPC (the gRPC transport has it;
// a transport without it simply never reports readiness).
type ReadinessTransport interface {
	Readiness(ctx context.Context, in *nodev1.ReadinessReport) (*nodev1.ReadinessAck, error)
}

func (g grpcTransport) Readiness(ctx context.Context, in *nodev1.ReadinessReport) (*nodev1.ReadinessAck, error) {
	return g.c.Readiness(ctx, in)
}

const (
	readinessReporter = "belai"
	maxCITokens       = 200
	maxBranches       = 200
	maxReadinessStr   = 300
	maxCIFile         = 512 * 1024
)

// skipDirs are never walked (kls-scan walk.rs SKIP).
var skipDirs = map[string]bool{
	"node_modules": true, "target": true, "vendor": true, "dist": true, "build": true, "out": true,
	"__pycache__": true, "venv": true, "site-packages": true, "Library": true, "AppData": true,
	"Applications": true, "snap": true, "pkg": true, "bower_components": true, "Pods": true, "DerivedData": true,
}

// dispatchers and shellWords mirror kls-scan catalog.rs.
var dispatchers = map[string]bool{"cargo": true, "npx": true, "pipx": true, "uvx": true, "gh": true, "cosign": true}

var shellWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`if then else elif fi for do done while case esac export echo cd set test [ [[ true false exit source . printf mkdir rm cp mv cat ls chmod sudo env local return shift unset read eval exec { } ( ) tee grep sed awk tr cut sort uniq head tail xargs find touch ln pwd wc curl wget tar unzip sh bash zsh pushd popd sleep date basename dirname`) {
		shellWords[w] = true
	}
}

// readinessHostname matches kls-scan machine::hostname.
func readinessHostname() string {
	if h := os.Getenv("HOSTNAME"); h != "" {
		return h
	}
	for _, p := range []string{"/etc/hostname", "/proc/sys/kernel/hostname"} {
		if b, err := os.ReadFile(p); err == nil { // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	return os.Getenv("COMPUTERNAME")
}

func osMachineID(ctx context.Context) string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil { // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output() // nosec GOSEC-G204 -- fixed system probes and git/forge CLIs with argv, no shell
		if err == nil {
			for _, l := range strings.Split(string(out), "\n") {
				if strings.Contains(l, "IOPlatformUUID") {
					parts := strings.Split(l, `"`)
					if len(parts) >= 2 {
						return parts[len(parts)-2]
					}
				}
			}
		}
	case "windows":
		out, err := exec.CommandContext(ctx, "reg", "query", `HKLM\SOFTWARE\Microsoft\Cryptography`, "/v", "MachineGuid").Output() // nosec GOSEC-G204 -- fixed system probes and git/forge CLIs with argv, no shell
		if err == nil {
			for _, l := range strings.Split(string(out), "\n") {
				if strings.Contains(l, "MachineGuid") {
					f := strings.Fields(l)
					if len(f) > 0 {
						return f[len(f)-1]
					}
				}
			}
		}
	}
	return ""
}

// machineKeyOf is kls-scan machine::key_of.
func machineKeyOf(machineID, user string) string {
	h := sha256.New()
	h.Write([]byte("keleustes-readiness-machine\x00"))
	h.Write([]byte(machineID))
	h.Write([]byte("\x00"))
	h.Write([]byte(user))
	return hex.EncodeToString(h.Sum(nil))
}

// ReadinessMachineKey is this machine's key, as Keleustes computes it.
func ReadinessMachineKey(ctx context.Context) string {
	id := osMachineID(ctx)
	if id == "" {
		id = readinessHostname()
	}
	user := os.Getenv("USER")
	if user == "" {
		user = os.Getenv("USERNAME")
	}
	return machineKeyOf(id, user)
}

func rcut(s string) string {
	if len(s) > maxReadinessStr {
		return s[:maxReadinessStr]
	}
	return s
}

func (m *Manager) homeRel(p string) string {
	h := m.o.UserHome
	if h == "" {
		return filepath.ToSlash(p)
	}
	if p == h {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, h+string(filepath.Separator)); ok {
		return "~/" + filepath.ToSlash(rest)
	}
	return filepath.ToSlash(p)
}

func (m *Manager) expand(s string) string {
	if s == "~" {
		return m.o.UserHome
	}
	if rest, ok := strings.CutPrefix(s, "~/"); ok && m.o.UserHome != "" {
		return filepath.Join(m.o.UserHome, filepath.FromSlash(rest))
	}
	return s
}

// readinessState is the reporter's memory across steps.
type readinessState struct {
	generation uint64
	digest     string
	owner      bool
	wantFull   bool
	nextFull   time.Time
	heartbeat  time.Duration
	interval   time.Duration
	config     *nodev1.ReadinessConfig
	rescans    []*nodev1.ReadinessRescan
	machine    *nodev1.ReadinessMachine
}

// readinessLoop reports until ctx ends; a failed call waits and retries
// (a Keleustes too old for Host.Readiness answers Unimplemented: back off).
func (m *Manager) readinessLoop(ctx context.Context, t ReadinessTransport) {
	st := &readinessState{heartbeat: 20 * time.Second, interval: 30 * time.Minute}
	for ctx.Err() == nil {
		wait, err := m.readinessStep(ctx, t, st)
		if err != nil {
			wait = 5 * time.Minute
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}
}

func (m *Manager) readinessStep(ctx context.Context, t ReadinessTransport, st *readinessState) (time.Duration, error) {
	if st.machine == nil {
		st.machine = &nodev1.ReadinessMachine{
			Key:             ReadinessMachineKey(ctx),
			Hostname:        readinessHostname(),
			Os:              readinessOS(),
			Arch:            runtime.GOARCH,
			Reporter:        readinessReporter,
			ReporterVersion: m.o.Version,
		}
	}
	var rescan *nodev1.ReadinessRescan
	if st.owner && len(st.rescans) > 0 {
		rescan = st.rescans[0]
	}
	full := st.owner && (st.wantFull || (!st.nextFull.IsZero() && time.Now().After(st.nextFull)))
	var rep *nodev1.ReadinessReport
	switch {
	case rescan != nil:
		rep = m.readinessScan(ctx, st, rescan.GetRepos(), rescan.GetMachineOnly())
		rep.Scope.Answers = []string{rescan.GetId()}
		if rescan.GetFix() != "" {
			// belai runs no fixes for Keleustes; the person runs the command.
			rep.Scope.FixResults = []*nodev1.ReadinessFixResult{{Id: rescan.GetId(), Ok: false, Output: "belai does not run readiness fixes; run the command on this machine"}}
		}
	case full:
		rep = m.readinessScan(ctx, st, nil, false)
	default:
		rep = &nodev1.ReadinessReport{
			Machine: st.machine,
			Scope:   &nodev1.ReadinessScope{Generation: st.generation, Digest: st.digest, DigestOnly: true},
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	ack, err := t.Readiness(cctx, rep)
	cancel()
	if err != nil {
		return 0, err
	}
	if rescan != nil || full {
		st.digest = rep.GetScope().GetDigest()
		st.generation = max(st.generation, rep.GetScope().GetGeneration())
		if rescan != nil {
			st.rescans = st.rescans[1:]
		}
		if full {
			st.nextFull = time.Now().Add(st.interval)
		}
	}
	st.owner = ack.GetOwner()
	st.generation = max(st.generation, ack.GetAcceptedGeneration())
	if s := ack.GetHeartbeatS(); s > 0 {
		st.heartbeat = time.Duration(min(max(s, 5), 600)) * time.Second
	}
	if s := ack.GetIntervalS(); s > 0 {
		st.interval = time.Duration(max(s, 60)) * time.Second
	}
	if ack.GetConfig() != nil {
		st.config = ack.GetConfig()
	}
	st.wantFull = st.owner && ack.GetWant() == "full"
	for _, r := range ack.GetRescans() {
		dup := false
		for _, x := range st.rescans {
			dup = dup || x.GetId() == r.GetId()
		}
		if !dup {
			st.rescans = append(st.rescans, r)
		}
	}
	if !st.owner {
		st.rescans = nil
		st.nextFull = time.Time{}
	} else if st.nextFull.IsZero() {
		st.nextFull = time.Now().Add(st.interval)
	}
	if st.wantFull || len(st.rescans) > 0 {
		return 0, nil
	}
	return st.heartbeat, nil
}

func readinessOS() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

// readinessScan builds a report: everything, the listed repositories, or
// only the machine-wide facts.
func (m *Manager) readinessScan(ctx context.Context, st *readinessState, only []string, machineOnly bool) *nodev1.ReadinessReport {
	cfg := st.config
	if cfg == nil {
		cfg = &nodev1.ReadinessConfig{}
	}
	roots := cfg.GetRoots()
	if len(roots) == 0 {
		roots = []string{"~"}
	}
	depth := int(cfg.GetMaxDepth())
	if depth <= 0 {
		depth = 6
	}
	budget := time.Duration(cfg.GetBudgetS()) * time.Second
	if budget <= 0 {
		budget = 30 * time.Second
	}
	window := int(cfg.GetCommitWindow())
	started := time.Now()
	var dirs []string
	complete := true
	var notes []string
	switch {
	case machineOnly:
		complete = false
	case len(only) > 0:
		complete = false
		for _, p := range only {
			d := m.expand(p)
			if isRepo(d) {
				dirs = append(dirs, d)
			}
		}
	default:
		var ok bool
		dirs, ok, notes = m.walkRepos(roots, cfg.GetExcludes(), depth, budget)
		complete = ok
	}
	git, _ := exec.LookPath("git")
	rep := &nodev1.ReadinessReport{Machine: st.machine}
	if git != "" {
		for _, d := range dirs {
			rep.Repos = append(rep.Repos, m.readRepo(ctx, git, d, window))
		}
		rep.GitGlobal = m.gitConfig(ctx, git, "", true)
		resolveSSHAliases(ctx, rep.Repos)
	}
	rep.Tools = probeTools(cfg.GetTools())
	rep.Keys = m.sshKeys()
	rep.MachineContext = machineContext(m.o.UserHome)
	rep.ForgeClis = forgeCLIs(ctx, rep.Repos, cfg.GetForgeHosts())
	rep.Scope = &nodev1.ReadinessScope{
		Roots:      roots,
		Complete:   complete,
		StartedMs:  started.UnixMilli(),
		FinishedMs: time.Now().UnixMilli(),
		Generation: max(st.generation+1, uint64(time.Now().UnixMilli())),
		Notes:      notes,
		OnlyRepos:  only,
	}
	rep.Scope.Digest = readinessDigest(rep)
	return rep
}

// readinessDigest hashes the facts (everything but scope).
func readinessDigest(r *nodev1.ReadinessReport) string {
	h := sha256.New()
	for _, x := range r.Repos {
		h.Write([]byte(x.String()))
	}
	for _, x := range r.Tools {
		h.Write([]byte(x.String()))
	}
	for _, x := range r.ForgeClis {
		h.Write([]byte(x.String()))
	}
	for _, x := range r.Keys {
		h.Write([]byte(x.String()))
	}
	h.Write([]byte(r.GetGitGlobal().String()))
	h.Write([]byte(r.GetMachineContext().String()))
	return hex.EncodeToString(h.Sum(nil))
}

// isRepo: ".git" is a directory with a HEAD, or a "gitdir:" file.
func isRepo(dir string) bool {
	g := filepath.Join(dir, ".git")
	fi, err := os.Lstat(g)
	if err != nil {
		return false
	}
	if fi.IsDir() {
		h, err := os.Stat(filepath.Join(g, "HEAD")) // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
		return err == nil && h.Mode().IsRegular()
	}
	if fi.Mode().IsRegular() {
		b, err := os.ReadFile(g) // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
		return err == nil && strings.HasPrefix(strings.TrimSpace(string(b)), "gitdir:")
	}
	return false
}

// walkRepos finds repositories under roots (breadth first, no symlinks,
// stopping at each repository) within the depth and time budget.
func (m *Manager) walkRepos(roots, excludes []string, depth int, budget time.Duration) ([]string, bool, []string) {
	deadline := time.Now().Add(budget)
	type item struct {
		dir   string
		depth int
	}
	var out, notes []string
	complete := true
	excluded := func(p string) bool {
		base := filepath.Base(p)
		for _, e := range excludes {
			if e == base || m.expand(e) == p {
				return true
			}
		}
		return false
	}
	var queue []item
	for _, r := range roots {
		d := m.expand(r)
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() { // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
			complete = false
			notes = append(notes, r+": missing")
			continue
		}
		queue = append(queue, item{d, 0})
	}
	for len(queue) > 0 {
		if time.Now().After(deadline) {
			return out, false, append(notes, "time budget")
		}
		it := queue[0]
		queue = queue[1:]
		if isRepo(it.dir) {
			out = append(out, it.dir)
			continue
		}
		if it.depth >= depth {
			continue
		}
		ents, err := os.ReadDir(it.dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			n := e.Name()
			if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || strings.HasPrefix(n, ".") || skipDirs[n] {
				continue
			}
			p := filepath.Join(it.dir, n)
			if excluded(p) {
				continue
			}
			queue = append(queue, item{p, it.depth + 1})
		}
	}
	sort.Strings(out)
	return out, complete, notes
}

func readinessGit(ctx context.Context, git, dir string, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, git, args...) // nosec GOSEC-G204 -- fixed system probes and git/forge CLIs with argv, no shell
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	return string(out), err == nil
}

const configKeys = `^(user\.(name|email|signingkey)|commit\.gpgsign|tag\.gpgsign|gpg\.format|gpg\.ssh\.allowedsignersfile)$`

func (m *Manager) readRepo(ctx context.Context, git, dir string, window int) *nodev1.ReadinessRepo {
	r := &nodev1.ReadinessRepo{Path: m.homeRel(dir)}
	if fi, err := os.Lstat(filepath.Join(dir, ".git")); err == nil && fi.Mode().IsRegular() {
		r.Worktree = true
	}
	if s, ok := readinessGit(ctx, git, dir, "rev-parse", "--verify", "-q", "HEAD"); ok {
		r.Head = strings.TrimSpace(s)
	}
	if s, ok := readinessGit(ctx, git, dir, "symbolic-ref", "-q", "--short", "HEAD"); ok {
		r.Branch = strings.TrimSpace(s)
	}
	r.Detached = r.Branch == ""
	if s, ok := readinessGit(ctx, git, dir, "status", "--porcelain", "--untracked-files=no"); ok {
		r.Dirty = strings.TrimSpace(s) != ""
	}
	if s, ok := readinessGit(ctx, git, dir, "for-each-ref", "--format=%(refname:short)%1f%(objectname)%1f%(upstream:short)%1f%(upstream:track,nobracket)", "refs/heads"); ok {
		r.Branches = parseBranches(s)
	}
	if s, ok := readinessGit(ctx, git, dir, "remote", "-v"); ok {
		r.Remotes = parseRemotes(s)
	}
	r.Git = m.gitConfig(ctx, git, dir, false)
	if window > 0 {
		if s, ok := readinessGit(ctx, git, dir, "log", "-n"+strconv.Itoa(window), "--format=%H%x1f%ae%x1f%ce%x1f%G?%x1f%GK%x1f%ct%x1e"); ok {
			r.Commits = parseLog(s)
		}
	}
	r.Ci = readCI(dir)
	hooksDir, hooksPath := hooksLocation(ctx, git, dir)
	r.Context = repoContext(dir, hooksDir, hooksPath)
	return r
}

func parseBranches(s string) []*nodev1.ReadinessBranch {
	var out []*nodev1.ReadinessBranch
	for _, l := range strings.Split(s, "\n") {
		f := strings.Split(l, "\x1f")
		if len(f) == 0 || f[0] == "" {
			continue
		}
		get := func(i int) string {
			if i < len(f) {
				return f[i]
			}
			return ""
		}
		num := func(word string) uint32 {
			for _, p := range strings.Split(get(3), ",") {
				if rest, ok := strings.CutPrefix(strings.TrimSpace(p), word); ok {
					n, err := strconv.ParseUint(strings.TrimSpace(rest), 10, 32)
					if err != nil {
						return 0
					}
					return uint32(n)
				}
			}
			return 0
		}
		out = append(out, &nodev1.ReadinessBranch{Name: rcut(f[0]), Head: get(1), Upstream: rcut(get(2)), Ahead: num("ahead"), Behind: num("behind")})
		if len(out) >= maxBranches {
			break
		}
	}
	return out
}

// stripCredentials drops "user:password@" from URLs ("git@host:path" keeps
// its user: that is not a secret). Keleustes works the forge out itself.
func stripCredentials(u string) string {
	i := strings.Index(u, "://")
	if i < 0 {
		return u
	}
	rest := u[i+3:]
	slash := strings.IndexByte(rest, '/')
	host := rest
	if slash >= 0 {
		host = rest[:slash]
	}
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		return u[:i+3] + rest[at+1:]
	}
	return u
}

func parseRemotes(s string) []*nodev1.ReadinessRemote {
	var out []*nodev1.ReadinessRemote
	seen := map[string]bool{}
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || seen[f[0]] {
			continue
		}
		seen[f[0]] = true
		out = append(out, &nodev1.ReadinessRemote{Name: rcut(f[0]), Url: rcut(stripCredentials(f[1]))})
	}
	return out
}

func parseLog(s string) []*nodev1.ReadinessCommit {
	var out []*nodev1.ReadinessCommit
	for _, r := range strings.Split(s, "\x1e") {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		f := strings.Split(r, "\x1f")
		get := func(i int) string {
			if i < len(f) {
				return f[i]
			}
			return ""
		}
		sig := get(3)
		if sig == "" {
			sig = "N"
		}
		at, _ := strconv.ParseInt(get(5), 10, 64)
		out = append(out, &nodev1.ReadinessCommit{Sha: f[0], AuthorEmail: rcut(get(1)), CommitterEmail: rcut(get(2)), Signature: sig, SignerKey: rcut(get(4)), AtMs: at * 1000})
	}
	return out
}

func (m *Manager) gitConfig(ctx context.Context, git, dir string, global bool) *nodev1.ReadinessGitConfig {
	args := []string{"config", "-z", "--get-regexp", configKeys}
	if global {
		args = []string{"config", "--global", "-z", "--get-regexp", configKeys}
	}
	s, _ := readinessGit(ctx, git, dir, args...)
	c := &nodev1.ReadinessGitConfig{}
	truthy := func(v string) bool {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "yes", "on", "1":
			return true
		}
		return false
	}
	for _, rec := range strings.Split(s, "\x00") {
		k, v, _ := strings.Cut(rec, "\n")
		switch strings.ToLower(k) {
		case "user.name":
			c.UserName = rcut(v)
		case "user.email":
			c.UserEmail = rcut(v)
		case "user.signingkey":
			c.SigningKey = rcut(v)
		case "commit.gpgsign":
			c.CommitGpgsign = truthy(v)
		case "tag.gpgsign":
			c.TagGpgsign = truthy(v)
		case "gpg.format":
			c.GpgFormat = rcut(v)
		case "gpg.ssh.allowedsignersfile":
			c.AllowedSignersFile = rcut(v)
		}
	}
	m.finishSigningKey(c)
	return c
}

// finishSigningKey: an inline key becomes its fingerprint, a key path
// becomes home-relative with the fingerprint of its .pub (kls-scan git.rs).
func (m *Manager) finishSigningKey(c *nodev1.ReadinessGitConfig) {
	k := strings.TrimSpace(c.SigningKey)
	if k == "" {
		return
	}
	inline, isInline := strings.CutPrefix(k, "key::")
	if !isInline && strings.HasPrefix(k, "ssh-") {
		inline, isInline = k, true
	}
	if isInline {
		c.SigningKeyFingerprint = sshFingerprint(inline)
		c.SigningKey = "key::" + c.SigningKeyFingerprint
		return
	}
	if c.GpgFormat == "ssh" || strings.Contains(k, "/") || strings.HasPrefix(k, "~") {
		p := m.expand(k)
		pub := p
		if filepath.Ext(p) != ".pub" {
			pub = p + ".pub"
		}
		if b, err := os.ReadFile(pub); err == nil { // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
			c.SigningKeyFingerprint = sshFingerprint(strings.TrimSpace(string(b)))
		}
		c.SigningKey = m.homeRel(p)
	}
}

// sshFingerprint is OpenSSH's SHA256 fingerprint of a public key line.
func sshFingerprint(line string) string {
	f := strings.Fields(line)
	if len(f) == 0 {
		return ""
	}
	blob := f[0]
	if (strings.HasPrefix(f[0], "ssh-") || strings.HasPrefix(f[0], "ecdsa-") || strings.HasPrefix(f[0], "sk-")) && len(f) > 1 {
		blob = f[1]
	}
	raw, err := base64.StdEncoding.DecodeString(blob)
	if err != nil || len(raw) < 16 {
		return ""
	}
	d := sha256.Sum256(raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(d[:])
}

func (m *Manager) sshKeys() []*nodev1.ReadinessKey {
	if m.o.UserHome == "" {
		return nil
	}
	dir := filepath.Join(m.o.UserHome, ".ssh")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []*nodev1.ReadinessKey
	for _, e := range ents {
		if filepath.Ext(e.Name()) != ".pub" || len(out) >= 64 {
			continue
		}
		p := filepath.Join(dir, e.Name())
		fi, err := os.Stat(p) // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > 16*1024 {
			continue
		}
		b, err := os.ReadFile(p) // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
		if err != nil {
			continue
		}
		line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
		f := strings.Fields(line)
		fp := sshFingerprint(line)
		if len(f) < 2 || fp == "" {
			continue
		}
		comment := strings.Join(f[2:], " ")
		if len(comment) > 120 {
			comment = comment[:120]
		}
		out = append(out, &nodev1.ReadinessKey{Kind: "ssh", Fingerprint: fp, Path: m.homeRel(p), Algorithm: f[0], Comment: comment})
	}
	return out
}

// probeTools looks for each "name|program" Keleustes listed.
func probeTools(list []string) []*nodev1.ReadinessTool {
	var out []*nodev1.ReadinessTool
	for _, e := range list {
		name, prog, ok := strings.Cut(e, "|")
		if !ok || prog == "" || strings.ContainsAny(prog, `/\`) {
			continue
		}
		if p, err := exec.LookPath(prog); err == nil {
			out = append(out, &nodev1.ReadinessTool{Name: name, Path: p})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// remoteHost is the host of a remote URL (scp-style or URL).
func remoteHost(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		rest := u[i+3:]
		if at := strings.LastIndexByte(strings.SplitN(rest, "/", 2)[0], '@'); at >= 0 {
			rest = rest[at+1:]
		}
		h := strings.SplitN(rest, "/", 2)[0]
		return strings.ToLower(strings.SplitN(h, ":", 2)[0])
	}
	if at := strings.IndexByte(u, '@'); at >= 0 {
		u = u[at+1:]
	}
	if c := strings.IndexByte(u, ':'); c > 0 {
		return strings.ToLower(u[:c])
	}
	return ""
}

func forgeOfHost(h string) string {
	switch {
	case h == "github.com" || h == "ssh.github.com":
		return "github"
	case h == "gitlab.com" || strings.HasPrefix(h, "gitlab."):
		return "gitlab"
	case h == "codeberg.org":
		return "codeberg"
	case strings.HasPrefix(h, "gitea.") || strings.HasPrefix(h, "forgejo."):
		return "gitea"
	}
	return ""
}

// forgeCLIs reports whether gh, glab or tea is signed in for each forge
// host the repositories (and Keleustes' "forge|host" list) use.
func forgeCLIs(ctx context.Context, repos []*nodev1.ReadinessRepo, extra []string) []*nodev1.ReadinessForgeCli {
	type fh struct{ forge, host string }
	seen := map[fh]bool{}
	var hosts []fh
	add := func(f, h string) {
		k := fh{f, h}
		if f != "" && h != "" && !seen[k] {
			seen[k] = true
			hosts = append(hosts, k)
		}
	}
	for _, r := range repos {
		for _, rm := range r.GetRemotes() {
			h := remoteHostOf(rm)
			add(forgeOfHost(h), h)
		}
	}
	for _, e := range extra {
		f, h, _ := strings.Cut(e, "|")
		add(f, h)
	}
	var out []*nodev1.ReadinessForgeCli
	for _, x := range hosts {
		cli := map[string]string{"github": "gh", "gitlab": "glab", "gitea": "tea", "forgejo": "tea", "codeberg": "tea"}[x.forge]
		if cli == "" {
			continue
		}
		row := &nodev1.ReadinessForgeCli{Cli: cli, Host: x.host}
		prog, err := exec.LookPath(cli)
		if err != nil {
			row.Note = "not installed"
			out = append(out, row)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		var cmd *exec.Cmd
		switch cli {
		case "tea":
			cmd = exec.CommandContext(cctx, prog, "login", "list", "--output", "simple") // nosec GOSEC-G204 -- fixed system probes and git/forge CLIs with argv, no shell
		default:
			cmd = exec.CommandContext(cctx, prog, "auth", "status", "--hostname", x.host) // nosec GOSEC-G204 -- fixed system probes and git/forge CLIs with argv, no shell
		}
		cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
		var buf bytes.Buffer
		cmd.Stdout, cmd.Stderr = &buf, &buf
		err = cmd.Run()
		cancel()
		text := buf.String()
		switch cli {
		case "tea":
			row.SignedIn = err == nil && strings.Contains(text, x.host)
		default:
			row.SignedIn = err == nil
		}
		row.Account = accountIn(text)
		if !row.SignedIn {
			row.Note = "not signed in"
		}
		out = append(out, row)
	}
	return out
}

// accountIn finds "account NAME" / "as NAME" in auth status output.
func accountIn(s string) string {
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		for i, w := range f {
			if (w == "account" || w == "as") && i+1 < len(f) {
				return strings.Trim(f[i+1], "()'\".,")
			}
		}
	}
	return ""
}

// ---- CI -------------------------------------------------------------------

var errNotFile = errors.New("not a file")

func readCIFile(root, p, system string) (*nodev1.ReadinessCiFile, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxCIFile {
		return nil, errNotFile
	}
	b, err := os.ReadFile(p) // nosec GOSEC-G304 -- fixed system and home files probed for host readiness
	if err != nil {
		return nil, err
	}
	rel, _ := filepath.Rel(root, p)
	return &nodev1.ReadinessCiFile{Path: filepath.ToSlash(rel), System: system, Tokens: ciTokens(b)}, nil
}

func readCI(root string) []*nodev1.ReadinessCiFile {
	var out []*nodev1.ReadinessCiFile
	for _, d := range []string{".github/workflows", ".gitea/workflows", ".forgejo/workflows"} {
		ents, err := os.ReadDir(filepath.Join(root, d))
		if err != nil {
			continue
		}
		var names []string
		for _, e := range ents {
			if ext := filepath.Ext(e.Name()); ext == ".yml" || ext == ".yaml" {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		if len(names) > 64 {
			names = names[:64]
		}
		for _, n := range names {
			if f, err := readCIFile(root, filepath.Join(root, d, n), "github-actions"); err == nil {
				out = append(out, f)
			}
		}
	}
	for _, x := range [][2]string{{".gitlab-ci.yml", "gitlab-ci"}, {"bitbucket-pipelines.yml", "bitbucket-pipelines"}} {
		if f, err := readCIFile(root, filepath.Join(root, x[0]), x[1]); err == nil {
			out = append(out, f)
		}
	}
	return out
}

// ciTokens mirrors kls-scan ci.rs tokens: "uses:<action>", "image:<name>",
// "run:<program>" and allowlisted "var:<NAME>".
func ciTokens(b []byte) []string {
	var doc yaml.Node
	if yaml.Unmarshal(b, &doc) != nil {
		return nil
	}
	var out []string
	push := func(t string) {
		if len(out) >= maxCITokens {
			return
		}
		for _, x := range out {
			if x == t {
				return
			}
		}
		out = append(out, t)
	}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		switch n.Kind {
		case yaml.DocumentNode, yaml.SequenceNode:
			for _, c := range n.Content {
				walk(c)
			}
		case yaml.AliasNode:
			// Aliases are not followed (no loops).
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i].Value, n.Content[i+1]
				switch k {
				case "uses":
					if v.Kind == yaml.ScalarNode {
						r := strings.TrimSpace(strings.SplitN(v.Value, "@", 2)[0])
						if r != "" && !strings.Contains(r, "${{") {
							push("uses:" + strings.ToLower(r))
						}
					}
				case "image":
					name := ""
					if v.Kind == yaml.ScalarNode {
						name = v.Value
					} else if v.Kind == yaml.MappingNode {
						for j := 0; j+1 < len(v.Content); j += 2 {
							if v.Content[j].Value == "name" {
								name = v.Content[j+1].Value
							}
						}
					}
					name = strings.TrimSpace(name)
					if name != "" && !strings.Contains(name, "$") {
						push("image:" + name)
					}
				case "variables":
					if v.Kind == yaml.MappingNode {
						for j := 0; j+1 < len(v.Content); j += 2 {
							if v.Content[j].Value == "RUNNER_GENERATE_ARTIFACTS_METADATA" {
								push("var:RUNNER_GENERATE_ARTIFACTS_METADATA")
							}
						}
					}
				case "run", "script", "before_script", "after_script":
					for _, line := range scriptLines(v) {
						for _, c := range ciCommands(line) {
							push("run:" + c)
						}
					}
					walk(v)
				default:
					walk(v)
				}
			}
		}
	}
	walk(&doc)
	return out
}

func scriptLines(v *yaml.Node) []string {
	switch v.Kind {
	case yaml.ScalarNode:
		return strings.Split(v.Value, "\n")
	case yaml.SequenceNode:
		var out []string
		for _, c := range v.Content {
			if c.Kind == yaml.ScalarNode {
				out = append(out, strings.Split(c.Value, "\n")...)
			}
		}
		return out
	}
	return nil
}

func isAssignment(w string) bool {
	k, _, ok := strings.Cut(w, "=")
	if !ok || k == "" {
		return false
	}
	for _, c := range k {
		if !(c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func plainWord(w string) bool {
	for _, c := range w {
		if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// pipelineSeparators split a shell line into the stages that each run a program.
const pipelineSeparators = "|;&"

// ciCommands mirrors kls-scan ci.rs commands: the programs a shell line runs.
func ciCommands(line string) []string {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return nil
	}
	var out []string
	stages := strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(pipelineSeparators, r) })
	for _, stage := range stages {
		words := strings.Fields(stage)
		i := 0
		for i < len(words) && (words[i] == "sudo" || words[i] == "time" || words[i] == "exec" || isAssignment(words[i])) {
			i++
		}
		if i >= len(words) {
			continue
		}
		first := strings.Trim(words[i], `()"'`)
		rest := words[i+1:]
		if first == "" {
			continue
		}
		c := first[0]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '/') || strings.Contains(first, "${{") || shellWords[first] {
			continue
		}
		if strings.HasPrefix(first, "/") {
			first = first[strings.LastIndexByte(first, '/')+1:]
		}
		out = append(out, first)
		if !dispatchers[first] {
			continue
		}
		var args []string
		for _, w := range rest {
			if !strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "+") {
				args = append(args, w)
			}
		}
		if len(args) == 0 {
			continue
		}
		switch args[0] {
		case "run", "exec":
			if len(args) > 1 && plainWord(args[1]) {
				out = append(out, args[1])
			}
		default:
			if plainWord(args[0]) {
				out = append(out, first+" "+args[0])
			}
		}
	}
	return out
}
