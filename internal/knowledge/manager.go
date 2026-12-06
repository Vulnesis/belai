package knowledge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/knowledge/tags"
)

// Profile names the documents an agent profile lists. ID keys the index on
// disk, Name labels its addresses, and Paths are the user's own files and
// directories (the profile file is the user's, never a model's or a
// repository's).
type Profile struct {
	ID    string
	Name  string
	Paths []string
}

// Options says what a Store covers and how big each part may be.
type Options struct {
	// Root is the trusted repository root whose .vulnesis output is indexed;
	// empty means no project index.
	Root string
	// Profile is the agent profile whose documents are indexed, or nil.
	Profile *Profile
	// IndexTokens caps the profile's corpus, ProjectTokens the project's
	// (.vulnesis output and session files together); zero or less means the
	// config default.
	IndexTokens, ProjectTokens int
	// ProfileGate and ProjectGate admit chunks at ingestion; nil is sanitising
	// alone (the guardrails-off posture).
	ProfileGate, ProjectGate Gate
	// CopyOutside has a refresh also place copies of the profile's documents
	// that live outside the project under Root/.vulnesis/knowledge, so an agent
	// whose working directory is the project can open them with its file
	// tools. A fleet worker is copied to by the harness in its worktree
	// instead, so it leaves this off.
	CopyOutside bool
	// Tagger labels the persistent indexes' documents as they are ingested;
	// nil is the deterministic tags.Fast. A tagger that also implements
	// BeginRefresh(), is told when each Refresh starts, so it can bound the
	// work it does per refresh.
	Tagger tags.Tagger
	// SourceIndex turns on the source-tree index of Root (docs/knowledge.md,
	// "Source index"): it is the user's opt-in and off by default.
	// SourceTokens caps it and SourceFileBytes bounds one file; zero or less
	// means the config default. SourceGate admits its chunks; nil is sanitising
	// alone, the guardrails-off posture.
	SourceIndex                   bool
	SourceTokens, SourceFileBytes int
	SourceGate                    Gate
}

// sourceEvery is how long a source sync is left alone: it walks the whole
// tree, so a session that refreshes often does not repeat the walk. A
// Reindex overrides it.
const sourceEvery = 2 * time.Minute

// Report is what a Refresh did, as counts and harness-worded warnings only.
type Report struct {
	Profile, Project, Source Stats
	Warnings                 []string
}

// Store owns the indexes a session searches: the profile's, the project's and
// the session's own. Searches see whatever is loaded; Refresh brings the
// persistent two in line with their sources in the background. The profile can
// change under a live session (SetProfile), which is how the TUI follows the
// agent the user engages.
type Store struct {
	opts    Options
	projDir string

	refresh sync.Mutex // one Refresh at a time

	project *Index
	session *Index

	mu          sync.Mutex // guards what follows
	src         *Index     // the source-tree index, nil while it is off
	srcDir      string
	lastSource  time.Time
	forceSource bool
	prof        *Profile
	profile     *Index
	profDir     string
	warnings    []string
	running     bool
	again       bool
	lastRefresh time.Time
}

// Open loads the persisted indexes. It never fails the session: an index file
// that is missing is empty, one that fails its integrity check is replaced by
// an in-memory empty one (and never overwritten on disk), and each such case
// is a warning.
func Open(o Options) *Store {
	if o.IndexTokens <= 0 {
		o.IndexTokens = config.DefaultKnowledgeIndexTokens
	}
	if o.ProjectTokens <= 0 {
		o.ProjectTokens = config.DefaultKnowledgeProjectTokens
	}
	s := &Store{opts: o, session: NewIndex(SessionScope)}
	s.SetProfile(o.Profile)
	if o.Root != "" {
		dir, err := config.ProjectKnowledgeDir(o.Root)
		if err != nil {
			s.warn("knowledge: project index unavailable: " + err.Error())
		} else {
			s.projDir = dir
			s.project = s.load(dir, ProjectScope, "project")
			s.project.Fit(o.ProjectTokens)
		}
	}
	s.SetSource(o.SourceIndex, o.SourceTokens, o.SourceFileBytes)
	return s
}

