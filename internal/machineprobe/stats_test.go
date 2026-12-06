package machineprobe

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReadStatsFromFakeProc(t *testing.T) {
	dir := t.TempDir()
	load := filepath.Join(dir, "loadavg")
	mem := filepath.Join(dir, "meminfo")
	if err := os.WriteFile(load, []byte("2.50 1.10 0.90 3/812 4242\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mem, []byte("MemTotal:       16384000 kB\nMemFree:  1000 kB\nMemAvailable:    4096000 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	smi := func(context.Context) string {
		return "NVIDIA GeForce RTX 4090, 24564, 20000, 37\nbad line\nNVIDIA A100, 81920, 1024, 140\n"
	}
	s := readStats(context.Background(), statsSources{loadavg: load, meminfo: mem, diskDir: dir, gpus: smi})
	if s.CPUs <= 0 {
		t.Fatalf("cpus %d", s.CPUs)
	}
	if !s.LoadKnown || s.Load1 != 2.5 {
		t.Fatalf("load %v %v", s.Load1, s.LoadKnown)
	}
	if s.RAMTotal != 16384000*1024 || s.RAMFree != 4096000*1024 {
		t.Fatalf("ram %d %d", s.RAMTotal, s.RAMFree)
	}
	if len(s.GPUs) != 2 {
		t.Fatalf("gpus %+v", s.GPUs)
	}
	g := s.GPUs[0]
	if g.Name != "NVIDIA GeForce RTX 4090" || g.VRAMTotal != 24564<<20 || g.VRAMFree != 20000<<20 || g.UtilPct != 37 {
		t.Fatalf("gpu %+v", g)
	}
	if s.GPUs[1].UtilPct != 100 {
		t.Fatalf("utilisation is capped at 100: %+v", s.GPUs[1])
	}
}

func TestMissingSourcesReadAsUnknown(t *testing.T) {
	dir := t.TempDir()
	s := readStats(context.Background(), statsSources{
		loadavg: filepath.Join(dir, "none"),
		meminfo: filepath.Join(dir, "none"),
		diskDir: filepath.Join(dir, "missing-dir"),
	})
	if s.LoadKnown || s.RAMTotal != 0 || s.DiskFree != 0 || s.GPUs != nil {
		t.Fatalf("want unknowns, got %+v", s)
	}
	if _, ok := parseLoadavg("garbage"); ok {
		t.Fatal("garbage load parsed")
	}
	total, free := parseMeminfo("MemTotal: 1000 kB\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 25 kB\n")
	if total != 1000*1024 || free != 175*1024 {
		t.Fatalf("fallback free %d %d", total, free)
	}
}
