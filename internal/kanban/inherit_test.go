package kanban

import (
	"strings"
	"testing"
)

// A card filed under a finding card stands for the same finding, with the
// parent's facts ahead of whatever the filing agent wrote.
func TestAHandoffInheritsItsParentsFinding(t *testing.T) {
	s := testStore(t)
	parent, _, err := s.UpsertFinding(FindingInput{Finding: "CVE-2021-23369", Title: "handlebars", Body: "package: handlebars\necosystem: npm\nversion: 4.0.11\nseverity: critical\n", Ref: refOld}, prov)
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := s.Add(ItemInput{Title: "remove handlebars", Body: "package: something-else\nEdit package.json.", Parent: parent.ID}, prov)
	if err != nil {
		t.Fatal(err)
	}
	if child.Finding != "CVE-2021-23369" {
		t.Fatalf("finding %q, want the parent's", child.Finding)
	}
	if !strings.HasPrefix(child.Body, "package: handlebars\necosystem: npm\nversion: 4.0.11\nseverity: critical\n\n") {
		t.Fatalf("the parent's facts do not lead the body: %q", child.Body)
	}
	if l, ok := LaneOf(child); !ok || l.Package != "handlebars" || l.Ecosystem != "npm" {
		t.Fatalf("lane %+v %v, want the parent's package", l, ok)
	}
}

// A parent that stands for no finding changes nothing.
func TestAHandoffFromAnOrdinaryCardHasNoFinding(t *testing.T) {
	s := testStore(t)
	parent, _, err := s.Add(ItemInput{Title: "request", Body: "package: x"}, prov)
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := s.Add(ItemInput{Title: "child", Body: "do it", Parent: parent.ID}, prov)
	if err != nil {
		t.Fatal(err)
	}
	if child.Finding != "" || child.Body != "do it" {
		t.Fatalf("an ordinary handoff changed: finding %q body %q", child.Finding, child.Body)
	}
}
