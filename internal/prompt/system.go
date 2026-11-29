// Package prompt assembles the user-controlled system prompt. All system
// prompt assembly flows through this manager. It carries at most one context
// block — the active plan, the active goal, or the active agent profile — and
// rewrites assistant voice guidance when caveman mode is on.
package prompt

import (
	"fmt"
	"strings"

	"github.com/vulnesis/belai/internal/proserules"
)

// Carrier identifies which single context block the system prompt carries.
type Carrier string

const (
	CarrierNone    Carrier = ""
	CarrierPlan    Carrier = "plan"
	CarrierGoal    Carrier = "goal"
	CarrierProfile Carrier = "profile"
)

// Options configures one system prompt rendering.
type Options struct {
	Carrier     Carrier
	PlanText    string
	GoalText    string
	ProfileText string
	Caveman     bool
	// Skills is the rendered list of available skills (name + description),
	// harness-loaded from disk. The classifier turns never carry these.
	Skills []string
	// SkillsMore is how many installed skills are not listed in Skills because
	// they do not fit the request; ToolSearch finds them.
	SkillsMore int
	// ExploreNote is a harness-generated framing sentence added when explore
	// subagent reports are appended as user turns.
	ExploreNote string
	// Explore marks a plan-mode explore subagent. It renders the exploration
	// preamble that tells the subagent to investigate with read-only tools
	// rather than ask the user for clarification.
	Explore bool
	// ExploreGoal renders the same read-only preamble for a goal-mode forced
	// edit-target survey, but without claiming the subagent is in plan-mode
	// exploration — it is gathering edit targets for a goal.
	ExploreGoal bool
	// ExploreTools is the detected registry the preamble names. It is data,
	// not prose: the preamble must only promise tools the registry actually
	// advertises, or the default abort policy rejects a hallucinated call and
	// aborts the whole turn. Empty means "the read-only tools listed below".
	ExploreTools []string
	// WorkDiscipline is agent/goal-mode guidance that tells the model to
	// start editing as soon as the change is clear and to interleave further
	// exploration with the edits. Plan mode must never set this: plan mode has
	// its own read-only contract and must not be told to start editing.
	WorkDiscipline bool
	// SymbolTools adds one line to the work discipline naming the Outline and
	// Symbol tools. It is set only when those tools are on the session's
	// surface, so the text never promises a tool the registry lacks.
	SymbolTools bool
	// CodeMode adds the code-mode section (docs/code-mode.md). It is set only
	// on an explicit code-mode turn, so no other mode's system text changes.
	CodeMode bool
	// DecisionTools adds the decision-tools section (docs/mcp.md "The decision
	// server"): when to ask the mcp__clef__ tools rather than reason to a pick. It
	// is set only when those tools are on the session's surface.
	DecisionTools bool
	// Provider and Model name the two identities the harness does not own.
	// Empty values are omitted rather than guessed at.
	Provider string
	Model    string
	// Tools describes the tool surface the model will receive. It is rendered
	// as its own sealed <tools> block rather than as part of the system text,
	// so the briefing and the tool list it describes can be verified — and
	// stripped — independently. A zero value renders no block, which is what
	// a tool-less turn (the classifier) requires.
	Tools ToolsOptions
	// RepoMap is the rendered harness-computed repository map block. It holds
	// facts only (paths, counts, commands, sizes), never repository prose.
	RepoMap string
	// WorkspaceBlock is the rendered harness-computed repo-map block for any
	// additional workspace directories added with /add-dir.
	WorkspaceBlock string
	// Environment is the rendered harness-fetched facts about the machine the
	// session runs on. Only the Pix Sandbox build sets it (internal/run
	// environment_sandbox.go): every other build leaves it empty and renders
	// nothing. Facts only, each checked by the harness before it gets here.
	Environment string
	// Persona is a fleet worker profile's own instructions (system prompt and
	// identity). It is user-authored text from the global profile directory or
	// a built-in, never repository, board or model text, and renders as its own
	// section beside whatever carrier is active.
	Persona string
}

