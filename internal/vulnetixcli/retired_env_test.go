package vulnetixcli

import (
	"slices"
	"testing"
)

// The CLI gets belai's variables under both names, always with belai's value,
// and nothing that was set only under a retired name.
func TestProbeEnvWritesBothNamesFromTheNewOne(t *testing.T) {
	t.Setenv("VULNESIS_API_KEY", "new")
	t.Setenv("VULNETIX_API_KEY", "old")
	t.Setenv("VULNETIX_API_TOKEN", "old")
	env := probeEnv()
	for _, want := range []string{"VULNESIS_API_KEY=new", "VULNETIX_API_KEY=new"} {
		if !slices.Contains(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, bad := range []string{"VULNETIX_API_KEY=old", "VULNETIX_API_TOKEN=old"} {
		if slices.Contains(env, bad) {
			t.Errorf("a retired name reached the CLI: %s", bad)
		}
	}
}
