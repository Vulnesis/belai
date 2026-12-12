//go:build unix

package dirmigrate

import (
	"os"
	"syscall"
)

// foreignHome reports whether this process is root working in a home
// directory another user owns (sudo -E keeps HOME). Migrating there would
// leave root-owned files the user cannot write, so Run leaves it to them.
func foreignHome(home string) bool {
	if os.Geteuid() != 0 {
		return false
	}
	fi, err := os.Stat(home) // nosec GOSEC-G304 -- the user's home dir
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid != 0
}