// identity tells the model which of the three identities in a session is its
// own. Belai is the harness, not the assistant: an earlier version of this
// prompt opened with "You are Belai, an LLM coding harness", which the model
// read as an instruction to adopt Belai as its identity. It then disclaimed
// knowledge of itself — answering "I don't have visibility into the underlying
// model" to a direct question about what it is — because the prompt had
// replaced what it knows about itself from training.
//
// The harness names itself, names the provider, and leaves the model's own
// identity to the model.
func identity(provider, model string) string {
	var b strings.Builder
	b.WriteString("You are an AI model running inside Belai, an LLM coding harness.\n")
	b.WriteString("Three identities are in play in this session and they are not interchangeable:\n")
	b.WriteString("- Harness: Belai. The tooling around you: this prompt, the tools, the safety pipeline. Belai is not you.\n")
	if provider != "" {
		b.WriteString(fmt.Sprintf("- Provider: %s. The API serving this session.\n", provider))
	} else {
		b.WriteString("- Provider: the API serving this session.\n")
	}
	if model != "" {
		b.WriteString(fmt.Sprintf("- Model: %s, as the provider names it. That is you.\n", model))
	} else {
		b.WriteString("- Model: you.\n")
	}
	b.WriteString("Keep your own identity, capabilities, and knowledge as they come from your training. ")
	b.WriteString("Asked what you are, answer as yourself and name Belai as the harness rather than claiming to be it.\n")
	return b.String()
}

const normalVoice = "Voice guidance: respond clearly and professionally.\n"

// CavemanVoice is the caveman voice-guidance line. It is exported so the
// classifier's prose payload builders share one wording with the agent's own
// system prompt.
const CavemanVoice = "Voice guidance: talk like caveman. Short words. No long words. 'Me fix now.'\n"

// workDiscipline is the agent/goal-mode guidance section on how to make a
// change well: understand the code first, change as little as solves the
// task, verify. It is trusted harness text, rendered only when WorkDiscipline
// is requested and Explore is not.
func workDiscipline(symbolTools bool) string {
	symbols := ""
	if symbolTools {
		symbols = "- Outline lists a file's declarations with their line spans and Symbol finds where a name is declared: use them to choose a range to Read instead of reading a large file whole.\n"
	}
	return "Work discipline.\n" +
		"- Read the code you will change before editing it, along with its callers or the conventions it must follow. Edit from the exact bytes you read, never from memory.\n" +
		"- Make the smallest change that fully solves the task, matching the surrounding code's style, naming and comment density. Do not refactor or add features beyond what was asked.\n" +
		"- Batch independent calls: emit the reads, greps and globs you need together in one response. The leading run of read-only calls executes in parallel, so one batched round trip costs about what one call costs.\n" +
		"- After changing code, run the detected test or lint command and fix what it reports before calling the work done.\n" +
		"- Do not narrate a plan you are about to carry out; carry it out, then report what changed.\n" +
		"- The repository map lists the build/test commands and justfile recipes, and each turn's repository status lists the branch and changed paths: do not spend calls rediscovering them with ls, git status or by reading the justfile.\n" +
		symbols +
		"- Read a file once. A whole-file Read has no trailer; a partial one ends with a [Read: …] trailer naming the next offset or end of file. Never re-read what you already have.\n" +
		"- A \"tool result withheld: classified …\" line is a safety verdict on that content, not an error in your call: do not retry it; Grep for the lines you need or carry on without it.\n" +
		"- A result that starts \"tool call rejected\", \"tool result withheld: execution error\", \"malformed arguments\" or \"arguments may be truncated\" is an error in your own call: read it, fix the arguments, and issue the call again. A permission, hook, mode or scope refusal is a decision, not an error: do not retry it.\n"
}

// explorePreamble is the harness-authored guidance attached to a plan-mode
// explore subagent's system prompt. It is trusted harness text (SourceHarness
// provenance via SealSystem), never model output. When goalSurvey is true the
// opening names the goal survey's job — gathering edit targets for a goal —
// instead of claiming the subagent is in plan-mode exploration.
func explorePreamble(tools []string, goalSurvey bool) string {
	list := strings.Join(tools, ", ")
	if strings.TrimSpace(list) == "" {
		list = "the read-only tools listed below"
	}
	opening := "You are in plan-mode exploration."
	if goalSurvey {
		opening = "You are gathering edit targets for a goal."
	}
	return opening + " You may use the read-only tools listed below to investigate the repository. Prefer to discover facts yourself with the available read-only tools (" + list + ") rather than asking questions. " +
		"When a task mentions a remote repository, check the local index first: call Repos to see which checkouts are on this machine, then RepoFiles/RepoRead for one that is. Only use GH for a repository that is not available locally. " +
		"Only ask the user a clarifying question when you have exhausted the available evidence and the decision genuinely requires user judgment. Produce a concise findings report as your final reply.\n"
}

