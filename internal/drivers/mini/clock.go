package mini

import (
	"log"

	"github.com/OpenYAS/yass/internal/drivers/internal/common"
)

// clockDisplay drives Station Mini 2's 32-LED monochrome 7-segment display via
// /sys/class/leds/mini2:white:clock{loc}/brightness (0..255), verified in
// yandexmini_2 quasar.cfg (30bf8d0aded1d62d, lines 840-913).
type clockDisplay = common.SegmentClock

func newClockDisplay(lg *log.Logger, ledRoot string) *clockDisplay {
	c := common.NewSegmentClock(lg, common.SegmentClockConfig{
		Name:      "mini2 clock",
		Prefix:    "mini2:white:clock",
		ProbeLoc:  "A1",
		Uppercase: true,
		CenterSymbols: map[rune][]string{
			':': {"PLUS1", "PLUS2"},
			'-': {"MINUS"},
			'+': {"PLUS1", "PLUS2", "MINUS"},
		},
		DegreeLoc: "DEGREE",
		ExtraLocs: []string{"PLUS1", "PLUS2", "MINUS", "DEGREE"},
	})
	c.SysfsRoot = ledRoot
	return c
}
