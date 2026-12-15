package main

import (
	"bytes"
	"context"
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vulnesis/belai/internal/hostmgmt"
)

// A relaunch's saved flags apply at rc's start, and a flag typed on the
// command line wins over the saved one.
func TestRCAppliesSavedFlagsUnderTheCommandLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BELAI_HOME", home)
	if err := os.MkdirAll(home+"/rc", 0o700); err != nil {
		t.Fatal(err)
	}
	saved := `{"web_shell":"true","max":"5","idle_s":"600","web_controls":"true"}`
	if err := os.WriteFile(hostmgmt.RCFlagsPath(home), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("rc", flag.ContinueOnError)
	shell := fs.Bool("web-shell", false, "")
	controls := fs.Bool("web-controls", false, "")
	max := fs.Int("max", 2, "")
	idle := fs.Duration("idle", time.Hour, "")
	if err := fs.Parse([]string{"--max=3", "--web-controls=false"}); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	rcApplySavedFlags(fs, &stderr)
	if !*shell || *controls || *max != 3 || *idle != 10*time.Minute {
		t.Fatalf("shell %v controls %v max %d idle %v", *shell, *controls, *max, *idle)
	}
	if !flagGiven(fs, "web-shell") {
		t.Fatal("a saved flag counts as given")
	}
	if s := stderr.String(); !strings.Contains(s, "--web-shell=true") || strings.Contains(s, "--max=5") {
		t.Fatalf("stderr %q", s)
	}

	var stdout bytes.Buffer
	if code := runRCCLI(context.Background(), []string{"--reset-flags"}, &stdout, &stderr); code != 0 {
		t.Fatalf("--reset-flags exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(hostmgmt.RCFlagsPath(home)); !os.IsNotExist(err) {
		t.Fatalf("rc-flags.json still there: %v", err)
	}
}
