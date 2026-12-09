package telemetry

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type SystemMetrics struct {
	CPUPercent        float64 `json:"cpu_percent"`
	HostMemUsedMB     float64 `json:"host_mem_used_mb"`
	HostMemTotalMB    float64 `json:"host_mem_total_mb"`
	HostMemPercent    float64 `json:"host_mem_percent"`
	ContainerMemMB    float64 `json:"container_mem_mb"`
	ContainerMemMaxMB float64 `json:"container_mem_max_mb"`
}

var (
	sysMetricsMu     sync.Mutex
	lastMetrics      SystemMetrics
	lastMetricsTime  time.Time
	lastCPUIdle      uint64
	lastCPUTotal     uint64
	hasLastCPUSample bool
)

// ReadSystemMetrics returns host CPU/RAM and container cgroup v2 memory usage.
// Results are cached for 2 seconds and CPU delta is computed from previous
// readings so /api/overview never blocks on time.Sleep under load.
func ReadSystemMetrics() SystemMetrics {
	sysMetricsMu.Lock()
	defer sysMetricsMu.Unlock()

	now := time.Now()
	if !lastMetricsTime.IsZero() && now.Sub(lastMetricsTime) < 2*time.Second {
		return lastMetrics
	}

	var out SystemMetrics
	idle, total, ok := readProcStatCPU()
	if ok {
		if hasLastCPUSample && total > lastCPUTotal {
			totalDelta := float64(total - lastCPUTotal)
			idleDelta := float64(idle - lastCPUIdle)
			pct := (1.0 - idleDelta/totalDelta) * 100.0
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
			out.CPUPercent = pct
		} else {
			// First call only: short non-recurring sample to seed baseline.
			time.Sleep(80 * time.Millisecond)
			if idle2, total2, ok2 := readProcStatCPU(); ok2 && total2 > total {
				pct := (1.0 - float64(idle2-idle)/float64(total2-total)) * 100.0
				if pct < 0 {
					pct = 0
				} else if pct > 100 {
					pct = 100
				}
				out.CPUPercent = pct
				idle, total = idle2, total2
			}
		}
		lastCPUIdle = idle
		lastCPUTotal = total
		hasLastCPUSample = true
	}

	if totalKB, availKB, ok := readProcMemInfo(); ok && totalKB > 0 {
		usedKB := totalKB - availKB
		out.HostMemTotalMB = float64(totalKB) / 1024.0
		out.HostMemUsedMB = float64(usedKB) / 1024.0
		out.HostMemPercent = float64(usedKB) / float64(totalKB) * 100.0
	}

	if curBytes, maxBytes, ok := readCgroupV2Mem(); ok {
		out.ContainerMemMB = float64(curBytes) / (1024.0 * 1024.0)
		if maxBytes > 0 {
			out.ContainerMemMaxMB = float64(maxBytes) / (1024.0 * 1024.0)
		}
	}

	lastMetrics = out
	lastMetricsTime = now
	return out
}

func readProcStatCPU() (idle, total uint64, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0, 0, false
	}
	fields := strings.Fields(sc.Text())
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	for i := 1; i < len(fields); i++ {
		v, err := strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			continue
		}
		total += v
		if i == 4 || i == 5 { // idle + iowait
			idle += v
		}
	}
	return idle, total, total > 0
}

func readProcMemInfo() (totalKB, availKB uint64, ok bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	var gotTotal, gotAvail bool
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				totalKB, _ = strconv.ParseUint(fields[1], 10, 64)
				gotTotal = true
			}
		} else if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				availKB, _ = strconv.ParseUint(fields[1], 10, 64)
				gotAvail = true
			}
		}
		if gotTotal && gotAvail {
			break
		}
	}
	return totalKB, availKB, gotTotal && gotAvail
}

func readCgroupV2Mem() (curBytes, maxBytes uint64, ok bool) {
	rawCur, err := os.ReadFile("/sys/fs/cgroup/memory.current")
	if err != nil {
		return 0, 0, false
	}
	curBytes, err = strconv.ParseUint(strings.TrimSpace(string(rawCur)), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	if rawMax, err := os.ReadFile("/sys/fs/cgroup/memory.max"); err == nil {
		s := strings.TrimSpace(string(rawMax))
		if s != "" && s != "max" {
			maxBytes, _ = strconv.ParseUint(s, 10, 64)
		}
	}
	return curBytes, maxBytes, true
}
