package midi

import (
	"log"

	"github.com/OpenYAS/yass/internal/drivers/internal/common"
)

// clockDisplay drives Station Midi's monochrome segmented front display via
// /sys/class/leds/cucumber:white:clock-{loc}/brightness (0..255), verified in
// maind (SHA-256 9ACBC4A9CF017F84ADB28E4EECE85BD73E56C38D614172BB6FD580ECAFDA1EB9,
// 0x1fc2c6c..0x1fc3500).
type clockDisplay = common.SegmentClock

func newClockDisplay(lg *log.Logger) *clockDisplay {
	return common.NewSegmentClock(lg, common.SegmentClockConfig{
		Name:     "midi clock",
		Prefix:   "cucumber:white:clock-",
		ProbeLoc: "a1",
		CenterSymbols: map[rune][]string{
			':': {"p3", "q3"},
		},
		DegreeLoc: "deg",
		ExtraLocs: []string{"p3", "q3", "deg"},
	})
}
