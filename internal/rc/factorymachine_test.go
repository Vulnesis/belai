package rc

import (
	"testing"

	"github.com/vulnesis/belai/internal/machineprobe"
)

func TestMachinePBReportsCPUsOnlyWithALoad(t *testing.T) {
	m := machinePB(machineprobe.Stats{CPUs: 8, Load1: 3.5, LoadKnown: true, RAMTotal: 16 << 30, RAMFree: 4 << 30, DiskFree: 100 << 30,
		GPUs: []machineprobe.GPUUse{{Name: "RTX\x07 4090", VRAMTotal: 24 << 30, VRAMFree: 20 << 30, UtilPct: 40}}})
	if m.CpuCount != 8 || m.Load1 != 3.5 || m.RamFree != 4<<30 || m.DiskFree != 100<<30 {
		t.Fatalf("%+v", m)
	}
	if len(m.Gpus) != 1 || m.Gpus[0].UtilPct != 40 || m.Gpus[0].Name != "RTX 4090" {
		t.Fatalf("gpus %+v", m.Gpus)
	}
	// Without /proc/loadavg (macOS, Windows) the load is unknown: no CPUs,
	// so Keleustes does not read 0 as an idle machine.
	m = machinePB(machineprobe.Stats{CPUs: 8, RAMTotal: 1})
	if m.CpuCount != 0 || m.Load1 != 0 {
		t.Fatalf("%+v", m)
	}
}

func TestWithMachineFillsAStatus(t *testing.T) {
	if withMachine(nil) != nil {
		t.Fatal("nil stays nil")
	}
}
