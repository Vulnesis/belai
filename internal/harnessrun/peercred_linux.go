//go:build linux

package harnessrun

import (
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// peerCred reads the connecting process's pid and uid (SO_PEERCRED).
func peerCred(c net.Conn) (pid, uid int, ok bool) {
	uc, isUnix := c.(*net.UnixConn)
	if !isUnix {
		return 0, 0, false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, 0, false
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || cerr != nil || cred == nil {
		// A unix socket on Linux always names its peer: an unreadable one is
		// refused, not waved through.
		return -1, -1, true
	}
	return int(cred.Pid), int(cred.Uid), true
}

// readProcStat reads a process's parent, process group and session from
// /proc/<pid>/stat.
func readProcStat(pid int) (ppid, pgrp, sid int, ok bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") // nosec GOSEC-G304 -- procfs path built from an integer pid
	if err != nil {
		return 0, 0, 0, false
	}
	return parseProcStat(string(data))
}

// parseProcStat takes the fields after the command name, which may itself
// hold spaces and parentheses: state, ppid, pgrp, session.
func parseProcStat(s string) (ppid, pgrp, sid int, ok bool) {
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, 0, 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 4 {
		return 0, 0, 0, false
	}
	var errs [3]error
	ppid, errs[0] = strconv.Atoi(f[1])
	pgrp, errs[1] = strconv.Atoi(f[2])
	sid, errs[2] = strconv.Atoi(f[3])
	return ppid, pgrp, sid, errs[0] == nil && errs[1] == nil && errs[2] == nil
}
