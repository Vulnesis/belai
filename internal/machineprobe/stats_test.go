package machineprobe

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

func TestAMDGPUsFromFakeSysfs(t *testing.T) {
	drm := t.TempDir()
	write := func(card, file, v string) {
		dir := filepath.Join(drm, card, "device")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// An AMD APU without a product name.
	write("card1", "vendor", "0x1002")
	write("card1", "mem_info_vram_total", "4294967296")
	write("card1", "mem_info_vram_used", "1073741824")
	write("card1", "gpu_busy_percent", "12")
	write("card1", "uevent", "DRIVER=amdgpu\nPCI_ID=1002:15BF\n")
	// A discrete card with a name.
	write("card2", "vendor", "0x1002")
	write("card2", "mem_info_vram_total", "17179869184")
	write("card2", "mem_info_vram_used", "0")
	write("card2", "gpu_busy_percent", "250")
	write("card2", "product_name", "Radeon RX 7800 XT")
	// A connector, an Intel card, and an AMD card without VRAM files.
	write("card1-DP-1", "vendor", "0x1002")
	write("card0", "vendor", "0x8086")
	write("card3", "vendor", "0x1002")

	g := amdGPUs(drm)
	if len(g) != 2 {
		t.Fatalf("want 2 AMD GPUs, got %+v", g)
	}
	if g[0].Name != "AMD GPU 1002:15BF" || g[0].VRAMTotal != 4<<30 || g[0].VRAMFree != 3<<30 || g[0].UtilPct != 12 {
		t.Fatalf("apu %+v", g[0])
	}
	if g[1].Name != "Radeon RX 7800 XT" || g[1].VRAMFree != 16<<30 || g[1].UtilPct != 100 {
		t.Fatalf("discrete %+v", g[1])
	}
	if amdGPUs(filepath.Join(drm, "missing")) != nil {
		t.Fatal("a missing drm directory reads as no GPUs")
	}

	// Alongside NVIDIA, the total stays capped.
	smi := func(context.Context) string {
		return strings.Repeat("NVIDIA A100, 81920, 1024, 40\n", maxGPUs)
	}
	s := readStats(context.Background(), statsSources{gpus: smi, drm: drm})
	if len(s.GPUs) != maxGPUs {
		t.Fatalf("want %d GPUs at most, got %d", maxGPUs, len(s.GPUs))
	}
}
