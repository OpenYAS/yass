package system

import (
	"runtime"
	"testing"

	"github.com/OpenYAS/yass/pkg/hal"
)

func TestReadStats(t *testing.T) {
	st := ReadStats()
	if st.CPUArch != runtime.GOARCH || st.NumCPU != runtime.NumCPU() || st.OS != runtime.GOOS {
		t.Fatalf("runtime facts missing: %+v", st)
	}
	// /proc is absent on this host (Windows); fields must stay zero, no panic.
	if runtime.GOOS != "linux" {
		if st.UptimeSec != 0 || st.MemTotalKB != 0 {
			t.Fatalf("expected zero proc fields off Linux: %+v", st)
		}
	}
}

func TestReadStatsMatchesHalType(t *testing.T) {
	var _ hal.SystemStats = ReadStats()
}
