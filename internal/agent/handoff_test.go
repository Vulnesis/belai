// nosec GOSEC-G101 -- fixture credentials are fake values

package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/posture"
	"github.com/vulnesis/belai/internal/rolemanager"
	"github.com/vulnesis/belai/internal/run"
	"github.com/vulnesis/belai/internal/tools"
)

func TestHandoffGateRefusesEditBeforeTodo(t *testing.T) {
	s := testSession(t)
	s.turnIntent = rolemanager.IntentHandoff
	s.handoffTodoCalled = false

	call := rolemanager.ToolCall{Name: "Edit", Args: map[string]any{"path": "a.go", "old_string": "x", "new_string": "y"}}
	out := s.executeCall(context.Background(), call, func(Event) {}, nil)
	if !strings.Contains(out, "Todo") {
		t.Fatalf("expected handoff refusal, got %q", out)
	}
}

func TestHandoffGateAllowsTodoFirst(t *testing.T) {
	s := testSession(t)
	s.turnIntent = rolemanager.IntentHandoff
	s.handoffTodoCalled = false

	call := rolemanager.ToolCall{Name: "Todo", Args: map[string]any{"todos": []any{map[string]any{"id": "1", "content": "step", "status": "in_progress"}}}}
	out := s.executeCall(context.Background(), call, func(Event) {}, nil)
	if strings.Contains(out, "withheld") {
		t.Fatalf("expected Todo to succeed, got %q", out)
	}
	if !s.handoffTodoCalled {
		t.Fatal("handoffTodoCalled not set")
	}
}

func TestHandoffGateAllowsEditAfterTodo(t *testing.T) {
	s := testSession(t)
	s.turnIntent = rolemanager.IntentHandoff
	s.handoffTodoCalled = true

	call := rolemanager.ToolCall{Name: "Edit", Args: map[string]any{"path": "a.go", "old_string": "x", "new_string": "y"}}
	out := s.executeCall(context.Background(), call, func(Event) {}, nil)
	// The call may still be refused for other reasons (permission, file not
	// existing), but not by the handoff gate.
	if strings.Contains(out, "Todo") {
		t.Fatalf("unexpected handoff refusal after update_plan: %q", out)
	}
}

func TestHandoffGateNoEffectOutsideHandoff(t *testing.T) {
	s := testSession(t)
	s.turnIntent = rolemanager.IntentAgent
	s.handoffTodoCalled = false

	call := rolemanager.ToolCall{Name: "Edit", Args: map[string]any{"path": "a.go", "old_string": "x", "new_string": "y"}}
	out := s.executeCall(context.Background(), call, func(Event) {}, nil)
	if strings.Contains(out, "Todo") {
		t.Fatalf("unexpected handoff refusal outside handoff: %q", out)
	}
}

func TestHandoffScopeRefusesOutOfScopeRead(t *testing.T) {
	s := testSession(t)
	s.scope = []string{"internal/plan.go"}

	call := rolemanager.ToolCall{Name: "Read", Args: map[string]any{"file_path": "other.go"}}
	out := s.executeCall(context.Background(), call, func(Event) {}, nil)
	if !strings.Contains(out, "outside the handoff scope") {
		t.Fatalf("expected out-of-scope refusal, got %q", out)
	}
}

func TestHandoffScopeRefusesPathlessRead(t *testing.T) {
	s := testSession(t)
	s.scope = []string{"internal/plan.go"}

	call := rolemanager.ToolCall{Name: "Read", Args: map[string]any{}}
	out := s.executeCall(context.Background(), call, func(Event) {}, nil)
	if !strings.Contains(out, "no path argument") {
		t.Fatalf("expected pathless-refusal, got %q", out)
	}
}

func testSession(t *testing.T) *Session {
	root := t.TempDir()
	s, err := NewSession(Options{
		Cfg:      run.Config{Provider: "openai", BaseURL: "http://localhost", APIKey: "test", Model: "test"},
		Registry: tools.Default(root, false),
		Posture:  posture.Defaults(),
		Workdir:  root,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