// SetSource turns the source index on or off and sets its bounds (zero or less
// keeps the config default). Turning it on loads what is on disk at once and
// waits for Refresh to bring it up to date; turning it off drops it from every
// search, and leaves its file where it is. A store with no Root has none.
func (s *Store) SetSource(on bool, tokens, fileBytes int) {
	if s == nil {
		return
	}
	if tokens <= 0 {
		tokens = config.DefaultKnowledgeSourceTokens
	}
	if fileBytes <= 0 {
		fileBytes = config.DefaultKnowledgeSourceFileBytes
	}
	s.mu.Lock()
	s.opts.SourceIndex, s.opts.SourceTokens, s.opts.SourceFileBytes = on, tokens, fileBytes
	have, root := s.src, s.opts.Root
	s.mu.Unlock()
	if !on || root == "" {
		s.mu.Lock()
		s.src, s.srcDir = nil, ""
		s.mu.Unlock()
		return
	}
	if have != nil {
		have.Fit(tokens)
		return
	}
	dir, err := config.ProjectSourceDir(root)
	if err != nil {
		s.warn("knowledge: source index unavailable: " + err.Error())
		return
	}
	ix, err := LoadSource(dir)
	if err != nil {
		s.warn(fmt.Sprintf("knowledge: the source index failed to load and is empty for this session (%v)", errors.Unwrap(err)))
		ix = NewSourceIndex(SourceScope)
	}
	ix.Fit(tokens)
	s.mu.Lock()
	s.src, s.srcDir = ix, dir
	s.mu.Unlock()
}

// Reindex asks the next Refresh to read the source tree again whatever the
// interval, and starts one in the background. A file whose size, time and
// SHA-256 are unchanged is still not gated again.
func (s *Store) Reindex(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.forceSource = true
	s.mu.Unlock()
	s.RefreshAsync(ctx, 0)
}

// SourceOn reports whether the source index is on for this store.
func (s *Store) SourceOn() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.src != nil
}

// SetProfile makes p the profile whose documents are searchable, or with nil
// or no paths none. The same profile (id, name and paths) is a no-op; a
// different one loads its persisted index at once and waits for Refresh to
// bring it up to date.
func (s *Store) SetProfile(p *Profile) {
	if s == nil {
		return
	}
	if p != nil && len(p.Paths) == 0 {
		p = nil
	}
	s.mu.Lock()
	if sameProfile(s.prof, p) {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	var (
		ix  *Index
		dir string
	)
	if p != nil {
		var err error
		if dir, err = config.ProfileKnowledgeDir(p.ID); err != nil {
			s.warn("knowledge: profile index unavailable: " + err.Error())
			p = nil
		} else {
			ix = s.load(dir, p.Name, "profile")
			idx, _ := s.limits()
			ix.Fit(idx)
		}
	}
	s.mu.Lock()
	s.prof, s.profile, s.profDir = p, ix, dir
	s.mu.Unlock()
}

func sameProfile(a, b *Profile) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && a.Name == b.Name && slices.Equal(a.Paths, b.Paths)
}

func (s *Store) load(dir, name, what string) *Index {
	ix, err := Load(dir, name)
	if err != nil {
		s.warn(fmt.Sprintf("knowledge: the %s index failed to load and is empty for this session (%v)", what, errors.Unwrap(err)))
		return NewIndex(name)
	}
	return ix
}

func (s *Store) warn(w string) {
	s.mu.Lock()
	s.warnings = append(s.warnings, w)
	s.mu.Unlock()
}

// Warnings returns what Open and Refresh reported.
func (s *Store) Warnings() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.warnings...)
}

// Set returns the merged view a session searches: profile, project, session.
// It follows the store: a profile set later is searched by a Set taken earlier.
func (s *Store) Set() *Set {
	if s == nil {
		return nil
	}
	return &Set{fn: s.indexes}
}

