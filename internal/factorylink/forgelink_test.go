package factorylink

import (
	"encoding/json"
	"testing"

	"github.com/vulnesis/belai/internal/clarify"
	"github.com/vulnesis/belai/internal/sessionsync"
)

// P4: the issue the agent filed for its questions (AskUserQuestion
// issue_url) rides on the published ask; a link that is not https is
// dropped, and Keleustes checks the repository.
func TestClarifyAskCarriesItsForgeLink(t *testing.T) {
	ask := func(url string) string {
		q := clarify.Questionnaire{
			Groups:   []clarify.Group{{Context: "Which database?", Options: []clarify.Option{{Label: "A"}, {Label: "B"}}}},
			ForgeURL: url,
		}
		meta, _ := json.Marshal(map[string]any{"ask_id": "ask-1", "kind": "clarify", "questionnaire": q})
		tr := newTracked()
		if !tr.observe(sessionsync.Entry{ID: "ask-1", Type: "ask", Content: "questions from the agent", Timestamp: 4, Meta: meta}) {
			t.Fatal("the ask did not change the published state")
		}
		return tr.ask.GetForgeUrl()
	}
	if got := ask("https://github.com/acme/api/issues/7"); got != "https://github.com/acme/api/issues/7" {
		t.Errorf("forge url = %q", got)
	}
	for _, bad := range []string{"", "http://github.com/acme/api/issues/7", "https://x y", "javascript:alert(1)"} {
		if got := ask(bad); got != "" {
			t.Errorf("%q published as %q", bad, got)
		}
	}
}
