package rolemanager

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSessionHandoff(t *testing.T) {
	p := BuildSessionHandoffPayload("User: fix it\x1b[31m " + strings.Repeat("x", SessionHandoffRunes))
	if len(p.Tools) > 0 || p.UseCase != UseCaseSessionHandoff || strings.Contains(p.User, "\x1b") || len([]rune(p.User)) > SessionHandoffRunes+100 {
		t.Fatalf("payload: %d runes, use case %q", len([]rune(p.User)), p.UseCase)
	}
	ctx := context.Background()
	for name, c := range map[string]Classifier{
		"no model":    nil,
		"unreachable": &fakeClassifier{err: errors.New("down")},
		"refusal":     &fakeClassifier{raw: "I cannot help with that."},
		"cut off":     &fakeClassifier{raw: "## Goal\nfix"},
	} {
		if got := SummariseSession(ctx, c, "x"); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
	got := SummariseSession(ctx, &fakeClassifier{raw: "Sure:\n## Goal\nfix\n## Done\n-\n## State\n-\n## Next\ntest"}, "x")
	if !strings.HasPrefix(got, "## Goal\nfix") || !strings.HasSuffix(got, "test") {
		t.Errorf("%q", got)
	}
}
