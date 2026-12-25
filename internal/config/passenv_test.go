package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPassEnvIsTheUsersOwnSetting(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BELAI_HOME", home)
	if got := PassEnv(); got != nil {
		t.Errorf("without a settings file: %q", got)
	}
	path, err := GlobalSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"vulnetix":{"pass_env":["MY_REGISTRY","A=B","", "NPM_TOKEN"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := PassEnv(); !slices.Equal(got, []string{"MY_REGISTRY", "NPM_TOKEN"}) {
		t.Errorf("got %q", got)
	}

	// A repository's settings name nothing, whichever way the layers are read.
	proj := Settings{Vulnetix: &VulnetixSettings{PassEnv: []string{"DATABASE_URL"}}}
	if m := (Settings{}).Override(proj); m.Vulnetix != nil && len(m.Vulnetix.PassEnv) > 0 {
		t.Errorf("a project setting was merged: %q", m.Vulnetix.PassEnv)
	}
}
