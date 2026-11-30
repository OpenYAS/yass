// Package orion implements the Yandex Station 3 driver. Facts are from
// the community reverse-engineering document verified on a live device
// (Yandex Station Extended chat, msg 51128, Lex, "orion(1).md",
// 2026-10-23/24): platform `orion`, Amlogic A5, 36-px RGB ring over
// sysfs (orion:{red,green,blue}:ring{0..35}, clockwise from 0, 3 x
// AW21036), mic-mute switch with SW_MUTE on event2, panel touch
// (aw933xx, event3) emitting KEY 581/582, and audio through
// hardvold-managed ACM8625 amplifiers.
//
// Implemented here: addressable 36-px ring LED (with ledfb trigger guard),
// panel buttons + ABS_X rotary groove, mic switch, 3-amp playback mute,
// 13ch/96kHz mroute mic/AEC capture, and the 21x12 "YNDX LED screen"
// dot-matrix display (15 Hz persistence refresh). Known but intentionally
// NOT implemented yet: RGBW ambilight (fb0, 12x2), ZigBee (/dev/ttyS2),
// and the ultrasound rig.
package orion

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/internal/drivers/internal/fbscreen"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

const (
	// Panel touch: two concentric capacitive zones. A glyph tap emits
	// KEY 582 (mapped to play_pause/action), an arc/circle gesture emits
	// KEY 581 (screensaver). Vertical gestures are ordered key pairs;
	// recognizing them is left to applications.
	panelDev = "/dev/input/event3"
	// Physical mic-mute switch: KEY 113 edges + authoritative SW_MUTE.
	muteDev = "/dev/input/event2"
)

// New builds the Yandex Station 3 driver.
func New(opts platform.Options) (platform.Station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	st := &station{
		lg:     opts.Logger,
		caps:   common.Caps(device.ModelOrion),
		ctx:    ctx,
		cancel: cancel,
	}
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice: "default",
		// Community & firmware verified (orion-system.ext4 /etc/asound.conf):
		// default capture reads `mroute` (13ch @ 96 kHz): channels 0..5 are the
		// 6 microphones (mapped from LOOPBACK-A slots 0,2,3,4,5,6) and channels
		// 6..10 are the 5 speaker feedback references (slots 8,9,11,12,13).
		CaptureDevice:         "default",
		CaptureRate:           96000,
		CaptureChannels:       13,
		CaptureOutputRate:     16000,
		CaptureOutputChannels: 1,
		CaptureTransform:      alsa.DecimateTo16kMono(96000, 13, []int{0, 1, 2, 3, 4, 5}),
		RawCaptureDevice:      "default",
		RawCaptureRate:        96000,
		RawCaptureChannels:    13,
		RawCaptureTransform:   alsa.ChannelPicker(13, []int{0, 1, 2, 3, 4, 5}),
		RawStreamInfo: hal.AudioStreamInfo{
			SampleRate: 96000,
			Channels:   6,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics6Ch,
		},
		AECDevice:   "default",
		AECRate:     96000,
		AECChannels: 13,
		AECStreamInfo: hal.AudioStreamInfo{
			SampleRate: 96000,
			Channels:   13,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics6Ref5Raw13Ch,
		},
		DefaultRate: 48000,
		DefaultCh:   2,
		Chime:       audio.ChimeActivation,
		// hardvold applies volume asynchronously (~100 ms) across the three
		// ACM8625 amplifiers (fr1, fr2, wf) verified in /etc/hardvold.config.
		// S94alsa + /etc/alsa-controls.conf also expose 'Loopback PDM Gain' (0..24).
		MicGainControl: "Loopback PDM Gain",
		MicGainMin:     0,
		MicGainMax:     24,
		MuteControls: []string{
			"fr1 Acm8625 AMP mute status",
			"fr2 Acm8625 AMP mute status",
			"wf Acm8625 AMP mute status",
		},
		MuteInverted:   true,
		VolumeSettleMs: 150,
	}, opts.Logger)
	st.led = &ledRing{lg: opts.Logger}
	st.display = fbscreen.New(opts.Logger, fbscreen.Config{
		// gowin_led_device shifts out the previous frame on write, so repeat static frames at ~15 Hz.
		RefreshInterval: 67 * time.Millisecond,
	})
	st.input = evdev.NewMultiInput(16)
	events := st.input.Channel()
	resolvedPanel := panelDev
	if p, ok := evdev.FindByName("", "aw933xx"); ok {
		resolvedPanel = p
	}
	resolvedMute := muteDev
	if m, ok := evdev.FindByName("", "mute"); ok {
		resolvedMute = m
	}
	st.input.Add(
		evdev.New(opts.Logger, resolvedPanel, events, nil, evdev.WithActionKey582(), evdev.WithABSXRotary(1000, 50)),
		evdev.New(opts.Logger, resolvedMute, events, nil, evdev.WithSwitchMute(), evdev.WithMuteState(st.input.SetMuteState)),
	)
	return st, nil
}

// station is the driver profile for Yandex Station 3.
type station struct {
	lg      *log.Logger
	caps    capability.Device
	audio   *alsa.Audio
	led     *ledRing
	input   *evdev.MultiInput
	display *fbscreen.Screen
	ctx     context.Context
	cancel  context.CancelFunc
}

func (s *station) ID() string                      { return device.ModelOrion }
func (s *station) Platform() string                { return device.PlatformOrion }
func (s *station) Name() string                    { return "Yandex Station 3" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return s.display }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}

