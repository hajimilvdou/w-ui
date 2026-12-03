package memlimit

import (
	"bufio"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	MiB           = int64(1 << 20)
	MicroLimit    = 40 * MiB
	MinLimit      = 64 * MiB
	MaxLimit      = 512 * MiB
	MicroVPSMax   = 320 * MiB // <= 320 MiB RAM (256MB micro VPS / container) pins to 40 MiB
	SmallVPSMax   = 600 * MiB // <= 600 MiB RAM (384–512MB low-spec VPS) pins to 64 MiB
)

// ComputeLimit computes an adaptive Go runtime soft memory limit from effective host/cgroup RAM:
//   - On 256 MB micro VPS / container (MemTotal <= 320 MiB): pins to 40 MiB for strict OOM safety.
//   - On 384-512 MB low-spec VPS (MemTotal <= 600 MiB): pins to 64 MiB for OOM safety.
//   - On larger VPS: scales to 25% of MemTotal clamped to [64 MiB, 512 MiB].
func ComputeLimit(totalRAMBytes int64) int64 {
	if totalRAMBytes <= 0 {
		return MinLimit
	}
	if totalRAMBytes <= MicroVPSMax {
		return MicroLimit
	}
	if totalRAMBytes <= SmallVPSMax {
		return MinLimit
	}
	quarter := totalRAMBytes / 4
	if quarter < MinLimit {
		return MinLimit
	}
	if quarter > MaxLimit {
		return MaxLimit
	}
	return quarter
}

// ComputeGCPercent picks an adaptive GOGC corresponding to the effective RAM ceiling.
func ComputeGCPercent(totalRAMBytes int64) int {
	if totalRAMBytes > 0 && totalRAMBytes <= MicroVPSMax {
		return 30
	}
	if totalRAMBytes <= 0 || totalRAMBytes <= SmallVPSMax {
		return 45
	}
	if ComputeLimit(totalRAMBytes) > 128*MiB {
		return 80
	}
	return 50
}

// ReadSystemMemTotal reads effective RAM in bytes: min(/proc/meminfo MemTotal, cgroup v2/v1 memory limit).
func ReadSystemMemTotal() int64 {
	hostMem := parseMemInfoFile("/proc/meminfo")
	cgMem := readCgroupMemoryLimit()
	if hostMem > 0 && cgMem > 0 {
		if cgMem < hostMem {
			return cgMem
		}
		return hostMem
	}
	if cgMem > 0 {
		return cgMem
	}
	return hostMem
}

func readCgroupMemoryLimit() int64 {
	// cgroup v2: /sys/fs/cgroup/memory.max
	if v := parseCgroupLimitFile("/sys/fs/cgroup/memory.max"); v > 0 {
		return v
	}
	// cgroup v1: /sys/fs/cgroup/memory/memory.limit_in_bytes
	if v := parseCgroupLimitFile("/sys/fs/cgroup/memory/memory.limit_in_bytes"); v > 0 {
		return v
	}
	return 0
}

func parseCgroupLimitFile(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	raw := strings.TrimSpace(string(b))
	if raw == "" || raw == "max" {
		return 0
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0
	}
	// Ignore kernel sentinel values (~1<<62 / page-aligned huge numbers) representing unlimited.
	if v >= (1 << 50) {
		return 0
	}
	return v
}

func parseMemInfoFile(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			kb, err := strconv.ParseInt(fields[1], 10, 64)
			if err == nil && kb > 0 {
				return kb * 1024
			}
		}
	}
	return 0
}

// ApplyAuto sets an adaptive GOMEMLIMIT and GOGC when the operator has not explicitly set them.
// Returns the applied memory limit in bytes (or 0 if operator overrode GOMEMLIMIT).
func ApplyAuto() int64 {
	effectiveRAM := ReadSystemMemTotal()
	var applied int64
	if os.Getenv("GOMEMLIMIT") == "" {
		applied = ComputeLimit(effectiveRAM)
		debug.SetMemoryLimit(applied)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(ComputeGCPercent(effectiveRAM))
	}
	return applied
}
