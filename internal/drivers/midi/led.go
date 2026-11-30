package midi

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

// Ring/logo geometry and stock kernel triggers. LED indices are
// 0-based on this model (verified by community fft_viz and msg 96876
// of the Yandex Station Extended chat: `cucumber:*:ring0..23`,
// `cucumber:*:logo0..5`).
const (
	ringCount = 24
	logoCount = 6

	ringTrigger = "ledfb-ring"
	logoTrigger = "ledfb-logo"
)

// ledRing drives the 24-LED ring plus 6-LED logo of Station Midi over
// sysfs (cucumber:{red,green,blue}:ring{0..23}|logo{0..5}).
//
// The stock firmware attaches kernel triggers (`ledfb-ring`,
// `ledfb-logo`) to these nodes. A direct brightness write while a
// trigger is active detaches it, and the stock indication never takes
// the LEDs back until the trigger is written again. The driver
// therefore follows an explicit protocol: capture (write `none` to
// every trigger) before drawing, release (restore `ledfb-*`) on Stop.
type ledRing struct {
	lg *log.Logger

	mu        sync.Mutex
	sysfsRoot string                       // test override
	writeNode func(node, val string) error // test hook

	color    [ringCount][3]uint8
	captured bool
	acquired map[string]string // only successfully detached trigger nodes
}

var _ platform.AddressableLEDSubsystem = (*ledRing)(nil)

func (l *ledRing) LEDCount() int { return ringCount }

func (l *ledRing) hasSysfs() bool {
	if l.writeNode != nil {
		return true
	}
	root := l.sysfsRoot
	if root == "" {
		root = "/sys/class/leds"
	}
	_, err := os.Stat(filepath.Join(root, "cucumber:red:ring0", "brightness"))
	return err == nil
}

func (l *ledRing) RGBAvailable() bool { return l.hasSysfs() }
func (l *ledRing) PatternAvailable() bool {
	return false // no separate firmware pattern player on this model
}

// put writes one node through the test hook or sysfs. The caller holds
// l.mu.
func (l *ledRing) put(name, val string) error {
	if l.writeNode != nil {
		return l.writeNode(name, val)
	}
	root := l.sysfsRoot
	if root == "" {
		root = "/sys/class/leds"
	}
	return os.WriteFile(filepath.Join(root, name), []byte(val), 0644)
}

// captureLocked marks ownership only after every detach succeeds. If a
// detach fails, restore the nodes already detached; retain failed restores
// for a later Stop retry without claiming a successful capture.
func (l *ledRing) captureLocked() error {
	if l.captured {
		return nil
	}
	if len(l.acquired) > 0 {
		if err := l.releaseLocked(); err != nil {
			return err
		}
	}
	l.acquired = make(map[string]string)
	for _, group := range []struct {
		name    string
		count   int
		trigger string
	}{{"ring", ringCount, ringTrigger}, {"logo", logoCount, logoTrigger}} {
		for i := 0; i < group.count; i++ {
			for _, c := range [...]string{"red", "green", "blue"} {
				node := fmt.Sprintf("cucumber:%s:%s%d/trigger", c, group.name, i)
				if err := l.put(node, "none"); err != nil {
					return errors.Join(fmt.Errorf("capture %s: %w", node, err), l.releaseLocked())
				}
				l.acquired[node] = group.trigger
			}
		}
	}
	l.captured = true
	return nil
}

// releaseLocked makes a best effort to blank owned LEDs and restore all
// acquired triggers, even if a brightness or trigger write fails.
func (l *ledRing) releaseLocked() error {
	if len(l.acquired) == 0 {
		return nil
	}
	var errs []error
	if l.captured {
		errs = append(errs, l.writeSysfsLocked(0, 0, 0))
	}
	l.captured = false
	for node, trigger := range l.acquired {
		if err := l.put(node, trigger); err != nil {
			errs = append(errs, fmt.Errorf("release %s: %w", node, err))
		} else {
			delete(l.acquired, node)
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) writePixelLocked(group string, index int, r, g, b uint8) error {
	var errs []error
	vals := []string{strconv.Itoa(int(r)), strconv.Itoa(int(g)), strconv.Itoa(int(b))}
	for ci, c := range [...]string{"red", "green", "blue"} {
		node := fmt.Sprintf("cucumber:%s:%s%d/brightness", c, group, index)
		if err := l.put(node, vals[ci]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", node, err))
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) writeSysfsLocked(r, g, b uint8) error {
	var errs []error
	for _, group := range []struct {
		name  string
		count int
	}{{"ring", ringCount}, {"logo", logoCount}} {
		for i := 0; i < group.count; i++ {
			if err := l.writePixelLocked(group.name, i, r, g, b); err != nil {
				errs = append(errs, err)
			}
			if group.name == "ring" {
				l.color[i] = [3]uint8{r, g, b}
			}
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) SetPixelRGB(index int, r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index < 0 || index >= ringCount {
		return fmt.Errorf("SetPixelRGB: index %d out of range [0..%d)", index, ringCount)
	}
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	if err := l.captureLocked(); err != nil {
		return err
	}
	if err := l.writePixelLocked("ring", index, r, g, b); err != nil {
		return err
	}
	l.color[index] = [3]uint8{r, g, b}
	return nil
}

func (l *ledRing) SetAllRGB(colors [][3]uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(colors) > ringCount {
		return fmt.Errorf("SetAllRGB: expected at most %d colors, got %d", ringCount, len(colors))
	}
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	if err := l.captureLocked(); err != nil {
		return err
	}
	var errs []error
	for i, c := range colors {
		if err := l.writePixelLocked("ring", i, c[0], c[1], c[2]); err != nil {
			errs = append(errs, err)
		} else {
			l.color[i] = c
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hasSysfs() {
		l.lg.Printf("[midi-indicator] RGB set (no sysfs nodes present) -> (%d, %d, %d)", r, g, b)
		return hal.ErrUnavailable
	}
	if err := l.captureLocked(); err != nil {
		return err
	}
	return l.writeSysfsLocked(r, g, b)
}

func (l *ledRing) SetState(state led.NamedState) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	if err := l.captureLocked(); err != nil {
		return err
	}
	return led.SetState(common.RGBFunc(l.writeSysfsLocked), state)
}

func (l *ledRing) PlayPattern(string) error { return hal.ErrUnsupported }

// Stop blanks the LEDs and returns control to the stock indication.
func (l *ledRing) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.acquired) == 0 {
		return nil
	}
	return l.releaseLocked()
}
