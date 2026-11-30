package lite

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

// ledRing drives the 3-ring RGB LED over sysfs
// (micro:{red,green,blue}:ring{1..3}) with a fallback to the firmware
// pattern player (led_util) when sysfs nodes are absent.
type ledRing struct {
	lg *log.Logger

	mu          sync.Mutex
	writeMu     sync.Mutex
	sysfsRoot   string                       // test override, default "/sys/class/leds"
	writeNode   func(node, val string) error // test hook
	active      bool                         // a write was attempted; Stop never touches an unused device
	ledUtilPath string
	patternDir  string
	proc        *common.PatternPlayer
	ani         *led.Animator
}

func (l *ledRing) animator() *led.Animator {
	if l.ani == nil {
		l.ani = led.NewAnimator(sysfsTarget{h: l}, led.Color{0, 0, 0})
	}
	return l.ani
}

func (l *ledRing) hasSysfs() bool {
	if l.writeNode != nil {
		return true
	}
	root := l.sysfsRoot
	if root == "" {
		root = "/sys/class/leds"
	}
	_, err := os.Stat(filepath.Join(root, "micro:red:ring1", "brightness"))
	return err == nil
}

func (l *ledRing) RGBAvailable() bool {
	if l.hasSysfs() {
		return true
	}
	return l.PatternAvailable()
}

func (l *ledRing) PatternAvailable() bool {
	if _, err := os.Stat(l.ledUtilPath); err == nil {
		return true
	}
	return l.hasSysfs()
}

func (l *ledRing) LEDCount() int {
	return 3
}

