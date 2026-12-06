package machineprobe

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Stats is the machine now, for the host status Keleustes routes by: cores,
// the 1-minute load, memory and disk in bytes, and each GPU's use. A value
// that cannot be read is 0; Load1 is meaningful only when LoadKnown.
type Stats struct {
	CPUs      int
	Load1     float64
	LoadKnown bool
	RAMTotal  uint64
	RAMFree   uint64
	DiskFree  uint64
	GPUs      []GPUUse
}

// GPUUse is one GPU's memory and utilisation.
type GPUUse struct {
	Name      string
	VRAMTotal uint64
	VRAMFree  uint64
	UtilPct   uint32
}

// statsTTL is how long one reading is reused: status frames are frequent,
// and nvidia-smi is not free.
const statsTTL = 30 * time.Second

// gpuTimeout bounds the GPU query.
const gpuTimeout = 5 * time.Second

// maxGPUs is the most GPUs reported.
const maxGPUs = 8

var (
	statsMu   sync.Mutex
	statsAt   time.Time
	statsLast Stats
)

// CurrentStats returns the machine's stats, reading at most every 30 s.
func CurrentStats(ctx context.Context) Stats {
	statsMu.Lock()
	defer statsMu.Unlock()
	if !statsAt.IsZero() && time.Since(statsAt) < statsTTL {
		return statsLast
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		home = "/"
	}
	statsLast = readStats(ctx, statsSources{
		loadavg: "/proc/loadavg",
		meminfo: "/proc/meminfo",
		diskDir: home,
		gpus:    nvidiaSMI,
	})
	statsAt = time.Now()
	return statsLast
}

// statsSources are where a reading comes from (fakes in tests).
type statsSources struct {
	loadavg string
	meminfo string
	diskDir string
	gpus    func(ctx context.Context) string
}

func readStats(ctx context.Context, src statsSources) Stats {
	s := Stats{CPUs: runtime.NumCPU()}
	if data, err := os.ReadFile(src.loadavg); err == nil {
		s.Load1, s.LoadKnown = parseLoadavg(string(data))
	}
	if data, err := os.ReadFile(src.meminfo); err == nil {
		s.RAMTotal, s.RAMFree = parseMeminfo(string(data))
	}
	s.DiskFree = diskFreeBytes(src.diskDir)
	if src.gpus != nil {
		s.GPUs = parseNvidiaSMI(src.gpus(ctx))
	}
	return s
}

// parseLoadavg reads the 1-minute load from /proc/loadavg.
func parseLoadavg(text string) (float64, bool) {
	f := strings.Fields(text)
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// parseMeminfo reads total and available memory in bytes.
func parseMeminfo(text string) (total, free uint64) {
	vals := map[string]uint64{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		vals[strings.TrimSuffix(fields[0], ":")] = kb * 1024
	}
	total = vals["MemTotal"]
	if a, ok := vals["MemAvailable"]; ok {
		return total, a
	}
	return total, vals["MemFree"] + vals["Buffers"] + vals["Cached"]
}

// nvidiaSMI asks nvidia-smi for each GPU's name, memory (MiB) and
// utilisation; "" when there is no NVIDIA GPU or it does not answer in time.
func nvidiaSMI(ctx context.Context) string {
	bin, err := exec.LookPath("nvidia-smi")
	if err != nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, gpuTimeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin,
		"--query-gpu=name,memory.total,memory.free,utilization.gpu",
		"--format=csv,noheader,nounits").Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// parseNvidiaSMI reads `name, total MiB, free MiB, util %` lines.
func parseNvidiaSMI(out string) []GPUUse {
	var gpus []GPUUse
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, ",")
		if len(f) != 4 || len(gpus) >= maxGPUs {
			continue
		}
		total, err1 := strconv.ParseUint(strings.TrimSpace(f[1]), 10, 64)
		free, err2 := strconv.ParseUint(strings.TrimSpace(f[2]), 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		util, err := strconv.ParseUint(strings.TrimSpace(f[3]), 10, 32)
		if err != nil {
			util = 0
		}
		gpus = append(gpus, GPUUse{
			Name:      strings.TrimSpace(f[0]),
			VRAMTotal: total << 20,
			VRAMFree:  free << 20,
			UtilPct:   uint32(min(util, 100)),
		})
	}
	return gpus
}