// LED returns the driver's low-level LED subsystem (ring only; the
// ambilight strip is a separate RGBW surface, not exposed yet).
func (s *station) LED() platform.LEDSubsystem { return s.led }

func (s *station) Init(ctx context.Context) error {
	s.lg.Printf("[station-3] initializing orion hardware")
	s.input.Start(s.ctx)
	return nil
}

// Close releases all hardware resources held by the driver.
func (s *station) Close() error {
	s.cancel()
	s.input.Stop()
	_ = s.display.Close()
	_ = s.audio.Close()
	_ = s.led.Stop()
	return nil
}

const ringCount = 36

// ledRing drives the 36-px top ring over sysfs. Indices are 0-based
// and run clockwise (community probe: all 36 live, no :sync poke
// required, fb not needed; quasar_led_ring's ledfb trigger is detached
// while active and restored on Stop).
type ledRing struct {
	lg *log.Logger

	mu            sync.Mutex
	sysfsRoot     string                       // test override
	writeNode     func(node, val string) error // test hook
	readTrigger   func(node string) ([]byte, error)
	writeTrigger  func(node, val string) error
	active        bool // a write was attempted; Stop never touches an unused device
	detached      map[string]bool
	savedTriggers map[string]string
}

var _ platform.AddressableLEDSubsystem = (*ledRing)(nil)

func (l *ledRing) root() string {
	if l.sysfsRoot != "" {
		return l.sysfsRoot
	}
	return "/sys/class/leds"
}

func (l *ledRing) hasSysfs() bool {
	if l.writeNode != nil {
		return true
	}
	_, err := os.Stat(filepath.Join(l.root(), "orion:red:ring0", "brightness"))
	return err == nil
}

func (l *ledRing) RGBAvailable() bool     { return l.hasSysfs() }
func (l *ledRing) PatternAvailable() bool { return false }
func (l *ledRing) LEDCount() int          { return ringCount }

func parseActiveTrigger(raw string) string {
	start := strings.IndexByte(raw, '[')
	end := strings.IndexByte(raw, ']')
	if start < 0 || end <= start+1 {
		return ""
	}
	trig := strings.TrimSpace(raw[start+1 : end])
	if trig == "" || trig == "none" {
		return ""
	}
	return trig
}

func (l *ledRing) detachTriggerLocked(root, node string) {
	if l.writeNode != nil && l.readTrigger == nil {
		return
	}
	if l.detached == nil {
		l.detached = make(map[string]bool)
		l.savedTriggers = make(map[string]string)
	}
	if l.detached[node] {
		return
	}
	l.detached[node] = true

	var (
		raw []byte
		err error
	)
	if l.readTrigger != nil {
		raw, err = l.readTrigger(node)
	} else {
		raw, err = os.ReadFile(filepath.Join(root, node, "trigger"))
	}
	if err != nil {
		return
	}
	if activeTrig := parseActiveTrigger(string(raw)); activeTrig != "" {
		var writeErr error
		if l.writeTrigger != nil {
			writeErr = l.writeTrigger(node, "none")
		} else {
			writeErr = os.WriteFile(filepath.Join(root, node, "trigger"), []byte("none"), 0644)
		}
		if writeErr == nil {
			l.savedTriggers[node] = activeTrig
		}
	}
}

func (l *ledRing) restoreTriggersLocked(root string) {
	if (l.writeNode != nil && l.writeTrigger == nil) || len(l.savedTriggers) == 0 {
		l.detached = nil
		l.savedTriggers = nil
		return
	}
	for node, trig := range l.savedTriggers {
		if l.writeTrigger != nil {
			_ = l.writeTrigger(node, trig)
		} else {
			_ = os.WriteFile(filepath.Join(root, node, "trigger"), []byte(trig), 0644)
		}
	}
	l.detached = nil
	l.savedTriggers = nil
}

func (l *ledRing) writePixelLocked(index int, r, g, b uint8) error {
	root := l.root()
	l.active = true
	var errs []error
	nodes := [3]struct{ name, val string }{
		{fmt.Sprintf("orion:red:ring%d", index), strconv.Itoa(int(r))},
		{fmt.Sprintf("orion:green:ring%d", index), strconv.Itoa(int(g))},
		{fmt.Sprintf("orion:blue:ring%d", index), strconv.Itoa(int(b))},
	}
	for _, n := range nodes {
		l.detachTriggerLocked(root, n.name)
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
	for i := 0; i < ringCount; i++ {
		if err := l.writePixelLocked(i, r, g, b); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) SetPixelRGB(index int, r, g, b uint8) error {
	if index < 0 || index >= ringCount {
		return fmt.Errorf("orion pixel index %d out of range [0..%d)", index, ringCount)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	return l.writePixelLocked(index, r, g, b)
}

func (l *ledRing) SetAllRGB(colors [][3]uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hasSysfs() {
		return hal.ErrUnavailable
	}
	n := len(colors)
	if n > ringCount {
		n = ringCount
	}
	var errs []error
	for i := 0; i < n; i++ {
		c := colors[i]
		if err := l.writePixelLocked(i, c[0], c[1], c[2]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (l *ledRing) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.hasSysfs() {
		l.lg.Printf("[orion-indicator] RGB set (no sysfs nodes present) -> (%d, %d, %d)", r, g, b)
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
	l.restoreTriggersLocked(l.root())
	if err == nil {
		l.active = false
	}
	return err
}
