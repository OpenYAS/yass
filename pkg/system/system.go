// Package system reads runtime metrics of the host. On Linux the values
// come from /proc; on other platforms only Go runtime facts are reported.
// Reading never fails hard: missing sources yield zero fields.
package system

import (
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/OpenYAS/yass/pkg/hal"
)

// ReadStats collects a SystemStats snapshot. It never returns an error:
// unavailable sources are simply zero.
func ReadStats() hal.SystemStats {
	st := hal.SystemStats{
		CPUArch: runtime.GOARCH,
		NumCPU:  runtime.NumCPU(),
		OS:      runtime.GOOS,
	}

	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(b))
		if len(fields) > 0 {
			if up, err := strconv.ParseFloat(fields[0], 64); err == nil {
				st.UptimeSec = int64(up)
			}
		}
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(b))
		if len(fields) >= 3 {
			l1, _ := strconv.ParseFloat(fields[0], 64)
			l5, _ := strconv.ParseFloat(fields[1], 64)
			l15, _ := strconv.ParseFloat(fields[2], 64)
			st.LoadAvg1 = l1
			st.LoadAvg5 = l5
			st.LoadAvg15 = l15
		}
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		lines := strings.Split(string(b), "\n")
		for _, line := range lines {
			if strings.HasPrefix(line, "MemTotal:") {
				parts := strings.Fields(line)
				if len(parts) >= 2 {
					if kb, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
						st.MemTotalKB = kb
					}
				}
			}
			if strings.HasPrefix(line, "MemAvailable:") {
				parts := strings.Fields(line)
				if len(parts) >= 2 {
					if kb, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
						st.MemAvailKB = kb
					}
				}
			}
		}
	}

	return st
}
