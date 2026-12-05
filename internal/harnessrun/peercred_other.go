//go:build !linux

package harnessrun

import "net"

// peerCred names no peer off Linux: the socket's mode and directory are the
// check there.
func peerCred(net.Conn) (pid, uid int, ok bool) { return 0, 0, false }

func readProcStat(int) (ppid, pgrp, sid int, ok bool) { return 0, 0, 0, false }
