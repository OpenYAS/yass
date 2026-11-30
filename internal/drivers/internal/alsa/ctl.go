package alsa

import (
	"math"
)

// KernelControlValue specifies an explicit integer/boolean value written to a
// Linux ALSA control before playback (e.g. releasing DAC/AMP standby switches).
type KernelControlValue struct {
	Control string
	Value   int64
}

// KernelMixer abstracts direct Linux /dev/snd/controlC* ioctl mixer access
// so models without an `amixer` binary (e.g. Android 9 on Station Max) and
// desktop unit tests can share one control path.
type KernelMixer interface {
	HasControl(name string) bool
	GetVolumePercent(controls []string) (int, error)
	SetVolumePercent(controls []string, percent int) error
	GetMuted(controls []string, inverted bool) (bool, error)
	SetMuted(controls []string, inverted, muted bool) error
	GetInt(name string) (int64, error)
	SetInt(name string, val int64) error
	Close() error
}

// DirectPCMConfig describes a raw kernel /dev/snd/pcmC*D*c capture session.
type DirectPCMConfig struct {
	Path         string
	Rate         int
	Channels     int
	PeriodFrames int
	Periods      int
}

func clampPercent(pct int) int {
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func rawToPercent(val, lo, hi int64) int {
	if lo > hi {
		lo, hi = hi, lo
	}
	if hi == lo {
		return 0
	}
	if val <= lo {
		return 0
	}
	if val >= hi {
		return 100
	}
	return int(math.Round(float64(val-lo) * 100.0 / float64(hi-lo)))
}

func percentToRaw(pct int, lo, hi int64) int64 {
	if lo > hi {
		lo, hi = hi, lo
	}
	pct = clampPercent(pct)
	if hi == lo {
		return lo
	}
	return lo + int64(math.Round(float64(pct)*float64(hi-lo)/100.0))
}
