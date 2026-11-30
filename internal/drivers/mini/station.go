// Package mini implements the Yandex Station Mini 1 (yandexmini) and
// Yandex Station Mini 2 (yandexmini_2) shared driver: Mini 2 adds 6-ring sysfs
// LEDs, optional 4-digit clock, 4-mic+2-ref capture, and evdev buttons/mute.
package mini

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

// New builds the Yandex Station Mini 1 driver (auto-upgrading to Mini 2
// when Mini 2 sysfs LED or device-tree markers are present on the host).
func New(opts platform.Options) (platform.Station, error) {
	return newStation(opts, hwProbe{})
}

// NewMini2 builds the driver explicitly locked to Yandex Station Mini 2
// (yandexmini_2 / station-mini-2), even before host sysfs nodes are checked.
func NewMini2(opts platform.Options) (platform.Station, error) {
	return newStation(opts, hwProbe{forceMini2: true})
}

func newStation(opts platform.Options, probe hwProbe) (*station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	isMini2, hasClock := detectMini2(probe)
	var (
		caps    capability.Device
		aud     *alsa.Audio
		input   hal.InputController   = common.NewInertInput()
		display hal.DisplayController = common.NoDisplay{}
		multiIn *evdev.MultiInput
	)
	if isMini2 {
		caps = common.Caps(device.ModelMini2)
		aud = newMini2Audio(opts.Logger)
		multiIn = newMini2Input(opts.Logger, probe.input())
		input = multiIn
		clock := newClockDisplay(opts.Logger, probe.leds())
		clock.WriteNode = probe.clockOut
		if probe.fileStat != nil {
			clock.HasNode = func(node string) bool {
				return probe.fileStat(filepath.Join(probe.leds(), node, "brightness"))
			}
		}
		display = clock
		var extra []string
		if hasClock {
			extra = append(extra, capability.FeatureDisplayText)
		}
		caps = withFeatures(caps, hasClock, extra...)
	} else {
		caps = common.Caps(device.ModelMini)
		aud = alsa.New(alsa.Config{
			PlaybackDevice: "default",
			CaptureDevice:  "default",
			DefaultRate:    48000,
			DefaultCh:      1,
			Chime:          audio.ChimeActivation,
		}, opts.Logger)
	}

	return &station{
		lg:      opts.Logger,
		caps:    caps,
		audio:   aud,
		led:     &ledRing{lg: opts.Logger, isMini2: isMini2, sysfsRoot: probe.ledRoot, dtRoot: probe.dtRoot},
		display: display,
		input:   input,
		multiIn: multiIn,
		isMini2: isMini2,
		ctx:     ctx,
		cancel:  cancel,
	}, nil
}

// station is the shared driver profile for Yandex Station Mini 1 and Mini 2.
type station struct {
	lg      *log.Logger
	caps    capability.Device
	audio   *alsa.Audio
	led     *ledRing
	display hal.DisplayController
	input   hal.InputController
	multiIn *evdev.MultiInput
	isMini2 bool
	ctx     context.Context
	cancel  context.CancelFunc
}

func (s *station) ID() string {
	if s.isMini2 {
		return device.ModelMini2
	}
	return device.ModelMini
}

func (s *station) Platform() string {
	if s.isMini2 {
		return device.PlatformYandexMini2
	}
	return device.PlatformYandexMini
}

func (s *station) Name() string {
	if s.isMini2 {
		return "Yandex Station Mini 2"
	}
	return "Yandex Station Mini"
}
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return s.display }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}
func (s *station) LED() platform.LEDSubsystem { return s.led }

func (s *station) Init(ctx context.Context) error {
	s.lg.Printf("[station-mini] initializing hardware drivers (mini2=%v)", s.isMini2)
	if s.multiIn != nil {
		s.multiIn.Start(s.ctx)
	}
	return nil
}

func (s *station) Close() error {
	s.cancel()
	if s.multiIn != nil {
		s.multiIn.Stop()
	}
	_ = s.audio.StopPlayback()
	_ = s.led.Stop()
	return nil
}

const (
	defaultMini1I2CDev = "/dev/i2c-0"
	mini1I2CAddr       = 0x3c // IS31FL3236A 18ch PWM LED driver
	is31RegEnable      = 0x00
	is31RegPWMBase     = 0x01
	is31RegUpdate      = 0x25
	is31RegModeBase    = 0x26
	is31RegFreq        = 0x4b
	mini1RingLEDCount  = 6
	mini1PWMChannels   = mini1RingLEDCount * 3
)

// ledRing drives the 6-LED RGB ring of Station Mini 2 over sysfs
// (mini2:{red,green,blue}:ring{1..6}) or Station Mini 1 over /dev/i2c-0
// (IS31FL3236A at 0x3c, 18 PWM channels). When neither interface is
// present on the host, writes return hal.ErrUnavailable.
type ledRing struct {
	lg *log.Logger

	mu              sync.Mutex
	isMini2         bool
	sysfsRoot       string                          // test override (sysfs)
	writeNode       func(node, val string) error    // test hook (sysfs)
	i2cPath         string                          // test override (i2c)
	asoundCardsPath string                          // test override
	dtRoot          string                          // test override
	writeI2C        func(uint8, byte, []byte) error // test hook (i2c)
	i2cReady        bool
	active          bool // a write was attempted; Stop never touches an unused device
}

