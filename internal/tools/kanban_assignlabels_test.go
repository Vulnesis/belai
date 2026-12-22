package tools

import (
	"context"
	"slices"
	"testing"

	"github.com/vulnesis/belai/internal/kanban"
)

// A profile claims only cards that carry all of its labels, so a handoff
// assigned to it carries them even when the model leaves them out.
func TestHandoffCarriesTheAssigneesClaimLabels(t *testing.T) {
	b := kanbanBase(t)
	parent, _, err := b.Store.Add(kanban.ItemInput{Title: "scan"}, b.prov())
	if err != nil {
		t.Fatal(err)
	}
	b.Claim = &WorkerClaim{
		Worker: "w1", Item: parent.ID, HandoffTo: []string{"patcher", "plain"}, HandoffLabels: []string{"vuln"},
		AssigneeLabels: map[string][]string{"patcher": {"vuln"}},
	}
	for _, c := range []struct {
		title string
		args  map[string]any
		want  []string
	}{
		{"left out", map[string]any{"assignee": "patcher"}, []string{"vuln"}},
		{"named too", map[string]any{"assignee": "patcher", "labels": []any{"vuln"}}, []string{"vuln"}},
		{"claims by no label", map[string]any{"assignee": "plain"}, nil},
	} {
		c.args["title"] = c.title
		res, err := KanbanHandoff{b}.Execute(context.Background(), c.args)
		if err != nil {
			t.Fatalf("%s: %v", c.title, err)
		}
		id, _ := res.Meta["kanban_id"].(string)
		if got, _ := b.Store.Get(id); !slices.Equal(got.Labels, c.want) {
			t.Errorf("%s: labels %v, want %v", c.title, got.Labels, c.want)
		}
	}
}
