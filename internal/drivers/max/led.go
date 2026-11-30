package max

import (
	"fmt"
	"io"
	"log"
	"os"
	"sync"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

// Community-verified facts (Yandex Station Extended, msg 134950/135631,
// rubcut's quasar-daemon, checked on a live yandexstation_2):
//
//   - the LED ring is the Android framebuffer /dev/graphics/fb5,
//     "YNDX LED ring", 24x1, 24 bpp RGB888, stride 72 bytes — one frame
//     is a plain 72-byte write;
//   - the panel (gpio_keypad) lives on /dev/input/event0 and emits
//     KEY_VOICECOMMAND (582) plus the authoritative SW_MUTE_DEVICE (14);
//   - the rotary ring is /dev/input/event2 and emits KEY_PAGEUP (104) /
//     KEY_PAGEDOWN (109) per notch — plain key events, not ABS_X;
//   - the HID remote is /dev/input/event4.
//
// The stock Max firmware has no amixer; the community uses tinymix2.

// fbRingPath is the ring framebuffer; overridden in tests.
var fbRingPath = "/dev/graphics/fb5"

// ringPixels and frameBytes describe the fb5 geometry.
const (
	ringPixels = 24
	frameBytes = 72 // 24 px * 3 bytes RGB888, stride == 72
)

// ledRing drives the 24-px ring by writing RGB888 frames into fb5.
type ledRing struct {
	lg *log.Logger

	mu      sync.Mutex
	fbPath  string                   // test override
	writeFB func(frame []byte) error // test hook (overrides fbPath)
	color   [ringPixels][3]uint8
	active  bool // only blank a framebuffer this instance has written
}

func (l *ledRing) hasFB() bool {
	if l.writeFB != nil {
		return true
	}
	path := l.fbPath
	if path == "" {
		path = fbRingPath
	}
	_, err := os.Stat(path)
	return err == nil
}

func (l *ledRing) RGBAvailable() bool     { return l.hasFB() }
func (l *ledRing) PatternAvailable() bool { return false }

var _ platform.AddressableLEDSubsystem = (*ledRing)(nil)

func (l *ledRing) LEDCount() int { return ringPixels }

func (l *ledRing) SetPixelRGB(index int, r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index < 0 || index >= ringPixels {
		return fmt.Errorf("SetPixelRGB: index %d out of range [0..%d)", index, ringPixels)
	}
	if !l.hasFB() {
		return hal.ErrUnavailable
	}
	prev := l.color[index]
	wasActive := l.active
	l.active = true
	l.color[index] = [3]uint8{r, g, b}
	if err := l.writeFrame(); err != nil {
		l.color[index] = prev
		l.active = wasActive
		return err
	}
	return nil
}

func (l *ledRing) SetAllRGB(colors [][3]uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(colors) > ringPixels {
		return fmt.Errorf("SetAllRGB: expected at most %d colors, got %d", ringPixels, len(colors))
	}
	if !l.hasFB() {
		return hal.ErrUnavailable
	}
	prev := l.color
	wasActive := l.active
	l.active = true
	for i, c := range colors {
		l.color[i] = c
	}
	if err := l.writeFrame(); err != nil {
		l.color = prev
		l.active = wasActive
		return err
	}
	return nil
}

// writeFrame composes the 72-byte RGB888 frame and sends it to fb5.
func (l *ledRing) writeFrame() error {
	frame := make([]byte, frameBytes)
	for i, c := range l.color {
		frame[i*3+0] = c[0]
		frame[i*3+1] = c[1]
		frame[i*3+2] = c[2]
	}
	if l.writeFB != nil {
		return l.writeFB(frame)
	}
	path := l.fbPath
	if path == "" {
		path = fbRingPath
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	if err := writeFullFrame(f, frame); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func (l *ledRing) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.setRGBLocked(r, g, b)
}

func (l *ledRing) setRGBLocked(r, g, b uint8) error {
	if !l.hasFB() {
		l.lg.Printf("[max-indicator] RGB set (fb ring not present) -> (%d, %d, %d)", r, g, b)
		return hal.ErrUnavailable
	}
	l.active = true
	previous := l.color
	for i := range l.color {
		l.color[i] = [3]uint8{r, g, b}
	}
	if err := l.writeFrame(); err != nil {
		l.color = previous // Cache records only the last successful write.
		return err
	}
	return nil
}

// SetState applies a named state; the ring is a uniform strip, so the
// whole ring gets the state color.
func (l *ledRing) SetState(state led.NamedState) error {
	return led.SetState(l, state)
}

func (l *ledRing) PlayPattern(string) error { return hal.ErrUnsupported }

func (l *ledRing) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active {
		return nil
	}
	err := l.setRGBLocked(0, 0, 0)
	if err == nil {
		l.active = false
	}
	return err
}

// GetColor returns the last written color (test helper).
func (l *ledRing) GetColor() [3]uint8 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.color[0]
}

func writeFullFrame(w io.Writer, frame []byte) error {
	n, err := w.Write(frame)
	if err != nil {
		return err
	}
	if n != len(frame) {
		return io.ErrShortWrite
	}
	return nil
}
