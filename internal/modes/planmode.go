package modes

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vulnesis/belai/internal/plans"
	"github.com/vulnesis/belai/internal/session"
	"github.com/vulnesis/belai/internal/tools"
)

// PlanOption is the user's choice after a plan is extracted.
type PlanOption string

const (
	PlanExecute    PlanOption = "execute"
	PlanExecuteNew PlanOption = "execute_new"
	PlanStay       PlanOption = "stay"
	PlanRefine     PlanOption = "refine"
)

// PlanRoute is the outcome of routing a plan option.
type PlanRoute struct {
	Mode   Mode
	Action string // execute, stay, refine
}

// RoutePlanOption maps a user selection to the resulting mode. Execute leaves
// plan mode (full tools restored); Stay and Refine remain in plan mode.
func RoutePlanOption(opt PlanOption) (PlanRoute, error) {
	switch opt {
	case PlanExecute, PlanExecuteNew:
		return PlanRoute{Mode: ModeAgent, Action: string(opt)}, nil
	case PlanStay:
		return PlanRoute{Mode: ModePlan, Action: "stay"}, nil
	case PlanRefine:
		return PlanRoute{Mode: ModePlan, Action: "refine"}, nil
	default:
		return PlanRoute{}, fmt.Errorf("unknown plan option %q", opt)
	}
}

// Todo is one tracked plan step.
type Todo struct {
	N    int    `json:"n"`
	Text string `json:"text"`
	Done bool   `json:"done"`
}

// PlanState is the persisted plan-mode state (enabled / executing / todos). It
// is stored as a session entry so it survives resume.
type PlanState struct {
	Enabled   bool   `json:"enabled"`
	Executing bool   `json:"executing"`
	Todos     []Todo `json:"todos"`
}

// ToEntry renders PlanState as a session entry.
func (s PlanState) ToEntry(parentID string) session.Entry {
	data, err := json.Marshal(s)
	if err != nil {
		data = []byte("{}")
	}
	return session.Entry{
		ID:       session.MustID(),
		ParentID: parentID,
		Type:     "plan_state",
		Content:  string(data),
	}
}

// PlanStateFromEntry parses a session entry back into PlanState.
func PlanStateFromEntry(e session.Entry) (PlanState, error) {
	var s PlanState
	if err := json.Unmarshal([]byte(e.Content), &s); err != nil {
		return PlanState{}, fmt.Errorf("parse plan state: %w", err)
	}
	return s, nil
}

// LatestPlanState returns the last plan_state entry, or ok=false when none.
// A malformed entry is skipped, mirroring goals.LatestGoalState.
func LatestPlanState(entries []session.Entry) (PlanState, bool) {
	var out PlanState
	found := false
	for _, e := range entries {
		if e.Type != "plan_state" {
			continue
		}
		ps, err := PlanStateFromEntry(e)
		if err != nil {
			continue
		}
		out = ps
		found = true
	}
	return out, found
}

// Progress builds a plans.Progress from the tracked todos.
func (s PlanState) Progress() *plans.Progress {
	p := plans.NewProgress(len(s.Todos))
	for _, t := range s.Todos {
		if t.Done {
			p.MarkDone(t.N)
		}
	}
	return p
}

// ApplyMarkers scans assistant text for [DONE:n] markers and writes completion
// back into s.Todos[i].Done, mutating the PlanState so the write is not
// discarded when Progress() is rebuilt on the next call.
//
// Pass only model-authored assistant text. A marker appearing in a tool result
// or a repository file must never advance the plan.
func (s *PlanState) ApplyMarkers(assistantText string) {
	for _, n := range plans.ParseDoneMarkers(assistantText) {
		for i := range s.Todos {
			if s.Todos[i].N == n {
				s.Todos[i].Done = true
			}
		}
	}
}

// writeTools are built-in edit/write tools disabled in plan mode.
var writeTools = map[string]bool{
	"write":         true,
	"edit":          true,
	"apply_patch":   true,
	"patch":         true,
	"create_file":   true,
	"delete_file":   true,
	"rename_file":   true,
	"move_file":     true,
	"copy_file":     true,
	"replace":       true,
	"remove":        true,
	"notebook_edit": true,
	"insert":        true,
}

// IsWriteTool reports whether a tool is a built-in edit/write tool. Tool
// names are case-folded so a registered "Bash" cannot bypass a lowercase key.
func IsWriteTool(name string) bool { return writeTools[strings.ToLower(name)] }

// BashAllowed reports whether a bash command is within the read-only allowlist.
// It forwards to internal/tools, the single source of truth; the read-only
// Bash tool and the read-only Git native share one parser and one word list.
func BashAllowed(command string) bool { return tools.BashAllowed(command) }

// ToolAllowed reports whether a tool call may proceed. The order is:
//   - outside plan mode: allow;
//   - guardrails off: allow everything, including write tools and Bash;
//   - write tools: deny;
//   - Bash: allow only when the user's permission rules explicitly allow it
//     AND the command is read-only;
//   - everything else: allow.
//
// This is the enforcement half of the plan-mode surface; Registry.PlanWith is
// the advertisement half. They must agree: a tool the registry still offers
// but this function refuses produces a call the model cannot understand being
// denied.
func ToolAllowed(name string, args map[string]any, planEnabled bool, s tools.PlanSurface) bool {
	if !planEnabled {
		return true
	}
	if s.GuardrailsOff {
		return true
	}
	if IsWriteTool(name) {
		return false
	}
	if strings.EqualFold(name, "bash") {
		cmd, _ := toolsArgString(args, "command")
		return s.Perms.ExplicitlyAllows("Bash", cmd) && tools.BashAllowed(cmd)
	}
	return true
}

// toolsArgString extracts a string argument from a tool call.
func toolsArgString(args map[string]any, key string) (string, bool) {
	if args == nil {
		return "", false
	}
	v, ok := args[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}
