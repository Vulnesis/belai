//go:build linux

package harnessrun

import "testing"

func linuxPeerCred() bool { return true }

func TestParseProcStat(t *testing.T) {
	ppid, pg, sid, ok := parseProcStat("1234 (a (weird) name) S 1 1234 1234 0 -1 4194560")
	if !ok || ppid != 1 || pg != 1234 || sid != 1234 {
		t.Fatal(ppid, pg, sid, ok)
	}
	if _, _, _, ok := parseProcStat("garbage"); ok {
		t.Fatal("parsed garbage")
	}
}
