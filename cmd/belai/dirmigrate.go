package main

import (
	"fmt"
	"os"

	"github.com/vulnesis/belai/internal/config"
	"github.com/vulnesis/belai/internal/dirmigrate"
	"github.com/vulnesis/belai/internal/version"
)

// migrateStateDirs moves ~/.vulnetix (with belai's state under it) and the
// working project's .vulnetix to their Vulnesis names, once per host, and
// records each run under "migrations" in the global settings file
// (internal/dirmigrate). Nothing reads the old names after this.
func migrateStateDirs() {
	path, err := config.GlobalSettingsPath()
	if err != nil {
		return
	}
	wd, _ := os.Getwd()
	notes, err := dirmigrate.Run(dirmigrate.Options{
		Version:  version.Version,
		Projects: dirmigrate.ProjectRoots(wd),
		Store:    dirmigrate.Store{Path: path},
	})
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "belai: "+n)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "belai: warning: state directory migration incomplete, it will retry on the next run:", err)
	}
}
