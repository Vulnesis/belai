package harnessrun

import (
	"net"
	"os"
)

// maxAncestry bounds the parent walk of peerAllowed.
const maxAncestry = 64

// procStat is one process's parent, process group and session.
type procStat func(pid int) (ppid, pgrp, sid int, ok bool)

// peerAllowed reports whether the process on the other end of a socket
// connection may use the session socket: this account, and either this
// process or one of the harness's (a descendant of it, or in its process
// group or session). Where the platform names no peer (peerCred false), the
// socket's 0600 mode and 0700 directory are the check.
func (s *Session) peerAllowed(c net.Conn) bool {
	pid, uid, ok := peerCred(c)
	if !ok {
		return true
	}
	return allowedPeer(pid, uid, os.Getpid(), int(s.harnessPID.Load()), os.Getuid(), readProcStat)
}

// allowedPeer is peerAllowed's rule over a process table (stat).
func allowedPeer(pid, uid, self, harness, myUID int, stat procStat) bool {
	if uid != myUID || pid <= 0 {
		return false
	}
	if pid == self {
		return true
	}
	if harness <= 0 {
		// The harness has not started: no other process belongs to the session.
		return false
	}
	_, hpg, hsid, hok := stat(harness)
	for p, i := pid, 0; p > 1 && i < maxAncestry; i++ {
		if p == harness {
			return true
		}
		ppid, pg, sid, ok := stat(p)
		if !ok {
			return false
		}
		if hok && p == pid && (pg == hpg || sid == hsid) {
			return true
		}
		p = ppid
	}
	return false
}
