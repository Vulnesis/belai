package fleet

import (
	"slices"
	"testing"

	"github.com/vulnesis/belai/internal/agentprofile"
)

// Every built-in handoff target gets the labels its own profile claims by, so a
// card handed to it by name can be claimed.
func TestAssigneeLabels(t *testing.T) {
	got := assigneeLabels([]string{"belai:patcher", "no-such-profile"})
	if !slices.Equal(got["belai:patcher"], []string{"vuln"}) || len(got) != 1 {
		t.Fatalf("labels %v", got)
	}
	scout, err := agentprofile.Load("belai:vuln-scout")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range scout.Kanban.HandoffTo {
		if len(assigneeLabels([]string{name})[name]) == 0 {
			t.Errorf("%s has no claim labels", name)
		}
	}
}
