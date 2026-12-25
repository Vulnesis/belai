package vulnetixcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func versionCLI(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake")
	}
	bin := filepath.Join(t.TempDir(), Binary)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin
}

func TestCheckScanVersion(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
		says       string
	}{
		{"old", "echo 0.6.3", false, "installed: 0.6.3"},
		{"old with v", "echo v0.5.12", false, "installed: 0.5.12"},
		{"candidate of the minimum", "echo 0.6.4-rc.1", false, "installed: 0.6.4-rc.1"},
		{"exact", "echo 0.6.4", true, ""},
		{"exact with v", "echo v0.6.4", true, ""},
		{"newer patch", "echo 0.6.10", true, ""},
		{"newer minor", "echo 0.10.0", true, ""},
		{"newer major", "echo 1.0.0", true, ""},
		{"no release", "echo dev", false, "could not be read"},
		{"a version among other text", "echo 'error: needs 9.9.9'", false, "could not be read"},
		{"no output", "true", false, "could not be read"},
		{"a failing program", "echo 0.6.4; exit 1", false, "could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckScanVersion(context.Background(), versionCLI(t, tc.body))
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var old *VersionError
			if !errors.As(err, &old) || old.Missing {
				t.Fatalf("err = %v", err)
			}
			for _, want := range []string{"needs 0.6.4 or newer", tc.says, "`vulnesis update`"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q lacks %q", err, want)
				}
			}
		})
	}
}

func TestCheckScanVersionWithoutTheCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, path := range []string{"", filepath.Join(t.TempDir(), Binary)} {
		var old *VersionError
		if err := CheckScanVersion(context.Background(), path); !errors.As(err, &old) || !old.Missing || !strings.Contains(err.Error(), "needs 0.6.4 or newer (it is not installed)") {
			t.Errorf("%q: err = %v", path, err)
		}
	}
}

// Asked outside any project, so the answer is the same everywhere.
func TestScanVersionIsReadOutsideTheProject(t *testing.T) {
	project, out := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	t.Chdir(project)
	for _, k := range []string{"VULNESIS_API_KEY", "DATABASE_URL", "SOME_OTHER_VARIABLE"} {
		t.Setenv(k, "x")
	}
	bin := versionCLI(t, "{ pwd; env; } > '"+out+"'; echo 0.6.4")
	if err := CheckScanVersion(context.Background(), bin); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	dir, env, _ := strings.Cut(string(b), "\n")
	if dir != "/" {
		t.Errorf("read in %q", dir)
	}
	for _, k := range []string{"VULNESIS_API_KEY", "DATABASE_URL", "SOME_OTHER_VARIABLE"} {
		if strings.Contains(env, k+"=") {
			t.Errorf("%s was passed on", k)
		}
	}

	// The answer is kept for this file, and asked for again when the file changes.
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	if err := CheckScanVersion(context.Background(), bin); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("the unchanged program was asked again")
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 0.6.3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckScanVersion(context.Background(), bin); err == nil {
		t.Error("a changed program kept the old answer")
	}
}