func (s *Store) indexes() []*Index {
	s.mu.Lock()
	prof := s.profile
	s.mu.Unlock()
	var out []*Index
	s.mu.Lock()
	src := s.src
	s.mu.Unlock()
	for _, ix := range []*Index{prof, s.project, s.session, src} {
		if ix != nil {
			out = append(out, ix)
		}
	}
	return out
}

// Refresh re-reads the profile's documents and the project's .vulnesis output,
// ingests what changed through the gates, drops what has gone, and saves the
// indexes. It is safe to run while searches go on. Only a cancelled context
// returns an error; every other problem is a warning in the report.
func (s *Store) Refresh(ctx context.Context) (Report, error) {
	var rep Report
	if s == nil {
		return rep, nil
	}
	s.refresh.Lock()
	defer s.refresh.Unlock()
	s.mu.Lock()
	prof, pix, pdir := s.prof, s.profile, s.profDir
	opts := s.opts
	s.mu.Unlock()
	if b, ok := opts.Tagger.(interface{ BeginRefresh() }); ok {
		b.BeginRefresh()
	}
	pix.SetTagger(opts.Tagger)
	s.project.SetTagger(opts.Tagger)
	if pix != nil && prof != nil {
		owned, _ := config.ProfileFilesDir(prof.ID)
		st, err := SyncProfileOwned(ctx, pix, prof.Name, opts.Root, owned, prof.Paths, opts.ProfileGate, opts.ProjectGate, opts.IndexTokens)
		rep.Profile = st
		if err != nil {
			return rep, err
		}
		if err := saveIfUsed(pix, pdir); err != nil {
			rep.Warnings = append(rep.Warnings, "the profile index was not saved: "+err.Error())
		}
		if opts.CopyOutside && opts.Root != "" {
			if files, _, eerr := EnumerateProfileOwned(ctx, opts.Root, owned, prof.Paths); eerr == nil {
				CopyDocs(opts.Root, files, nil, nil, true)
			}
		}
	}
	if s.project != nil && opts.Root != "" {
		st, err := SyncProject(ctx, s.project, opts.Root, opts.ProjectGate, opts.ProjectTokens)
		rep.Project = st
		if err != nil {
			if ctx.Err() != nil {
				return rep, ctx.Err()
			}
			rep.Warnings = append(rep.Warnings, "the project index was not refreshed: "+err.Error())
		} else if err := saveIfUsed(s.project, s.projDir); err != nil {
			rep.Warnings = append(rep.Warnings, "the project index was not saved: "+err.Error())
		}
	}
	s.refreshSource(ctx, &rep)
	for _, w := range rep.Warnings {
		s.warn(w)
	}
	return rep, nil
}

// refreshSource syncs the source index when it is on and due. Its chunks are
// admitted by SourceGate and its tags are the deterministic ones: the
// knowledge_topics job never sees source text.
func (s *Store) refreshSource(ctx context.Context, rep *Report) {
	s.mu.Lock()
	src, dir, opts := s.src, s.srcDir, s.opts
	due := s.forceSource || s.lastSource.IsZero() || time.Since(s.lastSource) >= sourceEvery
	s.mu.Unlock()
	if src == nil || opts.Root == "" || !due {
		return
	}
	st, err := SyncSource(ctx, src, opts.Root, opts.SourceGate, opts.SourceTokens, opts.SourceFileBytes)
	rep.Source = st
	if err != nil {
		if ctx.Err() == nil {
			rep.Warnings = append(rep.Warnings, "the source index was not refreshed: "+err.Error())
		}
		return
	}
	s.mu.Lock()
	s.lastSource, s.forceSource = time.Now(), false
	s.mu.Unlock()
	if err := saveIfUsed(src, dir); err != nil {
		rep.Warnings = append(rep.Warnings, "the source index was not saved: "+err.Error())
	}
}

func (s *Store) limits() (indexTokens, projectTokens int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opts.IndexTokens, s.opts.ProjectTokens
}

