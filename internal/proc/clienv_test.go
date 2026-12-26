package proc

import (
	"slices"
	"testing"
)

func TestCLIEnvPassesOnlyWhatIsListed(t *testing.T) {
	env := []string{
		"PATH=/bin", "Path=C:\\bin", "HOME=/h", "LC_ALL=C.UTF-8", "https_proxy=http://proxy", "GOPROXY=https://goproxy.example",
		"GITHUB_SHA=abc", "VULNESIS_API_URL=https://api", "VULNESIS_SCA_TIMEOUT=30s", "VVD_ORG=o", "MY_REGISTRY=r",

		"SOMETHING_NEW=x", "GITHUB_SOMETHING_NEW=x", "GITHUB_TOKEN=x", "GH_TOKEN=x", "CI_JOB_TOKEN=x", "BELAI_HOME=x",
		"VULNESIS_API_KEY=x", "VULNESIS_SIEM_TOKEN=x", "VVD_SECRET=x", "VULNETIX_API_URL=x", "VULNETIX_OTHER=x",
		"GIT_DIR=x", "OTHER_REGISTRY=x",
	}
	want := append(slices.Clone(env[:11]), "VULNETIX_API_URL=https://api", "VULNETIX_SCA_TIMEOUT=30s")
	if got := CLIEnv(env, "my_registry"); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := CLIEnv([]string{"VULNESIS_API_KEY=k", "GITHUB_TOKEN=t"}, "VULNESIS_API_KEY", "GITHUB_TOKEN"); !slices.Equal(got, []string{"VULNESIS_API_KEY=k", "GITHUB_TOKEN=t", "VULNETIX_API_KEY=k"}) {
		t.Errorf("a named variable did not pass: %q", got)
	}
}
