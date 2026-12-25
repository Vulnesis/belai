package vulnetixcli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNotPassedNotice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BELAI_HOME", home)
	for _, k := range append([]string{"CARGO_REGISTRIES_TEAM_TOKEN"}, oftenNeeded...) {
		t.Setenv(k, "")
	}
	if got := NotPassedNotice(true); got != "" {
		t.Errorf("nothing is set: %q", got)
	}

	for _, k := range []string{"NPM_TOKEN", "SSH_AUTH_SOCK", "CARGO_REGISTRIES_TEAM_TOKEN", "GH_TOKEN", "SOME_OTHER_VARIABLE"} {
		t.Setenv(k, "the-value")
	}
	path := filepath.Join(home, "settings.json")
	if err := os.WriteFile(path, []byte(`{"vulnetix":{"pass_env":["GH_TOKEN"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "Not passed to the Vulnesis CLI: SSH_AUTH_SOCK, NPM_TOKEN, CARGO_REGISTRIES_TEAM_TOKEN. To pass them, list them in vulnetix.pass_env in " + path + "."
	got := NotPassedNotice(true)
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if strings.Contains(got, "the-value") {
		t.Error("a value is in the line")
	}
	if again := NotPassedNotice(true); again != "" {
		t.Errorf("said twice: %q", again)
	}
	t.Setenv("NPM_TOKEN", "")
	if again := NotPassedNotice(true); again != "" {
		t.Errorf("fewer names are nothing new: %q", again)
	}
	t.Setenv("GITHUB_TOKEN", "the-value")
	if got := NotPassedNotice(true); !strings.Contains(got, "GITHUB_TOKEN") {
		t.Errorf("a new name was not said: %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(home, notPassedFile)); err != nil || strings.Contains(string(b), "the-value") {
		t.Errorf("kept: %q, %v", b, err)
	}
}

func TestNotPassedLeavesOutWhatIsNamed(t *testing.T) {
	env := []string{"SSH_AUTH_SOCK=s", "GITHUB_TOKEN=t", "GIT_SSH_COMMAND="}
	if got := notPassed(env, []string{"SSH_AUTH_SOCK"}); !slices.Equal(got, []string{"GITHUB_TOKEN"}) {
		t.Errorf("got %q", got)
	}
}

func TestNotPassedNoticeInALogLeavesTheUserToBeTold(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BELAI_HOME", home)
	for _, k := range oftenNeeded {
		t.Setenv(k, "")
	}
	t.Setenv("NPM_TOKEN", "the-value")
	logged := notPassedLogged
	notPassedLogged = nil
	t.Cleanup(func() { notPassedLogged = logged })

	if got := NotPassedNotice(false); !strings.Contains(got, "NPM_TOKEN") {
		t.Errorf("not logged: %q", got)
	}
	if again := NotPassedNotice(false); again != "" {
		t.Errorf("logged twice by one process: %q", again)
	}
	if _, err := os.Stat(filepath.Join(home, notPassedFile)); !os.IsNotExist(err) {
		t.Errorf("a line in a log counts as told: %v", err)
	}
	if got := NotPassedNotice(true); !strings.Contains(got, "NPM_TOKEN") {
		t.Errorf("the user was not told: %q", got)
	}
	notPassedLogged = nil
	if got := NotPassedNotice(false); got != "" {
		t.Errorf("logged after the user was told: %q", got)
	}
}
