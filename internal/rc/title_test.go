package rc

import (
	"slices"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
)

// A Keleustes title reaches the child only in its environment, held to the
// harness thread-name shape; anything else is dropped, never repaired.
func TestDispatchTitle(t *testing.T) {
	if !slices.Contains(factoryDispatchFeatures, "title") {
		t.Error("the daemon does not advertise title")
	}
	if r := factoryRequest(&nodev1.Dispatch{Id: "d", Kind: "session", Title: "Fix the login redirect"}); r.Title != "Fix the login redirect" {
		t.Errorf("title = %q", r.Title)
	}
	for _, bad := range []string{"-rm -rf", "Fix\nit", "日本", strings.Repeat("a", 65), "", "bad;title"} {
		if r := factoryRequest(&nodev1.Dispatch{Id: "d", Kind: "session", Title: bad}); r.Title != "" {
			t.Errorf("%q kept as %q", bad, r.Title)
		}
	}
	env := withTitle([]string{"A=1", TitleEnv + "=inherited"}, "Upgrade Gemma broker")
	if !slices.Equal(env, []string{"A=1", TitleEnv + "=Upgrade Gemma broker"}) {
		t.Errorf("env = %v", env)
	}
	if env := withTitle([]string{TitleEnv + "=inherited"}, "-x"); len(env) != 0 {
		t.Errorf("a bad title left %v", env)
	}
	c := Child{Dispatch: "d", SessionID: "s", Title: "Fix it"}
	if strings.Contains(strings.Join(childArgs(c), " "), "Fix it") {
		t.Error("the title is in argv")
	}
	t.Setenv(TitleEnv, "Name me")
	if got := TakeTitle(); got != "Name me" {
		t.Errorf("TakeTitle = %q", got)
	}
	if got := TakeTitle(); got != "" {
		t.Errorf("the title was not unset: %q", got)
	}
}
