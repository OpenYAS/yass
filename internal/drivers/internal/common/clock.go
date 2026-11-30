package common

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/OpenYAS/yass/pkg/hal"
)

const defaultLEDClassRoot = "/sys/class/leds"

var clockDigitSegments = map[rune]string{
	' ': "",
	'0': "abcdef",
	'1': "bc",
	'2': "abdeg",
	'3': "abcdg",
	'4': "bcfg",
	'5': "acdfg",
	'6': "acdefg",
	'7': "abc",
	'8': "abcdefg",
	'9': "abcdfg",
	'-': "g",
}

// SegmentClockConfig describes a sysfs-backed 4-digit 7-segment front clock
// display controlled via /sys/class/leds/<Prefix><loc>/brightness (0..255).
type SegmentClockConfig struct {
	Name          string
	Prefix        string
	ProbeLoc      string
	SysfsRoot     string
	Uppercase     bool
	ZeroBased     bool // true uses 0..3 digit suffixes (plum/bergamot), false uses 1..4 (midi/mini2)
	CenterSymbols map[rune][]string
	DegreeLoc     string
	ExtraLocs     []string
}

// SegmentClock drives a 4-digit 7-segment LED matrix over Linux LED sysfs.
type SegmentClock struct {
	mu        sync.Mutex
	lg        *log.Logger
	cfg       SegmentClockConfig
	SysfsRoot string
	HasNode   func(node string) bool
	WriteNode func(node, value string) error
}

// NewSegmentClock builds a sysfs 7-segment clock display controller.
func NewSegmentClock(lg *log.Logger, cfg SegmentClockConfig) *SegmentClock {
	return &SegmentClock{lg: lg, cfg: cfg, SysfsRoot: cfg.SysfsRoot}
}

func (c *SegmentClock) root() string {
	if c.SysfsRoot != "" {
		return c.SysfsRoot
	}
	return defaultLEDClassRoot
}

func (c *SegmentClock) hasSysfs() bool {
	if c.WriteNode != nil {
		return true
	}
	if c.cfg.ProbeLoc == "" {
		return false
	}
	node := c.cfg.Prefix + c.cfg.ProbeLoc
	if c.HasNode != nil {
		return c.HasNode(node)
	}
	_, err := os.Stat(filepath.Join(c.root(), node, "brightness"))
	return err == nil
}

func (c *SegmentClock) writeLoc(loc, val string) error {
	node := c.cfg.Prefix + loc
	if c.WriteNode != nil {
		return c.WriteNode(node, val)
	}
	return os.WriteFile(filepath.Join(c.root(), node, "brightness"), []byte(val), 0o644)
}

func (c *SegmentClock) IsAvailable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hasSysfs()
}

// DisplayInfo reports segment-clock kind and 4-digit geometry without writing sysfs.
func (c *SegmentClock) DisplayInfo() hal.DisplayInfo {
	return hal.DisplayInfo{
		Available: c.IsAvailable(),
		Kind:      "segment-clock",
		Chars:     4,
	}
}

func (c *SegmentClock) normalize(text string) ([6]rune, error) {
	frame := [6]rune{' ', ' ', ' ', ' ', ' ', ' '}
	runes := []rune(strings.ReplaceAll(text, "°", "'"))
	if len(runes) == 0 {
		return frame, nil
	}
	if len(runes) == 5 {
		runes = append(runes, ' ')
	}
	if len(runes) <= 4 && !strings.ContainsRune(text, ':') {
		if runes[len(runes)-1] == '\'' && len(runes) >= 2 {
			frame[5] = '\''
			runes = runes[:len(runes)-1]
		}
		slots := [4]int{0, 1, 3, 4}
		offset := 4 - len(runes)
		for i, r := range runes {
			if _, ok := clockDigitSegments[r]; !ok {
				return frame, fmt.Errorf("%s: unsupported character %q in %q", c.cfg.Name, r, text)
			}
			frame[slots[offset+i]] = r
		}
		return frame, nil
	}
	if len(runes) != 6 {
		return frame, fmt.Errorf("%s: unsupported frame length %d in %q", c.cfg.Name, len(runes), text)
	}
	for i, r := range runes {
		if i == 2 {
			if _, ok := c.cfg.CenterSymbols[r]; !ok && r != ' ' {
				return frame, fmt.Errorf("%s: unsupported center character %q in %q", c.cfg.Name, r, text)
			}
		} else if i == 5 {
			if r != ' ' && r != '\'' {
				return frame, fmt.Errorf("%s: unsupported degree character %q in %q", c.cfg.Name, r, text)
			}
		} else {
			if _, ok := clockDigitSegments[r]; !ok {
				return frame, fmt.Errorf("%s: unsupported digit character %q in %q", c.cfg.Name, r, text)
			}
		}
		frame[i] = r
	}
	return frame, nil
}

func (c *SegmentClock) SetText(text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasSysfs() {
		return hal.ErrUnsupported
	}
	frame, err := c.normalize(text)
	if err != nil {
		return err
	}

	basePos := byte('1')
	if c.cfg.ZeroBased {
		basePos = byte('0')
	}
	active := make(map[string]bool)
	slotPos := [4]struct {
		idx int
		pos byte
	}{{0, basePos}, {1, basePos + 1}, {3, basePos + 2}, {4, basePos + 3}}
	for _, s := range slotPos {
		for _, seg := range clockDigitSegments[frame[s.idx]] {
			b := byte(seg)
			if c.cfg.Uppercase {
				b -= 'a' - 'A'
			}
			active[string([]byte{b, s.pos})] = true
		}
	}
	for _, loc := range c.cfg.CenterSymbols[frame[2]] {
		active[loc] = true
	}
	if frame[5] != ' ' && c.cfg.DegreeLoc != "" {
		active[c.cfg.DegreeLoc] = true
	}
	return c.applyFrame(active)
}

func (c *SegmentClock) Clear() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasSysfs() {
		return hal.ErrUnsupported
	}
	return c.applyFrame(nil)
}

func (c *SegmentClock) applyFrame(active map[string]bool) error {
	segBase := byte('a')
	if c.cfg.Uppercase {
		segBase = 'A'
	}
	basePos := byte('1')
	if c.cfg.ZeroBased {
		basePos = byte('0')
	}
	for pos := basePos; pos <= basePos+3; pos++ {
		for i := byte(0); i < 7; i++ {
			loc := string([]byte{segBase + i, pos})
			val := "0"
			if active[loc] {
				val = "255"
			}
			if err := c.writeLoc(loc, val); err != nil {
				return err
			}
		}
	}
	for _, loc := range c.cfg.ExtraLocs {
		val := "0"
		if active[loc] {
			val = "255"
		}
		if err := c.writeLoc(loc, val); err != nil {
			return err
		}
	}
	return nil
}