func (l *ledRing) useSysfs() bool {
	return l.isMini2 || l.writeNode != nil || l.sysfsRoot != ""
}

func (l *ledRing) hasSysfs() bool {
	if l.writeNode != nil {
		return true
	}
	root := l.sysfsRoot
	if root == "" {
		root = "/sys/class/leds"
	}
	_, err := os.Stat(filepath.Join(root, "mini2:red:ring1", "brightness"))
	return err == nil
}

func (l *ledRing) hasI2C() bool {
	if l.writeI2C != nil {
		return true
	}
	dev := l.i2cPath
	if dev == "" {
		dev = defaultMini1I2CDev
	}
	if _, err := os.Stat(dev); err != nil {
		return false
	}
	if l.i2cPath != "" {
		return true
	}
	return l.hasMini1HostEvidence()
}

func (l *ledRing) hasMini1HostEvidence() bool {
	cardsPath := l.asoundCardsPath
	if cardsPath == "" {
		cardsPath = "/proc/asound/cards"
	}
	if raw, err := os.ReadFile(cardsPath); err == nil {
		if strings.Contains(strings.ToLower(string(raw)), "audiocodec") {
			return true
		}
	}
	dtRoot := l.dtRoot
	if dtRoot == "" {
		dtRoot = defaultDTRoot
	}
	for _, f := range []string{"compatible", "model"} {
		if raw, err := os.ReadFile(filepath.Join(dtRoot, f)); err == nil {
			norm := strings.ToLower(strings.ReplaceAll(string(raw), "\x00", " "))
			if strings.Contains(norm, "yandex,station-mini") || strings.Contains(norm, "yandexmini") || strings.Contains(norm, "sun8i") {
				return !strings.Contains(norm, "mini2")
			}
		}
	}
	return false
}

func (l *ledRing) RGBAvailable() bool {
	if l.useSysfs() {
		return l.hasSysfs()
	}
	return l.hasI2C()
}

func (l *ledRing) PatternAvailable() bool {
	return false // no firmware pattern player on this model
}

func (l *ledRing) writeI2CRegister(reg byte, data []byte) error {
	if l.writeI2C != nil {
		return l.writeI2C(mini1I2CAddr, reg, data)
	}
	dev := l.i2cPath
	if dev == "" {
		dev = defaultMini1I2CDev
	}
	return writeI2CReg(dev, mini1I2CAddr, reg, data)
}

func (l *ledRing) writeI2CRGB(r, g, b uint8) error {
	l.active = true
	if !l.i2cReady {
		if err := l.writeI2CRegister(is31RegEnable, []byte{0x01}); err != nil {
			return err
		}
		mode := make([]byte, mini1PWMChannels)
		for i := range mode {
			mode[i] = 0x03
		}
		if err := l.writeI2CRegister(is31RegModeBase, mode); err != nil {
			return err
		}
		if err := l.writeI2CRegister(is31RegFreq, []byte{0x01}); err != nil {
			return err
		}
		l.i2cReady = true
	}
	pwm := make([]byte, mini1PWMChannels)
	for i := 0; i < mini1RingLEDCount; i++ {
		pwm[i*3] = r
		pwm[i*3+1] = g
		pwm[i*3+2] = b
	}
	if err := l.writeI2CRegister(is31RegPWMBase, pwm); err != nil {
		return err
	}
	return l.writeI2CRegister(is31RegUpdate, []byte{0xaa})
}

func (l *ledRing) writeSysfs(r, g, b uint8) error {
	root := l.sysfsRoot
	if root == "" {
		root = "/sys/class/leds"
	}
	l.active = true
	var errs []error
	rStr, gStr, bStr := strconv.Itoa(int(r)), strconv.Itoa(int(g)), strconv.Itoa(int(b))
	for ring := 1; ring <= 6; ring++ {
		nodes := []struct{ name, val string }{
			{fmt.Sprintf("mini2:red:ring%d", ring), rStr},
			{fmt.Sprintf("mini2:green:ring%d", ring), gStr},
			{fmt.Sprintf("mini2:blue:ring%d", ring), bStr},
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
	}
	return errors.Join(errs...)
}

func (l *ledRing) writeRGB(r, g, b uint8) error {
	if l.useSysfs() {
		return l.writeSysfs(r, g, b)
	}
	return l.writeI2CRGB(r, g, b)
}

func (l *ledRing) available() bool {
	if l.useSysfs() {
		return l.hasSysfs()
	}
	return l.hasI2C()
}

func (l *ledRing) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.available() {
		return l.writeRGB(r, g, b)
	}
	l.lg.Printf("[mini-indicator] RGB set (no hardware LED interface present) -> (%d, %d, %d)", r, g, b)
	return hal.ErrUnavailable
}

func (l *ledRing) SetState(state led.NamedState) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.available() {
		return hal.ErrUnavailable
	}
	return led.SetState(common.RGBFunc(l.writeRGB), state)
}

func (l *ledRing) PlayPattern(string) error { return hal.ErrUnsupported }

func (l *ledRing) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active {
		return nil
	}
	if !l.available() {
		return hal.ErrUnavailable
	}
	err := l.writeRGB(0, 0, 0)
	if err == nil {
		l.active = false
	}
	return err
}