func (l *ledRing) SetPixelRGB(index int, r, g, b uint8) error {
	if index < 0 || index >= 3 {
		return fmt.Errorf("led index %d out of range (0..2)", index)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ani != nil {
		_ = l.ani.Stop()
	}
	if l.proc != nil {
		_ = l.proc.Stop()
	}
	if !l.hasSysfs() {
		return hal.ErrUnsupported
	}
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	return l.writeRing(index+1, r, g, b)
}

func (l *ledRing) SetAllRGB(colors [][3]uint8) error {
	count := l.LEDCount()
	if len(colors) != count {
		return fmt.Errorf("SetAllRGB: expected %d colors, got %d", count, len(colors))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ani != nil {
		_ = l.ani.Stop()
	}
	if l.proc != nil {
		_ = l.proc.Stop()
	}
	if !l.hasSysfs() {
		return hal.ErrUnsupported
	}
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	return l.writeSysfsAll(colors)
}

func (l *ledRing) writeRing(ring int, r, g, b uint8) error {
	root := l.sysfsRoot
	if root == "" {
		root = "/sys/class/leds"
	}
	l.active = true
	var errs []error
	rStr, gStr, bStr := strconv.Itoa(int(r)), strconv.Itoa(int(g)), strconv.Itoa(int(b))
	nodes := []struct{ name, val string }{
		{fmt.Sprintf("micro:red:ring%d", ring), rStr},
		{fmt.Sprintf("micro:green:ring%d", ring), gStr},
		{fmt.Sprintf("micro:blue:ring%d", ring), bStr},
	}
	for _, n := range nodes {
		if l.writeNode != nil {
			if err := l.writeNode(n.name, n.val); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", n.name, err))
			}
		} else {
			if err := os.WriteFile(filepath.Join(root, n.name, "brightness"), []byte(n.val), 0644); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) writeSysfs(r, g, b uint8) error {
	var errs []error
	for ring := 1; ring <= 3; ring++ {
		if err := l.writeRing(ring, r, g, b); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) SetState(state led.NamedState) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ani != nil {
		_ = l.ani.Stop()
	}
	if l.proc != nil {
		_ = l.proc.Stop()
	}
	return l.setNamedLocked(state)
}

// setNamedLocked applies a semantic state; the caller holds l.mu.
func (l *ledRing) setNamedLocked(state led.NamedState) error {
	if l.hasSysfs() {
		l.writeMu.Lock()
		defer l.writeMu.Unlock()
		return led.SetState(sysfsTargetUnlocked{h: l}, state)
	}
	// Firmware pattern names differ from semantic states.
	pattern, ok := map[led.NamedState]string{
		led.StateListening: "alice_listening",
		led.StateThinking:  "alice_thinking",
		led.StateSpeaking:  "alice_speaking",
		led.StateError:     "error",
		led.StateMuted:     "mics_muted",
		led.StateVolume:    "volume",
		led.StateOff:       "off",
		led.StateIdle:      "off",
	}[state]
	if !ok {
		pattern = "off"
	}
	return l.playPatternLocked(pattern)
}

func (l *ledRing) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ani != nil {
		_ = l.ani.Stop()
	}
	if l.proc != nil {
		_ = l.proc.Stop()
	}
	if l.hasSysfs() {
		l.writeMu.Lock()
		defer l.writeMu.Unlock()
		return l.writeSysfs(r, g, b)
	}
	// Without sysfs only the known state colors can be reproduced by
	// firmware patterns; arbitrary colors are unsupported.
	for _, st := range []led.NamedState{led.StateListening, led.StateThinking, led.StateVolume, led.StateError, led.StateOff} {
		if c, _ := led.StateColor(st); c == (led.Color{r, g, b}) {
			return l.setNamedLocked(st)
		}
	}
	return hal.ErrUnsupported
}

func (l *ledRing) PlayPattern(pattern string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.playPatternLocked(pattern)
}

func (l *ledRing) playPatternLocked(pattern string) error {
	if !common.ValidPatternName.MatchString(pattern) {
		return fmt.Errorf("invalid LED pattern")
	}
	if l.ani != nil {
		_ = l.ani.Stop()
	}
	if l.proc != nil {
		_ = l.proc.Stop()
	}
	if pattern == "off" {
		l.writeMu.Lock()
		if l.active && l.hasSysfs() {
			_ = l.writeSysfs(0, 0, 0)
			l.active = false
		}
		l.writeMu.Unlock()
		return nil
	}
	patFile := filepath.Join(l.patternDir, pattern+".led")
	if _, err := os.Stat(patFile); err == nil && l.proc != nil {
		if _, errUtil := os.Stat(l.ledUtilPath); errUtil == nil {
			return l.proc.Start(l.ledUtilPath, patFile)
		}
	}
	// Fallback to pure Go autonomous pattern if sysfs is available
	if l.hasSysfs() {
		pat := led.GeneratePattern(pattern, 3)
		if pat != nil && len(pat.Frames) > 0 {
			return l.animator().Play(context.Background(), pat)
		}
	}
	return os.ErrNotExist
}

func (l *ledRing) writeSysfsAll(colors [][3]uint8) error {
	var errs []error
	for i := 0; i < len(colors) && i < 3; i++ {
		c := colors[i]
		if err := l.writeRing(i+1, c[0], c[1], c[2]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var errs []error
	if l.ani != nil {
		errs = append(errs, l.ani.Stop())
	}
	if l.proc != nil {
		errs = append(errs, l.proc.Stop())
	}
	l.writeMu.Lock()
	if l.active {
		if !l.hasSysfs() {
			errs = append(errs, hal.ErrUnavailable)
		} else if err := l.writeSysfs(0, 0, 0); err != nil {
			errs = append(errs, err)
		} else {
			l.active = false
		}
	}
	l.writeMu.Unlock()
	return errors.Join(errs...)
}

// sysfsTarget adapts ledRing to led.Target and led.MultiTarget.
type sysfsTarget struct{ h *ledRing }

func (t sysfsTarget) SetRGB(r, g, b uint8) error {
	t.h.writeMu.Lock()
	defer t.h.writeMu.Unlock()
	return t.h.writeSysfs(r, g, b)
}

func (t sysfsTarget) SetAllRGB(colors [][3]uint8) error {
	t.h.writeMu.Lock()
	defer t.h.writeMu.Unlock()
	return t.h.writeSysfsAll(colors)
}

// sysfsTargetUnlocked adapts ledRing to led.SetState without re-locking writeMu.
type sysfsTargetUnlocked struct{ h *ledRing }

func (t sysfsTargetUnlocked) SetRGB(r, g, b uint8) error { return t.h.writeSysfs(r, g, b) }
