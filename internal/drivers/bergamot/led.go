package bergamot

import (
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/OpenYAS/yass/internal/drivers/internal/fbscreen"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

// Community-verified on live bergamot firmware 0.369.1.50 (reverse-mini-3.md):
//   - LED ring: /dev/fb0 ("logo"), 6x1 pixels, 24 bpp, pixel byte order B, G, R (18 bytes).
//   - Sysfs nodes bergamot:{red,green,blue}:logo{0..5} use trigger ledfb-logo (fb0 mirrors).
const (
	fbRingPath = "/dev/fb0"
	ledMarker  = "/sys/class/leds/bergamot:red:logo0/brightness"
	ringPixels = 6
	frameBytes = ringPixels * 3 // 6 * 3 bytes BGR888 = 18 bytes
)

type fbRing struct {
	mu      sync.Mutex
	hasFunc func() bool
	writeFB func(frame []byte) error
	color   [ringPixels][3]uint8 // stored as R,G,B; encoded as B,G,R on wire
	active  bool
}

func (l *fbRing) hasFB() bool {
	if l.hasFunc != nil {
		return l.hasFunc()
	}
	if l.writeFB != nil {
		return true
	}
	f, err := openRing(os.O_RDONLY)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func validRingLayout(info fbscreen.Info) bool {
	return info.ID == "logo" && info.Width == ringPixels && info.Height == 1 &&
		info.BitsPerPixel == 24 && info.LineLength == frameBytes &&
		info.XOffset == 0 && info.YOffset == 0 &&
		info.RedOffset == 16 && info.GreenOffset == 8 && info.BlueOffset == 0
}

func openRing(flags int) (*os.File, error) {
	if _, err := os.Stat(ledMarker); err != nil {
		return nil, hal.ErrUnavailable
	}
	f, err := os.OpenFile(fbRingPath, flags, 0)
	if err != nil {
		return nil, err
	}
	info, err := fbscreen.QueryInfo(f)
	if err == nil && !validRingLayout(info) {
		err = fmt.Errorf("%w: unexpected bergamot logo framebuffer layout: %+v", hal.ErrUnavailable, info)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (l *fbRing) RGBAvailable() bool     { return l.hasFB() }
func (l *fbRing) PatternAvailable() bool { return false }
func (l *fbRing) LEDCount() int          { return ringPixels }

var _ platform.AddressableLEDSubsystem = (*fbRing)(nil)

func (l *fbRing) writeFrame() error {
	frame := make([]byte, frameBytes)
	for i, c := range l.color {
		// reverse-mini-3.md §3: pixel byte order in /dev/fb0 is B, G, R.
		frame[i*3+0] = c[2]
		frame[i*3+1] = c[1]
		frame[i*3+2] = c[0]
	}
	if l.writeFB != nil {
		return l.writeFB(frame)
	}
	f, err := openRing(os.O_RDWR)
	if err != nil {
		return fmt.Errorf("open %s: %w", fbRingPath, err)
	}
	defer f.Close()
	for written := 0; written < len(frame); {
		n, werr := f.Write(frame[written:])
		if werr != nil {
			return fmt.Errorf("write %s: %w", fbRingPath, werr)
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		written += n
	}
	return nil
}

func (l *fbRing) SetPixelRGB(index int, r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index < 0 || index >= ringPixels {
		return fmt.Errorf("SetPixelRGB: index %d out of range [0..%d)", index, ringPixels)
	}
	if l.hasFunc != nil && !l.hasFunc() {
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

func (l *fbRing) SetAllRGB(colors [][3]uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(colors) > ringPixels {
		return fmt.Errorf("SetAllRGB: expected at most %d colors, got %d", ringPixels, len(colors))
	}
	if l.hasFunc != nil && !l.hasFunc() {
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

func (l *fbRing) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hasFunc != nil && !l.hasFunc() {
		return hal.ErrUnavailable
	}
	prev := l.color
	wasActive := l.active
	l.active = true
	for i := range l.color {
		l.color[i] = [3]uint8{r, g, b}
	}
	if err := l.writeFrame(); err != nil {
		l.color = prev
		l.active = wasActive
		return err
	}
	return nil
}

func (l *fbRing) SetState(state led.NamedState) error {
	return led.SetState(l, state)
}

func (l *fbRing) PlayPattern(string) error { return hal.ErrUnsupported }

func (l *fbRing) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active || (l.hasFunc != nil && !l.hasFunc()) {
		return nil
	}
	prev := l.color
	l.color = [ringPixels][3]uint8{}
	if err := l.writeFrame(); err != nil {
		l.color = prev
		return err
	}
	l.active = false
	return nil
}
