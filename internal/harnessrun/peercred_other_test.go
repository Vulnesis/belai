//go:build !linux && !windows

package harnessrun

func linuxPeerCred() bool { return false }