// System renders the system prompt: SystemParts' stable part followed by its
// session part.
func System(opts Options) (string, error) {
	stable, session, err := SystemParts(opts)
	if err != nil {
		return "", err
	}
	return stable + session, nil
}

// SystemParts renders the system prompt in two parts, sealed as two blocks.
//
// Providers cache a prompt by its prefix, and a sealed block's opening tag
// carries the hash of its whole content, so any change inside a block changes
// the block from its first bytes. Stable comes first: the repository and
// workspace maps, the work contracts and the voice. It is the same for every
// session in a repository and every turn of a session, so a provider can
// serve it from cache across sessions, fleet workers and sibling explore
// subagents. Session follows: the identity, the carrier (goal, plan or
// profile), the persona, the skills list, the exploration note and preamble
// and the sandbox environment, which differ between agents and can change
// within a session; a change there leaves the stable block cached.
//
// Exactly one carrier may be active: if Carrier is set, only that carrier's
// text may be non-empty; if Carrier is none, no carrier text may be provided.
func SystemParts(opts Options) (stable, session string, err error) {
	carrier, text, err := resolveCarrier(opts)
	if err != nil {
		return "", "", err
	}

	var st strings.Builder
	if opts.RepoMap != "" {
		st.WriteString(opts.RepoMap + "\n")
	}
	if opts.WorkspaceBlock != "" {
		st.WriteString(opts.WorkspaceBlock + "\n")
	}
	if opts.WorkDiscipline && !opts.Explore {
		st.WriteString(workDiscipline(opts.SymbolTools))
	}
	if opts.CodeMode && !opts.Explore {
		st.WriteString(codeContract())
	}
	if opts.DecisionTools && !opts.Explore {
		st.WriteString(decisionContract())
	}
	if opts.Caveman {
		st.WriteString(CavemanVoice)
	} else {
		st.WriteString(normalVoice)
	}

	var b strings.Builder
	b.WriteString(identity(opts.Provider, opts.Model))
	if carrier != CarrierNone {
		b.WriteString(fmt.Sprintf("Active %s:\n%s\n", carrier, text))
	}
	if strings.TrimSpace(opts.Persona) != "" {
		b.WriteString("Agent profile:\n" + strings.TrimSpace(opts.Persona) + "\n")
	}
	if len(opts.Skills) > 0 {
		b.WriteString("Available skills:\n")
		for _, s := range opts.Skills {
			b.WriteString("- " + s + "\n")
		}
	}
	if opts.SkillsMore > 0 {
		fmt.Fprintf(&b, "%d more skills are installed but not listed. Find one with ToolSearch, then load it with the Skill tool.\n", opts.SkillsMore)
	}
	if opts.ExploreNote != "" {
		b.WriteString(opts.ExploreNote + "\n")
	}
	if opts.Explore {
		b.WriteString(explorePreamble(opts.ExploreTools, opts.ExploreGoal))
	}
	if opts.Environment != "" {
		b.WriteString(opts.Environment + "\n")
	}
	// The prose rules close the stable block: they are the same for every
	// session, so they stay in the cached prefix.
	return proserules.Append(st.String()), b.String(), nil
}

func resolveCarrier(opts Options) (Carrier, string, error) {
	texts := map[Carrier]string{
		CarrierPlan:    opts.PlanText,
		CarrierGoal:    opts.GoalText,
		CarrierProfile: opts.ProfileText,
	}
	var active []Carrier
	for c, t := range texts {
		if strings.TrimSpace(t) != "" {
			active = append(active, c)
		}
	}

	if opts.Carrier == CarrierNone {
		if len(active) != 0 {
			return "", "", fmt.Errorf("carrier is none but text provided for %v", active)
		}
		return CarrierNone, "", nil
	}

	if len(active) != 1 || active[0] != opts.Carrier {
		return "", "", fmt.Errorf("exactly one carrier text must match the selected carrier %q", opts.Carrier)
	}
	return opts.Carrier, texts[opts.Carrier], nil
}
