package rc

import (
	"context"

	"github.com/vulnesis/belai/internal/factorylink/nodev1"
	"github.com/vulnesis/belai/internal/intconv"
	"github.com/vulnesis/belai/internal/machineprobe"
	"github.com/vulnesis/belai/internal/sanitize"
)

// machinePB maps a reading onto the wire form. CPUs are reported only with
// a known load, so Keleustes never reads a missing load as an idle machine.
func machinePB(s machineprobe.Stats) *nodev1.MachineStats {
	m := &nodev1.MachineStats{
		RamTotal: s.RAMTotal,
		RamFree:  s.RAMFree,
		DiskFree: s.DiskFree,
	}
	if s.LoadKnown && s.CPUs > 0 {
		m.CpuCount = intconv.U32(s.CPUs)
		m.Load1 = s.Load1
	}
	for _, g := range s.GPUs {
		m.Gpus = append(m.Gpus, &nodev1.MachineGpu{
			Name:      sanitize.Line(g.Name, 120),
			VramTotal: g.VRAMTotal,
			VramFree:  g.VRAMFree,
			UtilPct:   g.UtilPct,
		})
	}
	return m
}

// withMachine adds the machine's cores, load, memory, disk and GPUs to a
// status (read at most every 30 s), so Keleustes can keep work off an
// overloaded host.
func withMachine(st *nodev1.HostStatus) *nodev1.HostStatus {
	if st != nil {
		st.Machine = machinePB(machineprobe.CurrentStats(context.Background()))
	}
	return st
}
