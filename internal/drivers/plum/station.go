// Package plum implements the Yandex Station Lite 2 driver. The model
// facts come from the community system dump (Yandex Station Extended
// chat, msg 121115, "STATION-SYSTEM-public.md", verified on a live
// device), primary Device Tree (plum-fdt.dts), and 0001-plum.patch:
// platform `plum`, Amlogic AXG, 3-LED RGB ring over sysfs (1-based
// plum:*:ring1..3), 0-based white 7-segment clock (plum:white:clock{A..G}{0..3}
// + clock{DH,DL,DM,DEGREE,H0..H3}), mic mute on gpio-keys (EV_SW 14),
// aw9610x capacitive touch on event2 (EV_KEY 582=Action, 114=Vol-, 115=Vol+),
// and 8ch/48kHz TDM capture (hw:0,0) because PDM is disabled on this board.
package plum

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

const (
	micSwitchDev = "/dev/input/event1" // gpio-keys: mute-key + mute-switch (SW_MUTE 14)
	touchDev     = "/dev/input/event2" // aw9610x: plum-fdt linux,keycodes <0x246 0x72 0x73>
)

// New builds the Yandex Station Lite 2 driver.
func New(opts platform.Options) (platform.Station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	st := &station{
		lg:     opts.Logger,
		caps:   common.Caps(device.ModelLite2),
		ctx:    ctx,
		cancel: cancel,
	}
	// PDM platform probe fails on this board (no reserved memory); the
	// mic array is reachable through the TDM card, 8 channels @ 48 kHz.
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice:        "default",
		CaptureDevice:         "hw:0,0",
		DefaultRate:           48000,
		DefaultCh:             2,
		Chime:                 audio.ChimeActivation,
		CaptureRate:           48000,
		CaptureChannels:       8,
		CaptureOutputRate:     48000,
		CaptureOutputChannels: 8,
		RawStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   8,
			Format:     "S16_LE",
			Layout:     hal.LayoutRaw8Ch,
		},
	}, opts.Logger)
	st.led = &ledRing{lg: opts.Logger}
	st.display = common.NewSegmentClock(opts.Logger, common.SegmentClockConfig{
		Name:      "plum clock",
		Prefix:    "plum:white:clock",
		ProbeLoc:  "A0",
		Uppercase: true,
		ZeroBased: true,
		CenterSymbols: map[rune][]string{
			':': {"DH", "DL"},
			'-': {"DM"},
		},
		DegreeLoc: "DEGREE",
		ExtraLocs: []string{"DH", "DL", "DM", "DEGREE", "H0", "H1", "H2", "H3"},
	})
	st.input = evdev.NewMultiInput(16)
	resolvedMute := micSwitchDev
	if m, ok := evdev.FindByName("", "gpio-keys"); ok {
		resolvedMute = m
	}
	st.input.Add(evdev.New(opts.Logger, resolvedMute, st.input.Channel(), nil, evdev.WithSwitchMute(), evdev.WithMuteState(st.input.SetMuteState)))
	resolvedTouch := touchDev
	if t, ok := evdev.FindByName("", "aw933xx_aw9610x"); ok {
		resolvedTouch = t
	} else if t, ok := evdev.FindByName("", "aw9610x"); ok {
		resolvedTouch = t
	}
	// Do not grab touch evdev: stock maind reads it concurrently when running.
	st.input.Add(evdev.New(opts.Logger, resolvedTouch, st.input.Channel(), nil, evdev.WithActionKey582()))
	return st, nil
}

// station is the driver profile for Yandex Station Lite 2.
type station struct {
	lg      *log.Logger
	caps    capability.Device
	audio   *alsa.Audio
	led     *ledRing
	display *common.SegmentClock
	input   *evdev.MultiInput
	ctx     context.Context
	cancel  context.CancelFunc
}

func (s *station) ID() string                      { return device.ModelLite2 }
func (s *station) Platform() string                { return device.PlatformPlum }
func (s *station) Name() string                    { return "Yandex Station Lite 2" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return s.display }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}

// LED returns the driver's low-level LED subsystem.
func (s *station) LED() platform.LEDSubsystem { return s.led }

func (s *station) Init(ctx context.Context) error {
	s.lg.Printf("[station-lite-2] initializing plum hardware")
	s.input.Start(s.ctx)
	return nil
}

// Close releases all hardware resources held by the driver.
func (s *station) Close() error {
	s.cancel()
	s.input.Stop()
	_ = s.audio.StopPlayback()
	_ = s.led.Stop()
	return nil
}

// ledRing drives the 3-segment RGB ring over sysfs. Indices are
// 1-based on this model: plum:{red,green,blue}:ring{1,2,3} (aw9110).
type ledRing struct {
	lg *log.Logger

	mu        sync.Mutex
	sysfsRoot string                       // test override
	writeNode func(node, val string) error // test hook
	active    bool                         // a write was attempted; Stop never touches an unused device
}

func (l *ledRing) hasSysfs() bool {
	if l.writeNode != nil {
		return true
	}
	root := l.sysfsRoot
	if root == "" {
		root = "/sys/class/leds"
	}
	_, err := os.Stat(filepath.Join(root, "plum:red:ring1", "brightness"))
	return err == nil
}

var _ platform.AddressableLEDSubsystem = (*ledRing)(nil)

func (l *ledRing) LEDCount() int          { return 3 }
func (l *ledRing) RGBAvailable() bool     { return l.hasSysfs() }
func (l *ledRing) PatternAvailable() bool { return false }

func (l *ledRing) writeRingPixel(ring int, r, g, b uint8) error {
	root := l.sysfsRoot
	if root == "" {
		root = "/sys/class/leds"
	}
	l.active = true
	var errs []error
	rStr, gStr, bStr := strconv.Itoa(int(r)), strconv.Itoa(int(g)), strconv.Itoa(int(b))
	nodes := []struct{ name, val string }{
		{fmt.Sprintf("plum:red:ring%d", ring), rStr},
		{fmt.Sprintf("plum:green:ring%d", ring), gStr},
		{fmt.Sprintf("plum:blue:ring%d", ring), bStr},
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
		if err := l.writeRingPixel(ring, r, g, b); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) SetPixelRGB(index int, r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index < 0 || index >= 3 {
		return fmt.Errorf("SetPixelRGB: index %d out of range [0..3)", index)
	}
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	return l.writeRingPixel(index+1, r, g, b)
}

func (l *ledRing) SetAllRGB(colors [][3]uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(colors) > 3 {
		return fmt.Errorf("SetAllRGB: expected at most 3 colors, got %d", len(colors))
	}
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	var errs []error
	for i, c := range colors {
		if err := l.writeRingPixel(i+1, c[0], c[1], c[2]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hasSysfs() {
		l.lg.Printf("[plum-indicator] RGB set (no sysfs nodes present) -> (%d, %d, %d)", r, g, b)
		return hal.ErrUnavailable
	}
	return l.writeSysfs(r, g, b)
}

func (l *ledRing) SetState(state led.NamedState) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	return led.SetState(common.RGBFunc(l.writeSysfs), state)
}

func (l *ledRing) PlayPattern(string) error { return hal.ErrUnsupported }

func (l *ledRing) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active {
		return nil
	}
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	err := l.writeSysfs(0, 0, 0)
	if err == nil {
		l.active = false
	}
	return err
}
