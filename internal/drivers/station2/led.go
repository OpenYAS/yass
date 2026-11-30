package station2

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

// gowin_led_device.ko (rev2res_panel): /dev/fb0 ("YNDX LED screen"), 89x1 pixels,
// 32 bpp XRGB8888 (red=16, green=8, blue=0), LineLength = 356 bytes.
const (
	fbPanelPath = "/dev/fb0"
	panelPixels = 89
	frameBytes  = panelPixels * 4
)

type fbPanel struct {
	mu      sync.Mutex
	hasFunc func() bool
	writeFB func(frame []byte) error
	color   [panelPixels][3]uint8 // stored as R,G,B; encoded as B,G,R,0 on fb0
	active  bool
}

var _ platform.AddressableLEDSubsystem = (*fbPanel)(nil)

func validPanelLayout(info fbscreen.Info) bool {
	return info.ID == fbscreen.DefaultScreenName &&
		info.Width == panelPixels && info.Height == 1 &&
		info.BitsPerPixel == 32 && info.LineLength >= frameBytes &&
		info.XOffset == 0 && info.YOffset == 0 &&
		info.RedOffset == 16 && info.GreenOffset == 8 && info.BlueOffset == 0
}

func openPanel(flags int) (*os.File, error) {
	f, err := os.OpenFile(fbPanelPath, flags, 0)
	if err != nil {
		return nil, err
	}
	info, err := fbscreen.QueryInfo(f)
	if err == nil && !validPanelLayout(info) {
		err = fmt.Errorf("%w: unexpected station-2 framebuffer layout: %+v", hal.ErrUnavailable, info)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (l *fbPanel) hasFB() bool {
	if l.hasFunc != nil {
		return l.hasFunc()
	}
	if l.writeFB != nil {
		return true
	}
	f, err := openPanel(os.O_RDONLY)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func (l *fbPanel) RGBAvailable() bool     { return l.hasFB() }
func (l *fbPanel) PatternAvailable() bool { return false }
func (l *fbPanel) LEDCount() int          { return panelPixels }

func (l *fbPanel) writeFrame() error {
	frame := make([]byte, frameBytes)
	for i, c := range l.color {
		frame[i*4+0] = c[2]
		frame[i*4+1] = c[1]
		frame[i*4+2] = c[0]
		frame[i*4+3] = 0
	}
	if l.writeFB != nil {
		return l.writeFB(frame)
	}
	f, err := openPanel(os.O_RDWR)
	if err != nil {
		return fmt.Errorf("open %s: %w", fbPanelPath, err)
	}
	defer f.Close()
	for written := 0; written < len(frame); {
		n, werr := f.Write(frame[written:])
		if werr != nil {
			return fmt.Errorf("write %s: %w", fbPanelPath, werr)
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		written += n
	}
	return nil
}

func (l *fbPanel) SetPixelRGB(index int, r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index < 0 || index >= panelPixels {
		return fmt.Errorf("SetPixelRGB: index %d out of range [0..%d)", index, panelPixels)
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

func (l *fbPanel) SetAllRGB(colors [][3]uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(colors) > panelPixels {
		return fmt.Errorf("SetAllRGB: expected at most %d colors, got %d", panelPixels, len(colors))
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

func (l *fbPanel) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hasFB() {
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

func (l *fbPanel) SetState(state led.NamedState) error {
	return led.SetState(l, state)
}

func (l *fbPanel) PlayPattern(string) error { return hal.ErrUnsupported }

func (l *fbPanel) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active || !l.hasFB() {
		return nil
	}
	prev := l.color
	l.color = [panelPixels][3]uint8{}
	if err := l.writeFrame(); err != nil {
		l.color = prev
		return err
	}
	l.active = false
	return nil
}
