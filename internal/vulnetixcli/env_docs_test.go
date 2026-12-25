package vulnetixcli

import (
	"slices"
	"strings"
	"testing"

	"github.com/vulnesis/belai/internal/docparity"
)

// TestVulnetixPageStatesTheCLIEnvironment checks the paragraph under the
// command table of docs/vulnetix.md against probeEnv, with real variables set.
func TestVulnetixPageStatesTheCLIEnvironment(t *testing.T) {
	doc := strings.Join(strings.Fields(docparity.Read(t, "docs/vulnetix.md")), " ")
	for _, want := range []string{
		"whether the API is reachable at `$VULNESIS_API_URL` (default `https://api.vdb.vulnetix.com/v1`)",
		"Every run Belai starts itself gets a fixed list of environment variables",
		"`vulnetix.pass_env`",
		"`NO_COLOR=1`, `TERM=dumb` and `HOMEBREW_NO_AUTO_UPDATE=1` are set",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("docs/vulnetix.md does not say %q", want)
		}
	}
	kept := []string{"VULNESIS_API_TOKEN", "VULNESIS_API_KEY", "VULNESIS_ORG_ID", "VULNESIS_API_URL", "VULNESIS_WEB_URL", "VULNESIS_CREDENTIALS_DIR", "VULNESIS_BRAND", "VVD_ORG", "VVD_SECRET"}
	removed := []string{"OPENAI_BASE", "ANTHROPIC_VERSION", "CLOUDFLARE_ZONE", "BELAI_THEME", "GITHUB_TOKEN", "STRIPE_API_KEY", "DB_SECRET", "SOME_OTHER_VARIABLE"}
	passed := []string{"HTTPS_PROXY", "GOPROXY", "DOCKER_HOST", "GITHUB_SHA", "VULNESIS_SCA_TIMEOUT"}
	t.Setenv("BELAI_HOME", t.TempDir())
	for _, k := range append(append(slices.Clone(kept), removed...), passed...) {
		t.Setenv(k, "v")
	}
	env := probeEnv()
	has := func(name string) bool {
		for _, e := range env {
			if strings.HasPrefix(e, name+"=") {
				return true
			}
		}
		return false
	}
	for _, k := range kept {
		if !has(k) {
			t.Errorf("%s was removed, but the page says it is kept", k)
		}
		if !strings.Contains(doc, "`"+k+"`") {
			t.Errorf("the page does not name the kept variable %s", k)
		}
	}
	for _, k := range removed {
		if has(k) {
			t.Errorf("%s was kept, but the page says it is removed", k)
		}
	}
	for _, k := range passed {
		if !has(k) {
			t.Errorf("%s was removed; the page says it is passed", k)
		}
	}
	for _, want := range []string{"HOMEBREW_NO_AUTO_UPDATE=1", "NO_COLOR=1", "TERM=dumb"} {
		if !slices.Contains(env, want) {
			t.Errorf("the environment lacks %s", want)
		}
	}
}