// SetGates replaces the ingestion gates, so a store that outlives a change of
// provider classifies with the current one.
func (s *Store) SetGates(profile, project Gate) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.opts.ProfileGate, s.opts.ProjectGate = profile, project
	s.mu.Unlock()
}

// SetTagger replaces the tagger the persistent indexes use at their next
// Refresh, so a store that outlives a change of provider tags with the current
// backend.
func (s *Store) SetTagger(t tags.Tagger) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.opts.Tagger = t
	s.mu.Unlock()
}

// SetSourceGate replaces the gate that admits source chunks, so a store that
// outlives a change of provider classifies with the current one.
func (s *Store) SetSourceGate(g Gate) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.opts.SourceGate = g
	s.mu.Unlock()
}

// SetLimits replaces the corpus caps (zero or less keeps the config default)
// and trims any index that is now over its cap.
func (s *Store) SetLimits(indexTokens, projectTokens int) {
	if s == nil {
		return
	}
	if indexTokens <= 0 {
		indexTokens = config.DefaultKnowledgeIndexTokens
	}
	if projectTokens <= 0 {
		projectTokens = config.DefaultKnowledgeProjectTokens
	}
	s.mu.Lock()
	s.opts.IndexTokens, s.opts.ProjectTokens = indexTokens, projectTokens
	pix := s.profile
	s.mu.Unlock()
	pix.Fit(indexTokens)
	s.project.Fit(projectTokens)
}

// RefreshAsync starts a Refresh in the background unless the last one began
// less than minInterval ago. It reports whether it started one. A request with
// no interval (the profile just changed) that finds a refresh already running
// is not lost: it queues one more pass behind it, which sees the new profile.
func (s *Store) RefreshAsync(ctx context.Context, minInterval time.Duration) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	if s.running {
		if minInterval <= 0 {
			s.again = true
		}
		s.mu.Unlock()
		return false
	}
	if !s.lastRefresh.IsZero() && time.Since(s.lastRefresh) < minInterval {
		s.mu.Unlock()
		return false
	}
	s.running, s.lastRefresh = true, time.Now()
	s.mu.Unlock()
	go func() {
		for {
			_, _ = s.Refresh(ctx)
			s.mu.Lock()
			if s.again && ctx.Err() == nil {
				s.again = false
				s.mu.Unlock()
				continue
			}
			s.again, s.running = false, false
			s.mu.Unlock()
			return
		}
	}()
	return true
}

// saveIfUsed writes ix unless it is empty and has never been saved, so a
// project with nothing to index leaves no file behind.
func saveIfUsed(ix *Index, dir string) error {
	if len(ix.Docs()) == 0 {
		if _, err := os.Lstat(Path(dir)); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	return ix.Save(dir)
}

// AddSessionText indexes a file the user attached with `@`, for this session
// only: the text is chunked into the in-memory session index and dropped when
// the session ends. The file was already admitted by the attachment path, so
// there is no second classification. It shares the project cap with the
// .vulnesis output, which was indexed first.
func (s *Store) AddSessionText(ctx context.Context, name, source, text string) (Stats, error) {
	if s == nil {
		return Stats{}, nil
	}
	_, room := s.limits()
	if s.project != nil {
		room -= s.project.Tokens()
	}
	if room <= 0 {
		return Stats{Truncated: true, Skipped: 1}, ErrCapReached
	}
	// The session index holds other files too; the cap covers them all.
	other, addr := s.session.Tokens(), Address(SessionScope, name)
	for _, doc := range s.session.Docs() {
		if doc.Address == addr {
			other -= doc.Tokens
		}
	}
	return AddText(ctx, s.session, name, source, text, other+room)
}

// Docs lists the manifest of every index, for status output.
func (s *Store) Docs() map[string][]Doc {
	out := map[string][]Doc{}
	if s == nil {
		return out
	}
	for _, ix := range s.indexes() {
		out[ix.Name()] = append(out[ix.Name()], ix.Docs()...)
	}
	return out
}
