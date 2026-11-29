package tools

import (
	"github.com/vulnesis/belai/internal/agentstore"
)

// Default builds the default tool registry for a working directory: Read
// (bounded to 64 KiB), Write, Edit, apply_patch, WebFetch, WebSearch when a search backend
// is configured, Bash, Grep, Glob, and Cd. readOnly is the master read-only
// switch: when true, every mutating tool (Write, Edit, and full Bash) is
// removed from the registry — a read-only Bash still ships, so inspection
// remains available.
//
// Every path-taking tool shares one working-directory tracker rooted at
// workdir, so a Cd call moves all of them together and none of them can be
// left pointing at a directory the others have left.
func Default(workdir string, readOnly bool) *Registry {
	cwd := NewCwd(workdir)
	hub := &KnowledgeHub{}
	cloud := &CloudHub{}
	// One read record for the session: Read notes, Edit and Write check.
	reads := NewReadState()
	var list []Tool
	list = append(list, &Read{Root: workdir, MaxBytes: 64 * 1024, Cwd: cwd, Reads: reads, Knowledge: hub})
	list = append(list, &Write{Root: workdir, MaxBytes: MaxWriteBytes, Cwd: cwd, Reads: reads})
	list = append(list, &Edit{Root: workdir, MaxBytes: MaxWriteBytes, Cwd: cwd, Reads: reads})
	list = append(list, &ApplyPatch{Root: workdir, MaxBytes: MaxWriteBytes, Cwd: cwd, Reads: reads})
	// Outline and Symbol serve the session's symbol index; until a session
	// installs its source in the hub they answer that it is not available.
	symbols := &SymbolHub{}
	list = append(list, &Outline{Root: workdir, Cwd: cwd, Hub: symbols}, &Symbol{Hub: symbols, MaxResults: 50})
	pages := &WebPages{}
	list = append(list, &WebFetch{Pages: pages})
	ws := &WebSearch{}
	if ws.Available() {
		list = append(list, ws)
	}
	list = append(list, &Bash{Root: workdir, ReadOnly: readOnly, Timeout: BashDefaultTimeout, MaxBytes: 64 * 1024, Cwd: cwd})
	list = append(list, &Grep{Root: workdir, MaxMatches: 200, MaxLineLen: 200, Cwd: cwd, Knowledge: hub})
	list = append(list, &Glob{Root: workdir, MaxResults: 200, Cwd: cwd, Knowledge: hub})
	list = append(list, &Cd{Cwd: cwd})
	list = append(list, UpdatePlan{})
	list = append(list, Todo{})
	list = append(list, ExitPlanMode{})
	list = append(list, AskUserQuestion{})
	list = append(list, Task{})
	// Skill loads an installed skill by name; SkillDraft proposes a new one
	// and always asks. ReadOnly drops SkillDraft with the other writers.
	list = append(list, Skill{}, SkillDraft{})
	// The three agent-store tools read other agents' stores through the
	// static registry. Probing is lazy (first use), not at startup, so a
	// registry built here costs nothing until a call is made.
	list = append(list, NewAgentStoreTools(agentstore.New("", workdir), workdir)...)
	// The repo memory tools are core: every session has them, scoped to the
	// working directory's repository key (docs/a2a.md#repo-memory).
	memory := NewRepoMemoryHub(workdir)
	list = append(list, RepoMemoryTools(memory)...)

	base := NewRegistry(list...)
	base.cwd = cwd
	base.hub = hub
	base.cloud = cloud
	base.pages = pages
	base.symbols = symbols
	base.memory = memory
	if readOnly {
		return base.ReadOnly()
	}
	return base
}
